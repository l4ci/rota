package round

import (
	"context"
	"testing"
	"time"

	"github.com/l4ci/rota/internal/blockedby"
	"github.com/l4ci/rota/internal/escalation"
	"github.com/l4ci/rota/internal/host"
	"github.com/l4ci/rota/internal/jsonx"
	"github.com/l4ci/rota/internal/tracker"
	"github.com/l4ci/rota/internal/worker"
)

func TestHealthAndStatusStallVerdicts(t *testing.T) {
	now := time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name, native, state, eventAt     string
		escalationSlot, escalationStatus string
		off, dead                        bool
		health                           string
	}{
		{name: "stalled", native: "working", health: HealthStalled},
		{name: "reported done", native: "working", eventAt: "2026-11-01T11:30:00Z", health: HealthHealthy},
		{name: "done at state change", native: "working", eventAt: "2026-11-01T11:00:00Z", health: HealthHealthy},
		{name: "stale done report", native: "working", eventAt: "2026-11-01T10:59:59Z", health: HealthStalled},
		{name: "native done", native: "done", state: "done", health: HealthHealthy},
		{name: "native idle", native: "idle", state: "idle", health: HealthHealthy},
		{name: "registry done fallback", state: "done", health: HealthHealthy},
		{name: "native working overrides registry done", native: "working", state: "done", health: HealthStalled},
		{name: "native done before dispatch", native: "done", state: "busy", health: HealthStalled},
		{name: "native idle before dispatch", native: "idle", state: "busy", health: HealthStalled},
		{name: "open escalation", native: "working", escalationSlot: "kit", escalationStatus: "pending", health: HealthHealthy},
		{name: "closed escalation", native: "working", escalationSlot: "kit", escalationStatus: "answered", health: HealthStalled},
		{name: "another slot escalation", native: "working", escalationSlot: "ben", escalationStatus: "pending", health: HealthStalled},
		{name: "disabled", native: "working", off: true, health: HealthHealthy},
		{name: "dead", native: "working", dead: true, health: HealthDead},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			s := slot(root, "kit", "kit/7-work", func(o *jsonx.Object) {
				o.Set("handle", "w1:kit")
				o.Set("worktree", "")
				o.Set("activeAt", "2026-11-01T11:00:00Z")
				o.Set("state", tc.state)
				if tc.eventAt != "" {
					o.Set("event", jsonx.Obj("kind", "done", "ts", tc.eventAt))
				}
			})
			e := (Env{HostName: "herdr", Snapshot: func(context.Context) ([]host.Agent, error) {
				if tc.dead {
					return nil, nil
				}
				return []host.Agent{{Tab: "w1:kit", Name: "kit", Status: host.AgentStatus{State: tc.native}}}, nil
			}}).WithWorkerEnv(worker.Env{Config: worker.NoConfig, Now: func() time.Time { return now }})
			e.Round.StallMinutes = 30
			if tc.off {
				e.Round.StallMinutes = 0
			}
			if tc.escalationSlot != "" {
				if err := escalation.Section.Update(root, func([]escalation.Entry) []escalation.Entry {
					return []escalation.Entry{{ID: "e1", Slot: tc.escalationSlot, Status: tc.escalationStatus}}
				}); err != nil {
					t.Fatal(err)
				}
			}
			r := &Row{Name: "kit", Issue: "7", HostState: tc.native}
			findings := e.stalledFindings(bg, root, []*Row{r}, map[string]*view{"kit": {}}, map[string]*worker.Slot{"kit": s}, true, map[string]bool{"kit": !tc.dead}, waitingEscalations(root))
			if got := hasKind(kinds(findings)["kit"], StalledSlot); got != (tc.health == HealthStalled) {
				t.Errorf("status stalled = %v, want %v", got, tc.health == HealthStalled)
			}
			if h := e.Health(bg, root, s, now); h.Health != tc.health || h.Stall.Stalled != (tc.health == HealthStalled) {
				t.Errorf("health = %+v, want %s", h, tc.health)
			}
		})
	}
}

func TestReclaimRefusesFinishedSlotWaitingOnReview(t *testing.T) {
	f := newMoveFx(t)
	f.env.Snapshot = func(context.Context) ([]host.Agent, error) {
		return []host.Agent{{Tab: "w1:ben", Name: "ben", Cwd: f.wt("ben"), Status: host.AgentStatus{State: "done"}}}, nil
	}
	rawSlot(f.root, "ben", func(s *jsonx.Object) {
		s.Set("handle", "w1:ben")
		s.Set("state", "done")
		s.Set("pr", "https://github.com/x/y/pull/42")
	})
	f.forge.prs = []tracker.PR{{Number: 42, URL: "https://github.com/x/y/pull/42", Branch: f.slot("ben").Branch()}}
	f.now = f.now.Add(2 * time.Hour)
	rep, err := f.env.Status(bg, f.root)
	if err != nil {
		t.Fatal(err)
	}
	if hasKind(kinds(rep.Findings)["ben"], StalledSlot) {
		t.Fatalf("status must not flag the slot waiting on review: %+v", rep.Findings)
	}
	res, err := f.reclaim("ben", nil)
	if blockedBy(t, err) != blockedby.Healthy || res.Health != HealthHealthy || res.Changed {
		t.Fatalf("reclaim should refuse a finished slot: result=%+v err=%v", res, err)
	}
	if len(f.killed) != 0 || f.be.claims["12"] != "ben@1" || f.slot("ben").Task() != "12" {
		t.Fatal("refusal must keep the session, claim and assignment")
	}
}
