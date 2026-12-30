package round

import (
	"context"
	"fmt"
	"github.com/l4ci/rota/internal/blockedby"
	"github.com/l4ci/rota/internal/exitcode"
	"github.com/l4ci/rota/internal/stamp"
	"github.com/l4ci/rota/internal/strutil"

	"github.com/l4ci/rota/internal/backlog"
	"github.com/l4ci/rota/internal/tracker"
	"github.com/l4ci/rota/internal/worker"
)

// The PR queue: a slot whose worker is done and whose PR is open is free for
// the next issue. Its PR waits in the registry's `prs` (review and merge do not
// need the slot), and the issue stays claimed and in progress.

// queuedIssue is the issue a queued record holds, in the backend's spelling.
func queuedIssue(q worker.QueuedPR) string {
	return worker.NormID(q.Issue)
}

// parkable says whether a slot's PR can be queued so the slot takes new work:
// it holds an issue, records a PR (or, for a review item, the issues it filed),
// reports done or idle and its worktree has
// no dirty paths. why names what is missing when it is not.
func (e Env) parkable(ctx context.Context, root string, be Board, s *worker.Slot) (ok bool, why string) {
	switch {
	case s.HeldID() == "":
		return false, "holds nothing"
	case worker.HasQuestion(s):
		return false, "its question is unanswered: " + strutil.Clip(strutil.Sanitize(s.Event().Body, false), 200)
	case s.PR() == "" && !s.ReviewResult().Complete() && s.Finding() != "":
		if e.acceptable(ctx, root, be, s) {
			return false, "its finding awaits `rota round accept`"
		}
		return false, fmt.Sprintf("its finding has no PR and accept takes only research and architecture-review items; hand it over with `rota round transfer %s --to human`", s.HeldID())
	case s.PR() == "" && !s.ReviewResult().Complete():
		return false, fmt.Sprintf("no PR recorded for branch %s; check the forge and run `rota round reconcile --apply`", strutil.FirstNonEmpty(s.Branch(), "(none)"))
	}
	// A merged PR leaves the slot nothing to queue: it frees however its worker
	// ended, and a dirty worktree is not a reason to keep it, because Park
	// salvages the changes onto the branch (the existing park rules).
	if e.prMerged(ctx, s.PR()) {
		accept := worker.Parkable
		// A relay can leave a slot blocked after its PR merged: the merged PR frees it.
		if worker.IsBlocked(s.State()) {
			accept = worker.IsBlocked
		}
		return e.settled(ctx, s, accept, true)
	}
	return e.settled(ctx, s, worker.Parkable, false)
}

// acceptable says whether `round accept` takes the item the slot holds: a
// decision:research item, or an architecture review this round minted. It mirrors Accept's own
// gate, so the hint and the verb agree. An unreadable item, or no board, is no.
func (e Env) acceptable(ctx context.Context, root string, be Board, s *worker.Slot) bool {
	if be == nil {
		return false
	}
	it, err := be.Get(s.HeldID())
	if err != nil {
		return false
	}
	d, err := e.Deliverable(ctx, root, be, it)
	return err == nil && d != DeliverPR
}

// settled is the slot half of parkable: no partial or failed report, a state
// the predicate accepts and a clean worktree (unless allowDirty: the caller
// parks it and Park salvages). why names what is missing when it is not.
func (e Env) settled(ctx context.Context, s *worker.Slot, accept func(state string) bool, allowDirty bool) (ok bool, why string) {
	// A partial or failed report waits for a relay or transfer: queuing its PR
	// would let the gate merge it by number with nobody having answered it.
	if k, _ := s.Outcome(); worker.OutcomeOpen(k) {
		return false, "reported " + k + "; relay or transfer it first"
	}
	if st := s.State(); !accept(st) {
		return false, strutil.FirstNonEmpty(st, "busy")
	}
	dirty, err := e.dirtyPaths(ctx, s.Worktree())
	if err != nil {
		return false, "worktree unreadable"
	}
	if len(dirty) > 0 && !allowDirty {
		return false, dirtyWhy
	}
	return true, ""
}

// prMerged says whether the forge shows the PR merged. Any other answer, or none, is no.
func (e Env) prMerged(ctx context.Context, pr string) bool {
	n, ok := worker.PRRefNumber(pr)
	if !ok || e.Forge == nil {
		return false
	}
	st, err := e.Forge.PRState(ctx, n)
	return err == nil && st == "merged"
}

// adoptBranchPR is the assign-side repair for a worker whose done landed before
// its PR was recorded: a held slot that records no PR and no issues gets the
// open PR headed by its own branch, when the forge shows one. The PR is set on
// the loaded slot so the caller's parkable sees it, and written to the registry
// unless persist is false (a check-only run writes nothing). A forge that
// cannot answer, no PR or a parked branch leaves the slot as it was.
func (e Env) adoptBranchPR(ctx context.Context, root string, s *worker.Slot, persist bool) {
	if e.Forge == nil || s.HeldID() == "" || s.PR() != "" || s.ReviewResult().Complete() || s.Branch() == "" || worker.IsOwnPark(s.Branch(), s.Name()) {
		return
	}
	if !worker.Parkable(s.State()) {
		return
	}
	url := e.branchPR(ctx, root, s.Branch(), strutil.FirstNonEmpty(s.Base(), e.Base))
	if url == "" {
		return
	}
	if persist && editSlot(root, s.Name(), func(w *worker.Slot) error { w.SetPR(url); return nil }) != nil {
		return
	}
	s.SetPR(url)
}

// branchPR is the URL of the PR headed by branch: the open one, else the merged
// one the branch owns (it opened and merged between two looks at the open
// list). "" when the forge has none or cannot answer.
func (e Env) branchPR(ctx context.Context, root, branch, base string) string {
	if e.Forge == nil || branch == "" {
		return ""
	}
	if url, _ := e.openBranchPR(ctx, branch); url != "" {
		return url
	}
	if m, _ := e.mergedBranchPR(ctx, root, branch, base); m != nil {
		return m.URL
	}
	return ""
}

// openBranchPR is the URL of the open PR headed by branch, "" when none.
// A forge failure is returned separately so adoption can warn while proceeding.
func (e Env) openBranchPR(ctx context.Context, branch string) (string, error) {
	prs, err := e.Forge.OpenPRs(ctx)
	if err != nil {
		return "", err
	}
	p, _ := tracker.BranchPR(prs, branch)
	return p.URL, nil
}

// mergedBranchPR is the merged PR headed by branch that the branch owns, nil
// when none. The error is the forge's: callers that act on the answer report it.
func (e Env) mergedBranchPR(ctx context.Context, root, branch, base string) (*tracker.PR, error) {
	merged, err := e.Forge.MergedPRs(ctx, branch)
	if err != nil {
		return nil, err
	}
	for i := range merged {
		if merged[i].URL != "" && e.ownsMergedPR(ctx, root, merged[i].HeadSHA, base, branch) {
			return &merged[i], nil
		}
	}
	return nil, nil
}

// dirtyWhy is settled's reason for a worktree with uncommitted changes.
const dirtyWhy = "uncommitted changes"

// dirtyMsg is the refusal for a slot that cannot park because its worktree is
// dirty: it names that state, not the item the slot holds.
func dirtyMsg(name, why string) string {
	return fmt.Sprintf("slot %s has %s in its worktree: commit or discard them, or wait for its worker to report done", name, why)
}

// busyMsg is the refusal text for a slot that holds an issue and cannot park.
func busyMsg(name, held, why string) string {
	if why == dirtyWhy {
		return dirtyMsg(name, why)
	}
	return fmt.Sprintf("slot %s holds %s (%s; a slot frees when its worker reports done with a PR)", name, held, why)
}

// queuePR frees a parkable slot by queuing its PR: the branch is pushed and the
// worktree moves to park/<agent> (no salvage commit, it has no dirty paths),
// then in one registry write the record is appended and the slot freed like
// freeSlot does. A PR the forge already shows merged leaves no record and ends
// the item's books (endHold), the work is in; any other forge answer, or none,
// keeps it. The issue's claim and in-progress state stay: it is still taken. No
// handoff comment.
func (e Env) queuePR(ctx context.Context, root string, be Board, name string) error {
	reg, err := worker.LoadRegistry(root)
	if err != nil {
		return err
	}
	s := reg.Slot(name)
	if s == nil {
		return &exitcode.Error{Exit: exitcode.ExitResolution, Message: fmt.Sprintf("slot %s is not in the pool", name)}
	}
	if ok, why := e.parkable(ctx, root, be, s); !ok {
		return blocked(blockedby.SlotBusy, "%s", busyMsg(name, s.HeldID(), why))
	}
	if s.PR() == "" {
		return e.closeReview(ctx, root, be, s)
	}
	// A PR another issue's record already holds is not this slot's: the pane's
	// last ROTA-DONE is the previous issue's until the new worker prints its own.
	// Queuing it would pair that PR with this issue and branch.
	if q := reg.QueuedPR(s.PR()); q != nil && queuedIssue(*q) != s.HeldID() {
		return blocked(blockedby.SlotBusy, "%s", busyMsg(name, s.HeldID(), fmt.Sprintf("its recorded PR %s is already queued for %s", s.PR(), q.Issue)))
	}
	// The forge calls above can outlast a competing caller that bound the slot
	// to a new task. Park would switch that caller's worktree, so re-read and
	// park only a slot that still holds the same issue under the same claim.
	if cur, err := worker.LoadRegistry(root); err != nil {
		return err
	} else if now := cur.Slot(name); now == nil || now.HeldID() != s.HeldID() || now.ClaimID() != s.ClaimID() {
		held := ""
		if now != nil {
			held = now.HeldID()
		}
		return blocked(blockedby.SlotBusy, "slot %s changed while queuing its PR: it holds %s", name, strutil.FirstNonEmpty(held, "nothing"))
	}
	p, err := e.Park(ctx, root, name, "assign")
	if err != nil {
		return err
	}
	pr := s.PR()
	merged := e.prMerged(ctx, pr)
	rec := worker.QueuedPR{
		Issue: s.HeldID(), Branch: strutil.FirstNonEmpty(p.Branch, s.Branch()), PR: pr,
		Base: strutil.FirstNonEmpty(s.Base(), e.Base), From: name, ClaimID: s.ClaimID(), Attempt: s.Attempt(),
		Round: e.currentRound(ctx, root), Relays: s.Relays(), Bundle: s.Bundle(), DecisionContext: s.BriefDecisionContext(), SettledAnswers: s.BriefSettledAnswers(),
		// Input the worker already had is not a follow-up (#2580).
		ReviewSeen: strutil.FirstNonEmpty(s.ReviewSeen(), worker.ReviewBaseline(e.Now())),
	}
	if err := e.endHold(root, heldOf(s.HeldID(), s.Bundle()), merged, func(doc *worker.Doc) error {
		current, held := doc.Slot(name), ""
		if current != nil {
			held = current.HeldID()
		}
		// Park ran outside the registry lock. A caller that has since taken
		// the slot owns its binding: neither queue nor free this stale snapshot.
		if current == nil || held != s.HeldID() || current.ClaimID() != s.ClaimID() {
			return blocked(blockedby.SlotBusy, "slot %s changed while queuing its PR: it holds %s", name, strutil.FirstNonEmpty(held, "nothing"))
		}
		if !merged {
			doc.QueuePR(rec) // still a hold on the item, so its clock runs on
		}
		parkFreedSlot(doc, current, freeSlotOpts{}, stamp.Format(e.Now()))
		return nil
	}); err != nil {
		return err
	}
	if merged {
		e.noteMergedPark(ctx, root, name, s.HeldID(), pr, s.Kind())
	}
	return nil
}

// reviewItem returns the item a slot holds when it is an architecture-review
// item a round minted, and a "needs a PR" refusal otherwise. Only such an
// item closes without a PR, so a worker cannot close an arbitrary issue by
// naming issues in its done line. A review-titled item no registry knows is
// refused for its own reason (blockedby.ReviewNotMinted), so a support machine
// sees why main's review was not recognised.
func (e Env) reviewItem(ctx context.Context, root string, be Board, name, id, did string) (*backlog.Item, error) {
	it, err := be.Get(id)
	if err != nil {
		return it, wrap(err)
	}
	if !IsReviewTitle(it.Title) {
		return it, blocked(blockedby.SlotBusy, "%s", busyMsg(name, id, did+", but it is not an architecture review item; it needs a PR"))
	}
	minted, err := e.mintedReview(ctx, root, be, it)
	if err != nil {
		return it, err
	}
	if !minted {
		why := "it has no rota review-minted comment from a user with write access"
		if _, ok := any(e.Forge).(tracker.PushTrust); !ok {
			why = "write access cannot be checked here (no forge permission check), so no review-minted comment can be trusted"
		}
		return it, blocked(blockedby.ReviewNotMinted, "%s", busyMsg(name, id, did+", but it was not minted by main: "+why))
	}
	return it, nil
}

// closeReview frees a slot whose architecture-review item reported done with
// the issues it filed (`ROTA-DONE <slot> issues:#a,#b`): the item is closed
// with a note listing them and the slot is freed. Any other held item is refused.
func (e Env) closeReview(ctx context.Context, root string, be Board, s *worker.Slot) error {
	it, err := e.reviewItem(ctx, root, be, s.Name(), s.HeldID(), "reported issues")
	if err != nil {
		return err
	}
	return e.closeNoPR(ctx, root, be, s, it, "Review done: ", s.ReviewResult().Note(), nil)
}

// closeNoPR completes an item that delivers no PR: the slot parks, the note is
// commented on the item and closes it without proof, the claim and in-progress
// state go and the slot is freed. Assign, transfer and accept all close here;
// did opens the comment ("Review done: ", "Finding accepted: "). Acceptance is
// checked first using that artifact as a recorded override reason. before logs
// a research decision only after that check succeeds.
func (e Env) closeNoPR(ctx context.Context, root string, be Board, s *worker.Slot, it *backlog.Item, did, note string, before func() error) error {
	in := backlog.CompleteInput{Date: stamp.Date(e.Now()), Reason: "done", Note: note, NoProof: true, UnmetReason: did + note}
	if checker, ok := be.(backlog.AcceptanceChecker); ok && !it.Closed {
		if err := checker.CheckAcceptance(it.ID, in); err != nil {
			return wrap(err)
		}
	}
	if before != nil && !it.Closed {
		if err := before(); err != nil {
			return wrap(err)
		}
	}
	name := s.Name()
	return runSteps(e.giveBackSteps(ctx, slotRelease{
		cause: releaseNoPR, root: root, slot: name, id: it.ID, be: be, claimID: s.ClaimID(),
		prepare: []step{
			{name: "park", do: func() error { _, err := e.Park(ctx, root, name, "assign"); return err }},
			// File completion drops the close note, so also post it as a comment.
			{name: "close note", skip: func() bool { return it.Closed }, do: func() error { _, err := be.AddComment(it.ID, "feedback", did+note+"."); return wrap(err) }},
			{name: "complete", skip: func() bool { return it.Closed }, do: func() error { _, err := be.Complete(it.ID, in); return wrap(err) }},
		},
		finish: &step{name: "free the slot", do: func() error { return freeSlot(root, name, freeSlotOpts{}, stamp.Format(e.Now())) }},
	}, &released{}))
}
