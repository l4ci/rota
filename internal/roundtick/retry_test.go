package roundtick

import (
	"context"
	"errors"
	"github.com/l4ci/rota/internal/landing"
	"strings"
	"testing"
)

func TestTickFirstFailedHeadReportExplainsRetry(t *testing.T) {
	for _, v := range []string{landing.GateStale, landing.GateVerifyFailed, landing.GateVacuousTests} {
		for _, train := range []bool{false, true} {
			name := "gate"
			if train {
				name = "train"
			}
			t.Run(v+"/"+name, func(t *testing.T) {
				f := &fake{slots: []Slot{{Name: "ben", State: "done", PR: "#10"}}}
				if train {
					f.queued = []string{"#11"}
				}
				f.gateOut = func(string) GateRun { return GateRun{Result: landing.GateResult{Verdict: v}} }
				f.trainOut = func([]string) TrainRun {
					return TrainRun{Result: landing.TrainResult{Verdict: v, Culprit: "ben"}}
				}
				e := f.env()
				e.Head = func(_ context.Context, target string) (string, error) { return target + ":head-a", nil }
				first, err := Run(context.Background(), e)
				if err != nil {
					t.Fatal(err)
				}
				want := v + "; held at PR head; push a new head to retry"
				if len(first.New) != 1 || first.New[0] != (Item{Kind: "gate-failed", Target: "ben", Why: want}) {
					t.Fatalf("first report lacks held-head next step: %+v", first.New)
				}
				cd := t.TempDir()
				if err := SaveState(cd, 40, first); err != nil {
					t.Fatal(err)
				}
				loadState(t, cd, 40).Apply(&e)
				f.queued = nil
				second, err := Run(context.Background(), e)
				if err != nil || len(second.New) != 0 || len(second.NeedsYou) != 1 || second.NeedsYou[0].Why != want {
					t.Fatalf("held report changed after restart: %+v %v", second, err)
				}
			})
		}
	}
}

func TestTickFailedHeadWaitsForPushAcrossRestart(t *testing.T) {
	for _, v := range []string{landing.GateStale, landing.GateVerifyFailed, landing.GateVacuousTests} {
		for _, train := range []bool{false, true} {
			name := "gate"
			if train {
				name = "train"
			}
			t.Run(v+"/"+name, func(t *testing.T) {
				f := &fake{slots: []Slot{{Name: "ben", State: "done", PR: "#10"}}}
				if train {
					f.queued = []string{"#11"}
				}
				f.gateOut = func(string) GateRun {
					return GateRun{Result: landing.GateResult{Verdict: v}}
				}
				f.trainOut = func([]string) TrainRun {
					return TrainRun{Result: landing.TrainResult{Verdict: v, Culprit: "ben"}}
				}
				head := "head-a"
				e := f.env()
				e.Head = func(context.Context, string) (string, error) { return head, nil }
				cd := t.TempDir()
				tick := func() {
					t.Helper()
					loadState(t, cd, 40).Apply(&e)
					r, err := Run(context.Background(), e)
					if err != nil {
						t.Fatal(err)
					}
					if err := SaveState(cd, 40, r); err != nil {
						t.Fatal(err)
					}
				}
				tick()
				// The train's innocent member can run separately on later ticks.
				f.queued = nil
				f.slots[0].State = "busy"
				tick()
				f.slots[0].State = "done"
				tick()
				if got := len(f.gated) + len(f.trained); got != 1 {
					t.Fatalf("unchanged failed head attempted %d times, want 1", got)
				}
				// Reassigning the worker queues its old PR under a new target.
				// The failed head belongs to the PR, not its registry location.
				f.slots = nil
				f.queued = []string{"#10"}
				tick()
				if got := len(f.gated) + len(f.trained); got != 1 {
					t.Fatalf("queued unchanged failed head attempted %d times, want 1", got)
				}
				head = "head-b"
				tick()
				if got := len(f.gated) + len(f.trained); got != 2 {
					t.Fatalf("new head attempted %d times total, want 2", got)
				}
			})
		}
	}
}

func TestTickTransientRefusalRetriesSameHead(t *testing.T) {
	for _, v := range []string{landing.GateRunning, landing.GateForge, landing.GateOrder,
		landing.GateCINotRun, landing.GateVerifyTimeout, landing.GateCheckBroke,
		landing.GateProvenanceFail, landing.GateMergeFailed, landing.GateCIConfigChanged,
		landing.GateNoVerify, landing.GateStaleAttempt} {
		for _, train := range []bool{false, true} {
			name := "gate"
			if train {
				name = "train"
			}
			t.Run(v+"/"+name, func(t *testing.T) {
				f := &fake{slots: []Slot{{Name: "ben", State: "done", PR: "#10"}}}
				if train {
					f.queued = []string{"#11"}
				}
				f.gateOut = func(string) GateRun { return GateRun{Result: landing.GateResult{Verdict: v}} }
				f.trainOut = func([]string) TrainRun { return TrainRun{Result: landing.TrainResult{Verdict: v, Culprit: "ben"}} }
				e := f.env()
				e.Head = func(_ context.Context, target string) (string, error) { return target + ":head-x", nil }
				cd := t.TempDir()
				first, err := Run(context.Background(), e)
				if err != nil {
					t.Fatal(err)
				}
				for _, item := range first.NeedsYou {
					if strings.Contains(item.Why, "push a new head") {
						t.Fatalf("retryable refusal asks for a push: %+v", item)
					}
				}
				if err := SaveState(cd, 40, first); err != nil {
					t.Fatal(err)
				}
				loadState(t, cd, 40).Apply(&e)
				// The external condition clears, with the slot still done at X.
				f.gateOut, f.trainOut = nil, nil
				f.gated, f.trained = nil, nil
				second, err := Run(context.Background(), e)
				landedBen := false
				for _, a := range second.Did {
					landedBen = landedBen || a.Action == "merge" && a.Target == "ben"
				}
				if err != nil || len(f.gated)+len(f.trained) != 1 || !landedBen {
					t.Fatalf("transient %s prevented retry at unchanged head: second tick attempts=%d result=%+v err=%v", v, len(f.gated)+len(f.trained), second, err)
				}
			})
		}
	}
}

func TestTickUnreadableHeadDoesNotRetry(t *testing.T) {
	f := &fake{queued: []string{"#10"}}
	e := f.env()
	e.Head = func(context.Context, string) (string, error) { return "", errors.New("forge unavailable") }
	e.FailedHeads = map[string]FailedHead{"#10": {Head: "head-a", Why: "verify-failed: tests failed"}}
	r, err := Run(context.Background(), e)
	if err != nil || len(f.gated)+len(f.trained) != 0 || r.FailedHeads["#10"].Head != "head-a" {
		t.Fatalf("unreadable head retried or forgot failure: %+v %v", r, err)
	}
}

func TestTickDiscardsPersistedTransientFailures(t *testing.T) {
	for _, v := range []string{landing.GateRunning, landing.GateForge, landing.GateOrder, landing.GateCINotRun, landing.GateVerifyTimeout} {
		t.Run(v, func(t *testing.T) {
			f := &fake{slots: []Slot{{Name: "ben", State: "done", PR: "#10"}}}
			e := f.env()
			e.Head = func(context.Context, string) (string, error) { return "10:head-x", nil }
			// An earlier version persisted these refusals in both stores.
			state := State{Held: map[string]string{"ben": v}, FailedHeads: map[string]FailedHead{"ben": {Head: "10:head-x", Why: v}}}
			state.Apply(&e)
			r, err := Run(context.Background(), e)
			if err != nil || len(f.gated) != 1 || len(r.Did) != 1 || len(r.Held)+len(r.FailedHeads) != 0 {
				t.Fatalf("persisted transient refusal was not cleared: %+v %v", r, err)
			}
		})
	}
}

func TestTickQueuedFailureClearsOnNewHead(t *testing.T) {
	f := &fake{queued: []string{"#10"}}
	e := f.env()
	e.Head = func(context.Context, string) (string, error) { return "head-b", nil }
	e.Held = map[string]string{"#10": "verify-failed"}
	e.FailedHeads = map[string]FailedHead{"#10": {Head: "head-a", Why: "verify-failed"}}
	r, err := Run(context.Background(), e)
	if err != nil || len(f.gated) != 1 || len(r.FailedHeads) != 0 || len(r.Held) != 0 {
		t.Fatalf("new queued head did not clear failure: %+v %v", r, err)
	}
	if e.FailedHeads["#10"].Head != "head-a" {
		t.Fatal("tick mutated its input state")
	}
}

// The current head is read again for follow-ups, but that later read must never
// replace the identity of the failure. Provenance failures route this tick even
// though, unlike verification failures, they do not persist a head hold.
func TestTickRoutesFailureAtCheckedHead(t *testing.T) {
	for _, v := range []string{landing.GateVerifyFailed, landing.GateProvenanceFail} {
		for _, current := range []string{"head-B", "head-C"} {
			t.Run(v+"/current="+current, func(t *testing.T) {
				head := "head-A"
				f := &fake{queued: []string{"#10"}, slots: []Slot{{Name: "ben", State: "working"}, {Name: "dana", State: "idle"}}}
				f.gateOut = func(string) GateRun {
					head = current // push before or after the check of B
					return GateRun{Result: landing.GateResult{PR: "10", CheckedHead: "head-B", SHA: "scratch-merge", Verdict: v, Err: "red"}}
				}
				e := f.env()
				e.Head = func(context.Context, string) (string, error) { return "10:" + head, nil }
				e.FreshHead = e.Head
				var started []string
				e.FollowUp = FollowUpSources{Auto: true, StartFailed: func(_ context.Context, pr, why, slot string, reserve bool) error {
					started = append(started, pr)
					if pr != "#10" || why != v+": red" || slot != "dana" || reserve {
						t.Fatalf("follow-up %s %q to %s reserve=%v", pr, why, slot, reserve)
					}
					return nil
				}}
				r, err := Run(context.Background(), e)
				if err != nil {
					t.Fatal(err)
				}
				wantStarted := 0
				if current == "head-B" {
					wantStarted = 1
				}
				if len(started) != wantStarted {
					t.Fatalf("follow-ups %v, want %d at current %s", started, wantStarted, current)
				}
				if v == landing.GateVerifyFailed {
					if got := r.FailedHeads["#10"]; got.Head != "10:head-B" {
						t.Fatalf("failed head %+v, want checked B even if C was pushed", got)
					}
				} else if len(r.FailedHeads) != 0 || len(r.Held) != 0 {
					t.Fatalf("transient verdict persisted a hold: %v %v", r.FailedHeads, r.Held)
				}
			})
		}
	}
}

func TestTickFallsBackWhenCheckedIdentityIsIncomplete(t *testing.T) {
	for _, tc := range []struct{ name, pr, checked string }{
		{"before checking", "10", ""},
		{"missing PR", "", "head-B"},
		{"unreadable PR", "unknown", "head-B"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := &fake{slots: []Slot{{Name: "ben", State: "done", PR: "#10"}}}
			f.gateOut = func(string) GateRun {
				return GateRun{Result: landing.GateResult{PR: tc.pr, CheckedHead: tc.checked, SHA: "scratch-merge", Verdict: landing.GateVerifyFailed}}
			}
			e := f.env()
			e.Head = func(context.Context, string) (string, error) { return "10:head-A", nil }
			r, err := Run(context.Background(), e)
			if err != nil || r.FailedHeads["ben"].Head != "10:head-A" {
				t.Fatalf("failed heads %v err %v, want planned head A", r.FailedHeads, err)
			}
		})
	}
}
