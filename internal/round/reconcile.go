package round

import (
	"context"
	"errors"
	"fmt"
	"github.com/l4ci/rota/internal/stamp"
	"slices"
	"strings"

	"github.com/l4ci/rota/internal/backlog"
	"github.com/l4ci/rota/internal/ledger"
	"github.com/l4ci/rota/internal/limits"
	"github.com/l4ci/rota/internal/strutil"
	"github.com/l4ci/rota/internal/tracker"
	"github.com/l4ci/rota/internal/worker"
)

// Outcome is what Reconcile reports: the drift still present, the drift it
// repaired, and the assembled state it worked from.
type Outcome struct {
	Report   *Report
	Drift    []Finding
	Proposed []Finding // eligible repairs; execution may still fail its live checks
	Repaired []Finding
}

// Clean: nothing drifted, so nothing needed repair.
func (o Outcome) Clean() bool { return len(o.Drift) == 0 && len(o.Repaired) == 0 }

// Reconcile assembles the round and, with apply, makes the safe repairs: it
// clears the handle of a dead tab, follows a pane moved to another tab, registers an unregistered worktree,
// records an unrecorded or superseding open PR, adds a missing in-progress label, removes claim labels from a closed issue,
// syncs visible claim labels from comment claims and clears a
// claimId whose claim is gone from the tracker (never the tracker's side) and
// drops a queued PR record whose PR is merged or closed (with its item's clock), parks a slot whose PR is merged and releases an adopted slot whose PR is merged (worktree and branch kept). Every other
// kind is only reported (a tab may be a live worker; opening a PR is the
// worker's act; resetting a slot and removing a label are the orchestrator's).
// A repair that fails becomes a warning and leaves its finding in Drift.
func (e Env) Reconcile(ctx context.Context, root string, apply bool) (Outcome, error) {
	return e.reconcile(ctx, root, apply, apply)
}

// InspectReconcile discovers the repairs an applying pass would attempt, but
// leaves every finding in Drift and never calls a repair adapter.
func (e Env) InspectReconcile(ctx context.Context, root string) (Outcome, error) {
	return e.ReadOnly().reconcile(ctx, root, false, true)
}

// ReadOnly returns e with its shared probes in observation mode: git status
// takes no optional locks and remote activity that needs a fetch is unknown.
func (e Env) ReadOnly() Env {
	e.inspectReads = true
	return e
}

// Inspecting is ReadOnly when observe is set and e unchanged otherwise, so a
// caller states the mode once instead of branching on it.
func (e Env) Inspecting(observe bool) Env {
	if observe {
		return e.ReadOnly()
	}
	return e
}

func (e Env) reconcile(ctx context.Context, root string, apply, propose bool) (Outcome, error) {
	rep, err := e.Status(ctx, root)
	if err != nil {
		return Outcome{}, err
	}
	// A corrupt registry is not an empty pool: refuse rather than report every
	// adoptable branch as unregistered (#712).
	reg, err := worker.LoadRegistry(root)
	if err != nil {
		return Outcome{}, err
	}
	e.findUnregisteredBranches(ctx, root, rep, reg) // a branch scan: reconcile and the tick, not every status
	e.findSupportBounced(ctx, rep, reg)
	e.findBaseDrift(ctx, root, rep, reg)
	if e.SweepClosedClaims {
		e.findClosedClaimLabels(ctx, rep)
	}
	out := Outcome{Report: rep}
	for _, f := range rep.Findings {
		if !propose || f.Repair == "" {
			out.Drift = append(out.Drift, f)
			continue
		}
		if src := unreadSource(rep, f.Kind); src != "" {
			// A finding computed without its source is a guess, and repairing
			// on a guess releases or parks a slot that may be fine (#579).
			rep.Warnings = append(rep.Warnings, fmt.Sprintf("repair %s %s skipped: %s was unreadable this run", f.Kind, strutil.FirstNonEmpty(f.Slot, f.branch), src))
			out.Drift = append(out.Drift, f)
			continue
		}
		out.Proposed = append(out.Proposed, f)
		if !apply {
			out.Drift = append(out.Drift, f)
			continue
		}
		if err := e.repair(ctx, root, rep, f); err != nil {
			rep.Warnings = append(rep.Warnings, fmt.Sprintf("repair %s %s: %v", f.Kind, strutil.FirstNonEmpty(f.Slot, f.branch), err))
			out.Drift = append(out.Drift, f)
			continue
		}
		out.Repaired = append(out.Repaired, f)
	}
	return out, nil
}

// searchCap is the most rows GitHub search returns. gh filters by label through
// it, so a filtered list this long may be cut short with nothing to say so.
const searchCap = 1000

// closedStrays lists the closed issues carrying a claim label or one of
// ClosedLabels. It asks by label, so its cost follows the labels and their
// holders, not the number of closed issues. Where a label filter cannot be
// trusted it reads every closed issue instead, and the caller matches names.
// An error can come with the issues of the labels that did list.
func (e Env) closedStrays(ctx context.Context) ([]tracker.Issue, error) {
	everything := func() ([]tracker.Issue, error) {
		return e.Forge.List(ctx, tracker.ListFilter{State: "closed"})
	}
	if t, ok := e.Forge.(tracker.OneClosedList); ok && t.PrefersOneClosedList() {
		return everything()
	}
	all, err := e.Forge.ListLabels(ctx)
	if err != nil {
		return nil, err
	}
	matcher := tracker.LabelsFor(e.Forge)
	var stray []string
	for _, l := range all {
		if backlog.IsClaimLabel(l.Name, matcher) || tracker.HasLabel(e.Forge, e.ClosedLabels, l.Name) {
			// The CLIs read --label as a CSV list and search takes a comma as
			// "or", so such a name cannot be asked for.
			if strings.ContainsAny(l.Name, `,"`) {
				return everything()
			}
			stray = append(stray, l.Name)
		}
	}
	lists := make([][]tracker.Issue, len(stray))
	errs := make([]error, len(stray))
	tracker.Concurrently(len(stray), func(i int) {
		lists[i], errs[i] = e.Forge.List(ctx, tracker.ListFilter{State: "closed", Labels: []string{stray[i]}})
		if errs[i] != nil {
			errs[i] = fmt.Errorf("label %q: %w", stray[i], errs[i])
		}
	})
	if slices.ContainsFunc(lists, func(l []tracker.Issue) bool { return len(l) >= searchCap }) {
		return everything()
	}
	// An issue with two such labels is here twice; the caller keeps one.
	return slices.Concat(lists...), errors.Join(errs...)
}

// findClosedClaimLabels sweeps for closed issues whose only claim marker is a
// claimed: label. Keep this broad read out of Status and its polling callers:
// only `round reconcile` opts in (SweepClosedClaims). A failed list is a warning,
// not an unavailable forge, so the other forge repairs in the pass still run.
func (e Env) findClosedClaimLabels(ctx context.Context, rep *Report) {
	if e.Forge == nil || slices.Contains(rep.Unavailable, SourceForge) {
		return
	}
	closed, err := e.closedStrays(ctx)
	if err != nil {
		how := "skipped"
		if len(closed) > 0 {
			how = "incomplete"
		}
		rep.Warnings = append(rep.Warnings, fmt.Sprintf("closed claim-label sweep %s: %v", how, err))
	}
	seen := map[string]bool{}
	for _, finding := range rep.Findings {
		if finding.Kind == LabelStale {
			seen[finding.Issue] = true
		}
	}
	var keys []tracker.IssueKey
	for _, is := range closed {
		if is.State != "closed" || seen[is.Key.String()] {
			continue
		}
		if backlog.HasClaimLabel(is.Labels, tracker.LabelsFor(e.Forge)) || slices.ContainsFunc(is.Labels, func(l string) bool { return tracker.HasLabel(e.Forge, e.ClosedLabels, l) }) {
			keys = append(keys, is.Key)
			seen[is.Key.String()] = true
		}
	}
	tracker.SortKeys(keys)
	for _, key := range keys {
		rep.add(Finding{Kind: LabelStale, Issue: key.String(), Detail: fmt.Sprintf("%s is closed and still has workflow or claimed: labels", key.Ref()), Repair: "remove workflow and claim labels"})
	}
}

// unreadSource names the source a repair of kind depends on when the report
// could not read it: the host for a tab-derived finding, the forge for the
// PR, merge and label ones. "" when the source answered or the kind needs none.
func unreadSource(rep *Report, kind string) string {
	need := ""
	switch kind {
	case DeadTab, TabMoved:
		need = SourceHost
	case PRUnrecorded, PRSuperseded, MergedExternal, PRStale, BaseDrift, LabelMissing, LabelStale, ClaimLabelDrift:
		need = SourceForge
	}
	for _, u := range rep.Unavailable {
		if u == need {
			return need
		}
	}
	return ""
}

func (e Env) repair(ctx context.Context, root string, rep *Report, f Finding) error {
	v := rep.views[f.Slot]
	switch f.Kind {
	case DeadTab:
		return editSlot(root, f.Slot, func(s *worker.Slot) error {
			s.SetHandle("")
			return s.MarkState("dead", "")
		})
	case TabMoved:
		if e.FollowTab == nil {
			return fmt.Errorf("host cannot rename an agent")
		}
		// Rename first: the handle names the agent, so recording it ahead of a
		// failed rename would leave a handle nothing answers to.
		if err := e.FollowTab(ctx, f.Slot, f.from, f.to); err != nil {
			return err
		}
		return limits.FollowSession(root, f.Slot, f.to, f.pane)
	case PRUnrecorded, PRSuperseded:
		pr := v.recordablePR()
		if pr == nil {
			return fmt.Errorf("no PR to record")
		}
		return editSlot(root, f.Slot, func(s *worker.Slot) error { s.SetPR(pr.URL); return nil })
	case UnregisteredWorktree:
		var row Row
		for _, r := range rep.Rows {
			if r.Name == f.Slot {
				row = r
			}
		}
		return registerSlot(root, row, v)
	case UnregisteredBranch:
		return e.adoptBranch(ctx, root, f)
	case BaseDrift:
		return e.retarget(ctx, root, f)
	case MergedExternal:
		return e.Worker.ReleaseExternal(root, f.Slot, false)
	case PRStale:
		if f.Slot != "" {
			return e.parkMerged(ctx, root, f.Slot)
		}
		return e.dropStale(root, f)
	case ItemTimeout:
		if e.Board == nil {
			return fmt.Errorf("no backlog to park %s on", f.Issue)
		}
		note := fmt.Sprintf("%s has run past round.itemTimeoutMinutes (%d min): %s. Parked for a human; the PR, if any, stays open.", f.Issue, e.Round.ItemTimeoutMinutes, f.Detail)
		_, err := e.Transfer(ctx, root, e.Board, TransferOpts{Issue: f.Issue, To: HumanTarget, Note: note})
		return err
	case ClaimMismatch:
		if f.Repair == repairReleaseClaim {
			return e.releaseLeftoverClaim(f)
		}
		return e.rearmClaim(root, f)
	case ClaimLabelDrift:
		syncer, ok := e.Board.(backlog.ClaimLabelSyncer)
		if !ok {
			return fmt.Errorf("backlog cannot sync claim labels")
		}
		_, err := syncer.SyncClaimLabels(f.Issue)
		return err
	case LabelMissing:
		n, ok := tracker.ParseKey(f.Issue)
		if !ok {
			return fmt.Errorf("%s is not an issue key", f.Issue)
		}
		return e.Forge.AddLabels(ctx, n, []string{e.Label}, false)
	case LabelStale:
		n, ok := tracker.ParseKey(f.Issue)
		if !ok {
			return fmt.Errorf("%s is not an issue key", f.Issue)
		}
		_, err := backlog.CleanupClosedIssueLabels(ctx, e.Forge, n, e.ClosedLabels)
		return err
	}
	return fmt.Errorf("%s has no safe repair", f.Kind)
}

// dropStale drops the queued record a pr-stale finding is about, and no other
// record of its issue.
func (e Env) dropStale(root string, f Finding) error {
	stale := func(q worker.QueuedPR) bool {
		return queuedIssue(q) == worker.NormID(f.Issue) && (f.pr == "" || q.PR == f.pr)
	}
	reg, err := worker.LoadRegistry(root)
	if err != nil {
		return err
	}
	var ids []string
	for _, q := range reg.PRs() {
		if stale(q) {
			ids = append(ids, heldOf(queuedIssue(q), q.Bundle)...)
		}
	}
	return e.endHold(root, ids, f.merged, func(doc *worker.Doc) error {
		doc.DropQueued(stale)
		return nil
	})
}

// parkMerged frees a slot that still holds a branch whose PR is merged, as
// `assign` would: the worktree moves to park/<agent> at the base and the
// registry drops the issue, claim and PR. Nothing is pushed (the work is in the
// base) and nothing is salvaged: a worker still running, or a dirty worktree,
// is left alone. Pending relays and live questions are never parked. A dead
// or otherwise reclaimable slot can be parked when no relay work remains.
func (e Env) parkMerged(ctx context.Context, root, name string) error {
	reg, err := worker.LoadRegistry(root)
	if err != nil {
		return err
	}
	s := reg.Slot(name)
	if s == nil {
		return fmt.Errorf("slot %s is not in the registry", name)
	}
	if pendingRelayWork(s) {
		return fmt.Errorf("slot %s has a pending relay or worker question", name)
	}
	if st := s.State(); !worker.Reclaimable(st) {
		return fmt.Errorf("slot %s is %s, not done, idle, dead or blocked", name, strutil.FirstNonEmpty(st, "busy"))
	}
	dirty, err := e.dirtyPaths(ctx, s.Worktree())
	if err != nil {
		return err
	}
	if len(dirty) > 0 {
		return fmt.Errorf("slot %s has uncommitted changes", name)
	}
	base := strutil.FirstNonEmpty(s.ParkBase(), e.Base)
	issue, pr, kind := s.HeldID(), s.PR(), s.Kind()
	if err := runSteps(e.giveBackSteps(ctx, slotRelease{
		cause: releaseMerged, root: root, slot: name, id: s.HeldID(), members: s.Bundle(),
		prepare: []step{{name: "park merged worktree", do: func() error {
			if _, errOut, code := e.gitOut(ctx, s.Worktree(), "switch", "-q", "-C", worker.ParkBranch(name), base); code != 0 {
				return fmt.Errorf("could not switch %s to park/%s: %s", name, name, errOut)
			}
			return nil
		}}},
		finish: &step{name: "free the slot", do: func() error {
			return e.endHold(root, heldOf(s.HeldID(), s.Bundle()), true, func(doc *worker.Doc) error {
				cur := doc.Slot(name)
				if cur == nil {
					return fmt.Errorf("slot %s is not in the registry", name)
				}
				parkFreedSlot(doc, cur, freeSlotOpts{}, stamp.Format(e.Now()))
				return nil
			})
		}},
	}, &released{})); err != nil {
		return err
	}
	e.noteMergedPark(ctx, root, name, issue, pr, kind)
	return nil
}

// noteMergedPark writes the park row for a slot freed because its PR merged,
// with merged=true as wind-down does, so the round summary counts a merge
// whichever verb freed the slot. Reconcile, queue and wind-down share it.
func (e Env) noteMergedPark(ctx context.Context, root, slot, issue, pr, kind string) {
	merged := true
	pe := ledger.Entry{Kind: ledger.KindPark, Round: e.currentRound(ctx, root), Issue: issue, Slot: slot, PR: pr,
		Harness: kind, Detail: ledger.ParkDetail(&merged)}
	e.noteParkRow(ctx, root, pe, nil)
}

// noteParkRow adds the session keys to a park row and appends it. A common dir
// that cannot be read leaves the session keys marked unavailable.
func (e Env) noteParkRow(ctx context.Context, root string, pe ledger.Entry, warn func(string)) {
	if cd, err := e.commonDir(ctx, root); err != nil {
		ledger.SetUnavailable(pe.Detail)
	} else {
		worker.LedgerSessionAt(cd, e.Config(root), root, pe, pe.Detail, warn)
	}
	e.Worker.Ledger().Note(root, pe)
}

// editSlot edits one slot under the registry lock. A slot that is not there is
// an error, and so is whatever the edit returns.
func editSlot(root, name string, edit func(*worker.Slot) error) error {
	var editErr error
	found, err := worker.UpdateSlot(root, name, func(s *worker.Slot) { editErr = edit(s) })
	if err == nil && !found {
		err = fmt.Errorf("slot %s is not in the registry", name)
	}
	if err == nil {
		err = editErr
	}
	return err
}

// registerSlot adds the worktree's slot, parked or holding its issue. It
// leaves the registry's session and round alone.
func registerSlot(root string, row Row, v *view) error {
	return worker.Update(root, func(doc *worker.Doc) {
		if doc.Slot(row.Name) != nil {
			return
		}
		s := worker.NewSlot(row.Name, row.Branch, v.worktree, v.base, row.Tab)
		if row.Issue != "" {
			s.SetTask(row.Issue)
		}
		if v.openPR != nil {
			s.SetPR(v.openPR.URL)
		}
		doc.AppendSlot(s)
	})
}

// releaseLeftoverClaim releases the open claim a parked slot left on an issue
// no slot holds (a landed slice of a partial-slice issue), which also drops the
// issue's in-progress label once no claim remains. A claim that is gone or
// belongs to another holder by now is left alone.
func (e Env) releaseLeftoverClaim(f Finding) error {
	if e.Board == nil {
		return fmt.Errorf("no backlog to release %s on", f.Issue)
	}
	claim := openClaimBy(e.Board, f.Issue, f.Slot)
	if claim == "" {
		return nil
	}
	_, err := e.Board.Release(f.Issue, claim)
	return err
}

// rearmClaim repairs a slot whose claim is gone from the tracker (a release
// that raced an assign): the slot still holds the issue, so its
// claim is posted again under the slot's own claimId and the attempt stays. A
// claim another holder took meanwhile is theirs: the slot's claimId is
// cleared instead. A release a person made on purpose is never repaired: the
// finding carries no repair, so it only reaches here for an unmarked release.
func (e Env) rearmClaim(root string, f Finding) error {
	clear := func() error {
		return editSlot(root, f.Slot, func(s *worker.Slot) error { s.SetClaimID(""); return nil })
	}
	s := worker.LoadRegistryTolerant(root).Slot(f.Slot)
	if e.Board == nil || s == nil || s.ClaimID() == "" || worker.NormID(s.HeldID()) != worker.NormID(f.Issue) {
		return clear()
	}
	won, _, err := e.Board.Claim(f.Issue, s.ClaimID())
	if err != nil {
		return err
	}
	if !won {
		return clear()
	}
	return nil
}
