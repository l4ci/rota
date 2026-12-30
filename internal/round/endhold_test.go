package round

import (
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/l4ci/rota/internal/blockedby"
	"github.com/l4ci/rota/internal/worker"
)

// bounced counts n bounces on 12, which ben holds.
func (f *moveFx) bounced(t *testing.T, n int) {
	t.Helper()
	for i := range n {
		if _, err := recordBounceVia(f.ws, f.root, "12", "ben", string(rune('a'+i))+"bcdef1"); err != nil {
			t.Fatal(err)
		}
	}
}

// bestOf12 records 12 as a best-of issue of ben and dana.
func (f *moveFx) bestOf12(t *testing.T) {
	t.Helper()
	if err := worker.Update(f.root, func(d *worker.Doc) {
		d.SetBestOf(worker.BestOf{Issue: "12", Attempts: []worker.BestOfAttempt{
			{Slot: "ben", Branch: "ben/12-x", ClaimID: "ben@1"}, {Slot: "dana", Branch: "dana/12-x", ClaimID: "dana@1"}}})
	}); err != nil {
		t.Fatal(err)
	}
}

func (f *moveFx) reconcileApply(t *testing.T) Outcome {
	t.Helper()
	out, err := f.env.Reconcile(bg, f.root, true)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// assertBooks checks what the registry keeps for 12.
func (f *moveFx) assertBooks(t *testing.T, clock, bestOf bool, bounces int) {
	t.Helper()
	reg := worker.LoadRegistryTolerant(f.root)
	if _, ok := reg.ItemStart("12"); ok != clock {
		t.Errorf("clock of 12 runs: %v, want %v", ok, clock)
	}
	if got := reg.BestOf("12") != nil; got != bestOf {
		t.Errorf("best-of record of 12: %v, want %v", got, bestOf)
	}
	if got := reg.Bounces("12"); got != bounces {
		t.Errorf("bounces of 12: %d, want %d", got, bounces)
	}
}

// A person closes a queued PR: the item goes back to the pool, so its next
// worker gets the whole round.itemTimeoutMinutes. Its bounces still count.
func TestClosedQueuedPREndsTheItemClock(t *testing.T) {
	f := newMoveFx(t)
	f.env.Board, f.env.Round.ItemTimeoutMinutes = f.be, 240
	f.bounced(t, 2)
	f.finish(t, "ben", pr7)
	if _, err := f.assign("13", "ben"); err != nil {
		t.Fatal(err)
	}
	f.forge.states = map[int]string{7: "open"}
	f.reconcileApply(t)
	f.assertBooks(t, true, false, 2)

	f.forge.states[7] = "closed"
	f.reconcileApply(t)
	f.assertBooks(t, false, false, 2)

	if _, err := f.be.Release("12", "ben@1"); err != nil {
		t.Fatal(err)
	}
	f.now = f.now.Add(5 * time.Hour)
	if _, err := f.assign("12", "dana"); err != nil {
		t.Fatal(err)
	}
	rep, err := f.env.Status(bg, f.root)
	if err != nil {
		t.Fatal(err)
	}
	if hasKind(kinds(rep.Findings)["dana"], ItemTimeout) {
		t.Errorf("dana has just started 12: %+v", rep.Findings)
	}
}

// A PR merged outside the gate ends its item's books on every path that lets
// go of it, as a gate landing does.
func TestMergedPREndsTheItemBooks(t *testing.T) {
	for name, letGo := range map[string]func(*testing.T, *moveFx){
		"queued record": func(t *testing.T, f *moveFx) {
			if _, err := f.assign("13", "ben"); err != nil {
				t.Fatal(err)
			}
			f.forge.states = map[int]string{7: "merged"}
			f.reconcileApply(t)
		},
		"merged before it was queued": func(t *testing.T, f *moveFx) {
			f.forge.states = map[int]string{7: "merged"}
			if _, err := f.assign("13", "ben"); err != nil {
				t.Fatal(err)
			}
		},
		"slot parked": func(t *testing.T, f *moveFx) {
			f.forge.states = map[int]string{7: "merged"}
			f.reconcileApply(t)
			if got := f.slot("ben").Task(); got != "" {
				t.Fatalf("ben still holds %s", got)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newMoveFx(t)
			f.bounced(t, 3)
			f.bestOf12(t)
			f.finish(t, "ben", pr7)
			letGo(t, f)
			if len(f.queued()) != 0 {
				t.Errorf("merged work stays queued: %v", f.queued())
			}
			f.assertBooks(t, false, false, 0)
		})
	}
}

// The other attempt of a best-of issue still runs on the same books.
func TestStaleQueuedPRKeepsTheBooksOfAnotherHolder(t *testing.T) {
	for _, state := range []string{"merged", "closed"} {
		t.Run(state, func(t *testing.T) {
			f := newMoveFx(t)
			f.bounced(t, 1)
			f.bestOf12(t)
			if err := worker.Update(f.root, func(d *worker.Doc) {
				d.QueuePR(worker.QueuedPR{Issue: "12", PR: "#8", From: "dana", Branch: "dana/12-x"})
			}); err != nil {
				t.Fatal(err)
			}
			f.forge.states = map[int]string{8: state}
			f.reconcileApply(t)
			if len(f.queued()) != 0 {
				t.Errorf("the stale record goes: %v", f.queued())
			}
			f.assertBooks(t, true, true, 1)
		})
	}
}

type noBounceStore struct{ Worker }

func (noBounceStore) BounceStore(string) (worker.BounceStore, error) {
	return nil, errors.New("tracker down")
}

// A bounce count that could not be cleared leaves the hold as it was, so
// reconcile keeps reporting it and the first pass that can clear it repairs it.
func TestMergedPRIsReportedUntilItsBouncesClear(t *testing.T) {
	for _, tc := range []struct {
		name, slot string
		setup      func(*testing.T, *moveFx)
	}{
		{"queued record", "", func(t *testing.T, f *moveFx) {
			f.forge.states = nil
			if _, err := f.assign("13", "ben"); err != nil {
				t.Fatal(err)
			}
		}},
		{"slot parked", "ben", func(*testing.T, *moveFx) {}},
		{"assign refused", "ben", func(t *testing.T, f *moveFx) {
			real := f.env.Worker
			f.env.Worker = noBounceStore{real}
			if _, err := f.assign("13", "ben"); err == nil {
				t.Fatal("assign must not free ben with the count uncleared")
			}
			f.env.Worker = real
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newMoveFx(t)
			f.bounced(t, 1)
			f.finish(t, "ben", pr7)
			f.forge.states = map[int]string{7: "merged"}
			tc.setup(t, f)
			f.forge.states = map[int]string{7: "merged"}
			real := f.env.Worker
			f.env.Worker = noBounceStore{real}
			for pass := 1; pass <= 2; pass++ {
				if out := f.reconcileApply(t); !hasKind(kinds(out.Drift)[tc.slot], PRStale) {
					t.Fatalf("pass %d: the finding must stay: %+v", pass, out.Drift)
				}
			}
			f.assertBooks(t, true, false, 1)
			f.env.Worker = real
			f.reconcileApply(t)
			f.assertBooks(t, false, false, 0)
			if got := f.slot("ben").HeldID(); got == "12" || len(f.queued()) != 0 {
				t.Errorf("12 is still held: ben %q, queued %v", got, f.queued())
			}
		})
	}
}

// rebindStore runs hook in place of the first tracker call of a clear.
type rebindStore struct {
	Worker
	hook func()
}

func (r *rebindStore) BounceStore(root string) (worker.BounceStore, error) {
	if h := r.hook; h != nil {
		r.hook = nil
		h()
	}
	return r.Worker.BounceStore(root)
}

// A caller that assigns the slot while reconcile clears the count on the
// tracker owns the slot and its worktree.
func TestParkMergedLeavesASlotReboundDuringTheClear(t *testing.T) {
	f := newMoveFx(t)
	f.finish(t, "ben", pr7)
	f.forge.states = map[int]string{7: "merged"}
	var won *worker.Slot
	f.env.Worker = &rebindStore{Worker: f.env.Worker, hook: func() {
		if _, err := f.assign("13", "ben"); err != nil {
			t.Fatal(err)
		}
		won = f.slot("ben")
	}}
	err := f.env.parkMerged(bg, f.root, "ben")
	if won == nil {
		t.Fatal("rebind hook not reached")
	}
	if err == nil || blockedBy(t, err) != blockedby.SlotBusy {
		t.Errorf("a rebound slot must refuse with slot-busy: %v", err)
	}
	if got := f.slot("ben"); !reflect.DeepEqual(got.Raw(), won.Raw()) {
		t.Errorf("binding changed: ben holds %q, want 13", got.HeldID())
	}
	if got := gitIn(t, f.wt("ben"), "symbolic-ref", "--short", "HEAD"); got != won.Branch() {
		t.Errorf("worktree on %q, want %q", got, won.Branch())
	}
}
