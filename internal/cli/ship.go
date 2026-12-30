package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"github.com/l4ci/rota/internal/landing"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/l4ci/rota/internal/backlog"
	"github.com/l4ci/rota/internal/blockedby"
	"github.com/l4ci/rota/internal/config"
	"github.com/l4ci/rota/internal/exitcode"
	"github.com/l4ci/rota/internal/fsio"
	"github.com/l4ci/rota/internal/git"
	"github.com/l4ci/rota/internal/jsonx"
	"github.com/l4ci/rota/internal/labels"
	"github.com/l4ci/rota/internal/land"
	"github.com/l4ci/rota/internal/proof"
	"github.com/l4ci/rota/internal/pystr"
	"github.com/l4ci/rota/internal/repos"
	"github.com/l4ci/rota/internal/rotatree"
	"github.com/l4ci/rota/internal/ship"
	"github.com/l4ci/rota/internal/tracker"
	"github.com/l4ci/rota/internal/verdict"
)

// shipCommands is the `rota ship` group (#52). The flow itself is
// internal/ship; the verbs here parse flags, wire the ports and render.
func shipCommands() *Command {
	return &Command{Name: "ship", Summary: "PR bodies, pull requests, merges and undo", Subs: []*Command{
		{Name: "body", Fence: fenceAllowed, Summary: "build a PR body from a branch's commits", Repo: true, Verb: noFlags(shipBody)},
		{Name: "pr", Fence: fenceAllowed, Summary: "push a branch and open a PR or MR", Repo: true, Verb: shipPR},
		{Name: "merge", Fence: fenceRefused, Summary: "merge a branch into the base branch with --no-ff", Repo: true, Verb: shipMerge},
		{Name: "strategy", Fence: fenceAllowed, Summary: "how the branch lands: direct, pr, or unset (a local forge is always direct)", Repo: true, Verb: shipStrategy},
		{Name: "finish", Fence: fenceAllowed, Summary: "end-of-cycle bookkeeping: status, items and the post-cycle gates", Repo: true, Verb: shipFinish},
		{Name: "pr-merge", Fence: fenceRefused, Summary: "merge a PR in issue mode", Repo: true, Verb: shipPRMerge},
		{Name: "undo", Fence: fenceRefused, Summary: "roll back the last cycle merge on the base branch", Repo: true, Verb: shipUndo},
	}}
}

// shipGit runs git in dir; a failure to run it is mapped onto the exit table.
func shipGit(c *Ctx, dir string, args ...string) (git.Result, error) {
	res, err := c.deps().Repo(dir).Run(c.Context(), args...)
	return res, gitErr(err)
}

// shipLine is s without its trailing newlines, as bash `$(...)` returns it.
func shipLine(s string) string { return strings.TrimRight(s, "\n") }

// shipBlocked is a refusal carrying {blockedBy, changed: false}.
func shipBlocked(by, format string, a ...any) (Result, error) {
	return blockedRefusal(nil, by, fmt.Sprintf(format, a...), "")
}

// shipGitRunner adapts git in dir to ship.Git, mapping a failure to run git
// onto the exit table.
type shipGitRunner struct {
	c   *Ctx
	dir string
}

func (r shipGitRunner) Run(args ...string) (git.Result, error) {
	return shipGit(r.c, r.dir, args...)
}

// shipErr maps an internal/ship failure onto the envelope and exit table; an
// error it does not know is already shaped by the port that raised it.
func shipErr(err error) (Result, error) {
	var ref *ship.Refusal
	var gr *ship.GateRefusedError
	var nf *ship.NotFoundError
	var ge *ship.GitError
	var pe *ship.PartialError
	var vb *verdict.BlockedError
	var nc *ship.NoCommitsError
	var ui *ship.UnknownItemError
	switch {
	case errors.As(err, new(*land.PostMergeError)):
		return Result{}, Unavailable("%s", err.Error())
	case errors.As(err, new(*land.CleanupError)):
		return Result{}, Unavailable("%s", err.Error())
	case errors.As(err, &ref):
		res, e := shipBlocked(ref.By, "%s", ref.Msg)
		if ref.Hint != "" {
			e.(*Error).WithHint(ref.Hint)
		}
		return res, e
	case errors.As(err, &gr):
		return shipRefusal(gr.Ref)
	case errors.As(err, &vb):
		return verdictBlocked(vb, nil, true)
	case errors.As(err, &nf), errors.As(err, &ui):
		return Result{}, Resolution("%s", err.Error())
	case errors.As(err, &nc):
		return Result{}, Failed("%s", nc.Error())
	case errors.As(err, &ge), errors.As(err, &pe), errors.Is(err, fsio.ErrUnreadable):
		return Result{}, Unavailable("%s", err.Error())
	}
	return Result{}, err
}

// shipVerdictLookup refreshes the local store after gate report recovery.
type shipVerdictLookup struct {
	verdict.Check
	c               *Ctx
	dir, root, repo string
}

// shipVerdict is the B3 verdict gate for the checkout in dir. root holds its store.
func shipVerdict(c *Ctx, dir, root string) shipVerdictLookup {
	v := shipVerdictLookup{c: c, dir: dir, root: root, repo: repos.VerdictRepo(c.deps().Git, root, dir, c.Repo)}
	v.Check = v.local()
	return v
}

func (v shipVerdictLookup) local() verdict.Check {
	store, err := verdict.LoadStrict(v.root)
	return verdict.Check{Git: shipGitRunner{v.c, v.dir}, Store: store, StoreErr: err, Repo: v.repo}
}

func (v shipVerdictLookup) Block(branch string) error {
	lookupVerdicts(v.c, verdictBranch{root: v.root, dir: v.dir, repo: v.repo, branch: branch, key: verdict.BranchKey(v.repo, branch), head: v.local().Head(branch)})
	return v.local().Block(branch)
}

// BlockAt binds recovery and checking to the commit the local merge will land.
func (v shipVerdictLookup) BlockAt(branch, head string) error {
	lookupVerdicts(v.c, verdictBranch{root: v.root, dir: v.dir, repo: v.repo, branch: branch, key: verdict.BranchKey(v.repo, branch), head: head})
	return v.local().BlockAt(branch, head)
}

// shipPRVerdict is the verdict gate for the head branch of PR pr, with the PR
// number added to the refusal data.
func shipPRVerdict(c *Ctx, pr tracker.PR, head string) (Result, error) {
	dir, err := gitDir(c)
	if err != nil {
		return Result{}, err
	}
	root, _, err := c.Project()
	if err != nil {
		return Result{}, err
	}
	v := shipVerdict(c, dir, root)
	branch := pr.Branch
	// Recovery and staleness use the head MergePRGated pinned for landing,
	// including on clones without a local head branch.
	lookupPRVerdicts(c, verdictBranch{root: root, dir: dir, repo: v.repo, branch: branch, key: verdict.BranchKey(v.repo, branch), head: head}, pr)
	check := v.local()
	if err := check.BlockAt(branch, head); err != nil {
		res, e := shipErr(err)
		if d, ok := res.Data.(*jsonx.Object); ok {
			d.Set("pr", pr.Number)
		}
		return res, e
	}
	return Result{}, nil
}

// shipBodyArg reads --body-file (- is stdin); a missing, unreadable or blank
// body is exit 2. Trailing newlines go, as `$(cat)` dropped them.
func shipBodyArg(c *Ctx, path, what string) (string, error) {
	if path == "" {
		return "", Usage("--body-file is required")
	}
	raw, err := readBodyInput(c, "body-file", path, ExitUsage)
	if err != nil {
		return "", err
	}
	if pystr.Strip(string(raw)) == "" {
		return "", Usage("%s is empty", what)
	}
	return shipLine(string(raw)), nil
}

// shipExistingBranch resolves the checkout a branch-writing verb runs in and
// checks the branch exists: exit 2 at an umbrella root without --repo, 3 for
// a missing branch.
func shipExistingBranch(c *Ctx, branch string) (string, error) {
	dir, err := gitDir(c)
	if err != nil {
		return "", err
	}
	ok, err := c.deps().Repo(dir).Verify(c.Context(), branch+"^{commit}")
	if err != nil {
		return "", gitErr(err)
	}
	if !ok {
		return "", Resolution("branch '%s' not found", branch)
	}
	return dir, nil
}

// shipBase is the base branch of dir; none resolving is exit 3.
func shipBase(c *Ctx, dir string) (string, error) {
	base, ok, err := resolveBaseFor(c, dir)
	if err != nil {
		return "", err
	}
	if !ok {
		return "", Resolution(noBaseMsg)
	}
	return base, nil
}

// ---- ship body -------------------------------------------------------------

func shipBody(c *Ctx, args []string) (Result, error) {
	t, err := resolveBranch(c, args)
	if err != nil {
		return Result{}, err
	}
	body, err := ship.Body(shipGitRunner{c, t.Dir}, t.Base, t.Branch, func() (ship.TitleOf, error) {
		f, err := shipTitles(c, t.CorpusRoot)
		return ship.TitleOf(f), err
	}, func(id string) ([]proof.Row, error) {
		_, st, _, err := openProof(c, id)
		if err != nil {
			return nil, err
		}
		rows, _, err := proof.Show(st, id)
		return rows, err
	})
	if err != nil {
		return shipErr(err)
	}
	return Result{Data: jsonx.Obj("branch", t.Branch, "body", body), Text: body}, nil
}

// shipTitles resolves an item ID to its origin line and title: through the
// tracker in issue mode (an unresolvable ID has none), else through the file
// corpus.
func shipTitles(c *Ctx, root string) (func(id string) (line, title string, ok bool), error) {
	issue, err := c.issueBackend(root)
	if err != nil {
		return nil, err
	}
	if !issue {
		// File mode only (issue mode takes the tracker below): the corpus is BACKLOG.md and ARCHIVE.md.
		corpus := fileBackend(root).Corpus()
		return ship.CorpusTitles(corpus), nil
	}
	be, err := openBacklog(c, root, false, "")
	if err != nil {
		// The body is advisory text: an unreachable tracker lists the IDs bare.
		return func(string) (string, string, bool) { return "", "", false }, nil
	}
	return func(id string) (string, string, bool) {
		it, err := be.Get(id)
		if err != nil || it == nil {
			return "", "", false
		}
		return it.Line, it.Title, true
	}, nil
}

// ---- ship pr ---------------------------------------------------------------

func shipPR(fs *flag.FlagSet) RunFunc {
	title := fs.String("title", "", "PR title")
	bodyFile := fs.String("body-file", "", "PR body: a path, or - for stdin")
	items := fs.String("items", "", "item IDs the PR closes, comma separated (issue mode)")
	return func(c *Ctx, args []string) (Result, error) {
		if len(args) != 1 || args[0] == "" {
			return Result{}, Usage("usage: rota ship pr <branch> --title <text> --body-file <path|->")
		}
		branch := args[0]
		if *title == "" {
			return Result{}, Usage("--title is required")
		}
		body, err := shipBodyArg(c, *bodyFile, "the PR body")
		if err != nil {
			return Result{}, err
		}
		dir, err := shipExistingBranch(c, branch)
		if err != nil {
			return Result{}, err
		}
		ctx := c.Context()
		root := rootOrDir(dir)
		cfg := c.projectConfig(root)

		provider, err := actorForge(c, cfg, dir)
		if err != nil {
			return Result{}, err
		}
		cl, err := c.deps().forge(ctx, cfg, provider, dir)
		if err != nil {
			return Result{}, trackerErr(err)
		}
		given := pystr.SplitCSV(*items)
		remote, err := config.GitRemote(cfg)
		if err != nil {
			return Result{}, Refused("%v", err)
		}
		pr, err := ship.OpenPR(ctx, ship.PRPorts{
			Git:   shipGitRunner{c, dir},
			Forge: shipForge{cl},
			Closes: func(ids []string, src tracker.ClosingSource) (string, []string, error) {
				return shipClosesLines(c, root, ids, src)
			},
			Verdict: shipVerdict(c, dir, root).Block,
			Base:    func() (string, error) { return shipBase(c, dir) },
			Remote:  remote,
		}, ship.PRRequest{Branch: branch, Title: *title, Body: body, Items: given})
		if err != nil {
			return shipErr(err)
		}
		data := jsonx.Obj("branch", branch, "url", pr.URL, "provider", pr.Provider)
		if pr.Number != 0 {
			data.Set("number", pr.Number)
		}
		data.Set("items", given)
		if pr.Existing {
			data.Set("existing", true)
			c.Warn("%s already has an open PR; its title and body are unchanged, so add a missing closing line there by hand", branch)
		}
		data.Set("changed", pr.Changed)
		for _, id := range pr.Unlinked {
			c.Warn("this PR will not close %s: its tracker closes by the key in the branch name or PR title; edit the title, or run `rota item complete %s --commit <sha>` after the merge", id, id)
		}
		// Solo reviews run before the PR exists. Retry their durable reports
		// against the PR just created, without changing a successful ship.
		if t, err := resolveVerdictBranch(c, []string{branch}); err != nil {
			setReportStatus(data, err)
			c.Warn("the PR is open; reports pending: %v; retry: rota verdict post %s", err, branch)
		} else if reports, err := postLatestVerdictReports(c, t, pr.URL); len(reports) > 0 {
			data.Set("reports", reports)
			setReportStatus(data, err)
			if err != nil {
				c.Warn("the PR is open; reports pending: %v; retry: rota verdict post %s", err, branch)
			}
		}
		return Result{Data: data, Text: pr.URL}, nil
	}
}

// shipForge maps the forge's failures onto the exit table.
type shipForge struct{ tracker.Forge }

func (f shipForge) OpenPRs(ctx context.Context) ([]tracker.PR, error) {
	prs, err := f.Forge.OpenPRs(ctx)
	if err != nil {
		return nil, trackerErr(err)
	}
	return prs, nil
}

func (f shipForge) PRCreate(ctx context.Context, s tracker.PRSpec) (string, error) {
	url, err := f.Forge.PRCreate(ctx, s)
	if err != nil {
		return "", trackerErr(err)
	}
	return url, nil
}

// shipClosesLines is ship.ClosesLines in issue mode, nothing in file mode,
// where --items is accepted and ignored.
func shipClosesLines(c *Ctx, root string, ids []string, src tracker.ClosingSource) (string, []string, error) {
	if len(ids) == 0 {
		return "", nil, nil
	}
	caps, _, err := c.backendMode(root)
	if err != nil {
		return "", nil, err
	}
	if !caps.IssueIDs {
		return "", nil, nil
	}
	b, err := openBacklog(c, root, false, "")
	if err != nil {
		return "", nil, shipBackendErr(err)
	}
	// In an umbrella the PR opens in one sub-repo, so its items resolve there:
	// --repo, else the sub-repo the working directory is in.
	sub := ""
	if u, ok := b.(backlog.SubRepoScoped); ok {
		if sub = u.SubRepo(); sub == "" {
			return "", nil, Usage("umbrella issue mode needs --repo <name> with --items")
		}
	}
	lines, unlinked, err := ship.ClosesLines(b, sub, ids, src)
	var ui *ship.UnknownItemError
	if err != nil && !errors.As(err, &ui) {
		return "", nil, shipBackendErr(err)
	}
	return lines, unlinked, err
}

// shipBackendErr maps a backlog failure onto the exit table; one the
// mapping does not know is a tracker or storage failure (exit 5).
func shipBackendErr(err error) error {
	_, ferr := backlogFail(err)
	var e *Error
	if errors.As(ferr, &e) {
		return e
	}
	return Unavailable("%v", err)
}

// ---- ship merge ------------------------------------------------------------

func shipMerge(fs *flag.FlagSet) RunFunc {
	bodyFile := fs.String("body-file", "", "merge message: a path, or - for stdin")
	confirm := confirmFlags(fs)
	return func(c *Ctx, args []string) (Result, error) {
		if len(args) != 1 || args[0] == "" {
			return Result{}, Usage("usage: rota ship merge <branch> --body-file <path|->")
		}
		branch := args[0]
		conf, err := confirm()
		if err != nil {
			return Result{}, err
		}
		msg, err := shipBodyArg(c, *bodyFile, "the merge message")
		if err != nil {
			return Result{}, err
		}
		policy, err := mergePolicy(c)
		if err != nil {
			return Result{}, err
		}
		dir, err := shipExistingBranch(c, branch)
		if err != nil {
			return Result{}, err
		}
		base, err := shipBase(c, dir)
		if err != nil {
			return Result{}, err
		}
		cwd, err := c.deps().Getwd()
		if err != nil {
			return Result{}, err
		}
		g := shipGitRunner{c, dir}
		top, dirty, err := uncommitted(c.Context(), c.deps().Repo(dir), "--no-renames")
		if err != nil {
			return Result{}, err
		}
		_, owns, err := backlogOwner(c, rootOrDir(dir), top)
		if err != nil {
			return Result{}, err
		}
		sha, err := ship.MergeBranch(ship.MergePorts{
			Git:     g,
			Recover: land.RecoveryGit(c.Context(), c.deps().Git, dir),
			Verdict: shipVerdict(c, dir, rootOrDir(dir)).BlockAt,
			Approve: func(head string) (*exitcode.Refusal, error) {
				files := func() ([]string, error) {
					fl, err := ship.ChangedFiles(g, base+"..."+head)
					if err != nil {
						_, err = shipErr(err)
					}
					return fl, err
				}
				return clearMerge(c, policy, branch, conf, approvalReq{}, files, nil)
			},
			Checkout: ship.Checkout{Cwd: cwd, Dir: dir, Repo: c.Repo},
			Top:      top,
			Backlog:  slices.DeleteFunc(dirty, func(p string) bool { return !owns(p) }),
		}, branch, base, msg)
		var moved *ship.BranchMovedError
		if errors.As(err, &moved) {
			return Result{Text: sha, Data: jsonx.Obj("branch", branch, "base", base, "sha", sha, "changed", true,
				"blockedBy", blockedby.BranchMoved, "pinned", moved.Pinned, "tip", moved.Tip, "branchKept", true)}, Refused("%s", moved.Error())
		}
		if err != nil {
			return shipErr(err)
		}
		return Result{Data: jsonx.Obj("branch", branch, "base", base, "sha", sha, "changed", true), Text: sha}, nil
	}
}

// shipRefusal is the result of a merge an approval or verdict gate refused: the
// gate's own envelope with its exit-4 error, or shipErr's mapping when the
// refusal carries no envelope.
func shipRefusal(ref *exitcode.Refusal) (Result, error) {
	if d := refusalEnvelope(ref); d != nil {
		return Result{Data: d}, ref.Err
	}
	return shipErr(ref.Err)
}

// ---- ship pr-merge ---------------------------------------------------------

// shipPRMerge merges a PR in issue mode (hv-pr-merge).
func shipPRMerge(fs *flag.FlagSet) RunFunc {
	itemsFlag := fs.String("items", "", "item IDs the PR closes, comma separated")
	confirm := approvalFlags(fs)
	return func(c *Ctx, args []string) (Result, error) {
		if len(args) != 1 {
			return Result{}, Usage("usage: rota ship pr-merge <pr> [--items <ID>[,<ID>...]]")
		}
		conf, req, err := confirm()
		if err != nil {
			return Result{}, err
		}
		pr, err := strconv.Atoi(args[0])
		if err != nil || strings.Trim(args[0], "0123456789") != "" {
			return Result{}, Usage("<pr> must be all digits")
		}
		if err := releaseNotAtUmbrella(c); err != nil {
			return Result{}, err
		}
		// No --items means the PR body's links, which the backend reads from nil.
		var items []string
		if given := pystr.SplitCSV(*itemsFlag); len(given) > 0 {
			items = given
		}
		be, err := openIssueBackend(c, "use: rota ship merge", true)
		if err != nil {
			return backlogFail(err)
		}
		// The merge is confirmed on git.remote, so a bad value stops it here.
		if _, cfg, err := c.Project(); err != nil {
			return Result{}, err
		} else if _, err := config.GitRemote(cfg); err != nil {
			return Result{}, Refused("%v", err)
		}
		policy, err := mergePolicy(c)
		if err != nil {
			return Result{}, err
		}
		// The verdict check (B3) runs before the merge-approval gate (B1), so
		// a branch that would be refused never writes an audit line.
		approve := func(selected tracker.PR, head string, files func() ([]string, error)) (*exitcode.Refusal, error) {
			if selected.Branch == "" {
				c.Warn("could not resolve the head branch of PR %d; verdicts not checked", pr)
			} else if res, err := shipPRVerdict(c, selected, head); err != nil {
				return refusalOf(res, err)
			}
			req.Thread = func() (landing.ApprovalThread, error) {
				return landing.ApprovalThread{Kind: "pr", Number: pr, Title: landing.ApprovalTitle(fmt.Sprintf("PR #%d", pr))}, nil
			}
			return clearMerge(c, policy, "PR "+args[0], conf, req, files, jsonx.Obj("pr", pr))
		}
		merged, err := ship.MergePR(be, pr, items, approve)
		var refused *land.MergeRefusedError
		var unproven *ship.UnprovenError
		var gateRefused *ship.GateRefusedError
		var unconfirmed *tracker.UnconfirmedError
		switch {
		case errors.As(err, &gateRefused):
			return shipRefusal(gateRefused.Ref)
		case errors.As(err, &refused):
			return Result{Data: jsonx.Obj("pr", pr, "merged", false, "unproven", []string{}, "changesRequested", []string{}, "changed", false)},
				Refused("%s", err.Error())
		case errors.As(err, &unproven):
			return Result{Data: jsonx.Obj("pr", pr, "merged", false, "unproven", unproven.IDs, "changesRequested", unproven.IDs, "changed", true)},
				Refused("%s", err.Error())
		case errors.As(err, &unconfirmed):
			// The exit code stays the cause's own; the translated message names
			// only the cause, which would read as a merge that never happened.
			res, ferr := backlogFail(err)
			var e *exitcode.Error
			if errors.As(ferr, &e) {
				e.Message = err.Error()
				e.Hint = "check PR " + args[0] + " on the forge before merging again"
			}
			return res, ferr
		case err != nil:
			return backlogFail(err)
		}
		closed, lines := []string{}, []string{"merged " + args[0] + " as " + merged.SHA}
		for _, r := range merged.Closed {
			closed = append(closed, r.ID)
			lines = append(lines, "closed "+r.Ref())
		}
		for _, r := range merged.LeftOpen {
			c.Warn("%s stays open: it is labelled %s; remove the label before its final slice merges", r.ID, labels.PartialSlice)
		}
		for _, r := range merged.ToClose {
			c.Warn("%s stays open: its tracker does not close it on a merge; if this PR finishes it, run `rota item complete %s --commit %s`", r.ID, r.ID, merged.SHA)
		}
		if len(merged.Failed) > 0 {
			// The PR is merged; only the bookkeeping is unfinished. Say so,
			// keep the SHA and exit failed so the caller finishes the close.
			failed := []string{}
			for _, f := range merged.Failed {
				failed = append(failed, f.ID)
				lines = append(lines, "not closed "+f.ID+": "+f.Err.Error())
			}
			e := Failed("PR %s merged as %s but %d linked item(s) did not close: %s",
				args[0], merged.SHA, len(failed), strings.Join(failed, ", "))
			e.Hint = "the PR is merged; close the listed items with rota item complete"
			if label := merged.Failed[0].Label; label != "" { // one base, so one label for all
				e.Hint = "the PR is merged; for each listed item run rota issues label <id> --add " + label + ", then rota item complete"
			}
			return Result{Data: jsonx.Obj("pr", pr, "merged", true, "sha", merged.SHA, "closed", closed, "failed", failed, "changed", true),
				Text: strings.Join(lines, "\n")}, e
		}
		return Result{Data: jsonx.Obj("pr", pr, "sha", merged.SHA, "closed", closed, "changed", true),
			Text: strings.Join(lines, "\n")}, nil
	}
}

// ---- ship undo -------------------------------------------------------------

// Where a restored item lands; restoreBackend.State and the undo plan share it.
const (
	stateOnTracker = "open on the tracker"
	stateInFile    = "active in BACKLOG.md"
)

func shipUndo(fs *flag.FlagSet) RunFunc {
	cycle := fs.String("cycle", "", "undo this merge commit instead of the last cycle")
	allowPost := fs.Bool("allow-post-merge", false, "discard commits made after the cycle merge")
	apply := fs.Bool("apply", false, "reset the base branch and restore the items")
	return func(c *Ctx, args []string) (Result, error) {
		if err := noArgs(args); err != nil {
			return Result{}, err
		}
		dir, err := gitDir(c)
		if err != nil {
			return Result{}, err
		}
		ctx := c.Context()
		base, err := shipBase(c, dir)
		if err != nil {
			return Result{}, err
		}
		cur := ""
		if res, err := shipGit(c, dir, "symbolic-ref", "--short", "HEAD"); err != nil {
			return Result{}, err
		} else if res.ExitCode == 0 {
			cur = shipLine(res.Stdout)
		}
		root := rootOrDir(dir)
		g := shipGitRunner{c, dir}
		// Both sides of a rename: the reset touches both.
		top, dirty, err := uncommitted(ctx, c.deps().Repo(dir), "--no-renames")
		if err != nil {
			return Result{}, err
		}
		caps, _, err := c.backendMode(root)
		if err != nil {
			return Result{}, err
		}
		issueIDs := caps.IssueIDs
		real, owns, err := backlogOwner(c, root, top)
		if err != nil {
			return Result{}, err
		}
		untouched, err := resetSparesBacklog(c, top, real)
		if err != nil {
			return Result{}, err
		}
		plan, err := ship.PlanUndo(g, base, cur, dirty, ship.UndoOpts{
			Cycle: *cycle, AllowPost: *allowPost, Owns: owns, BacklogUntouched: untouched,
			IDs: func(undone func(id, hash string) (bool, error)) ([]string, error) {
				return backlog.CycleIDs(root, undone)
			},
		})
		if err != nil {
			return shipErr(err)
		}
		short, ids := plan.Short, plan.IDs

		text := shipPlan(short, plan.Subject, base, plan.PostCount, ids, plan.Keep, *apply, issueIDs)
		data := jsonx.Obj("applied", *apply, "cycle", short, "subject", pystr.Strip(plan.Subject), "base", base,
			"items", append([]string{}, ids...))
		if !*apply {
			c.Warn("preview only; pass --apply")
			data.Set("changed", false)
			return Result{Data: data, Text: text}, nil
		}

		if err := ship.ApplyUndo(g, top, plan, func(ids []string) error {
			// The backend is opened after the reset, so it reads the restored config.
			b, err := openBacklog(c, root, false, "")
			if err != nil {
				return err
			}
			return ship.Restore(restoreBackend{b, root}, ids, c.Stderr)
		}); err != nil {
			return shipErr(err)
		}
		restored := "none"
		if len(ids) > 0 {
			restored = strings.Join(ids, ",")
		}
		text = fmt.Sprintf("Undone cycle %s. Reset %s to %s. Restored: %s.", short, base, plan.PreShort, restored)
		data.Set("restoredTo", plan.PreShort)
		data.Set("restored", append([]string{}, ids...))
		data.Set("changed", true)
		return Result{Data: data, Text: text}, nil
	}
}

// backlogOwner returns the project root with its links resolved, as git names
// the work tree root top, and whether a path relative to top is a file the
// backlog's own writes leave dirty. A tracker backlog has none.
func backlogOwner(c *Ctx, root, top string) (real string, owns func(string) bool, err error) {
	caps, _, err := c.backendMode(root)
	if err != nil {
		return "", nil, err
	}
	if real, err = filepath.EvalSymlinks(root); err != nil {
		return "", nil, Unavailable("%v", err)
	}
	return real, func(p string) bool {
		rel, ok := fsio.RelUnderRoot(real, filepath.Join(top, p))
		return !caps.IssueIDs && ok && backlog.OwnsPath(filepath.ToSlash(rel))
	}, nil
}

// resetSparesBacklog reports whether a reset of the work tree at top leaves the
// done lines of the project at root alone: git tracks none of their files there.
func resetSparesBacklog(c *Ctx, top, root string) (bool, error) {
	args := []string{"--literal-pathspecs", "ls-files", "--"}
	for _, name := range rotatree.DoneSources() {
		rel, inside := fsio.RelUnderRoot(top, rotatree.File(root, name))
		if !inside {
			return true, nil
		}
		args = append(args, rel)
	}
	res, err := shipGit(c, top, args...)
	if err != nil {
		return false, err
	}
	if res.ExitCode != 0 {
		return false, Unavailable("git ls-files failed: %s", strings.TrimSpace(res.Stderr))
	}
	return res.Stdout == "", nil
}

// shipPlan is the block ship undo prints before it changes anything.
func shipPlan(short, subject, base string, postCount int, ids, keep []string, apply, issueIDs bool) string {
	var b strings.Builder
	note := ""
	if postCount > 0 {
		note = fmt.Sprintf(", %d commit(s) past the merge will be discarded", postCount)
	}
	fmt.Fprintf(&b, "Undo plan for last cycle: %s\n\n", short)
	fmt.Fprintf(&b, "Subject:  %s\n", subject)
	fmt.Fprintf(&b, "Base:     %s will reset --hard %s^1 (currently %s%s)\n", base, short, short, note)
	if len(ids) == 0 {
		b.WriteString("Items:    none (cycle resolved no tracked items)\n")
	}
	for i, id := range ids {
		lead := "          "
		if i == 0 {
			lead = "Items:    "
		}
		if issueIDs {
			fmt.Fprintf(&b, "%s%s will be reopened (%s)\n", lead, id, stateOnTracker)
			continue
		}
		sec := "Unknown"
		if t, ok := backlog.TypeByLetter(id[:1]); ok && t.Section != "" {
			sec = t.Section
		}
		fmt.Fprintf(&b, "%s%s will be restored to BACKLOG.md (%s)\n", lead, id, sec)
	}
	if len(keep) > 0 {
		fmt.Fprintf(&b, "Backlog:  kept over the reset, uncommitted changes included: %s\n", strings.Join(keep, ", "))
	}
	b.WriteString("\n")
	fmt.Fprintf(&b, "Branch:   deleted by rota ship merge; rerun `git branch <name> %s^2` to keep the work\n", short)
	b.WriteString("Status:   no active entry to clear (cycle already removed it)\n")
	b.WriteString("Handoff:  gitignored — not restorable\n")
	b.WriteString("Plans:    removed on ship for milestone items — not restored\n")
	if !apply {
		b.WriteString("\nRe-run with --apply to apply.\n")
	}
	return b.String()
}

// restoreBackend adapts a backlog backend to ship.Reopener. A file backlog
// skips Reopen for an item already active, so the no-op leaves no lock
// sidecar; a tracker always reopens, and words its no-op after the tracker.
type restoreBackend struct {
	backlog.Backend
	root string
}

func (r restoreBackend) Reopen(id string) (bool, error) {
	if !r.Capabilities().IssueIDs && backlog.IsActive(r.root, id) {
		return false, nil
	}
	return r.Backend.Reopen(id)
}

func (r restoreBackend) State() string {
	if r.Capabilities().IssueIDs {
		return stateOnTracker
	}
	return stateInFile
}
