package round

import (
	"context"
	"fmt"
	"slices"

	"github.com/l4ci/rota/internal/blockedby"
	"github.com/l4ci/rota/internal/stamp"
	"github.com/l4ci/rota/internal/strutil"
	"github.com/l4ci/rota/internal/worker"
)

// releaseClaims gives the slot's claim back: the registry's claimId when
// known, and with sweep every open claim whose id starts `<slot>@` (the
// registry may have lost it). A claim already gone is not an error.
func releaseClaims(be Board, id, slot, claimID string, sweep bool) (bool, error) {
	released := false
	if claimID != "" {
		ok, err := be.Release(id, claimID)
		if err != nil {
			return released, err
		}
		released = ok
	}
	for i := 0; sweep && i < 20; i++ {
		c := openClaimBy(be, id, slot)
		if c == "" {
			break
		}
		ok, err := be.Release(id, c)
		if err != nil || !ok {
			return released, err
		}
		released = true
	}
	return released, nil
}

// ---- release a slot ---------------------------------------------------------

type releaseReason string

const (
	releaseReturn   releaseReason = "return"
	releaseReclaim  releaseReason = "reclaim"
	releaseWindDown releaseReason = "wind-down"
	releaseHuman    releaseReason = "to human"
	releaseBundle   releaseReason = "bundle to human"
	releaseTransfer releaseReason = "to slot"
	releaseNoPR     releaseReason = "no PR"
)

// slotRelease describes a slot giving up its issues. The reason owns the
// release policy; callers supply only the worktree/comment preparation and the
// destination-specific steps (a human label, receiver claim or bundle promotion).
// Wind-down prepares its worktree with ResetTo before entering this operation.
type slotRelease struct {
	cause                releaseReason
	root, slot, id, verb string
	be                   Board
	round                int
	reason, note         string
	claimID              string
	tolerate             func(step string, err error) error
	// members are the bundle's issues beside id, released with it; tolerateOf is
	// the tolerate of one of them (nil: tolerate, the lead's, serves every one).
	members    []string
	tolerateOf func(id string) func(step string, err error) error
	prepare    []step
	claimIDOf  func() string
	leftover   []string
	skipClaim  func() bool
	afterClaim func(id string) []step
	// An adopted PR or work coming back from the human needs its receiving
	// claim's in-progress state restored. Ordinary slot transfers keep state.
	restoreProgress bool
	afterState      []step
	finish          *step
}

// released is what the sequence did, filled in as its steps run.
type released struct {
	Park      Parked
	CommentID string
	Released  bool
}

// giveBackSteps is the release operation as steps for runSteps. Park and the handoff
// comment have no undo: the branch is pushed and the comment is deduplicated, so
// a repeated call finishes the rest. Return, Reclaim and wind-down compensate
// completed claim/state steps on a later failure; transfers and completion stay
// forward-only. A bundle's members (read from the
// slot before the park unbinds them) are released with the lead, each with the
// lead's comment, claim id and undo, in the same step order.
func (e Env) giveBackSteps(ctx context.Context, r slotRelease, out *released) []step {
	parkHandoff, sweep, gone, compensate, reset, clock := false, true, false, false, true, true
	switch r.cause {
	case releaseReturn:
		parkHandoff, sweep, compensate = true, false, true
	case releaseReclaim:
		parkHandoff, gone, compensate = true, true, true
	case releaseWindDown:
		compensate = true
	case releaseHuman, releaseBundle, releaseNoPR:
	case releaseTransfer:
		sweep, reset, clock = false, false, false // the receiver continues this work
	default:
		return []step{{name: "release reason", do: func() error { return fmt.Errorf("unknown release reason %q", r.cause) }}}
	}
	ids := append([]string{r.id}, r.members...)
	tol := func(id string) func(string, error) error {
		if id != r.id && r.tolerateOf != nil {
			return r.tolerateOf(id)
		}
		if r.tolerate != nil {
			return r.tolerate
		}
		return func(_ string, err error) error { return err }
	}
	label := func(name, id string) string {
		if id == r.id {
			return name
		}
		return name + " of " + id
	}
	// The sender's saved Core delivery is dropped with its work when the session
	// is gone or its worker demonstrably consumed it (#3320). The evidence is
	// read here, before the park moves the slot to its park branch.
	spent := gone
	if cur := worker.LoadRegistryTolerant(r.root).Slot(r.slot); parkHandoff && cur != nil && !spent {
		spent = e.Worker.CoreConsumed(ctx, r.root, cur)
	}
	steps := append([]step{}, r.prepare...)
	if parkHandoff {
		steps = append(steps, step{name: "park", do: func() (err error) {
			out.Park, err = e.Park(ctx, r.root, r.slot, r.verb)
			return wrap(err)
		}})
		for _, id := range ids {
			steps = append(steps, step{name: label("handoff comment", id), do: func() error {
				h := handoff{verb: r.verb, from: r.slot, round: r.round, branch: out.Park.Branch, head: out.Park.Head,
					salvaged: out.Park.Salvaged, reason: r.reason, note: r.note}
				cid, _, err := h.post(r.be, id)
				if err = tol(id)("handoff comment", err); err != nil {
					return wrap(err)
				}
				if id == r.id {
					out.CommentID = cid
				}
				return nil
			}})
		}
	}
	for _, id := range ids {
		if id == "" || r.be == nil {
			continue
		}
		got := false
		claimID := r.claimID
		claimStep := "release the claim"
		if id == r.id && (r.cause == releaseHuman || r.cause == releaseTransfer) {
			claimStep = "release the old claim"
		}
		steps = append(steps, step{name: label(claimStep, id), skip: r.skipClaim, do: func() (err error) {
			if r.claimIDOf != nil {
				claimID = r.claimIDOf()
			}
			got, err = releaseClaims(r.be, id, r.slot, claimID, sweep)
			if id == r.id {
				for _, c := range r.leftover {
					if err != nil {
						break
					}
					_, err = r.be.Release(id, c)
				}
			}
			if id == r.id {
				out.Released = got
			}
			return wrap(tol(id)("claim release", err))
		}, undo: func() error {
			// Only the recorded claim can be taken back; a swept claim the registry
			// never knew has no id to restore.
			if !compensate || !got || claimID == "" {
				return nil
			}
			_, _, err := r.be.Claim(id, claimID)
			return err
		}})
		if r.afterClaim != nil {
			steps = append(steps, r.afterClaim(id)...)
		}
		if r.cause == releaseTransfer && r.restoreProgress && id == r.id {
			steps = append(steps, step{name: label("restore the receiver state", id), do: func() error {
				_, err := r.be.SetState(id, "in-progress")
				return wrap(err)
			}})
		}
	}
	for _, id := range ids {
		if !reset || id == "" || r.be == nil {
			continue
		}
		cleared := false
		steps = append(steps, step{name: label("reset the state", id), do: func() (err error) {
			cleared, err = clearState(r.root, r.be, id, r.slot)
			return wrap(tol(id)("state reset", err))
		}, undo: func() error {
			if !compensate || !cleared {
				return nil
			}
			_, err := r.be.SetState(id, "in-progress")
			return err
		}})
	}
	steps = append(steps, r.afterState...)
	// The item goes back to the pool, so startClockStep starts a new clock when
	// a slot next gets it; a transfer between slots skips this part and keeps
	// it (#4997).
	for _, id := range ids {
		if !clock || id == "" {
			continue
		}
		steps = append(steps, step{name: label("stop the item clock", id), do: func() error {
			return wrap(worker.ClearItemStart(r.root, worker.NormID(id)))
		}})
	}
	if r.finish != nil {
		return append(steps, *r.finish)
	}
	return append(steps, step{name: "free the slot", do: func() error {
		return wrap(worker.Update(r.root, func(doc *worker.Doc) {
			parkFreedSlot(doc, doc.Slot(r.slot), freeSlotOpts{keepRelays: true, spent: spent, gone: gone}, stamp.Format(e.Now()))
		}))
	}})
}

// endHold ends one hold on ids, a slot's or a queued PR's. move, when set, takes
// the slot's worktree off its branch; drop then removes the hold from the
// registry, or changes nothing and says why the caller no longer has it. An item
// nothing holds after that loses its clock in the same write; when its PR merged,
// also its best-of record and bounce count, as after a gate landing. An item
// another slot or queued PR still holds keeps all three.
func (e Env) endHold(root string, ids []string, merged bool, move func() error, drop func(*worker.Doc) error) error {
	if merged {
		// First: reconcile sees a merged PR only through its record or a slot still
		// on its branch, so a failed clear must leave both for the next pass.
		reg, err := worker.LoadRegistry(root)
		if err != nil {
			return err
		}
		store, err := e.Worker.BounceStore(root)
		if err != nil {
			return err
		}
		held := map[string]int{}
		for _, id := range registryHeld(reg) {
			held[id]++
		}
		for _, id := range ids {
			if held[id] > 1 {
				continue
			}
			if err := store.Clear(id); err != nil {
				return err
			}
		}
	}
	if move != nil {
		if err := move(); err != nil {
			return err
		}
	}
	var gone error
	err := worker.Update(root, func(doc *worker.Doc) {
		if gone = drop(doc); gone != nil {
			return
		}
		held := registryHeld(doc.Registry)
		for _, id := range ids {
			if slices.Contains(held, id) {
				continue
			}
			doc.DropItemStart(id)
			if merged {
				doc.DropBestOf(id)
			}
		}
	})
	if err != nil {
		return err
	}
	return gone
}

// endSlotHold frees slot s, as its caller read it, by endHold: park moves the
// worktree and record adds what the freed slot leaves behind. A competing caller
// can bind the slot to a new task during the tracker calls or the park. It then
// owns the binding and the worktree, so the slot is read again before each write.
func (e Env) endSlotHold(root string, s *worker.Slot, merged bool, park func() error, record func(*worker.Doc)) error {
	unchanged := func(now *worker.Slot) error {
		held := ""
		if now != nil {
			held = now.HeldID()
			if held == s.HeldID() && now.ClaimID() == s.ClaimID() {
				return nil
			}
		}
		return blocked(blockedby.SlotBusy, "slot %s changed while it was being freed: it holds %s", s.Name(), strutil.FirstNonEmpty(held, "nothing"))
	}
	return e.endHold(root, heldOf(s.HeldID(), s.Bundle()), merged, func() error {
		reg, err := worker.LoadRegistry(root)
		if err != nil {
			return err
		}
		if err := unchanged(reg.Slot(s.Name())); err != nil {
			return err
		}
		return park()
	}, func(doc *worker.Doc) error {
		now := doc.Slot(s.Name())
		if err := unchanged(now); err != nil {
			return err
		}
		record(doc)
		parkFreedSlot(doc, now, freeSlotOpts{}, stamp.Format(e.Now()))
		return nil
	})
}

// startClockStep starts the clock of an item that becomes a slot's task, by
// assign, transfer or bundle promotion. An item whose clock still runs keeps it.
func (e Env) startClockStep(root, id string) step {
	return step{name: "start the item clock", do: func() error {
		return worker.RecordItemStart(root, worker.NormID(id), e.now())
	}}
}

// freeSlotOpts makes each release path's retention policy explicit.
type freeSlotOpts struct {
	keepRelays, spent, gone bool
	// Wind-down clears a stopped session's handle but retains its port block.
	clearHandle bool
}

// parkFreedSlot owns the registry mutation for every freed round slot. Callers
// hold the registry lock, so queueing a PR and freeing its slot remain atomic.
func parkFreedSlot(doc *worker.Doc, s *worker.Slot, o freeSlotOpts, now string) {
	if s == nil {
		return
	}
	if o.keepRelays {
		doc.KeepSlotRelays(s)
	}
	if o.spent {
		s.ClearCoreDelivery()
	}
	s.Park(o.gone || o.clearHandle, now)
	if o.gone {
		s.ReleasePort()
	}
}

// freeSlot is the single-slot transaction; queuePR uses parkFreedSlot inside
// its combined registry update instead. A missing slot remains an error.
func freeSlot(root, name string, o freeSlotOpts, now string) error {
	found := false
	err := worker.Update(root, func(doc *worker.Doc) {
		s := doc.Slot(name)
		found = s != nil
		parkFreedSlot(doc, s, o, now)
	})
	if err == nil && !found {
		return fmt.Errorf("slot %s is not in the registry", name)
	}
	return err
}
