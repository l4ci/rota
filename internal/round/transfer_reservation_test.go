package round

import (
	"context"
	"reflect"
	"strings"
	"testing"

	"github.com/l4ci/rota/internal/blockedby"
)

type transferInterleaveBoard struct {
	Board
	duringHandoff func()
}

type queueInterleaveForge struct {
	Forge
	afterState func(int)
}

func (f *queueInterleaveForge) PRState(ctx context.Context, n int) (string, error) {
	state, err := f.Forge.PRState(ctx, n)
	f.afterState(n)
	return state, err
}

func TestQueueReservationPreservesConcurrentWinner(t *testing.T) {
	for _, operation := range []string{"assignment", "transfer"} {
		t.Run(operation, func(t *testing.T) {
			f := newMoveFx(t)
			if _, err := f.assign("13", "dana"); err != nil {
				t.Fatal(err)
			}
			f.finish(t, "dana", "#8")
			f.be.add("15", "Fourth issue", "M01", false, "## Acceptance\n- [ ] works\n\n## Files\n- internal/fourth.go")
			fired := false
			var assertWinner func()
			f.env.Forge = &queueInterleaveForge{Forge: f.env.Forge, afterState: func(n int) {
				if n != 8 || fired || gitIn(t, f.wt("dana"), "symbolic-ref", "--short", "HEAD") != "park/dana" {
					return
				}
				// The outer queue has parked, but has not freed its snapshot.
				// This writer queues the completed PR and takes the receiver.
				fired = true
				if _, err := f.env.Assign(bg, f.root, f.be, AssignOpts{ID: "14", Agent: "dana", AcceptOverlap: true}); err != nil {
					t.Fatal(err)
				}
				want := f.slot("dana")
				spawns, kills := len(f.host.spawned), len(f.killed)
				assertWinner = func() {
					if got := f.slot("dana"); !reflect.DeepEqual(got.Raw(), want.Raw()) {
						t.Errorf("stale queue changed winner: got %+v want %+v", got.Raw(), want.Raw())
					}
					if len(f.host.spawned) != spawns || len(f.killed) != kills {
						t.Error("stale queue changed live sessions")
					}
					if got := gitIn(t, f.wt("dana"), "symbolic-ref", "--short", "HEAD"); got != want.Branch() {
						t.Errorf("winner checkout changed: %s", got)
					}
				}
			}}
			var err error
			if operation == "assignment" {
				_, err = f.assign("15", "dana")
			} else {
				_, err = f.transfer("12", "dana", nil)
			}
			if assertWinner == nil {
				t.Fatal("interleave hook not reached")
			}
			if err == nil || blockedBy(t, err) != blockedby.SlotBusy {
				t.Errorf("stale queue must lose with slot-busy: %v", err)
			}
			assertWinner()
			q := f.queued()
			if len(q) != 1 || q[0].Issue != "13" || q[0].PR != "#8" {
				t.Errorf("winner's queued PR changed: %v", q)
			}
			if f.be.claims["12"] != "ben@1" || f.be.claims["13"] != "dana@1" || f.be.claims["14"] != "dana@1" || f.be.claims["15"] != "" {
				t.Errorf("stale queue changed or stranded claims: %v", f.be.claims)
			}
		})
	}
}

func (b *transferInterleaveBoard) AddComment(ref, kind, text string) (string, error) {
	if ref == "12" && strings.Contains(text, "rota:handoff") && b.duringHandoff != nil {
		fn := b.duringHandoff
		b.duringHandoff = nil
		fn()
	}
	return b.Board.AddComment(ref, kind, text)
}

func TestTransferReservationRefusesCompetingAssignment(t *testing.T) {
	for _, queued := range []bool{false, true} {
		t.Run(map[bool]string{false: "idle", true: "queued PR"}[queued], func(t *testing.T) {
			f := newMoveFx(t)
			loser := "13"
			if queued {
				if _, err := f.assign("13", "dana"); err != nil {
					t.Fatal(err)
				}
				f.finish(t, "dana", "#8")
				loser = "14"
			}
			branch := f.slot("ben").Branch()
			b := &transferInterleaveBoard{Board: f.be}
			fired := false
			winners := 1
			b.duringHandoff = func() {
				fired = true
				assigned, err := f.assign(loser, "dana")
				if err == nil {
					winners++
				}
				if err == nil || blockedBy(t, err) != blockedby.SlotBusy || assigned.Dispatched {
					t.Errorf("competing assignment must lose with slot-busy: dispatched=%v err %v", assigned.Dispatched, err)
				}
			}
			res, err := f.env.Transfer(bg, f.root, b, TransferOpts{Issue: "12", To: "dana"})
			if !fired || err != nil || !res.Dispatched {
				t.Fatalf("transfer winner: fired=%v result %+v err %v", fired, res, err)
			}
			s := f.slot("dana")
			if s.Task() != "12" || s.ClaimID() != "dana@1" || s.Branch() != branch || s.Attempt() == "" || s.PaneHandle() == "" {
				t.Errorf("winner lost its binding: %+v", s.Raw())
			}
			if f.be.claims["12"] != "dana@1" || f.be.claims[loser] != "" {
				t.Errorf("loser stranded a claim: %v", f.be.claims)
			}
			if queued {
				q := f.queued()
				if len(q) != 1 || q[0].Issue != "13" || q[0].PR != "#8" || f.be.claims["13"] != "dana@1" {
					t.Errorf("receiver's completed work lost: queue %v claims %v", q, f.be.claims)
				}
			}
			stranded := 0
			if f.be.claims[loser] != "" {
				stranded++
			}
			t.Logf("race measurements: winners=%d stranded claims=%d", winners, stranded)
		})
	}
}

func TestTransferReservationPreservesEarlierWinner(t *testing.T) {
	for _, operation := range []string{"assignment", "transfer", "same transfer"} {
		t.Run(operation, func(t *testing.T) {
			f := newMoveFxN(t, 3)
			if operation == "transfer" {
				if _, err := f.assign("13", "nia"); err != nil {
					t.Fatal(err)
				}
			}
			var assertWinner func()
			fired := false
			f.be.onReady = func(ref string) {
				if ref != "12" || fired {
					return
				}
				fired = true
				// Transfer has read the idle receiver; the competing public call
				// now fills it before the outer transfer can reserve it.
				if operation == "assignment" {
					if _, err := f.assign("13", "dana"); err != nil {
						t.Fatal(err)
					}
				} else {
					id := "13"
					if operation == "same transfer" {
						id = "12"
					}
					if _, err := f.transfer(id, "dana", nil); err != nil {
						t.Fatal(err)
					}
				}
				want := f.slot("dana")
				spawns, kills := len(f.host.spawned), len(f.killed)
				assertWinner = func() {
					if got := f.slot("dana"); !reflect.DeepEqual(got.Raw(), want.Raw()) {
						t.Errorf("loser changed winner's binding: got %+v want %+v", got.Raw(), want.Raw())
					}
					if len(f.host.spawned) != spawns || len(f.killed) != kills {
						t.Error("loser changed live sessions")
					}
					if got := gitIn(t, f.wt("dana"), "symbolic-ref", "--short", "HEAD"); got != want.Branch() {
						t.Errorf("winner checkout changed: %s", got)
					}
				}
			}
			res, err := f.transfer("12", "dana", nil)
			if assertWinner == nil {
				t.Fatal("interleave hook not reached")
			}
			if err == nil || blockedBy(t, err) != blockedby.SlotBusy || res.Changed || res.Dispatched {
				t.Errorf("late transfer must lose with slot-busy: result %+v err %v", res, err)
			}
			assertWinner()
			want12, want13, senderTask := "ben@1", "dana@1", "12"
			if operation == "same transfer" {
				want12, want13, senderTask = "dana@1", "", ""
			}
			if f.be.claims["12"] != want12 || f.be.claims["13"] != want13 || f.slot("ben").Task() != senderTask {
				t.Errorf("loser changed claims or sender: %v", f.be.claims)
			}
		})
	}
}

func TestAssignmentReservationPreservesTransferWinner(t *testing.T) {
	f := newMoveFx(t)
	fired := false
	var assertWinner func()
	f.be.onReady = func(ref string) {
		if ref != "13" || fired {
			return
		}
		fired = true
		if _, err := f.transfer("12", "dana", nil); err != nil {
			t.Fatal(err)
		}
		want := f.slot("dana")
		spawns, kills := len(f.host.spawned), len(f.killed)
		assertWinner = func() {
			if got := f.slot("dana"); !reflect.DeepEqual(got.Raw(), want.Raw()) {
				t.Errorf("losing assignment changed winner: got %+v want %+v", got.Raw(), want.Raw())
			}
			if len(f.host.spawned) != spawns || len(f.killed) != kills {
				t.Error("loser changed live sessions")
			}
			if got := gitIn(t, f.wt("dana"), "symbolic-ref", "--short", "HEAD"); got != want.Branch() {
				t.Errorf("winner checkout changed: %s", got)
			}
		}
	}
	res, err := f.assign("13", "dana")
	if assertWinner == nil {
		t.Fatal("interleave hook not reached")
	}
	if err == nil || blockedBy(t, err) != blockedby.SlotBusy || res.Dispatched {
		t.Errorf("late assignment must lose with slot-busy: dispatched=%v err %v", res.Dispatched, err)
	}
	assertWinner()
	if f.be.claims["12"] != "dana@1" || f.be.claims["13"] != "" {
		t.Errorf("loser stranded a claim: %v", f.be.claims)
	}
}
