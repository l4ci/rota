package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"strconv"
	"strings"

	"github.com/l4ci/rota/internal/backlog"
	"github.com/l4ci/rota/internal/blockedby"
	"github.com/l4ci/rota/internal/config"
	"github.com/l4ci/rota/internal/issues"
	"github.com/l4ci/rota/internal/jsonx"
	"github.com/l4ci/rota/internal/migrate"
	"github.com/l4ci/rota/internal/repos"
	"github.com/l4ci/rota/internal/tracker"
)

// The `rota issues label|imported|close|provider` and `rota migrate
// issues` verbs. Shapes, flags and exits are the verb contract's
// (docs/contributing/contract/); the old helpers named in each `old:`
// line are the behaviour to match. These verbs exec gh or glab, always
// through internal/tracker.

func issuesCommands() []*Command {
	return []*Command{
		{Name: "issues", Summary: "upstream issues on GitHub or GitLab", Subs: []*Command{
			{Name: "label", Fence: fenceAllowed, Summary: "add or remove a label on an upstream issue", Repo: true, Verb: issuesLabel},
			{Name: "imported", Fence: fenceAllowed, ReadOnly: true, Summary: "backlog items that point at upstream issues", Verb: issuesImported},
			{Name: "close", Fence: fenceAllowed, Summary: "close an upstream issue naming the shipping commit", Repo: true, Verb: issuesClose},
			{Name: "provider", Fence: fenceAllowed, ReadOnly: true, Summary: "github, gitlab or unknown for the origin remote", Repo: true, Verb: issuesProvider},
		}},
	}
}

// issuesVerbReads: the issues verbs read an upstream issue and then write to it
// (comment, label, close) or check its state right after, so a cached read
// would hand back the state from before their own write.
var issuesVerbReads = uncachedReads("an issues verb reads an upstream issue, writes to it and may read it again")

// issuesEnv is the issues environment for cfg, reading uncached.
func issuesEnv(c *Ctx, cfg any) issues.Env {
	return issues.NewEnv(cfg, c.deps().trackerOptions(issuesVerbReads), c.deps().IssuesForge)
}

// issuesScope is the project root, the issues config and the directory the
// forge CLI runs in (scope S): --repo's sub-repo, else the registered
// sub-repo whose checkout the working directory belongs to (repos.Lookup),
// else the root.
func issuesScope(c *Ctx) (root, dir string, env issues.Env, err error) {
	root, err = c.Root()
	if err != nil {
		return
	}
	dir = root
	if c.Repo != "" {
		if dir, err = c.RepoPath(); err != nil {
			return
		}
	} else if cwd, werr := c.deps().Getwd(); werr == nil {
		if r, lerr := repos.Lookup(c.deps().Git, cwd, repos.Load(root)); lerr == nil {
			dir = r.Path
		}
	}
	env = issuesEnv(c, c.projectConfig(root))
	return
}

// issuesErr maps the issues package's failures onto the exit table.
func issuesErr(err error) error {
	switch {
	case errors.Is(err, issues.ErrCommitNotFound):
		return Resolution("%s", strings.TrimPrefix(err.Error(), issues.ErrCommitNotFound.Error()+": "))
	case errors.Is(err, issues.ErrNoProvider):
		return Resolution("%s", strings.TrimPrefix(err.Error(), issues.ErrNoProvider.Error()+": "))
	}
	return trackerRefusal(err)
}

// issueKeyArg is an issue argument: a number, or a key like PROJ-123.
func issueKeyArg(c *Ctx, text string) (tracker.IssueKey, error) {
	k, ok := tracker.ParseKey(text)
	if !ok || strings.TrimSpace(text) != text || strings.HasPrefix(text, "+") {
		return "", Usage("%s: issue must be a number or a key like PROJ-123, got %q", c.Path, text)
	}
	return k, nil
}

// issueJSON is the `issue` field of the verbs' data: the number of a numbered
// issue, the key text of a key-based one.
func issueJSON(k tracker.IssueKey) any {
	if n, ok := k.Number(); ok {
		return n
	}
	return k.String()
}

// ---- provider ---------------------------------------------------------------

func issuesProvider(fs *flag.FlagSet) RunFunc {
	return func(c *Ctx, args []string) (Result, error) {
		if err := argCount(args, 0, 0, "issues provider takes no arguments"); err != nil {
			return Result{}, err
		}
		_, dir, env, err := issuesScope(c)
		if err != nil {
			return Result{}, err
		}
		s, err := tracker.ReadSettings(env.Config)
		if err != nil {
			return Result{}, trackerErr(err)
		}
		r, err := tracker.ResolveIssueForge(c.Context(), s, dir, env.Opts...)
		if tracker.IsKind(err, tracker.KindInternal) { // a corrupt config; a reader otherwise never fails
			return Result{}, trackerErr(err)
		}
		if note := r.Note(); note != "" {
			c.Warn("%s", note)
		}
		return Result{Data: jsonx.Obj("provider", r.Provider), Text: r.Provider}, nil
	}
}

// ---- label ------------------------------------------------------------------

func issuesLabel(fs *flag.FlagSet) RunFunc {
	var add, remove stringList
	fs.Var(&add, "add", "label to add (repeatable)")
	fs.Var(&remove, "remove", "label to remove (repeatable)")
	return func(c *Ctx, args []string) (Result, error) {
		if err := argCount(args, 1, 1, "issues label takes one issue number or key"); err != nil {
			return Result{}, err
		}
		if (len(add) > 0) == (len(remove) > 0) {
			return Result{}, Usage("%s: pass exactly one of --add and --remove", c.Path)
		}
		// Every repeated --add (or --remove) applies (#2571): a repeated flag
		// must never silently drop all but its last value.
		isAdd, names := len(add) > 0, []string(add)
		if !isAdd {
			names = remove
		}
		seen := map[string]bool{}
		for _, name := range names {
			if name == "" {
				return Result{}, Usage("%s: --%s needs a label name", c.Path, labelAction(isAdd))
			}
			if seen[name] {
				return Result{}, Usage("%s: label %s is named more than once", c.Path, name)
			}
			seen[name] = true
		}
		key, err := issueKeyArg(c, args[0])
		if err != nil {
			return Result{}, err
		}
		root, dir, env, err := issuesScope(c)
		if err != nil {
			return Result{}, err
		}
		auto, err := config.Bool(c.projectConfig(root), "issues.autoCreateLabel")
		if err != nil {
			return Result{}, Unavailable("%v", err)
		}
		action := labelAction(isAdd)
		var done []any
		var lines []string
		anyChanged := false
		for _, name := range names {
			changed, err := issues.Label(c.Context(), env, dir, key, name, isAdd, auto)
			if err != nil {
				err = issuesErr(err)
				if len(done) > 0 {
					err = withNote(err, " (already applied: "+strings.Join(lines, "; ")+")")
				}
				return Result{}, err
			}
			anyChanged = anyChanged || changed
			done = append(done, jsonx.Obj("label", name, "action", action, "changed", changed))
			lines = append(lines, fmt.Sprintf("%s %s on %s", action, name, key.Ref()))
		}
		if len(names) == 1 {
			return Result{Data: jsonx.Obj("issue", issueJSON(key), "label", names[0], "action", action, "changed", anyChanged), Text: lines[0]}, nil
		}
		return Result{Data: jsonx.Obj("issue", issueJSON(key), "labels", done, "changed", anyChanged), Text: strings.Join(lines, "\n")}, nil
	}
}

// withNote appends note to the message err prints: that of its *Error, which
// keeps the exit, hint and data, or the error's own text.
func withNote(err error, note string) error {
	var e *Error
	if !errors.As(err, &e) {
		return fmt.Errorf("%w%s", err, note)
	}
	noted := *e
	noted.Message += note
	return &noted
}

// labelAction is the verb name a label change reports.
func labelAction(add bool) string {
	if add {
		return "add"
	}
	return "remove"
}

// ---- imported ---------------------------------------------------------------

func issuesImported(fs *flag.FlagSet) RunFunc {
	forRepo := fs.String("for-repo", "", "only entries of this Repos: name")
	openOnly := fs.Bool("open-only", false, "drop issues that are closed upstream")
	return func(c *Ctx, args []string) (Result, error) {
		if err := argCount(args, 0, 0, "issues imported takes no positional arguments"); err != nil {
			return Result{}, err
		}
		root, cfg, err := c.Project()
		if err != nil {
			return Result{}, err
		}
		entries := backlog.ScanImported(root, *forRepo)
		if *openOnly {
			ctx := c.Context()
			env := issuesEnv(c, cfg)
			paths := repos.Paths(root)
			var kept []backlog.Imported
			for _, e := range entries {
				dir := root
				if p, ok := paths[e.Repo]; ok && e.Repo != "" {
					dir = p
				}
				if issues.StillOpen(ctx, env, e.Provider, dir, tracker.NumKey(e.Issue)) {
					kept = append(kept, e)
				}
			}
			entries = kept
		}
		rows := []any{}
		var lines []string
		for _, e := range entries {
			rows = append(rows, jsonx.Obj("provider", e.Provider, "repo", nullStr(e.Repo), "issue", e.Issue,
				"itemId", e.ItemID, "status", e.Status))
			lines = append(lines, fmt.Sprintf("%s %s#%d %s %s", e.Provider, e.Repo, e.Issue, e.ItemID, e.Status))
		}
		return Result{Data: jsonx.Obj("entries", rows), Text: strings.Join(lines, "\n")}, nil
	}
}

// ---- close ------------------------------------------------------------------

func issuesClose(fs *flag.FlagSet) RunFunc {
	commit := fs.String("commit", "", "the commit that shipped the issue")
	item := fs.String("item", "", "backlog item ID named in the comment")
	return func(c *Ctx, args []string) (Result, error) {
		if err := argCount(args, 1, 1, "issues close takes one issue number or key"); err != nil {
			return Result{}, err
		}
		if *commit == "" {
			return Result{}, Usage("%s: --commit is required", c.Path)
		}
		key, err := issueKeyArg(c, args[0])
		if err != nil {
			return Result{}, err
		}
		_, dir, env, err := issuesScope(c)
		if err != nil {
			return Result{}, err
		}
		changed, err := issues.Close(c.Context(), env, dir, key, *commit, *item)
		if err != nil {
			err = issuesErr(err)
			return Result{}, err
		}
		text := "closed " + key.Ref()
		if !changed {
			text = key.Ref() + " already closed"
		}
		return Result{Data: jsonx.Obj("issue", issueJSON(key), "commit", *commit, "changed", changed), Text: text}, nil
	}
}

// ---- migrate issues -----------------------------------------------------------

func migrateIssues(fs *flag.FlagSet) RunFunc {
	apply := fs.Bool("apply", false, "do the work; without it only report the plan")
	limit := fs.String("limit", "", "create at most this many items this run")
	return func(c *Ctx, args []string) (Result, error) {
		if err := argCount(args, 0, 0, "migrate issues takes no positional arguments"); err != nil {
			return Result{}, err
		}
		lim := -1
		if givenFlags(fs)["limit"] {
			n, err := strconv.Atoi(*limit)
			if *limit == "" || err != nil || n < 0 || strings.HasPrefix(*limit, "+") {
				return Result{}, Usage("%s: --limit must be a number", c.Path)
			}
			lim = n
		}
		root, cfg, err := c.Project()
		if err != nil {
			return Result{}, err
		}
		// Notices are kept until the run's outcome is known: a failure answers
		// with its error alone, so they go to stderr only.
		var notices []string
		opts := migrate.Options{Root: root, Apply: *apply, Limit: lim, Cfg: cfg, Ctx: c.Context(),
			Sleep: c.deps().MigrateSleep, Warn: func(s string) { notices = append(notices, s) },
			NoteLimit: c.deps().Getenv("ROTA_NOTE_LIMIT"),
			Tracker:   func() (migrate.Tracker, error) { return c.deps().MigrateTracker(c.Context(), root, cfg) }}
		res, err := migrate.Run(opts)
		if err != nil {
			for _, n := range notices {
				fmt.Fprintf(c.Stderr, "%s: warning: %s\n", c.Path, n)
			}
			return migrateIssuesFail(res, err)
		}
		for _, n := range notices {
			c.Warn("%s", n)
		}
		if !*apply {
			c.Warn("preview only; pass --apply")
		}
		ops := []any{}
		for _, o := range res.Ops {
			ops = append(ops, jsonx.Obj("action", o.Action, "text", o.Text))
		}
		data := jsonx.Obj("applied", *apply, "operations", ops, "map", res.Map, "migrated", res.Migrated,
			"total", res.Total, "changed", res.Changed)
		return Result{Data: data, Text: strings.Join(res.Lines, "\n")}, nil
	}
}

// migrateIssuesFail maps a stopped migration onto the exit table. A tracker
// failure carries no failure data, so its message ends with the progress the
// map kept.
func migrateIssuesFail(res *migrate.Result, err error) (Result, error) {
	var te *tracker.Error
	var ref *backlog.RefusedError
	switch {
	case errors.As(err, &ref):
		return blockedRefusal(jsonx.Obj("changed", res.Changed), ref.BlockedBy, ref.Msg, ref.Hint)
	case errors.Is(err, migrate.ErrNothingToMigrate):
		return Result{}, Resolution("%s", strings.TrimPrefix(err.Error(), migrate.ErrNothingToMigrate.Error()+": ")+" (nothing to migrate)")
	case errors.Is(err, migrate.ErrUmbrellaMigrate):
		return blockedRefusal(nil, blockedby.Umbrella, err.Error(), "run rota migrate issues inside each sub-repo")
	case errors.Is(err, migrate.ErrBadMap):
		return Result{}, &Error{Exit: ExitInternal, Message: err.Error()}
	case errors.Is(err, migrate.ErrSourceUnreadable):
		return Result{}, Unavailable("%s", err.Error()).WithHint("fix the source file or directory's permissions or contents, then rerun the migration")
	case errors.As(err, &te):
		progress := fmt.Sprintf("%d of %d migrated", res.Migrated, res.Total)
		if errors.Is(te, context.Canceled) {
			return Result{}, &Error{Exit: ExitInterrupted, Message: "interrupted; " + progress}
		}
		switch te.Kind {
		case tracker.KindRateLimited:
			return Result{}, Retry("%s", progress)
		case tracker.KindBusy:
			return Result{}, Retry("%s; %s", te.Message, progress)
		case tracker.KindInternal:
			return Result{}, &Error{Exit: ExitInternal, Message: te.Message + "; " + progress}
		}
		return Result{}, Unavailable("%s; %s", te.Message, progress)
	case errors.Is(err, backlog.ErrInvalid):
		return Result{}, Usage("%s", err.Error())
	}
	return Result{}, &Error{Exit: ExitInternal, Message: err.Error()}
}
