package round

import (
	"context"
	"testing"

	"github.com/l4ci/rota/internal/blockedby"
	"github.com/l4ci/rota/internal/git"
	"github.com/l4ci/rota/internal/jsonx"
	"github.com/l4ci/rota/internal/worker"
)

// rebindForge runs hook once, on the first PRState call: the forge round trip
// queuePR makes before it parks.
type rebindForge struct {
	Forge
	hook func()
}

func (r *rebindForge) PRState(ctx context.Context, n int) (string, error) {
	if r.hook != nil {
		h := r.hook
		r.hook = nil
		h()
	}
	return r.Forge.PRState(ctx, n)
}

func slotDoneWithPR(t *testing.T, f *moveFx) {
	t.Helper()
	if err := rawSlot(f.root, "ben", func(s *jsonx.Object) {
		s.Set("pr", "https://github.com/o/r/pull/77")
		s.Set("state", "done")
	}); err != nil {
		t.Fatal(err)
	}
}

// A caller that binds the slot to another task while queuePR waits on the
// forge owns the worktree: the stale caller must not park it (#5447).
func TestQueuePRLeavesTheWorktreeOfARebindSlot(t *testing.T) {
	f := newMoveFx(t)
	slotDoneWithPR(t, f)
	const other = "ben/13-other"
	f.env.Forge = &rebindForge{Forge: f.env.Forge, hook: func() {
		gitIn(t, f.wt("ben"), "switch", "-q", "-c", other)
		if err := rawSlot(f.root, "ben", func(s *jsonx.Object) {
			s.Set("task", "13")
			s.Set("claimId", "ben@2")
			s.Set("branch", other)
			s.Set("state", "busy")
			s.Set("pr", "")
		}); err != nil {
			t.Error(err)
		}
	}}
	err := f.env.queuePR(bg, f.root, f.be, "ben")
	if err == nil {
		t.Fatal("a rebound slot must refuse, not queue")
	}
	if by := blockedBy(t, err); by != blockedby.SlotBusy {
		t.Fatalf("want slot-busy, got %v", err)
	}
	if got := gitIn(t, f.wt("ben"), "symbolic-ref", "--short", "HEAD"); got != other {
		t.Fatalf("worktree on %q, want it left on %q", got, other)
	}
	reg := worker.LoadRegistryTolerant(f.root)
	if s := reg.Slot("ben"); s.HeldID() != "13" || s.ClaimID() != "ben@2" {
		t.Fatalf("registry binding changed: %s %s", s.HeldID(), s.ClaimID())
	}
	if q := reg.QueuedPR("https://github.com/o/r/pull/77"); q != nil {
		t.Fatalf("stale caller queued a record: %+v", q)
	}
}

// The single-caller path parks and queues as before.
func TestQueuePRSingleCallerParksAndQueues(t *testing.T) {
	f := newMoveFx(t)
	slotDoneWithPR(t, f)
	if err := f.env.queuePR(bg, f.root, f.be, "ben"); err != nil {
		t.Fatal(err)
	}
	if got := gitIn(t, f.wt("ben"), "symbolic-ref", "--short", "HEAD"); got != "park/ben" {
		t.Fatalf("worktree on %q, want park/ben", got)
	}
	reg := worker.LoadRegistryTolerant(f.root)
	if reg.Slot("ben").HeldID() != "" {
		t.Fatal("slot not freed")
	}
	if reg.QueuedPR("https://github.com/o/r/pull/77") == nil {
		t.Fatal("PR not queued")
	}
}

// A caller that takes the worktree while Park's push is in flight owns it: Park
// must not switch it to park/<agent> and must not report the slot parked (#5447).
func TestParkLeavesAWorktreeMovedDuringItsPush(t *testing.T) {
	f := newMoveFx(t)
	const other = "ben/13-other"
	inner := f.env.Git
	f.env.Git = func(ctx context.Context, dir string, args ...string) (git.Result, error) {
		res, err := inner(ctx, dir, args...)
		if len(args) > 0 && args[0] == "push" {
			gitIn(t, f.wt("ben"), "switch", "-q", "-c", other)
		}
		return res, err
	}
	p, err := f.env.Park(bg, f.root, "ben", "assign")
	if err == nil {
		t.Fatalf("a worktree moved mid-park must refuse, got %+v", p)
	}
	if p.Moved {
		t.Fatal("Park reports the worktree moved")
	}
	if got := gitIn(t, f.wt("ben"), "symbolic-ref", "--short", "HEAD"); got != other {
		t.Fatalf("worktree on %q, want it left on %q", got, other)
	}
}
