package round

import (
	"context"
	"fmt"
	"strings"

	"github.com/l4ci/rota/internal/backlog"
	"github.com/l4ci/rota/internal/blockedby"
	"github.com/l4ci/rota/internal/tracker"
	"github.com/l4ci/rota/internal/worker"
)

// AcceptInput is the flags of `rota round accept`.
type AcceptInput struct {
	ID string
	// Issues supplies review evidence when the slot recorded none ("none" for no findings).
	Issues []string
	// Gist replaces the close note ("filed #a, #b").
	Gist string
}

// Accepted is what Accept did.
type Accepted struct {
	ID, Slot   string
	Issues     []string
	NoFindings bool
	// Finding is the comment id a research worker reported, "" for a review.
	Finding string
	// Changed is false when the item was already closed by an earlier accept.
	Changed bool
}

// Accept is the orchestrator's close for an item that delivers no PR. It finds
// the slot holding the item: a round-minted architecture review closes on the
// filed issues from the slot or from in.Issues, a decision:research item on the
// finding its worker posted and a gist. Either way the item closes and the slot
// frees through closeNoPR. An item it already closed answers success unchanged,
// so a lost response can be retried.
func (e Env) Accept(ctx context.Context, root string, be Board, in AcceptInput) (Accepted, error) {
	id := worker.NormID(in.ID)
	res := Accepted{ID: id}
	reg, err := worker.LoadRegistry(root)
	if err != nil {
		return res, err
	}
	s := reg.SlotHolding(id)
	if s == nil {
		it, err := be.Get(id)
		if err != nil {
			return res, wrap(err)
		}
		if it.Closed {
			if d, err := e.Deliverable(ctx, root, be, it); err != nil {
				return res, err
			} else if d != DeliverPR {
				return res, nil
			}
		}
		return res, blocked(blockedby.NoSlotHolds, "no slot holds %s", tracker.RefOf(id))
	}
	res.Slot = s.Name()
	it, err := be.Get(id)
	if err != nil {
		return res, wrap(err)
	}
	dec, err := DecisionOf(be.Capabilities(), *it)
	if err != nil {
		return res, err
	}
	if dec != DecisionResearch {
		if it, err = e.reviewItem(ctx, root, be, s.Name(), id, "accept needs an architecture review or a research item"); err != nil {
			return res, err
		}
	}
	// Status/watch can observe a fresh sentinel without persisting it. Before
	// refusing an unsettled hosted slot, let the normal poll record its current
	// state and completion evidence. Solo and adopted slots have no pane.
	if !worker.Settled(s.State()) && reg.Host() != "" && !worker.IsSoloHost(reg.Host()) && !s.IsExternal() {
		if _, err := e.Worker.Poll(ctx, root, worker.PollOpts{Slot: s.Name()}); err != nil {
			return res, err
		}
		fresh, err := worker.LoadRegistry(root)
		if err != nil {
			return res, err
		}
		next := fresh.Slot(s.Name())
		if next == nil || next.HeldID() != id || next.Attempt() != s.Attempt() {
			return res, blocked(blockedby.NoSlotHolds, "slot %s no longer holds the same assignment of %s", s.Name(), tracker.RefOf(id))
		}
		s = next
	}
	if dec == DecisionResearch {
		return e.acceptResearch(ctx, root, be, s, it, in, res)
	}
	if ok, why := e.settled(ctx, s, worker.Settled, false); !ok {
		return res, blocked(blockedby.SlotBusy, "%s", busyMsg(s.Name(), id, why))
	}
	result := s.ReviewResult()
	if len(in.Issues) > 0 {
		result = worker.ParseReviewResult("issues:" + strings.Join(in.Issues, ","))
	}
	if !result.Complete() {
		return res, blocked(blockedby.NoIssues, "slot %s recorded no completed review evidence: pass --issues #a,#b or --issues none for a completed review with no findings", s.Name())
	}
	note := strings.TrimSpace(in.Gist)
	if note == "" {
		note = result.Note()
	}
	if err := e.closeNoPR(ctx, root, be, s, it, "Review done: ", note, nil); err != nil {
		return res, err
	}
	res.Issues, res.Changed = result.Issues(), true
	res.NoFindings = result.NoFindings()
	return res, nil
}

// acceptResearch closes a decision:research item whose worker posted a finding
// since the assignment. The gist is the line the milestone's decision log gets.
func (e Env) acceptResearch(ctx context.Context, root string, be Board, s *worker.Slot, it *backlog.Item, in AcceptInput, res Accepted) (Accepted, error) {
	if ok, why := e.settled(ctx, s, worker.Settled, false); !ok {
		return res, blocked(blockedby.SlotBusy, "%s", busyMsg(s.Name(), it.ID, why))
	}
	// Completion precedes claim release. A closed item with no remaining
	// holder can therefore finish an interrupted close without reviving its
	// claim. Any live claim still requires its own current finding.
	if it.Closed {
		if reader, ok := backlog.ItemTrackerFor(be); ok {
			status, err := reader.Status(it.ID)
			if err != nil {
				return res, wrap(err)
			}
			if status == nil {
				return res, fmt.Errorf("read claims of %s: missing status", tracker.RefOf(it.ID))
			}
			claims := openClaimsOf(status)
			for _, claim := range claims {
				if claim != s.ClaimID() {
					return res, blocked(blockedby.Claimed, "%s is claimed by %s", tracker.RefOf(it.ID), claim)
				}
			}
			if len(claims) == 0 {
				if err := e.closeNoPR(ctx, root, be, s, it, "Finding accepted: ", "", nil); err != nil {
					return res, err
				}
				res.Changed = true
				return res, nil
			}
		}
	}
	found, err := findingForSlot(be, it.ID, s)
	if err != nil {
		return res, fmt.Errorf("read the comments of %s: %w", tracker.RefOf(it.ID), err)
	}
	if !found {
		return res, blocked(blockedby.FindingMissing, "%s has no finding comment since it was assigned to %s: the worker posts one with `rota item comment add --kind finding`; if a finding already exists, verify and reconcile the current assignment claim before retrying", tracker.RefOf(it.ID), s.Name())
	}
	gist := strings.TrimSpace(in.Gist)
	if gist == "" {
		return res, blocked(blockedby.NoGist, "%s is a research item: pass --gist <one line> for the milestone's decision log", tracker.RefOf(it.ID))
	}
	// The decision log follows acceptance preflight but still precedes the
	// close, so a failed close can retry the idempotent log.
	before := func() error {
		_, err := backlog.LogDecision(be, it, backlog.DecisionRef(it.ID), gist)
		return err
	}
	if err := e.closeNoPR(ctx, root, be, s, it, "Finding accepted: ", gist, before); err != nil {
		return res, err
	}
	res.Finding, res.Changed = s.Finding(), true
	return res, nil
}

// findingSinceAssign reads the legacy assignment-feedback boundary.
func findingSinceAssign(be Board, id string) (bool, error) {
	cs, err := be.Comments(id, "")
	if err != nil {
		return false, err
	}
	start := -1
	for i, c := range cs {
		if c.Kind == "feedback" && strings.HasPrefix(c.Text, assignMarker) {
			start = i + 1
		}
	}
	if start < 0 {
		return false, nil
	}
	for _, c := range cs[start:] {
		if c.Kind == "finding" {
			return true, nil
		}
	}
	return false, nil
}

func findingForSlot(be Board, id string, s *worker.Slot) (bool, error) {
	if reader, ok := be.(backlog.ClaimFindingReader); ok {
		return reader.FindingSinceClaim(id, s.ClaimID())
	}
	if start, ok := s.FindingStart(); ok {
		cs, err := be.Comments(id, "")
		if err != nil {
			return false, err
		}
		if start > len(cs) {
			return false, nil
		}
		for _, c := range cs[start:] {
			if c.Kind == "finding" {
				return true, nil
			}
		}
		return false, nil
	}
	return findingSinceAssign(be, id)
}
