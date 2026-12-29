package round

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/l4ci/rota/internal/host"
	"github.com/l4ci/rota/internal/stamp"
	"github.com/l4ci/rota/internal/worker"
)

type questionWaitHost struct {
	*relayRoundHost
	firstRead func()
}

func (h *questionWaitHost) ReadPane(ctx context.Context, slot, handle string, lines int) (host.PaneRead, error) {
	if h.firstRead != nil {
		send := h.firstRead
		h.firstRead = nil
		send()
	}
	return h.relayRoundHost.ReadPane(ctx, slot, handle, lines)
}

// The recorded PR belongs to the completed task; a relay asks about another PR.
// A typed question must survive the old ROTA-DONE being held behind that relay.
func TestWaitRelayedQuestionWithMergedPR(t *testing.T) {
	f := newMoveFx(t)
	f.finish(t, "ben", pr7)
	f.forge.states = map[int]string{7: "merged", 8: "open"}
	h := &questionWaitHost{relayRoundHost: &relayRoundHost{hostFake: f.host}}
	f.ws.NewHost = func(host.Kind) host.Host { return h }
	f.env = f.env.WithWorkerEnv(f.ws)
	brief := filepath.Join(t.TempDir(), "relay.md")
	if err := os.WriteFile(brief, []byte("Please finish https://github.com/o/r/pull/8\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := f.ws.DispatchRelay(bg, f.root, worker.DispatchOpts{Slot: "ben", BodyFile: brief}); err != nil {
		t.Fatal(err)
	}
	h.capture = "ROTA-DONE ben " + pr7 + "\n"
	// The worker sends while the wait is armed, after its first registry read.
	h.firstRead = func() {
		if _, err := f.env.ReportSlot(bg, f.root, ReportOpts{Slot: "ben", Event: worker.EventQuestion, Body: "Which next?"}); err != nil {
			t.Fatal(err)
		}
	}
	res, err := f.ws.Wait(bg, f.root, worker.WaitOpts{Slots: []string{"ben"}, Timeout: time.Second})
	if err != nil || res.TimedOut || res.Slot != "ben" || res.State != worker.StateBlocked || res.Evidence != "Which next?" {
		t.Fatalf("relayed question was swallowed: %+v, %v", res, err)
	}
}

func TestStatusRelayedQuestionWithMergedPR(t *testing.T) {
	f := newMoveFx(t)
	f.finish(t, "ben", pr7)
	f.forge.states = map[int]string{7: "merged", 8: "open"}
	if _, err := worker.UpdateSlot(f.root, "ben", func(s *worker.Slot) {
		s.SetRelayPending(1, stamp.Format(f.now))
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.env.ReportSlot(bg, f.root, ReportOpts{Slot: "ben", Event: worker.EventQuestion, Body: "Which next?"}); err != nil {
		t.Fatal(err)
	}
	f.env.Snapshot = func(context.Context) ([]host.Agent, error) {
		return []host.Agent{{Name: "ben", Tab: f.slot("ben").PaneHandle(), Cwd: f.wt("ben"), Status: host.AgentStatus{State: "idle"}}}, nil
	}
	rep, err := f.env.Status(bg, f.root)
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range rep.Rows {
		if row.Name == "ben" {
			if row.State != "blocked" || row.Event == nil || row.Event.Body != "Which next?" {
				t.Fatalf("status hid the question: %+v", row)
			}
			return
		}
	}
	t.Fatal("status omitted ben")
}

// Autopilot reconciles before waiting; it must not park a question merely
// because the slot still records the PR from the earlier task.
func TestReconcileKeepsRelayedQuestionWithMergedPR(t *testing.T) {
	f := newMoveFx(t)
	f.finish(t, "ben", pr7)
	f.forge.states = map[int]string{7: "merged", 8: "open"}
	if _, err := worker.UpdateSlot(f.root, "ben", func(s *worker.Slot) { s.SetRelayPending(1, stamp.Format(f.now)) }); err != nil {
		t.Fatal(err)
	}
	if _, err := f.env.ReportSlot(bg, f.root, ReportOpts{Slot: "ben", Event: worker.EventQuestion, Body: "Which next?"}); err != nil {
		t.Fatal(err)
	}
	out, err := f.env.Reconcile(bg, f.root, true)
	if err != nil {
		t.Fatal(err)
	}
	if s := f.slot("ben"); s.State() != "blocked" || s.Event() == nil || s.Event().Body != "Which next?" {
		t.Fatalf("reconcile consumed the question: %s %+v (repairs=%+v)", s.State(), s.Event(), out.Repaired)
	}
	for _, finding := range out.Drift {
		if finding.Slot == "ben" && finding.Kind == PRStale {
			t.Fatalf("pending relay is not stale completed work: %+v", finding)
		}
	}
}
