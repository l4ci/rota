package hook

import (
	"github.com/l4ci/rota/internal/keepstate"
	"strings"
	"testing"
	"time"

	"github.com/l4ci/rota/internal/stamp"
)

func TestSessionReadingFreshness(t *testing.T) {
	set := Settings{Threshold: 75, StateMaxAge: 120, HandoffMaxBlks: 2, SwitchOnUsage: true, UsageThreshold: 90}
	for _, tc := range []struct {
		name, updated string
		fresh         bool
	}{
		{"recent", stamp.Format(t0), true},
		{"at max age", stamp.Format(t0.Add(-120 * time.Second)), true},
		{"past max age", stamp.Format(t0.Add(-121 * time.Second)), false},
		{"future", stamp.Format(t0.Add(time.Second)), true},
		{"missing", "", false},
		{"invalid", "invalid", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st := guardState(80, tc.updated)
			stop := DecideStop(StopIn{}, st, set, keepstate.Handoff{}, "/h", t0)
			guard := DecideGuardStop(st, set, keepstate.Handoff{}, t0)
			prompt := DecideGuardPrompt(st, set, t0)
			if stop.Block != tc.fresh || guard.Block != tc.fresh || (prompt.Line != "") != tc.fresh {
				t.Fatalf("fresh=%v: stop=%+v guard=%+v prompt=%+v", tc.fresh, stop, guard, prompt)
			}
			// Usage-only stops need a fresh timestamp, but no context percentage.
			st.ContextPct, st.RateLimits = nil, rl(95, 10, t0.Unix()+3600)
			stop = DecideStop(StopIn{Supervised: true}, st, set, keepstate.Handoff{}, "/h", t0)
			guard = DecideGuardStop(st, set, keepstate.Handoff{}, t0)
			prompt = DecideGuardPrompt(st, set, t0)
			if stop.Block != tc.fresh || guard.Block || prompt.Line != "" {
				t.Fatalf("usage-only fresh=%v: stop=%+v guard=%+v prompt=%+v", tc.fresh, stop, guard, prompt)
			}
		})
	}
}

func TestContextGuardReasonsByteExact(t *testing.T) {
	set := Settings{Threshold: 75, StateMaxAge: 120, HandoffMaxBlks: 2}
	st := guardState(80.5, stamp.Format(t0))
	warn := DecideGuardPrompt(st, set, t0)
	if want := "Context is at 80.5%, at or above the handoff threshold of 75%. Run /rota-pause at the next task boundary so planning state survives compaction."; warn.Line != want {
		t.Fatalf("warn = %q, want %q", warn.Line, want)
	}
	stop := DecideGuardStop(st, set, keepstate.Handoff{}, t0)
	if want := "Context is at 80.5%, at or above the handoff threshold of 75%. Finish the current task step, then run /rota-pause at the next task boundary before you stop."; stop.Reason != want {
		t.Fatalf("stop = %q, want %q", stop.Reason, want)
	}
}

// Both Stop deciders share one handoff-block rule; these tables cross it
// through the exported functions.
func TestStopDecidersHandoffBlock(t *testing.T) {
	now := time.Date(2026, 10, 30, 12, 0, 0, 0, time.UTC)
	set := Settings{Threshold: 70, StateMaxAge: 600, HandoffMaxAge: 600, HandoffMaxBlks: 2}
	pct := 80.0
	st := func(mod func(*HandoffState)) State {
		s := State{UpdatedAt: stamp.Format(now), ContextPct: &pct}
		if mod != nil {
			mod(&s.OrchestratorHandoff)
			s.GuardHandoff = s.OrchestratorHandoff
		}
		return s
	}
	blockedAt := stamp.Format(now.Add(-time.Minute))
	fresh := keepstate.Handoff{Exists: true, ModTime: now.Add(-10 * time.Second)}
	old := keepstate.Handoff{Exists: true, ModTime: now.Add(-time.Hour)}
	newerOld := keepstate.Handoff{Exists: true, ModTime: now.Add(-30 * time.Second)} // newer than blockedAt
	set2 := set
	set2.HandoffMaxAge = 5 // newerOld is newer than the block but no longer fresh

	type want struct {
		block, persist, failed bool
		blocks                 int
	}
	tests := []struct {
		name   string
		active bool // StopHookActive (DecideStop only)
		state  State
		ho     keepstate.Handoff
		set    Settings
		stop   want
		guard  want
	}{
		{"no handoff blocks and counts in both", false, st(nil), keepstate.Handoff{},
			set, want{true, true, false, 1}, want{true, true, false, 1}},
		{"re-entered stop counts in both", true, st(nil), keepstate.Handoff{},
			set, want{true, true, false, 1}, want{true, true, false, 1}},
		{"fresh existing handoff still needs a context request", false, st(nil), fresh,
			set, want{true, true, false, 1}, want{}},
		{"stale handoff does not pass", false, st(nil), old,
			set, want{true, true, false, 1}, want{true, true, false, 1}},
		{"handoff older than last block does not pass", false,
			st(func(s *HandoffState) { s.BlockedAt = stamp.Format(now) }), fresh,
			set, want{true, true, false, 1}, want{true, true, false, 1}},
		{"re-entered: newer but aged handoff passes Stop only", true,
			st(func(s *HandoffState) { s.BlockedAt = blockedAt }), newerOld,
			set2, want{false, true, false, 0}, want{true, true, false, 1}},
		{"cap reached latches failed", true,
			st(func(s *HandoffState) { s.HandoffBlocks = 2 }), keepstate.Handoff{},
			set, want{false, true, true, 2}, want{false, true, true, 2}},
		{"first stop at cap latches in both", false,
			st(func(s *HandoffState) { s.HandoffBlocks = 2 }), keepstate.Handoff{},
			set, want{false, true, true, 2}, want{false, true, true, 2}},
		{"already failed is left alone", true,
			st(func(s *HandoffState) { s.HandoffFailed = true; s.HandoffBlocks = 2 }), keepstate.Handoff{},
			set, want{false, false, true, 2}, want{false, false, true, 2}},
	}
	check := func(t *testing.T, who string, d StopDecision, budget HandoffState, w want) {
		t.Helper()
		if d.Block != w.block || d.Persist != w.persist || budget.HandoffFailed != w.failed || budget.HandoffBlocks != w.blocks {
			t.Errorf("%s = block %v persist %v failed %v blocks %d, want %+v", who,
				d.Block, d.Persist, budget.HandoffFailed, budget.HandoffBlocks, w)
		}
		if d.Block && (d.Reason == "" || budget.BlockedAt != stamp.Format(now)) {
			t.Errorf("%s block lacks reason or BlockedAt stamp: %+v", who, d)
		}
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			stop := DecideStop(StopIn{StopHookActive: tc.active}, tc.state, tc.set, tc.ho, "/h", now)
			check(t, "DecideStop", stop, stop.State.OrchestratorHandoff, tc.stop)
			guard := DecideGuardStop(tc.state, tc.set, tc.ho, now)
			check(t, "DecideGuardStop", guard, guard.State.GuardHandoff, tc.guard)
			if stop.State.GuardHandoff != tc.state.GuardHandoff || guard.State.OrchestratorHandoff != tc.state.OrchestratorHandoff {
				t.Fatal("decider changed the other role's handoff history")
			}
		})
	}
}

func TestStopDecidersOwnHandoffCounters(t *testing.T) {
	now := time.Date(2026, 11, 18, 12, 0, 0, 0, time.UTC)
	set := Settings{Threshold: 70, StateMaxAge: 600, HandoffMaxAge: 600, HandoffMaxBlks: 2}
	pct := 80.0
	st := State{UpdatedAt: stamp.Format(now), ContextPct: &pct}
	for i := 0; i < 3; i++ {
		st = DecideStop(StopIn{StopHookActive: true}, st, set, keepstate.Handoff{}, "/h", now).State
	}
	guard := DecideGuardStop(st, set, keepstate.Handoff{}, now)
	if !guard.Block || !guard.Persist {
		t.Fatalf("orchestrator's exhausted budget suppressed the guard's first block: %+v", guard)
	}
	st = guard.State
	st.ContextPct = new(float64) // a new guard crossing must not reset the orchestrator
	reset := DecideGuardStop(st, set, keepstate.Handoff{}, now)
	st = reset.State
	st.ContextPct = &pct
	if d := DecideStop(StopIn{StopHookActive: true}, st, set, keepstate.Handoff{}, "/h", now); d.Block || d.Persist {
		t.Fatalf("guard crossing reset the orchestrator's exhausted budget: %+v", d)
	}
}

func TestGuardStopCrossing(t *testing.T) {
	set := Settings{Threshold: 75, StateMaxAge: 120, HandoffMaxAge: 900, HandoffMaxBlks: 2}
	st := guardState(80, t0.Format(time.RFC3339))
	for i := 0; i < 3; i++ {
		st = DecideGuardStop(st, set, keepstate.Handoff{}, t0).State
	}
	if d := DecideStop(StopIn{StopHookActive: true}, st, set, keepstate.Handoff{}, "/h", t0); !d.Block || d.State.OrchestratorHandoff.HandoffBlocks != 1 {
		t.Fatalf("guard's exhausted budget suppressed the orchestrator: %+v", d)
	}
	st.ContextPct = pf(10)
	reset := DecideGuardStop(st, set, keepstate.Handoff{}, t0)
	if reset.Block || !reset.Persist || reset.State.GuardHandoff != (HandoffState{}) {
		t.Fatalf("guard crossing did not reset: %+v", reset)
	}
	st = reset.State
	st.ContextPct = pf(80)
	d := DecideGuardStop(st, set, keepstate.Handoff{}, t0)
	if !d.Block || d.State.GuardHandoff.HandoffBlocks != 1 || !strings.Contains(d.Reason, "/rota-pause") {
		t.Fatalf("guard crossing did not restart: %+v", d)
	}
	st.UpdatedAt = t0.Add(-3 * time.Minute).Format(time.RFC3339)
	if d := DecideGuardStop(st, set, keepstate.Handoff{}, t0); d.Block || d.Persist {
		t.Fatalf("guard acted on stale reading: %+v", d)
	}
}

func TestGuardStopUnrequestedHandoffDoesNotLatch(t *testing.T) {
	set := Settings{Threshold: 75, StateMaxAge: 120, HandoffMaxAge: 900, HandoffMaxBlks: 2}
	ho := keepstate.Handoff{Exists: true, ModTime: t0.Add(-time.Minute)}
	st := guardState(70, stamp.Format(ho.ModTime))
	st = DecideGuardStop(st, set, ho, ho.ModTime).State
	st.ContextPct, st.UpdatedAt = pf(80), stamp.Format(t0)
	first := DecideGuardStop(st, set, ho, t0)
	if first.Block || first.Persist || first.State.GuardHandoff != (HandoffState{}) {
		t.Fatalf("unrequested fresh note changed the crossing: %+v", first)
	}
	now := t0.Add(time.Hour)
	st = first.State
	st.UpdatedAt = stamp.Format(now)
	aged := DecideGuardStop(st, set, ho, now)
	if !aged.Block || !aged.Persist || aged.State.GuardHandoff.HandoffWritten || aged.State.GuardHandoff.HandoffBlocks != 1 {
		t.Fatalf("unrequested note suppressed the block after aging: %+v", aged)
	}
}

func TestGuardStopAcceptedHandoffStaysAccepted(t *testing.T) {
	set := Settings{Threshold: 75, StateMaxAge: 120, HandoffMaxAge: 900, HandoffMaxBlks: 2}
	st := guardState(80, stamp.Format(t0))
	first := DecideGuardStop(st, set, keepstate.Handoff{}, t0)
	if !first.Block || first.State.GuardHandoff.HandoffBlocks != 1 {
		t.Fatalf("first stop did not request a handoff: %+v", first)
	}
	ho := keepstate.Handoff{Exists: true, ModTime: t0.Add(time.Second)}
	accepted := DecideGuardStop(first.State, set, ho, t0.Add(time.Second))
	if accepted.Block {
		t.Fatal("stop rejected the handoff written since its request")
	}
	st = accepted.State
	now := t0.Add(time.Hour)
	st.UpdatedAt = stamp.Format(now)
	aged := DecideGuardStop(st, set, ho, now)
	if aged.Block || aged.Persist || aged.State.GuardHandoff != st.GuardHandoff {
		t.Fatalf("accepted handoff re-armed after aging: %+v", aged)
	}
	if d := DecideGuardStop(aged.State, set, keepstate.Handoff{}, now); d.Block || d.Persist {
		t.Fatalf("accepted handoff re-armed after the note disappeared: %+v", d)
	}
	if !accepted.Persist {
		t.Fatal("accepted handoff was not persisted")
	}
	// Only a fresh low reading may re-arm the crossing.
	st.ContextPct, st.UpdatedAt = pf(10), stamp.Format(t0)
	st = DecideGuardStop(st, set, ho, now).State
	st.ContextPct, st.UpdatedAt = pf(80), stamp.Format(now)
	if d := DecideGuardStop(st, set, ho, now); d.Block || d.Persist {
		t.Fatalf("stale low reading reset the accepted handoff: %+v", d)
	}
	st.ContextPct = pf(10)
	reset := DecideGuardStop(st, set, ho, now)
	if reset.Block || !reset.Persist || reset.State.GuardHandoff != (HandoffState{}) {
		t.Fatalf("fresh low reading did not reset the crossing: %+v", reset)
	}
	st = reset.State
	st.ContextPct = pf(80)
	if d := DecideGuardStop(st, set, ho, now); !d.Block || d.State.GuardHandoff.HandoffBlocks != 1 {
		t.Fatalf("new crossing did not request a handoff: %+v", d)
	}
}

func TestStopDecidersOwnBlockTimes(t *testing.T) {
	set := Settings{Threshold: 75, StateMaxAge: 120, HandoffMaxAge: 900, HandoffMaxBlks: 2}
	st := guardState(80, t0.Format(time.RFC3339))
	old := HandoffState{BlockedAt: stamp.Format(t0.Add(-time.Minute))}
	recent := HandoffState{BlockedAt: stamp.Format(t0)}
	ho := keepstate.Handoff{Exists: true, ModTime: t0.Add(-30 * time.Second)}
	for _, stopBlocked := range []bool{false, true} {
		st.OrchestratorHandoff, st.GuardHandoff = old, recent
		if stopBlocked {
			st.OrchestratorHandoff, st.GuardHandoff = recent, old
		}
		stop := DecideStop(StopIn{StopHookActive: true}, st, set, ho, "/h", t0)
		guard := DecideGuardStop(st, set, ho, t0)
		if stop.Block != stopBlocked || guard.Block == stopBlocked {
			t.Fatalf("other role's timestamp affected handoff freshness: stop=%+v guard=%+v", stop, guard)
		}
	}
}
