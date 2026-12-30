package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"github.com/l4ci/rota/internal/itemid"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/l4ci/rota/internal/backlog"
	"github.com/l4ci/rota/internal/jsonx"
	"github.com/l4ci/rota/internal/pystr"
	"github.com/l4ci/rota/internal/repos"
	"github.com/l4ci/rota/internal/rotatree"
	"github.com/l4ci/rota/internal/stale"
	"github.com/l4ci/rota/internal/status"
)

// The backlog views and maintenance verbs, `rota summary`, `rota status` and
// `rota refactor`. Shapes, flags and exits are the verb contract's
// (docs/contributing/contract/); the old helpers named on each verb are
// the behaviour to match.

func backlogCommands() []*Command {
	return []*Command{
		{Name: "backlog", Summary: "backlog views and upkeep", Subs: []*Command{
			{Name: "list", Fence: fenceAllowed, ReadOnly: true, Summary: "open items as sorted tables, with clusters", Repo: true, Verb: backlogList},
			{Name: "ids", Fence: fenceAllowed, ReadOnly: true, Summary: "IDs of the open items tagged with a milestone", Repo: true, Verb: backlogIDs},
			{Name: "milestones", Fence: fenceAllowed, ReadOnly: true, Summary: "milestones the given items are tagged with", Repo: true, Verb: backlogMilestones},
			{Name: "drift", Fence: fenceAllowed, ReadOnly: true, Summary: "open items that commits already mention", Repo: true, Verb: backlogDrift},
			{Name: "backfill", Fence: fenceRefused, Summary: "stamp Since: on open items that lack it", Repo: true, Verb: backlogBackfill},
			{Name: "archive", Fence: fenceRefused, Summary: "move old completed items to ARCHIVE.md", Repo: true, Verb: backlogArchive},
			{Name: "stale", Fence: fenceAllowed, ReadOnly: true, Summary: "stale map, knowledge or backlog entries", Repo: true, Verb: backlogStale},
		}},
		{Name: "summary", Fence: fenceAllowed, ReadOnly: true, Summary: "compact project state", Repo: true, Verb: summaryVerb},
		{Name: "status", Summary: "active work streams", Subs: []*Command{
			{Name: "add", Fence: fenceAllowed, Summary: "record an active work stream", Repo: true, Verb: statusAdd},
			{Name: "rm", Fence: fenceAllowed, Summary: "end a work stream and drop its handoff note", Repo: true, Verb: statusRm},
			{Name: "show", Fence: fenceAllowed, ReadOnly: true, Summary: "the active streams, or one branch's stream", Repo: true, Verb: statusShow},
			{Name: "handoff", Fence: fenceAllowed, ReadOnly: true, Summary: "path of a branch's handoff note", Repo: true, Verb: statusHandoff},
		}},
		{Name: "refactor", Summary: "refactor cycle bookkeeping", Subs: []*Command{
			{Name: "age", Fence: fenceAllowed, ReadOnly: true, Summary: "features and bugs completed since the last refactor", Repo: true, Verb: refactorAge},
			{Name: "reset", Fence: fenceRefused, Summary: "zero the since-refactor counters", Repo: true, Verb: refactorReset},
			{Name: "targets", Fence: fenceAllowed, ReadOnly: true, Summary: "what a refactor can cover", Verb: refactorTargets},
		}},
	}
}

func nullStr(s string) any {
	if s == "" {
		return nil
	}
	return s
}

// ---- backlog list ----------------------------------------------------------------

var relatedIDRe = regexp.MustCompile(itemid.IDPattern(1))

func backlogList(fs *flag.FlagSet) RunFunc {
	grep := fs.String("grep", "", "keep rows whose bullet contains this, case-insensitively")
	return func(c *Ctx, args []string) (Result, error) {
		if err := argCount(args, 0, 0, "backlog list takes no positional arguments"); err != nil {
			return Result{}, err
		}
		root, err := statusScope(c)
		if err != nil {
			return Result{}, err
		}
		be, err := openBacklog(c, root, false, "")
		if err != nil {
			return backlogFail(err)
		}
		rows, md, ok, err := backlog.OpenRows(be)
		if err != nil {
			return backlogFail(err)
		}
		data := jsonx.Obj("inProgress", []any{}, "bugs", []any{}, "features", []any{}, "tasks", []any{}, "clusters", []any{})
		if !ok {
			return Result{Data: data, Text: "No .rota/BACKLOG.md yet. Run rota init then /rota-capture."}, nil
		}
		var active []backlog.Active
		for _, e := range status.Entries(root) {
			active = append(active, backlog.Active{Branch: e.Branch, Repo: e.Repo, Items: e.Items, StartedAt: e.StartedAt})
		}
		l := backlog.BuildListing(rows, md, active, *grep)

		progress := []any{}
		for _, p := range l.InProgress {
			o := jsonx.Obj("id", p.ID, "type", p.Type, "title", p.Title, "branch", p.Branch, "startedAt", p.StartedAt)
			if p.Repo != "" {
				o.Set("repo", p.Repo)
			}
			progress = append(progress, o)
		}
		data.Set("inProgress", progress)
		issues := be.Capabilities().IssueIDs
		rowsOf := func(rs []backlog.ListRow, tagName string) []any {
			out := []any{}
			for _, r := range rs {
				o := jsonx.Obj("id", r.ID)
				if tagName != "" {
					o.Set(tagName, r.Tag)
				}
				o.Set("title", r.Title)
				o.Set("onHold", r.OnHold)
				rel := relatedIDRe.FindAllString(r.Related, -1)
				if issues {
					for i := range rel {
						rel[i] = rel[i][1:]
					}
				}
				if rel == nil {
					rel = []string{}
				}
				o.Set("related", rel)
				if r.Milestone != "" {
					o.Set("milestone", r.Milestone)
				}
				out = append(out, o)
			}
			return out
		}
		data.Set("bugs", rowsOf(l.Bugs, "priority"))
		data.Set("features", rowsOf(l.Features, "size"))
		data.Set("tasks", rowsOf(l.Tasks, ""))
		clusters := []any{}
		for _, cl := range l.Clusters {
			clusters = append(clusters, cl)
		}
		data.Set("clusters", clusters)
		return Result{Data: data, Text: l.Text()}, nil
	}
}

// ---- backlog ids / milestones ----------------------------------------------------

func backlogIDs(fs *flag.FlagSet) RunFunc {
	milestone := fs.String("milestone", "", "milestone ID, such as M01")
	return func(c *Ctx, args []string) (Result, error) {
		if err := argCount(args, 0, 0, "backlog ids takes no positional arguments"); err != nil {
			return Result{}, err
		}
		root, err := backlogScope(c)
		if err != nil {
			return Result{}, err
		}
		if *milestone == "" {
			return Result{}, Usage("--milestone is required")
		}
		be, err := openBacklog(c, root, false, "")
		if err != nil {
			return backlogFail(err)
		}
		rows, _, _, err := backlog.OpenRows(be)
		if err != nil {
			return backlogFail(err)
		}
		ids := backlog.IDsByMilestone(rows, *milestone)
		return Result{Data: jsonx.Obj("milestone", *milestone, "ids", ids), Text: strings.Join(ids, "\n")}, nil
	}
}

func backlogMilestones(fs *flag.FlagSet) RunFunc {
	return func(c *Ctx, args []string) (Result, error) {
		if err := argCount(args, 1, -1, "backlog milestones takes one or more item IDs"); err != nil {
			return Result{}, err
		}
		root, err := backlogScope(c)
		if err != nil {
			return Result{}, err
		}
		be, err := openBacklog(c, root, false, "")
		if err != nil {
			return backlogFail(err)
		}
		rows, _, _, err := backlog.OpenRows(be)
		if err != nil {
			return backlogFail(err)
		}
		wanted := map[string]bool{}
		for _, a := range args {
			wanted[a] = true
		}
		issues := be.Capabilities().IssueIDs
		ms := backlog.MilestonesFor(rows, func(r backlog.Row) bool {
			return wanted[r.ID] || (issues && r.IssueMatches(wanted))
		})
		return Result{Data: jsonx.Obj("milestones", ms), Text: strings.Join(ms, "\n")}, nil
	}
}

// ---- backlog drift / backfill / archive ------------------------------------------

func backlogDrift(fs *flag.FlagSet) RunFunc {
	return func(c *Ctx, args []string) (Result, error) {
		if err := argCount(args, 0, 0, "backlog drift takes no arguments"); err != nil {
			return Result{}, err
		}
		root, err := backlogScope(c)
		if err != nil {
			return Result{}, err
		}
		ops, err := openBacklogFile(c, root, `PRs carry "Closes #N", so the tracker closes shipped issues`)
		if err != nil {
			return backlogFail(err)
		}
		var targets []backlog.Target
		if registry := repos.Load(root); len(registry) > 0 {
			for _, r := range registry {
				if c.Repo == "" || r.Name == c.Repo {
					targets = append(targets, backlog.Target{Name: r.Name, Dir: r.Path})
				}
			}
		} else {
			targets = []backlog.Target{{Dir: root}}
		}
		drift, syms, err := ops.Drift(targets)
		if err != nil {
			return backlogFail(err)
		}
		dl, sl := []any{}, []any{}
		var lines []string
		for _, d := range drift {
			cs := []any{}
			for _, cm := range d.Commits {
				cs = append(cs, jsonx.Obj("repo", cm.Repo, "hash", cm.Hash, "subject", cm.Subject))
				lines = append(lines, fmt.Sprintf("%s: %s %s", d.ID, cm.Hash, cm.Subject))
			}
			dl = append(dl, jsonx.Obj("id", d.ID, "type", d.Type, "commits", cs))
		}
		for _, s := range syms {
			sl = append(sl, jsonx.Obj("id", s.ID, "type", s.Type, "symbols", s.Symbols, "files", s.Files))
			lines = append(lines, fmt.Sprintf("%s: symbols %s in %s", s.ID, strings.Join(s.Symbols, ", "), strings.Join(s.Files, ", ")))
		}
		return Result{Data: jsonx.Obj("drift", dl, "symbolDrift", sl), Text: strings.Join(lines, "\n")}, nil
	}
}

func backlogBackfill(fs *flag.FlagSet) RunFunc {
	return func(c *Ctx, args []string) (Result, error) {
		if err := argCount(args, 0, 0, "backlog backfill takes no arguments"); err != nil {
			return Result{}, err
		}
		root, err := backlogScope(c)
		if err != nil {
			return Result{}, err
		}
		ops, err := openBacklogFile(c, root, "Since: anchors exist only in the file backend")
		if err != nil {
			return backlogFail(err)
		}
		head, ok, gerr := c.deps().Repo(root).ShortHead(context.Background())
		if gerr != nil || !ok || head == "" {
			return Result{}, Unavailable("not in a git repo with a HEAD commit: cannot backfill Since:")
		}
		n, err := ops.BackfillSince(head)
		if err != nil {
			return backlogFail(err)
		}
		return Result{Data: jsonx.Obj("stamped", n, "changed", n > 0), Text: fmt.Sprintf("stamped %d", n)}, nil
	}
}

func backlogArchive(fs *flag.FlagSet) RunFunc {
	days := fs.Int("days", 5, "move done lines older than this many days")
	return func(c *Ctx, args []string) (Result, error) {
		if err := argCount(args, 0, 0, "backlog archive takes no positional arguments"); err != nil {
			return Result{}, err
		}
		root, err := backlogScope(c)
		if err != nil {
			return Result{}, err
		}
		if *days < 0 {
			return Result{}, Usage("--days must be a number")
		}
		ops, err := openBacklogFile(c, root, "closed issues are the archive")
		if err != nil {
			return backlogFail(err)
		}
		today, err := ageToday(c)
		if err != nil {
			return Result{}, err
		}
		moved, err := ops.Archive(*days, today)
		if err != nil {
			return backlogFail(err)
		}
		return Result{Data: jsonx.Obj("days", *days, "moved", moved, "changed", moved > 0), Text: fmt.Sprintf("archived %d", moved)}, nil
	}
}

// ageToday is the day archive and stale measure age against.
func ageToday(c *Ctx) (time.Time, error) {
	d := c.deps()
	if d.ClockErr != nil {
		return time.Time{}, d.ClockErr
	}
	return d.Today(), nil
}

// ---- backlog stale ---------------------------------------------------------------

func backlogStale(fs *flag.FlagSet) RunFunc {
	kind := fs.String("kind", "", "map|knowledge|todo")
	days := fs.Int("days", 90, "list entries this many days old or older")
	return func(c *Ctx, args []string) (Result, error) {
		if err := argCount(args, 0, 0, "backlog stale takes no positional arguments"); err != nil {
			return Result{}, err
		}
		root, err := backlogScope(c)
		if err != nil {
			return Result{}, err
		}
		if !slices.Contains(stale.Kinds, *kind) {
			return Result{}, Usage("--kind must be map|knowledge|todo")
		}
		today, err := ageToday(c)
		if err != nil {
			return Result{}, err
		}
		today = time.Date(today.Year(), today.Month(), today.Day(), 0, 0, 0, 0, time.UTC)
		var knowledgeFile string
		if *kind == "knowledge" {
			st, scope, err := knStore(c)
			if err != nil {
				return Result{}, err
			}
			if knowledgeFile, err = st.KnowledgePath(scope); err != nil {
				return Result{}, knErr(err)
			}
		}
		var todos stale.TodoSource
		if *kind == "todo" {
			be, err := openBacklog(c, root, false, "")
			if err != nil {
				return backlogFail(err)
			}
			todos = be
		}
		rep, err := stale.FindReport(c.deps().Repo(root), root, *kind, *days, today, knowledgeFile, todos)
		if err != nil {
			return backlogFail(err)
		}
		list := []any{}
		var lines []string
		for _, e := range rep.Entries {
			list = append(list, jsonx.Obj("name", e.Name, "date", e.Date))
			lines = append(lines, e.Name+" "+e.Date)
		}
		data := jsonx.Obj("kind", *kind, "days", *days, "entries", list)
		if *kind == "todo" {
			data.Set("skippedUndated", rep.SkippedUndated)
			if rep.SkippedUndated > 0 {
				verb := "have no usable Captured date and were"
				if rep.SkippedUndated == 1 {
					verb = "has no usable Captured date and was"
				}
				lines = append(lines, fmt.Sprintf("%s %s not checked", plural(rep.SkippedUndated, "open item"), verb))
			}
		}
		return Result{Data: data, Text: strings.Join(lines, "\n")}, nil
	}
}

// ---- summary ---------------------------------------------------------------------

func plural(n int, word string) string {
	if n == 1 {
		return fmt.Sprintf("%d %s", n, word)
	}
	return fmt.Sprintf("%d %ss", n, word)
}

func topicsText(count int, shown []string) string {
	suffix := ""
	if count > len(shown) {
		suffix = ", ..."
	}
	return fmt.Sprintf("%d topics (%s%s)", count, strings.Join(shown, ", "), suffix)
}

func summaryVerb(fs *flag.FlagSet) RunFunc {
	return func(c *Ctx, args []string) (Result, error) {
		if err := argCount(args, 0, 0, "summary takes no arguments"); err != nil {
			return Result{}, err
		}
		root, err := backlogScope(c)
		if err != nil {
			return Result{}, err
		}
		be, err := openBacklog(c, root, false, "")
		if err != nil {
			return backlogFail(err)
		}
		items, err := be.List(true)
		if errors.Is(err, backlog.ErrNotFound) {
			return Result{}, Resolution("no .rota/BACKLOG.md found").WithHint("run: rota init")
		}
		if err != nil {
			return backlogFail(err)
		}
		in, err := backlog.LoadSummaryInputs(root, items, !be.Capabilities().IssueIDs)
		if err != nil {
			return backlogFail(err)
		}
		sm := backlog.BuildSummary(in)
		lines := []string{fmt.Sprintf("Backlog: %s, %s, %s", plural(sm.Bugs, "bug"), plural(sm.Features, "feature"), plural(sm.Tasks, "task"))}
		data := jsonx.Obj("backlog", jsonx.Obj("bugs", sm.Bugs, "features", sm.Features, "tasks", sm.Tasks))

		active := []any{}
		for _, e := range sm.Active {
			ids := strings.Join(e.Items, ", ")
			if ids == "" {
				ids = "?"
			}
			loc, repoStr := "", ""
			if e.Worktree != "" {
				loc = " in " + e.Worktree
			}
			if e.Repo != "" {
				repoStr = " (repo: " + e.Repo + ")"
			}
			lines = append(lines, fmt.Sprintf("Active: %s on %s%s%s (since %s)", ids, e.Branch, loc, repoStr, e.Since))
			o := jsonx.Obj("items", e.Items, "branch", e.Branch)
			if e.Worktree != "" {
				o.Set("worktree", e.Worktree)
			}
			if e.Repo != "" {
				o.Set("repo", e.Repo)
			}
			o.Set("since", e.Since)
			active = append(active, o)
		}
		data.Set("active", active)

		recent := []any{}
		var done []string
		for _, it := range sm.Recent {
			s := "[" + it.Key() + "] on " + it.ClosedAt
			if it.Reason != "done" {
				s += " (" + it.Reason + ")"
			}
			done = append(done, s)
			o := jsonx.Obj("id", it.ID, "type", it.Type, "date", it.ClosedAt)
			if it.Reason != "done" {
				o.Set("reason", it.Reason)
			}
			recent = append(recent, o)
		}
		if len(done) > 0 {
			lines = append(lines, "Recent: "+strings.Join(done, ", "))
		}
		data.Set("recent", recent)

		ms := []any{}
		var msText []string
		for _, m := range sm.Milestones {
			ms = append(ms, jsonx.Obj("id", m.ID, "title", m.Title))
			msText = append(msText, pystr.Strip(m.ID+" "+m.Title))
		}
		if len(msText) > 0 {
			lines = append(lines, "Active milestones: "+strings.Join(msText, ", "))
		}
		data.Set("milestones", ms)

		for _, t := range sm.Topics {
			lines = append(lines, t.Label+": "+topicsText(t.Count, t.Shown))
			data.Set(t.Key, jsonx.Obj("count", t.Count, "topics", t.Shown))
		}
		if sm.Archive > 0 {
			lines = append(lines, "Archive: "+plural(sm.Archive, "older item"))
			data.Set("archive", sm.Archive)
		}
		return Result{Data: data, Text: strings.Join(lines, "\n")}, nil
	}
}

// ---- status ----------------------------------------------------------------------

// statusScope is backlogScope for the verbs that read or write work streams. It
// names the streams an older rota left in a cycle worktree's own status.json.
func statusScope(c *Ctx) (string, error) {
	root, err := backlogScope(c)
	if err != nil {
		return "", err
	}
	file, left := status.Unread(root)
	if len(left) == 0 {
		return root, nil
	}
	names := make([]string, len(left))
	for i, e := range left {
		names[i] = e.Branch + " (" + strings.Join(e.Items, ",") + ")"
	}
	c.Warn("%s lists work streams that rota no longer reads there: %s; record one in the main checkout with rota status add <branch> --items <IDs> [--worktree <absolute path>], or delete the file",
		file, strings.Join(names, ", "))
	return root, nil
}

func statusAdd(fs *flag.FlagSet) RunFunc {
	items := fs.String("items", "", "item IDs, comma-separated")
	worktree := fs.String("worktree", "", "worktree path (one repo)")
	reposCSV := fs.String("repos", "", "sub-repo names, comma-separated")
	worktrees := fs.String("worktrees", "", "worktree paths, comma-separated, one per --repos name")
	ifAbsent := fs.Bool("if-absent", false, "leave an existing entry alone")
	return func(c *Ctx, args []string) (Result, error) {
		if err := argCount(args, 1, 1, "status add takes one branch"); err != nil {
			return Result{}, err
		}
		branch := args[0]
		root, err := statusScope(c)
		if err != nil {
			return Result{}, err
		}
		given := givenFlags(fs)
		if *items == "" {
			return Result{}, Usage("--items is required")
		}
		multi := given["repos"]
		if multi && c.Repo != "" {
			return Result{}, Usage("--repo and --repos are mutually exclusive")
		}
		if multi && given["worktree"] || !multi && given["worktrees"] {
			return Result{}, Usage("use --worktree with one repo, --worktrees with --repos")
		}
		if branch == "" {
			return Result{}, Usage("status add needs a branch")
		}
		list := pystr.SplitCSV(*items)
		scope := []string{c.Repo}
		changed := false
		if multi {
			names := pystr.SplitCSV(*reposCSV)
			if len(names) == 0 {
				return Result{}, Usage("--repos needs at least one name")
			}
			var wt []string
			if given["worktrees"] {
				wt = strings.Split(*worktrees, ",")
				if len(wt) != len(names) {
					return Result{}, Usage("--worktrees must list one path per --repos name")
				}
			}
			if missing := status.Missing(repos.Load(root), names); len(missing) > 0 {
				return Result{}, Resolution("unregistered sub-repo(s): %s", strings.Join(missing, ", "))
			}
			scope = names
			for i, name := range names {
				w := ""
				if wt != nil {
					w = pystr.Strip(wt[i])
				}
				ch, err := status.Add(root, c.deps().Now(), branch, name, list, w, *ifAbsent)
				if err != nil {
					return backlogFail(err)
				}
				changed = changed || ch
			}
		} else {
			ch, err := status.Add(root, c.deps().Now(), branch, c.Repo, list, *worktree, *ifAbsent)
			if err != nil {
				return backlogFail(err)
			}
			changed = ch
		}
		entries := []any{}
		for _, e := range status.Entries(root) {
			if e.Branch != branch || !slices.Contains(scope, e.Repo) {
				continue
			}
			entries = append(entries, jsonx.Obj("repo", nullStr(e.Repo), "items", e.Items, "worktree", nullStr(e.Worktree), "startedAt", e.StartedAt))
		}
		return Result{Data: jsonx.Obj("branch", branch, "entries", entries, "changed", changed), Text: "active: " + branch}, nil
	}
}

func statusRm(fs *flag.FlagSet) RunFunc {
	return func(c *Ctx, args []string) (Result, error) {
		if err := argCount(args, 1, 1, "status rm takes one branch"); err != nil {
			return Result{}, err
		}
		root, err := statusScope(c)
		if err != nil {
			return Result{}, err
		}
		branch := args[0]
		if branch == "" {
			return Result{}, Usage("status rm needs a branch")
		}
		if _, err := status.HandoffPath(branch, c.Repo); err != nil {
			return Result{}, Usage("%s", err.Error())
		}
		removed, err := status.Remove(root, branch, c.Repo)
		if err != nil {
			return backlogFail(err)
		}
		swept, err := status.RemoveHandoff(root, branch, c.Repo)
		if err != nil {
			return backlogFail(err)
		}
		return Result{Data: jsonx.Obj("branch", branch, "removed", removed, "handoffRemoved", swept, "changed", removed > 0 || swept),
			Text: "removed " + branch}, nil
	}
}

func statusShow(fs *flag.FlagSet) RunFunc {
	return func(c *Ctx, args []string) (Result, error) {
		if err := argCount(args, 0, 1, "status show takes at most one branch"); err != nil {
			return Result{}, err
		}
		root, err := statusScope(c)
		if err != nil {
			return Result{}, err
		}
		if len(args) == 0 {
			entries, lines := []any{}, []string{}
			for _, e := range status.Entries(root) {
				if c.Repo != "" && e.Repo != c.Repo {
					continue
				}
				entries = append(entries, jsonx.Obj("branch", e.Branch, "repo", nullStr(e.Repo), "items", e.Items,
					"worktree", nullStr(e.Worktree), "startedAt", e.StartedAt))
				lines = append(lines, strings.Join([]string{e.Branch, dash(e.Repo), dash(strings.Join(e.Items, ",")), dash(e.Worktree), dash(e.StartedAt)}, "\t"))
			}
			return Result{Data: jsonx.Obj("entries", entries), Text: strings.Join(lines, "\n")}, nil
		}
		branch := args[0]
		e, ok := status.Find(root, branch, c.Repo)
		if !ok {
			return Result{Data: jsonx.Obj("branch", branch, "active", false, "repo", nil, "items", []string{}, "worktree", nil)}, nil
		}
		return Result{Data: jsonx.Obj("branch", branch, "active", true, "repo", nullStr(e.Repo), "items", e.Items,
			"worktree", nullStr(e.Worktree), "startedAt", e.StartedAt), Text: e.Repo}, nil
	}
}

func statusHandoff(fs *flag.FlagSet) RunFunc {
	canonical := fs.Bool("canonical", false, "return the write path without probing")
	return func(c *Ctx, args []string) (Result, error) {
		if err := argCount(args, 1, 1, "status handoff takes one branch"); err != nil {
			return Result{}, err
		}
		root, err := statusScope(c)
		if err != nil {
			return Result{}, err
		}
		branch := args[0]
		if branch == "" {
			return Result{}, Usage("status handoff needs a branch")
		}
		p, exists, err := status.Handoff(root, branch, c.Repo, *canonical)
		if err != nil {
			return Result{}, Usage("%s", err.Error())
		}
		if main := rotatree.StateRoot(root); main != root {
			if p != "" {
				p = filepath.Join(main, filepath.FromSlash(p)) // the caller stands in the worktree
			}
			if rel, err := status.HandoffPath(branch, c.Repo); err == nil {
				own := filepath.Join(root, filepath.FromSlash(rel))
				if _, err := os.Stat(own); err == nil {
					c.Warn("%s is a handoff note that rota no longer reads there; move it to %s", own, filepath.Join(main, filepath.FromSlash(rel)))
				}
			}
		}
		return Result{Data: jsonx.Obj("branch", branch, "path", nullStr(p), "exists", exists), Text: p}, nil
	}
}

// ---- refactor --------------------------------------------------------------------

func refactorAge(fs *flag.FlagSet) RunFunc {
	return func(c *Ctx, args []string) (Result, error) {
		if err := argCount(args, 0, 0, "refactor age takes no arguments"); err != nil {
			return Result{}, err
		}
		root, err := backlogScope(c)
		if err != nil {
			return Result{}, err
		}
		issue, err := c.issueBackend(root)
		if err != nil {
			return Result{}, err
		}
		if issue {
			// Issue mode counts closed issues since the review time, as the round does.
			be, err := openBacklog(c, root, false, "")
			if err != nil {
				return backlogFail(err)
			}
			n, err := roundEnv(c, c.Context(), root).RefactorPressure(c.Context(), root, be)
			if err != nil {
				return Result{}, &Error{Exit: ExitUnavailable, Message: err.Error()}
			}
			return Result{Data: jsonx.Obj("closed", n),
				Text: fmt.Sprintf("%d issues closed since the last refactor", n)}, nil
		}
		feats, bugs, err := fileBackend(root).RefactorAge()
		if err != nil {
			return backlogFail(err)
		}
		return Result{Data: jsonx.Obj("features", feats, "bugs", bugs),
			Text: fmt.Sprintf("%s features, %s bugs since the last refactor", numText(feats), numText(bugs))}, nil
	}
}

func numText(v any) string {
	b, _ := jsonx.MarshalCompact(v)
	return string(b)
}

func refactorReset(fs *flag.FlagSet) RunFunc {
	return func(c *Ctx, args []string) (Result, error) {
		if err := argCount(args, 0, 0, "refactor reset takes no arguments"); err != nil {
			return Result{}, err
		}
		root, err := backlogScope(c)
		if err != nil {
			return Result{}, err
		}
		issue, err := c.issueBackend(root)
		if err != nil {
			return Result{}, err
		}
		if issue {
			// Issue mode restarts the count by stamping the review time, as the round does.
			be, err := openBacklog(c, root, false, "")
			if err != nil {
				return backlogFail(err)
			}
			changed, err := roundEnv(c, c.Context(), root).RestartRefactorPressure(c.Context(), root, be)
			if err != nil {
				return backlogFail(err)
			}
			return Result{Data: jsonx.Obj("changed", changed), Text: "refactor count restarted at the current time"}, nil
		}
		changed, err := fileBackend(root).RefactorReset()
		if err != nil {
			return backlogFail(err)
		}
		return Result{Data: jsonx.Obj("changed", changed), Text: "refactor counters reset"}, nil
	}
}

func refactorTargets(fs *flag.FlagSet) RunFunc {
	return func(c *Ctx, args []string) (Result, error) {
		if err := argCount(args, 0, 0, "refactor targets takes no arguments"); err != nil {
			return Result{}, err
		}
		cwd, err := c.deps().Getwd()
		if err != nil {
			return Result{}, err
		}
		registry := repos.Load(cwd)
		if len(registry) == 0 {
			return Result{Data: jsonx.Obj("umbrella", nil, "subRepos", []any{}), Text: "single repo"}, nil
		}
		sort.Slice(registry, func(i, j int) bool { return registry[i].Name < registry[j].Name })
		subs := []any{}
		var lines []string
		for _, r := range registry {
			subs = append(subs, jsonx.Obj("name", r.Name, "path", r.Path))
			lines = append(lines, r.Name+" "+r.Path)
		}
		return Result{Data: jsonx.Obj("umbrella", jsonx.Obj("hasCode", status.HasCode(cwd, registry)), "subRepos", subs),
			Text: strings.Join(lines, "\n")}, nil
	}
}
