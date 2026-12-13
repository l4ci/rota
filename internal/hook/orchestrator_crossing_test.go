package hook

import (
	"testing"
	"time"

	"github.com/l4ci/rota/internal/jsonx"
	"github.com/l4ci/rota/internal/keepstate"
	"github.com/l4ci/rota/internal/stamp"
)

func TestOrchestratorAgedHandoffFirstStop(t *testing.T) {
	set := Settings{Threshold: 75, StateMaxAge: 120, HandoffMaxAge: 900, HandoffMaxBlks: 2}
	st := guardState(80, stamp.Format(t0))
	first := DecideStop(StopIn{}, st, set, keepstate.Handoff{}, "/h", t0)
	if !first.Block {
		t.Fatal("first crossing did not ask for a handoff")
	}
	ho := keepstate.Handoff{Exists: true, ModTime: t0.Add(time.Second)}
	now := t0.Add(time.Hour)
	st = first.State
	st.UpdatedAt = stamp.Format(now)
	accepted := DecideStop(StopIn{}, st, set, ho, "/h", now)
	if accepted.Block {
		t.Fatal("first (not re-entered) stop rejected an aged handoff written since the request")
	}
	// Once accepted, losing or consuming the handoff must not re-arm this crossing.
	if d := DecideStop(StopIn{}, accepted.State, set, keepstate.Handoff{}, "/h", now); d.Block {
		t.Fatal("accepted handoff did not latch for this crossing")
	}
}

func TestOrchestratorCrossingReset(t *testing.T) {
	set := Settings{Threshold: 75, StateMaxAge: 120, HandoffMaxAge: 900, HandoffMaxBlks: 2}
	for _, written := range []bool{false, true} {
		t.Run(map[bool]string{false: "cap", true: "written"}[written], func(t *testing.T) {
			st := guardState(75, stamp.Format(t0))
			first := DecideStop(StopIn{}, st, set, keepstate.Handoff{}, "/h", t0)
			st = first.State
			if written {
				st = DecideStop(StopIn{}, st, set, keepstate.Handoff{Exists: true, ModTime: t0}, "/h", t0).State
			} else {
				second := DecideStop(StopIn{}, st, set, keepstate.Handoff{}, "/h", t0)
				if !second.Block {
					t.Fatal("second permitted block was skipped")
				}
				st = second.State
			}
			for i := 0; i < 5; i++ {
				d := DecideStop(StopIn{}, st, set, keepstate.Handoff{}, "/h", t0)
				if d.Block {
					t.Fatal("completed crossing blocked again")
				}
				st = d.State
			}
			st.ContextPct = pf(74.9)
			st.UpdatedAt = stamp.Format(t0.Add(-3 * time.Minute))
			st = DecideStop(StopIn{}, st, set, keepstate.Handoff{}, "/h", t0).State
			st.ContextPct, st.UpdatedAt = pf(75), stamp.Format(t0)
			if d := DecideStop(StopIn{}, st, set, keepstate.Handoff{}, "/h", t0); d.Block {
				t.Fatal("stale low reading reset the crossing")
			}
			st.ContextPct = pf(74.9)
			st = DecideStop(StopIn{}, st, set, keepstate.Handoff{}, "/h", t0).State
			st.ContextPct = pf(75)
			previousNote := keepstate.Handoff{Exists: written, ModTime: t0}
			if d := DecideStop(StopIn{}, st, set, previousNote, "/h", t0); !d.Block {
				t.Fatal("fresh low reading did not re-arm the crossing")
			}
		})
	}
}

func TestOrchestratorContextOffKeepsUsage(t *testing.T) {
	cfg, err := jsonx.Decode([]byte(`{"orchestrator":{"contextGuard":"off","switchOnUsage":true}}`))
	if err != nil {
		t.Fatal(err)
	}
	set, err := LoadSettings(cfg)
	if err != nil {
		t.Fatal(err)
	}
	st := guardState(80, stamp.Format(t0))
	if d := DecideStop(StopIn{}, st, set, keepstate.Handoff{}, "/h", t0); d.Block {
		t.Fatal("context guard blocked while off")
	}
	// An exhausted context crossing must not suppress a new usage handoff.
	st.OrchestratorHandoff = HandoffState{HandoffBlocks: 2, HandoffFailed: true}
	st.RateLimits = rl(95, 10, t0.Unix()+3600)
	d := DecideStop(StopIn{Supervised: true}, st, set, keepstate.Handoff{}, "/h", t0)
	if !d.Block || d.State.UsageHandoff == nil {
		t.Fatal("disabled or exhausted context guard suppressed usage switching")
	}
	// A context reset must not replenish the usage rule's session budget.
	st = d.State
	st.OrchestratorUsageHandoff = HandoffState{HandoffBlocks: 2, HandoffFailed: true}
	st.ContextPct = pf(10)
	d = DecideStop(StopIn{Supervised: true}, st, set, keepstate.Handoff{}, "/h", t0)
	if d.Block || !d.State.OrchestratorUsageHandoff.HandoffFailed {
		t.Fatal("low context reset the usage handoff budget")
	}
}
