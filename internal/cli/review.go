package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"github.com/l4ci/rota/internal/itemid"
	"github.com/l4ci/rota/internal/repos"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/l4ci/rota/internal/backlog"
	"github.com/l4ci/rota/internal/config"
	"github.com/l4ci/rota/internal/git"
	"github.com/l4ci/rota/internal/jsonx"
	"github.com/l4ci/rota/internal/pystr"
	"github.com/l4ci/rota/internal/tracker"
	"github.com/l4ci/rota/internal/verdict"
	"github.com/l4ci/rota/internal/worker"
)

// reviewCommands is the `rota review` group (#52).
func reviewCommands() *Command {
	return &Command{Name: "review", Summary: "scope a review, package its diff, build the second-opinion brief, scan for scaffolding", Subs: []*Command{
		{Name: "scope", Fence: fenceAllowed, Summary: "commits, files, item IDs and origin entries of a branch", Repo: true, Verb: noFlags(reviewScope)},
		{Name: "brief", Fence: fenceAllowed, Summary: "fresh-eyes second-opinion brief for a branch", Repo: true, Verb: noFlags(reviewBrief)},
		{Name: "scaffolding", Fence: fenceAllowed, Summary: "added diff lines that look like leftover task scaffolding", Repo: true, Verb: reviewScaffolding},
		{Name: "prepare", Fence: fenceAllowed, Summary: "prepare a disposable reviewer workspace at a pinned commit", Repo: true, Verb: noFlags(reviewPrepare)},
		{Name: "cleanup", Fence: fenceAllowed, Summary: "remove only a prepared reviewer workspace", Verb: noFlags(reviewCleanup)},
		{Name: "probe", Fence: fenceRefused, Summary: "run a reviewer probe with disposable HOME and config roots", Verb: noFlags(reviewProbe)},
		{Name: "package", Fence: fenceAllowed, Summary: "write a branch's commits, stat and diff to a file for the reviewer", Repo: true, Verb: reviewPackage},
		{Name: "depth", Fence: fenceAllowed, Summary: "review depth (full, light, none) ship.review picks for a branch, and why", Repo: true, Verb: reviewDepth},
		{Name: "queue", Fence: fenceAllowed, Summary: "open issues waiting for review", Repo: true, Verb: noFlags(reviewQueue)},
	}}
}

type reviewCommit struct{ Hash, Subject string }

// reviewIntent is one resolved item; Type is "" when unknown (issue mode
// with a failed lookup never gets here).
type reviewIntent struct{ ID, Title, Entry, Type string }

// reviewInfo is what review scope reports about a branch.
type reviewInfo struct {
	Branch, Base string
	Commits      []reviewCommit
	Files        []string
	IDs          []string
	Intents      []reviewIntent
}

// reviewGit runs git in dir; a failed call is exit 5.
func reviewGit(ctx context.Context, d *Deps, dir string, args ...string) (string, error) {
	res, err := d.Repo(dir).Run(ctx, args...)
	if err != nil {
		return "", gitErr(err)
	}
	if res.ExitCode != 0 {
		msg := strings.TrimSpace(res.Stderr)
		if msg == "" {
			msg = fmt.Sprintf("exit %d", res.ExitCode)
		}
		return "", Unavailable("git %s failed: %s", args[0], msg)
	}
	return res.Stdout, nil
}

// nonBlankLines is the old helpers' `[l for l in text.splitlines() if l.strip()]`
// on a shell-captured value (trailing newlines already gone).
func nonBlankLines(s string) []string {
	var out []string
	for _, l := range pystr.Splitlines(s) {
		if pystr.Strip(l) != "" {
			out = append(out, l)
		}
	}
	return out
}

// reviewScan reads the branch's commits, files and origin entries
// (hv-review-scope). The caller has checked that the branch is not the base.
func reviewScan(c *Ctx, t reviewSpan) (reviewInfo, error) {
	info := reviewInfo{Branch: t.Branch, Base: t.Base, Commits: []reviewCommit{}, Files: []string{}, IDs: []string{}, Intents: []reviewIntent{}}
	ctx := c.Context()
	span := t.logSpan(t.Head)
	logOut, err := reviewGit(ctx, c.deps(), t.Dir, "log", "--no-merges", "--format=%h%x1f%s", span)
	if err != nil {
		return info, err
	}
	for _, l := range nonBlankLines(logOut) {
		if h, s, ok := strings.Cut(l, "\x1f"); ok {
			info.Commits = append(info.Commits, reviewCommit{h, s})
		}
	}
	files, err := git.ChangedPaths(ctx, c.deps().Git, t.Dir, t.diffSpan(t.Head))
	if err != nil {
		return info, diffErr(err)
	}
	set := map[string]bool{}
	for _, f := range files {
		set[f] = true
	}
	for f := range set {
		info.Files = append(info.Files, f)
	}
	sort.Strings(info.Files)
	bodies, err := reviewGit(ctx, c.deps(), t.Dir, "log", "--no-merges", "--format=%B", span)
	if err != nil {
		return info, err
	}
	issue, err := c.issueBackend(t.CorpusRoot)
	if err != nil {
		return info, err
	}
	if issue {
		reviewScanIssues(c, t.branchTarget, bodies, &info)
		return info, nil
	}
	if ids := backlog.FindItemIDs(bodies, itemid.ItemLetters); ids != nil {
		info.IDs = ids
	}
	// File mode only (the issue branch returned above): the corpus is BACKLOG.md and ARCHIVE.md.
	corpus := fileBackend(t.CorpusRoot).Corpus()
	for _, id := range info.IDs {
		if line, title, ok := backlog.FindOrigin(corpus, id); ok {
			info.Intents = append(info.Intents, reviewIntent{id, title, line, id[:1]})
		}
	}
	return info, nil
}

// reviewScanIssues fills info.IDs and info.Intents from the branch's leading
// issue and the "#N" refs of the commits' closing keywords. A ref the tracker cannot
// resolve (offline, unknown) stays in IDs without an intent.
func reviewScanIssues(c *Ctx, t branchTarget, bodies string, info *reviewInfo) {
	var ids []string
	if k, ok := worker.BranchIssue(t.Branch); ok {
		ids = append(ids, k.Ref())
	}
	for _, r := range backlog.FindIssueRefs(bodies) {
		if !slices.Contains(ids, r) {
			ids = append(ids, r)
		}
	}
	if ids == nil {
		return
	}
	info.IDs = ids
	be, err := openBacklog(c, t.CorpusRoot, false, "")
	if err != nil {
		return
	}
	for _, id := range ids {
		if it, err := be.Get(id); err == nil && it != nil {
			info.Intents = append(info.Intents, reviewIntent{id, it.Title, it.Line, it.Type})
		}
	}
}

// reviewTarget resolves the branch and refuses the base branch; what is the
// verb's name for the message.
func reviewTarget(c *Ctx, args []string, what, base string) (reviewSpan, error) {
	t, err := resolveReviewSpan(c, args, base, "")
	if err != nil {
		return t, err
	}
	if t.DefaultBaseErr != nil {
		return t, t.DefaultBaseErr
	}
	guardBase := t.DefaultBase
	if base != "" {
		guardBase = t.Base
	}
	onBase, err := t.isBase(c, guardBase)
	if err != nil {
		return t, err
	}
	if onBase {
		return t, Failed("cannot %s base branch '%s' against itself", what, guardBase)
	}
	return t, nil
}

func reviewScope(c *Ctx, args []string) (Result, error) {
	t, err := reviewTarget(c, args, "review", "")
	if err != nil {
		return Result{}, err
	}
	info, err := reviewScan(c, t)
	if err != nil {
		return Result{}, err
	}
	commits, intents := []any{}, []any{}
	for _, cm := range info.Commits {
		commits = append(commits, jsonx.Obj("hash", cm.Hash, "subject", cm.Subject))
	}
	for _, in := range info.Intents {
		// The old helper emitted null for a bullet without a "Title." part.
		var title any
		if in.Title != "" {
			title = in.Title
		}
		var typ any
		if in.Type != "" {
			typ = in.Type
		}
		intents = append(intents, jsonx.Obj("id", in.ID, "type", typ, "title", title, "entry", in.Entry))
	}
	data := jsonx.Obj("branch", info.Branch, "base", info.Base, "commitCount", len(info.Commits), "commits", commits,
		"touchedFiles", info.Files, "referencedIds", info.IDs, "intents", intents)
	text := fmt.Sprintf("%s vs %s: %d commits, %d files, %d items", info.Branch, info.Base, len(info.Commits), len(info.Files), len(info.IDs))
	return Result{Data: data, Text: text}, nil
}

func reviewBrief(c *Ctx, args []string) (Result, error) {
	t, err := reviewTarget(c, args, "second-opinion", "")
	if err != nil {
		return Result{}, err
	}
	ctx := c.Context()
	info, err := reviewScan(c, t)
	if err != nil {
		return Result{}, err
	}
	if len(info.Commits) == 0 {
		return Result{}, Failed("branch '%s' has no commits beyond '%s'", t.Branch, t.Base)
	}
	var b strings.Builder
	p := func(s string) { b.WriteString(s + "\n") }
	p("You are reviewing a feature branch with NO prior conversation context.")
	p("You receive only the goal and the diff. Your job: find what's wrong.")
	p("")
	p("A staff-engineer reviewer with full project context already evaluated this branch.")
	p("Your value is the blind spot — the issue the contextualized reviewer naturalized")
	p("because it knew \"why.\" Reason from the diff alone, as if you'd never seen this")
	p("project before.")
	p("")
	p(fmt.Sprintf("**Branch:** `%s` (%d commits vs `%s`)", info.Branch, len(info.Commits), info.Base))
	p("")
	p("**Goal (what the diff claims to accomplish):**")
	if len(info.Intents) > 0 {
		for _, in := range info.Intents {
			title := in.Title
			if title == "" {
				title = "None" // the old f-string printed the Python None
			}
			label := "[" + in.ID + "]"
			if strings.HasPrefix(in.ID, "#") {
				label = in.ID
			}
			p(fmt.Sprintf("- %s %s — %s", label, title, in.Entry))
		}
	} else {
		p("- (no linked TODO items — judge against commit subjects only)")
	}
	p("")
	p("**Commits:**")
	for _, cm := range info.Commits {
		p(fmt.Sprintf("- `%s` %s", cm.Hash, cm.Subject))
	}
	p("")
	p("**Diff:**")
	p("")
	for _, path := range info.Files {
		// A failing per-file diff printed as empty, as subprocess.run(check=False) did.
		// path is repository-relative, and t.Dir may be a subdirectory.
		res, err := c.deps().Repo(t.Dir).Run(ctx, "diff", "--no-relative", t.diffSpan(t.Head), "--", ":(top,literal)"+path)
		if err != nil {
			return Result{}, gitErr(err)
		}
		diff := res.Stdout
		if res.ExitCode != 0 {
			diff = ""
		}
		p(fmt.Sprintf("### `%s`", git.DisplayPath(path)))
		p("")
		p("```diff")
		p(strings.TrimRight(pystr.UniversalNewlines(diff), "\n"))
		p("```")
		p("")
	}
	for _, l := range []string{
		"## Evaluate",
		"",
		"Return PASS / CONCERNS / FAIL with file:line evidence for each issue.",
		"",
		"1. **Goal match** — does the diff deliver the stated goal? Missing pieces,",
		"   scope creep, off-target work? Compare commit subjects to goal text.",
		"2. **Obvious quality** — dead code, error swallowing, untested new branches,",
		"   security smells, API contract breaks, performance cliffs, leaky abstractions,",
		"   off-by-one errors, missing edge cases visible in the diff.",
		"3. **Fresh-eyes inconsistencies** — what would surprise a reader who has no",
		"   project context? Names that don't match what they do, comments that",
		"   contradict the code, dead-flag-style stubs, suspicious silence on a code",
		"   path the rest of the diff treats as load-bearing.",
		"",
		"Be specific: file:line for every concern. Rank by severity. If unsure, say so",
		"— a fresh reviewer flagging an honest uncertainty is more useful than a",
		"confident hand-wave.",
		"",
		"**Verdict body schema (also in `rota verdict add --help`).**",
		"",
		verdictBodySchema,
		"",
		"**Verdict block.** Write the bare JSON object to `.review/verdict.json`, without Markdown fences or surrounding prose. Omit an unknown line number; never use zero. End the report with the same object in one fenced `json` block and nothing after it.",
		"",
		"`verdict` is one of:",
		"- PASS — nothing worth surfacing",
		"- CONCERNS — works, but flag before merge",
		"- FAIL — merge would regress behavior, break the goal, or violate sane practice",
	} {
		p(l)
	}
	brief := b.String()
	return Result{Data: jsonx.Obj("branch", info.Branch, "base", info.Base, "commitCount", len(info.Commits), "brief", brief), Text: brief}, nil
}

// scaffoldRe is the old helper's pattern with Python's Unicode \b and \s: a
// match must start after, and end before, a non-word rune (Go's \b is ASCII
// only, so a letter like "é" next to "Task 1" would differ).
var scaffoldRe = func() *regexp.Regexp {
	const nw = `[^\p{L}\p{N}_]`
	sp := "[" + pystr.SpaceClass + "]"
	return regexp.MustCompile(`(?i)(?:^|` + nw + `)(?:Task` + sp + `+[0-9]+|in flight|placeholder|added later|not yet wired)(?:$|` + nw + `)`)
}()

var scaffoldHunkRe = regexp.MustCompile(`^@@ -[0-9]+(?:,[0-9]+)? \+([0-9]+)(?:,[0-9]+)? @@`)

type scaffoldFinding struct {
	File string
	Line int
	Text string
}

// scaffoldScan walks a unified diff with a/ and b/ prefixes and returns added
// lines that match.
func scaffoldScan(diff string) []scaffoldFinding {
	out := []scaffoldFinding{}
	file, newLine := "None", 0 // the old helper printed Python's None before any "+++ b/"
	inHunk := false            // "+++" and "---" are file headers only outside a hunk
	for _, line := range strings.Split(diff, "\n") {
		if m := scaffoldHunkRe.FindStringSubmatch(line); m != nil {
			newLine, _ = strconv.Atoi(m[1])
			inHunk = true
			continue
		}
		if strings.HasPrefix(line, "diff ") {
			inHunk = false
		}
		if !inHunk {
			if name, ok := scaffoldHeaderPath(line); ok {
				file, newLine = name, 0
			}
			continue
		}
		switch {
		case strings.HasPrefix(line, "+"):
			if text := line[1:]; scaffoldRe.MatchString(text) {
				out = append(out, scaffoldFinding{file, newLine, text})
			}
			newLine++
		case strings.HasPrefix(line, " "):
			newLine++
		}
	}
	return out
}

// scaffoldHeaderPath is the file a "+++ " header names. git C-quotes unusual
// names (Go unquotes the same escapes) and ends a name holding a space with a
// tab. "+++ /dev/null" names no file.
func scaffoldHeaderPath(line string) (string, bool) {
	name, ok := strings.CutPrefix(line, "+++ ")
	if !ok {
		return "", false
	}
	name = strings.TrimSuffix(name, "\t")
	if unquoted, err := strconv.Unquote(name); err == nil && strings.HasPrefix(name, `"`) {
		name = unquoted
	}
	return strings.CutPrefix(name, "b/")
}

func reviewScaffolding(fs *flag.FlagSet) RunFunc {
	baseFlag := fs.String("base", "", "base branch to diff against (default: the resolved base)")
	return func(c *Ctx, args []string) (Result, error) {
		t, err := resolveReviewSpan(c, args, *baseFlag, "")
		if err != nil {
			var e *Error
			if errors.As(err, &e) && e.Message == noBaseMsg {
				return Result{}, Resolution(noBaseMsg).WithHint("pass --base <ref>")
			}
			return Result{}, err
		}
		found, err := c.deps().Repo(t.Dir).Verify(c.Context(), t.Base+"^{commit}")
		if err != nil {
			return Result{}, gitErr(err)
		}
		if !found {
			return Result{}, Resolution("%s: no such branch", t.Base)
		}
		// Explicit prefixes: diff.noprefix and diff.mnemonicPrefix change the headers.
		diff, err := reviewGit(c.Context(), c.deps(), t.Dir, "diff", "--no-relative", "--src-prefix=a/", "--dst-prefix=b/", t.diffSpan(t.Head))
		if err != nil {
			return Result{}, err
		}

		findings := []any{}
		var lines []string
		// Data drops the CR of a CRLF line (the shim's line splitting did); text keeps it, as the old helper did.
		for _, f := range scaffoldScan(diff) {
			findings = append(findings, jsonx.Obj("file", f.File, "line", f.Line, "text", strings.TrimSuffix(f.Text, "\r")))
			lines = append(lines, fmt.Sprintf("%s:%d:%s", git.DisplayPath(f.File), f.Line, f.Text))
		}
		return Result{Data: jsonx.Obj("findings", findings), Text: strings.Join(lines, "\n")}, nil
	}
}

func reviewQueue(c *Ctx, args []string) (Result, error) {
	if err := noArgs(args); err != nil {
		return Result{}, err
	}
	be, err := openIssueBackend(c, "", false)
	if err != nil {
		return backlogFailRead(err)
	}
	rows, err := be.ReviewQueue()
	if err != nil {
		return backlogFailRead(err)
	}
	items, lines := []any{}, []string{}
	for _, r := range rows {
		prs := []any{}
		for _, p := range r.PRs {
			prs = append(prs, jsonx.Obj("number", p.Number, "title", p.Title, "branch", p.Branch, "url", p.URL, "body", p.Body))
		}
		row := jsonx.Obj("id", r.ID, "type", r.Type)
		if r.Number > 0 {
			row.Set("number", r.Number)
		}
		row.Set("title", r.Title)
		if r.Repo != "" {
			row.Set("repo", r.Repo)
		}
		row.Set("prs", prs)
		items = append(items, row)
		ref := r.ID
		if r.Number > 0 {
			ref = r.Type + strconv.Itoa(r.Number)
		}
		lines = append(lines, ref+" "+r.Title)
	}
	return Result{Data: jsonx.Obj("items", items), Text: strings.Join(lines, "\n")}, nil
}

// reviewDepth is `rota review depth`: the depth ship.review picks for a branch,
// from its diff size against the base and the labels of the branch's issue
// (read from the tracker when the policy has a labels map) plus any --labels. /rota-ship prints it and runs /rota-review accordingly.
func reviewDepth(fs *flag.FlagSet) RunFunc {
	labelsFlag := fs.String("labels", "", "extra labels, added to the branch issue's own")
	return func(c *Ctx, args []string) (Result, error) {
		t, err := reviewTarget(c, args, "review", "")
		if err != nil {
			return Result{}, err
		}
		var extra []string
		for _, l := range strings.Split(*labelsFlag, ",") {
			if l = strings.TrimSpace(l); l != "" {
				extra = append(extra, l)
			}
		}
		prNum := t.PRNumber
		res, why, err := branchReviewDepth(c, t, extra)
		if err != nil {
			return Result{}, err
		}
		depth := res.Depth
		data := jsonx.Obj("branch", t.Branch, "base", t.Base, "baseSource", baseSource(prNum), "depth", string(depth), "signal", res.Signal, "why", why, "changedLines", res.Changed, "labels", res.Labels)
		if res.Tier.Tier != "" {
			data.Set("tier", string(res.Tier.Tier))
		}
		text := fmt.Sprintf("REVIEW-DEPTH %s — %s (%s)", t.Branch, depth, why)
		// Names the span that was measured: the open PR's base or the default.
		if prNum > 0 {
			text += fmt.Sprintf("\nREVIEW-BASE %s — %s (open PR #%d)", t.Branch, t.Base, prNum)
		} else {
			text += fmt.Sprintf("\nREVIEW-BASE %s — %s (default base)", t.Branch, t.Base)
		}
		// Printed only when a label asks about it, so a Minor PR's output is
		// unchanged.
		if res.Cross != "" {
			data.Set("cross", res.Cross)
			data.Set("crossWhy", res.CrossWhy)
			text += fmt.Sprintf("\nREVIEW-CROSS %s — %s (%s)", t.Branch, res.Cross, res.CrossWhy)
			if a := res.CrossAccount; a != nil {
				acct := jsonx.Obj("kind", a.Kind, "name", a.Name, "dir", a.Dir, "fellBack", a.Fallback)
				if a.Headroom != nil {
					acct.Set("headroom", *a.Headroom)
				}
				data.Set("crossAccount", acct)
				text += fmt.Sprintf("\nREVIEW-ACCOUNT %s — %s", t.Branch, crossAccountLine(a))
			}
		}
		// Always present, so a caller reads "none" as an empty list, not a missing key.
		lenses := make([]any, 0, len(res.Lenses))
		for _, l := range res.Lenses {
			lenses = append(lenses, jsonx.Obj("name", l.Name, "why", l.Why))
			text += fmt.Sprintf("\nREVIEW-LENS %s — %s (%s)", t.Branch, l.Name, l.Why)
		}
		data.Set("lenses", lenses)
		data.Set("coverage", reviewCoverage(c, t, res, depth))
		// A bundled branch closes more than its lead: the reviewer checks every
		// bundled issue's acceptance.
		if len(res.Members) > 0 {
			refs := make([]string, len(res.Members))
			for i, m := range res.Members {
				refs[i] = m.Ref()
			}
			data.Set("bundle", refs)
			text += " bundle: " + strings.Join(refs, ", ")
		}
		// The depth can rise after the review ran (a bounce fix outside the
		// issue's files); the newest review set on record is the old depth.
		if root, err := backlogScope(c); err == nil {
			if last := verdict.LastReviewSet(verdict.Load(root).Branch(repos.VerdictRepo(c.deps().Git, root, t.Dir, c.Repo), t.Name)); len(last) > 0 {
				if old := verdict.CoveredDepth(last, res.HasSpec); verdict.DepthRose(old, depth) {
					note := fmt.Sprintf("review depth %s -> %s (%s): record the missing review verdict before gating", old, depth, why)
					data.Set("previousDepth", string(old))
					data.Set("depthNote", note)
					text += "\n" + note
				}
			}
		}
		return Result{Data: data, Text: text}, nil
	}
}

// reviewCoverage answers whether the review records at t's head already satisfy
// the review the gate would ask for, and which reviewer work remains. It reuses
// the gate's ReviewNeed and CoverageAt, so the skills' reuse shortcut cannot
// disagree with the gate (#5362). A direct /rota-review at depth none is an
// explicit request and runs full, so none is measured as full here.
// reuse is the one flag a skill reads: covered and not blocking.
func reviewCoverage(c *Ctx, t reviewSpan, res worker.ReviewDepth, depth config.ReviewDepth) *jsonx.Object {
	if depth == config.DepthNone {
		depth = config.DepthFull
	}
	var list []verdict.Record
	if root, err := backlogScope(c); err == nil {
		list = verdict.Load(root).Branch(repos.VerdictRepo(c.deps().Git, root, t.Dir, c.Repo), t.Name)
	}
	cov := verdict.CoverageAt(list, t.Head, res.ReviewNeed(depth))
	_, blocking := verdict.BlockingAtHead(list, t.Head)
	lenses := cov.Lenses
	if lenses == nil {
		lenses = []string{}
	}
	core := cov.Core
	if core == nil {
		core = []string{}
	}
	o := jsonx.NewObject()
	o.Set("depth", string(depth))
	o.Set("head", t.Head)
	o.Set("covered", cov.Covered())
	o.Set("blocking", blocking)
	o.Set("reuse", cov.Covered() && !blocking)
	o.Set("core", core)
	o.Set("cross", cov.Cross)
	o.Set("lenses", lenses)
	return o
}

func baseSource(prNum int) string {
	if prNum > 0 {
		return "pr"
	}
	return "default"
}

// branchReviewDepth resolves the depth ship.review picks for t, from its diff
// size against the base, the labels of the branch's issue (read from the
// tracker when the policy has a labels map) plus extra, and the Door line of
// its open PR. Both are read in t.Dir, the repo that holds the branch; config
// comes from the project root. why carries the Door note.
func branchReviewDepth(c *Ctx, t reviewSpan, extra []string) (worker.ReviewDepth, string, error) {
	root, err := backlogScope(c)
	if err != nil {
		return worker.ReviewDepth{}, "", err
	}
	cfg := c.projectConfig(root)
	inputs, err := worker.BuildReviewInputs(c.Context(), worker.ReviewInputOptions{
		Config: worker.ParseGateConfig(cfg), Root: root, Dir: t.Dir, Branch: t.Name,
		Span: t.diffSpan(t.Head), Git: c.deps().Git, Labels: extra,
		Issues: func() (worker.ReviewIssues, error) {
			return c.deps().issuesOrNone(c.Context(), cfg, t.Dir, cachedReads)
		},
		BranchForge: func() (tracker.Forge, error) { return c.deps().forge(c.Context(), cfg, "", t.Dir) },
		// The preview meters the reviewer accounts, so it names the account
		// the review runs on; the gate does not (any eligible harness passes).
		Pools: func(ctx context.Context) (worker.CrossPools, error) {
			return accountedRoundEnv(c, ctx, root).CrossPools(ctx, root)
		},
	})
	if err != nil {
		var de *worker.ReviewDepthError
		if errors.As(err, &de) && de.Stage == "issue-source" {
			return worker.ReviewDepth{}, "", c.unlessClassified(err, trackerErr(de.Err))
		}
		return worker.ReviewDepth{}, "", c.unlessClassified(err, Failed("%v", err))
	}
	res, err := inputs.Resolve(c.Context())
	if err != nil {
		var de *worker.ReviewDepthError
		if errors.As(err, &de) && de.Stage == "diff" {
			return worker.ReviewDepth{}, "", diffErr(de.Err)
		}
		return worker.ReviewDepth{}, "", c.unlessClassified(err, Failed("%v", err))
	}
	return res, inputs.PreviewWhy(res), nil
}

// crossAccountLine is the one-line REVIEW-ACCOUNT form of the reviewer login:
// harness, name (or the ambient login), config dir and whether it is a fallback.
func crossAccountLine(a *worker.CrossAccount) string {
	name := a.Name
	if name == "" {
		name = "ambient login"
	}
	line := fmt.Sprintf("%s account %s", a.Kind, name)
	if a.Dir != "" {
		line += " dir " + a.Dir
	}
	if a.Fallback {
		line += " (fallback to round.accounts)"
	}
	return line
}
