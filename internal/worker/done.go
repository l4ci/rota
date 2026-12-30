package worker

import (
	"cmp"
	"errors"
	"fmt"
	"strings"

	"github.com/l4ci/rota/internal/exitcode"
	"github.com/l4ci/rota/internal/fsio"
	"github.com/l4ci/rota/internal/git"
	"github.com/l4ci/rota/internal/ledger"
	"github.com/l4ci/rota/internal/proof"
	"github.com/l4ci/rota/internal/stamp"
	"github.com/l4ci/rota/internal/strutil"
	"github.com/l4ci/rota/internal/tracker"
)

// DoneRequest is `rota worker done` with its flags parsed. Root is the nearest
// project root (tracked config); PoolRoot holds the gitignored registry.
type DoneRequest struct {
	Root, PoolRoot, Slot string
	// Attempt is the id from the worker's brief; "" applies no fence.
	Attempt string
	// Base is the ref {files} is diffed against; "" means the base branch.
	Base string
	// Kind and Summary are the validated outcome: "" for a plain done.
	Kind    string
	Summary []string
	// Targeted is a small task's own proof command, standing in for test.fast.
	Targeted string
	// RequireRed turns the missing-RED and unchecked-diff warnings into refusals.
	RequireRed bool
	// FinalSlice marks the PR as the last slice of a partial-slice issue, which
	// may close it (the gate's --final-slice); the closing advisory honours it.
	FinalSlice bool
}

// DoneDeps is what done needs from outside package worker: the proof store, the
// backlog and {files} expansion all hang off the cli's context. Env carries git,
// the clock and config.
type DoneDeps struct {
	Env      Env
	Accounts *Accounts
	// Warn emits advisory messages before the done event is recorded. The same
	// messages are retained in DoneResult.Warnings for callers without a sink.
	Warn func(string)
	// ExpandFiles turns test.fast lines into the shell lines that run and that
	// proof records, {files} expanded against base in dir.
	ExpandFiles func(dir, base string, lines []string) ([]string, error)
	// ChangedFiles lists dir's files that differ from base.
	ChangedFiles func(dir, base string) ([]string, error)
	// ProofRows reads the proof rows of item id.
	ProofRows func(id string) ([]proof.Row, error)
	// ProofIgnored is the text naming the authors whose proof notes of item id
	// the last ProofRows left out (neither the current user nor push access); ""
	// when none, or when nil.
	ProofIgnored func(id string) string
	// Closed reports whether a bundle member's item is closed; false when it
	// cannot be read.
	Closed func(id string) bool
	// Acceptance checks explicit criteria on tracker items this branch's PR
	// closes. Partial and failed reports skip it.
	Acceptance func(dir, branch string, ids []string) error
	// RunTargeted proves each of ids with command at head: a PASS row or a run.
	// It returns the expanded command, "" when expansion failed.
	RunTargeted func(dir, command, base, head string, ids []string) (string, error)
	// IsReview reports whether item id is an architecture-review item: it ends
	// with the issues it filed, never a PR. nil means no item is. An error is a
	// failed lookup, not "no".
	IsReview func(id string) (bool, error)
}

// DoneResult is what done reports, set field by field as the sequence gets
// there, so a refusal still carries the facts gathered before it. Warnings are
// also emitted through DoneDeps.Warn when supplied.
type DoneResult struct {
	Slot, Item string
	// Changed is false when the slot was already done.
	Changed        bool
	Unread         int
	Pending        int
	Dirty          bool
	Unpushed       bool
	ProofSkipped   bool
	Targeted       bool
	ProofCommand   string
	ProofCwd       string
	Head           string
	Missing        []string
	NoRedUnchecked bool
	NoRed          bool
	Warnings       []string
}

// Done is the worker's last action: the attempt fence, pending/unread mail, a settled
// pushed branch, the test.fast (or targeted) proof at HEAD for every open
// bundle issue, acceptance marks for a completed outcome, the RED check and
// advisory PR-section warnings, then the slot's done event, state and ledger row.
// A refusal returns the partial result beside the exit-4 error.
func Done(req DoneRequest, dp DoneDeps) (*DoneResult, error) {
	res := &DoneResult{}
	err := done(req, dp, res)
	var nd noData
	if errors.As(err, &nd) {
		return nil, nd.error
	}
	return res, err
}

// noData wraps a failure that happened before done had facts to report, or
// that the verb has always reported bare: Done returns no result with it.
type noData struct{ error }

func done(req DoneRequest, dp DoneDeps, res *DoneResult) error {
	env := dp.Env.WithDefaults()
	reg, err := LoadRegistry(req.PoolRoot)
	if err != nil {
		return noData{err}
	}
	if !reg.Exists {
		return noData{fail(exitcode.ExitResolution, "no worker pool — run rota worker pool init first")}
	}
	sl := reg.Slot(req.Slot)
	if sl == nil {
		return noData{fail(exitcode.ExitResolution, fmt.Sprintf("slot '%s' is not in the pool", req.Slot))}
	}
	if err := FenceAttempt(sl, req.Attempt); err != nil {
		return noData{err}
	}
	id := HeldID(sl.Task(), sl.Branch(), sl.Name())
	if id == "" {
		return noData{fail(exitcode.ExitResolution, fmt.Sprintf("slot %s holds no item", req.Slot))}
	}
	res.Slot, res.Item = req.Slot, id
	// Mail first: a relay written after the last test run can change what
	// the worker must do, and the proof below would be of the old work.
	if err := unreadMailRefusal(sl); err != nil {
		res.Unread = len(sl.Unread())
		res.Pending = len(sl.Pending())
		return err
	}
	dir := doneDir(sl, req.Root)
	recorded := doneBinding{sl.Branch(), sl.PR()}
	// A review ends with the issues it filed, not a PR: no pushed branch, proof
	// or acceptance marks to check. `round accept` closes the item.
	if dp.IsReview != nil {
		review, err := dp.IsReview(id)
		if err != nil {
			return fail(exitcode.ExitUnavailable, "could not tell whether "+id+" is a minted review: "+err.Error())
		}
		if review {
			return markDone(env, req, dp, sl, recorded, id, "", res)
		}
	}
	// Done is the worker's last action: a late edit or commit after it moves
	// the head a review or the gate has already bound to.
	if req.Kind != OutcomeFailed {
		if err := doneCurrentBranch(env, req.Root, dir, sl); err != nil {
			return err
		}
		remote, err := env.Remote(req.Root)
		if err != nil {
			return fail(exitcode.ExitRefused, err.Error())
		}
		if err := settledBranch(env, dir, remote, sl.Branch(), res); err != nil {
			// A terminal PR can outlive its remote branch (or its last
			// fetched ref). Keep dirty-tree and git errors as refusals; only
			// a confirmed closed/merged PR waives the push check.
			if !res.Unpushed {
				return err
			}
			info, known := env.prInfoKnown(env.Ctx, req.Root, sl)
			state := strings.ToUpper(info.State)
			if !known || (state != "MERGED" && state != "CLOSED") {
				return err
			}
			res.Unpushed = false
			doneWarning(dp, res, fmt.Sprintf("PR %s is %s: push check skipped for %s", sl.PR(), state, sl.Branch()))
		}
	}
	bundle := func() []string { return OpenBundle(sl.BundleIssues(), dp.Closed) }
	if err := doneProof(env, req, dp, sl, dir, bundle, res); err != nil {
		return err
	}
	kind := req.Kind
	if kind == "" {
		kind, _ = sl.Outcome() // A plain done preserves a standing partial/failed.
	}
	if !OutcomeOpen(kind) && dp.Acceptance != nil {
		if err := dp.Acceptance(dir, sl.Branch(), bundle()); err != nil {
			return err
		}
	}
	if req.Kind != OutcomeFailed {
		if err := doneRed(env, req, dp, id, dir, bundle, res); err != nil {
			return err
		}
	}
	found := donePRSections(env, req, dp, reg, sl, res)
	return markDone(env, req, dp, sl, recorded, id, found, res)
}

type doneBinding struct{ branch, pr string }

// doneCurrentBranch resolves a split issue's next PR before any branch checks.
// Only the snapshot changes here; markDone publishes it with the done event.
func doneCurrentBranch(env Env, root, dir string, sl *Slot) error {
	if sl.Worktree() == "" || dir != sl.ProjectDir(root) {
		// doneDir fell back to the caller's checkout; it is not the worker's branch.
		return nil
	}
	current, err := (git.Repo{Dir: dir, Runner: env.Git}).CurrentBranch(env.Ctx)
	if err != nil {
		return doneGitErr(err)
	}
	if current == "" || current == sl.Branch() {
		return nil
	}
	recordedAgent, _, _ := strings.Cut(sl.Branch(), "/")
	currentAgent, _, _ := strings.Cut(current, "/")
	recordedIssue, recordedOK := branchIssue(sl.Branch())
	currentIssue, currentOK := branchIssue(current)
	if recordedOK && currentOK && recordedAgent == currentAgent && recordedIssue == currentIssue && currentIssue == sl.HeldID() {
		info, known := env.prInfoKnown(env.Ctx, root, sl)
		if known && strings.EqualFold(info.State, "MERGED") {
			prs, known := env.openPRs(env.Ctx, root)
			if pr, ok := tracker.BranchPR(prs, current); known && ok && pr.URL != "" {
				sl.SetBranch(current)
				sl.SetPR(pr.URL)
				return nil
			}
		}
	}
	e := fail(exitcode.ExitRefused, fmt.Sprintf("slot %s records branch %q but its worktree is on %q: done cannot bind this branch", sl.Name(), sl.Branch(), current))
	e.Hint = "use the recorded branch, or a same-agent, same-issue branch with an open PR after the recorded PR has merged"
	return e
}

// donePRSections is advisory: no open PR or an unreadable forge leaves the
// gate to check it later. It runs the PR-body refusals the gate would raise
// (required sections, Approvals against the relay log, closing keyword and
// partial-slice rules) so a worker fixes them once, before the train. It
// returns the open PR's URL, "" when none was read.
func donePRSections(env Env, req DoneRequest, dp DoneDeps, reg Registry, sl *Slot, res *DoneResult) string {
	pr, ok := donePRView(env, req.Root, sl)
	if !ok {
		return ""
	}
	body := pr.Body
	approvals := hasH2(body, "Approvals")
	for _, heading := range []string{"Approvals", "Rulings", "Assumptions"} {
		if !hasH2(body, heading) {
			doneWarning(dp, res, fmt.Sprintf("PR %s is missing ## %s; add the section (None is allowed) before review", pr.URL, heading))
		}
	}
	cfg := env.GateConfig(req.Root)
	forge, provider, refusal := env.openForge(env.Ctx, req.Root, pr.URL, cfg, tracker.ForgeReader)
	var issues Issues
	var forgeNumbers bool
	if refusal == nil {
		// An unreadable tracker leaves the closing check to the gate and the
		// support offer unread, like the other advisory reads.
		if is, own, err := env.issueSide(forge, provider, req.Root, cfg.Tracker); err == nil {
			issues, forgeNumbers = is, own
		}
	}
	if approvals {
		c := citableRelays(env.Ctx, reg, cfg, issues, sl.Relays(), pr.URL, HeldID(sl.Task(), sl.Branch(), sl.Name()), sl.Branch())
		if msg := c.refusal(body); msg != "" {
			doneWarning(dp, res, fmt.Sprintf("PR %s would fail the gate's provenance check: %s", pr.URL, msg))
		}
	}
	if issues != nil {
		doneClosesWarning(env, dp, sl, pr, req.FinalSlice, res, forge, issues, forgeNumbers)
	}
	return pr.URL
}

// doneClosesWarning runs the gate's closing check on the PR. The partial-slice
// rule needs the forge's closing references: a forge or tracker that cannot be
// opened leaves the check to the gate, like the other advisory reads.
func doneClosesWarning(env Env, dp DoneDeps, sl *Slot, pr donePR, finalSlice bool, res *DoneResult, forge Forge, issues Issues, forgeNumbers bool) {
	keys := bundleKeys(HeldID(sl.Task(), sl.Branch(), sl.Name()), sl.Bundle())
	if keys == nil {
		return
	}
	out := checkCloses(env.Ctx, closesInput{Slot: sl.Name(), PR: pr.URL, Keys: keys, FinalSlice: finalSlice, Issues: issues, Forge: forge, ForgeNumbers: forgeNumbers,
		Source: tracker.ClosingSource{Body: pr.Body, Title: pr.Title, Branch: pr.Branch}})
	switch {
	case out.Verdict != "":
		doneWarning(dp, res, fmt.Sprintf("%s; %s", out.Msg, out.Hint))
	case out.Broke != "":
		doneWarning(dp, res, "closing check could not run: "+out.Broke)
	}
}

// donePR is the open PR as done reads it.
type donePR struct{ URL, Title, Branch, Body string }

// donePRView also handles the normal first done, before the poll records the
// PR URL from ROTA-DONE or adopts it by branch. Discovery does not adopt it.
func donePRView(env Env, root string, sl *Slot) (donePR, bool) {
	if sl.PR() != "" {
		info, known := env.prInfoKnown(env.Ctx, root, sl)
		return donePR{URL: sl.PR(), Title: info.Title, Branch: info.Head, Body: info.Body}, known && strings.EqualFold(info.State, "OPEN")
	}
	if sl.Branch() == "" {
		return donePR{}, false
	}
	prs, known := env.openPRs(env.Ctx, root)
	if known {
		if p, ok := tracker.BranchPR(prs, sl.Branch()); ok {
			return donePR{URL: p.URL, Title: p.Title, Branch: p.Branch, Body: p.Body}, true
		}
	}
	return donePR{}, false
}

func doneWarning(dp DoneDeps, res *DoneResult, message string) {
	res.Warnings = append(res.Warnings, message)
	if dp.Warn != nil {
		dp.Warn(message)
	}
}

// doneProof gates the done on the proof at HEAD: none for a failed or partial outcome, the
// targeted command for a small task, else test.fast for every open bundle issue.
func doneProof(env Env, req DoneRequest, dp DoneDeps, sl *Slot, dir string, bundle func() []string, res *DoneResult) error {
	cmds := env.GateConfig(req.Root).Tier("fast")
	switch {
	case req.Kind == OutcomeFailed || req.Kind == OutcomePartial:
		// A worker that cannot deliver, or whose pre-flight failed and could not be
		// fixed, has no PASS row to show: the summary is its record.
		res.ProofSkipped = true
	case req.Targeted != "":
		head, err := branchHead(env, req.Root, sl.Branch())
		if err != nil {
			return noData{err}
		}
		command, err := dp.RunTargeted(dir, req.Targeted, req.Base, head, bundle())
		if command != "" {
			res.Targeted, res.ProofCommand, res.ProofCwd = true, command, dir
		}
		if err != nil {
			return err
		}
		res.Head = head
	case len(cmds) == 0:
		doneWarning(dp, res, fmt.Sprintf("test.fast is unset: the proof check is skipped for %s", req.Slot))
		res.ProofSkipped = true
	default:
		head, err := branchHead(env, req.Root, sl.Branch())
		if err != nil {
			return noData{err}
		}
		// {files} is the slot branch's diff, whatever cwd this runs from.
		want, err := dp.ExpandFiles(dir, req.Base, cmds)
		if err != nil {
			return noData{err}
		}
		// A bundle is one change: every issue it closes needs its own proof.
		for _, bid := range bundle() {
			rows, err := dp.ProofRows(bid)
			if err != nil {
				return noData{err}
			}
			missing := proof.MissingFastProof(rows, head, want)
			if len(missing) > 0 {
				res.Head, res.Missing = head, missing
				e := fail(exitcode.ExitRefused, fmt.Sprintf("%s has no PASS proof row at %s for test.fast: %s%s", bid, strutil.ShortSHA(head), strings.Join(missing, "; "), proofIgnored(dp, bid)))
				e.Hint = fmt.Sprintf("run `rota proof record %s -- %s` at the current HEAD, then `rota worker done %s` again", bid, proof.FastTierCheck, req.Slot)
				return e
			}
		}
		res.Head = head
	}
	return nil
}

// doneRed is the work.tdd check: non-test Go changed and no bundled issue holds
// a FAIL row. It warns, or refuses under RequireRed; a diff that cannot be
// computed is flagged the same way rather than passing unchecked.
func doneRed(env Env, req DoneRequest, dp DoneDeps, id, dir string, bundle func() []string, res *DoneResult) error {
	tdd, err := env.GateConfig(req.Root).TDDEnabled()
	if err != nil {
		return noData{err}
	}
	if !tdd {
		return nil
	}
	files, derr := dp.ChangedFiles(dir, req.Base)
	var noRed bool
	if derr == nil {
		if noRed, err = MissingRed(files, bundle, dp.ProofRows); err != nil {
			return noData{err}
		}
	}
	var msg, hint string
	switch {
	case derr != nil:
		res.NoRedUnchecked = true
		msg = fmt.Sprintf("cannot check for a RED proof row: %v", derr)
		hint = "fix the base (--base <ref>) so the diff resolves, or drop --require-red to accept the warning"
	case noRed:
		res.NoRed = true
		msg = fmt.Sprintf("%s changes non-test Go code and has no failing (RED) proof row: work.tdd wants a recorded red-first run (`rota proof record %s -- <test command>` before the change)", id, id)
		hint = "record the RED run, or drop --require-red to accept the warning"
	default:
		return nil
	}
	if req.RequireRed {
		e := fail(exitcode.ExitRefused, msg)
		e.Hint = hint
		return e
	}
	doneWarning(dp, res, msg)
	return nil
}

// markDone records the done event and moves the slot to done under the registry
// lock, re-checking the fence and the inbox against the fresh document: a
// reclaim and reassign, or mail, since the snapshot must not be marked done over.
func markDone(env Env, req DoneRequest, dp DoneDeps, snap *Slot, recorded doneBinding, id, foundPR string, res *DoneResult) error {
	changed := false
	donePR := snap.PR()
	var fenced, mailErr error
	lateUnread, latePending := 0, 0
	if err := Update(req.PoolRoot, func(doc *Doc) {
		s := doc.Slot(req.Slot)
		if s == nil {
			return
		}
		if fenced = FenceAttempt(s, req.Attempt); fenced != nil {
			return
		}
		if s.Branch() != recorded.branch || s.HeldID() != id || (recorded.pr != "" && s.PR() != recorded.pr) {
			fenced = fail(exitcode.ExitRefused, fmt.Sprintf("slot %s changed assignment while done checked branch %q; run done again for the current assignment", req.Slot, recorded.branch))
			return
		}
		if mailErr = unreadMailRefusal(s); mailErr != nil {
			lateUnread, latePending = len(s.Unread()), len(s.Pending())
			return
		}
		now := stamp.Format(env.Now())
		// The poll may have discovered a PR since the snapshot. Only an intentional
		// rebind replaces it with the snapshot's target.
		rebound := snap.Branch() != recorded.branch || snap.PR() != recorded.pr
		if rebound {
			s.SetBranch(snap.Branch())
			s.SetPR(snap.PR())
			s.SetPRMerged(false)
		}
		donePR = s.PR()
		// The worker's own word, read ahead of the pane: a static pane with
		// no sentinel must not turn this slot back into idle.
		// A plain done reports no outcome and so answers none: only a relay,
		// a transfer or an explicit --outcome lifts a standing partial.
		if req.Kind != "" {
			s.SetOutcome(req.Kind, req.Summary, now)
		}
		evidence := OutcomeEvidence(req.Kind, req.Summary, s.PR())
		if k, sum := s.Outcome(); req.Kind == "" && OutcomeOpen(k) {
			evidence = OutcomeEvidence(k, sum, s.PR())
		}
		s.SetEvent(EventDone, evidence, now)
		// The worker acted on what it was sent: its Core delivery is spent (#3320).
		s.ClearCoreDelivery()
		if IsDone(s.State()) && !rebound {
			return
		}
		// The poll never sees the busy-to-done edge that baselines the
		// review cursor elsewhere: the worker reports done after its PR.
		s.BaselineReview(env.Now())
		_ = s.MarkState("done", now)
		s.ClearSeen()
		changed = true
	}); err != nil {
		return noData{err}
	}
	if fenced != nil {
		return noData{fenced}
	}
	if mailErr != nil {
		res.Unread, res.Pending = lateUnread, latePending
		return mailErr
	}
	if changed {
		LedgerDone(env, env.Ctx, dp.Accounts, req.PoolRoot, ledger.Entry{Issue: id, Slot: req.Slot, Account: snap.MeteredAccount(), Harness: snap.Kind(), PR: cmp.Or(donePR, foundPR)})
	}
	res.Changed = changed
	return nil
}

// unreadMailRefusal is the exit-4 refusal of a done while the slot's inbox
// holds unread mail or unresolved requests, including requests already read.
func unreadMailRefusal(s *Slot) error {
	var owed []string
	if n := len(s.Unread()); n > 0 {
		owed = append(owed, fmt.Sprintf("%d unread mail", n))
	}
	if n := len(s.Pending()); n > 0 {
		owed = append(owed, fmt.Sprintf("%d pending request(s)", n))
	}
	if len(owed) == 0 {
		return nil
	}
	e := fail(exitcode.ExitRefused, fmt.Sprintf("slot %s has %s: resolve them before done", s.Name(), strings.Join(owed, " and ")))
	e.Hint = fmt.Sprintf("read it with `rota worker inbox %s` and act on it, %s, then `rota worker done %s` again", s.Name(), s.InboxNext(), s.Name())
	return e
}

// doneDir is the project folder of the slot's worktree when it exists on disk,
// else root: the tree whose HEAD is the slot branch, at the place where
// `proof record` runs a check.
func doneDir(sl *Slot, root string) string {
	if dir := sl.ProjectDir(root); fsio.IsDir(dir) {
		return dir
	}
	return root
}

func doneGitErr(err error) error {
	if errors.Is(err, git.ErrNoGit) {
		return fail(exitcode.ExitUnavailable, "git is not installed")
	}
	return err
}

// settledBranch refuses a worktree with uncommitted changes, and a branch
// whose pushed copy (<remote>/<branch>) is absent or not HEAD: the contract opens
// the PR, and so pushes, before done.
func settledBranch(env Env, dir, remoteName, branch string, res *DoneResult) error {
	repo := git.Repo{Dir: dir, Runner: env.Git}
	dirty, ok, err := repo.Dirty(env.Ctx)
	if err != nil {
		return doneGitErr(err)
	}
	if ok && dirty {
		res.Dirty = true
		e := fail(exitcode.ExitRefused, fmt.Sprintf("worktree %s has uncommitted changes: done is the last action", dir))
		e.Hint = "commit (or discard) them, push, record the proof at the new HEAD, then run `rota worker done` again"
		return e
	}
	remote, err := repo.Run(env.Ctx, "rev-parse", "--verify", "--quiet", "refs/remotes/"+remoteName+"/"+branch)
	if err != nil {
		return doneGitErr(err)
	}
	if remote.ExitCode != 0 {
		res.Unpushed = true
		e := fail(exitcode.ExitRefused, fmt.Sprintf("%s was never pushed to %s: done is the last action, after the PR", branch, remoteName))
		e.Hint = fmt.Sprintf("`git push %s %s` and open the PR, then run `rota worker done` again", remoteName, branch)
		return e
	}
	head, err := repo.Run(env.Ctx, "rev-parse", "HEAD")
	if err != nil {
		return doneGitErr(err)
	}
	if strings.TrimSpace(remote.Stdout) != strings.TrimSpace(head.Stdout) {
		res.Unpushed = true
		e := fail(exitcode.ExitRefused, fmt.Sprintf("%s has commits not pushed to %s/%s: done is the last action", branch, remoteName, branch))
		e.Hint = fmt.Sprintf("`git push %s %s`, then run `rota worker done` again", remoteName, branch)
		return e
	}
	return nil
}

// branchHead is the commit the slot's branch points at.
func branchHead(env Env, root, branch string) (string, error) {
	res, err := git.Repo{Dir: root, Runner: env.Git}.Run(env.Ctx, "rev-parse", "--verify", "--quiet", branch+"^{commit}")
	if err != nil {
		return "", doneGitErr(err)
	}
	head := strings.TrimSpace(res.Stdout)
	if res.ExitCode != 0 || head == "" {
		return "", fail(exitcode.ExitResolution, fmt.Sprintf("branch %s of the slot does not exist", branch))
	}
	return head, nil
}

// proofIgnored is the refusal text naming the authors whose proof notes of item
// id did not count; "" without a ProofIgnored hook.
func proofIgnored(dp DoneDeps, id string) string {
	if dp.ProofIgnored == nil {
		return ""
	}
	return dp.ProofIgnored(id)
}
