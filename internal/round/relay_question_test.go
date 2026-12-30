package round

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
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

func TestStatusKeepsIdleUnreportedRelayVisible(t *testing.T) {
	f := newMoveFx(t)
	f.finish(t, "ben", pr7)
	f.forge.states = map[int]string{7: "merged"}
	if _, err := worker.UpdateSlot(f.root, "ben", func(s *worker.Slot) { s.SetRelayPending(1, stamp.Format(f.now)); s.SetRelayMarkerSeen() }); err != nil {
		t.Fatal(err)
	}
	f.env.Snapshot = func(context.Context) ([]host.Agent, error) {
		return []host.Agent{{Name: "ben", Tab: f.slot("ben").PaneHandle(), Cwd: f.wt("ben"), Status: host.AgentStatus{State: "idle"}}}, nil
	}
	rep, err := f.env.Status(bg, f.root)
	if err != nil {
		t.Fatal(err)
	}
	for _, finding := range rep.Findings {
		if finding.Slot == "ben" && finding.Kind == PRStale && finding.Repair == "" {
			if !strings.Contains(finding.Detail, "rota worker done ben") {
				t.Fatalf("missing next step: %s", finding.Detail)
			}
			return
		}
	}
	t.Fatalf("idle relay disappeared instead of requesting a report: %+v", rep.Findings)
}

func TestStatusQuestionSurvivesUnavailableHost(t *testing.T) {
	for _, solo := range []bool{false, true} {
		t.Run(fmt.Sprint(solo), func(t *testing.T) {
			f := newMoveFx(t)
			if _, err := f.env.ReportSlot(bg, f.root, ReportOpts{Slot: "ben", Event: worker.EventQuestion, Body: "Which next?"}); err != nil {
				t.Fatal(err)
			}
			f.env.Snapshot = func(context.Context) ([]host.Agent, error) {
				if solo {
					return nil, nil
				}
				return nil, fmt.Errorf("host unavailable")
			}
			if solo {
				if err := worker.Update(f.root, func(d *worker.Doc) { d.SetHost("solo") }); err != nil {
					t.Fatal(err)
				}
			}
			rep, err := f.env.Status(bg, f.root)
			if err != nil {
				t.Fatal(err)
			}
			for _, row := range rep.Rows {
				if row.Name == "ben" {
					if row.State != "blocked" {
						t.Fatalf("question hidden without host: %+v", row)
					}
					return
				}
			}
			t.Fatal("ben missing")
		})
	}
}

func TestParkMergedRechecksQuestionAndPendingRelay(t *testing.T) {
	for _, question := range []bool{false, true} {
		t.Run(fmt.Sprint(question), func(t *testing.T) {
			f := newMoveFx(t)
			f.finish(t, "ben", pr7)
			if _, err := worker.UpdateSlot(f.root, "ben", func(s *worker.Slot) {
				if question {
					s.SetEvent(worker.EventQuestion, "Which next?", stamp.Format(f.now))
					s.MarkState("blocked", stamp.Format(f.now))
				} else {
					s.SetRelayPending(1, stamp.Format(f.now))
				}
			}); err != nil {
				t.Fatal(err)
			}
			branch := f.slot("ben").Branch()
			if err := f.env.parkMerged(bg, f.root, "ben"); err == nil {
				t.Fatal("park consumed unfinished relay work")
			}
			if f.slot("ben").Branch() != branch {
				t.Fatal("park changed the held assignment")
			}
		})
	}
}

func TestDrivenQuestionSurvivesBusyButRejectsReplacedSession(t *testing.T) {
	now := "2026-12-29T04:00:00Z"
	before := worker.NewSlot("ben", "ben/12-work", "worktree", "main", "")
	before.Dispatch("old-session", "12", "", now)
	before.SetEvent(worker.EventQuestion, "Which next?", now)
	before.MarkState("blocked", now)
	if !drivenQuestion(&Row{Name: "ben", Branch: before.Branch(), HostState: "working"}, before, before) {
		t.Fatal("native work erased an unanswered question")
	}
	current := worker.NewSlot("ben", before.Branch(), "worktree", "main", "")
	current.Dispatch("new-session", "12", "", now)
	current.SetEvent(worker.EventQuestion, "Which next?", now)
	current.MarkState("blocked", now)
	if drivenQuestion(&Row{Name: "ben", Branch: before.Branch(), HostState: "idle"}, before, current) {
		t.Fatal("old snapshot classified the replacement session")
	}
}

func TestDeliveredQuestionStaysUntilRealAnswer(t *testing.T) {
	f := newMoveFx(t)
	f.finish(t, "ben", pr7)
	f.forge.states = map[int]string{7: "merged"}
	h := &relayRoundHost{hostFake: f.host}
	f.ws.NewHost = func(host.Kind) host.Host { return h }
	f.env = f.env.WithWorkerEnv(f.ws)
	if _, err := f.env.ReportSlot(bg, f.root, ReportOpts{Slot: "ben", Event: worker.EventQuestion, Body: "Which next?"}); err != nil {
		t.Fatal(err)
	}
	if res, err := f.ws.Wait(bg, f.root, worker.WaitOpts{Slots: []string{"ben"}, Timeout: time.Second}); err != nil || res.Evidence != "Which next?" {
		t.Fatalf("delivery: %+v %v", res, err)
	}
	f.now = f.now.Add(time.Second)
	f.host.status = "working"
	if res, err := f.ws.Wait(bg, f.root, worker.WaitOpts{Slots: []string{"ben"}, Timeout: 20 * time.Millisecond}); err != nil || !res.TimedOut {
		t.Fatalf("repeated sending turn: %+v %v", res, err)
	}
	f.now = f.now.Add(time.Second)
	f.host.status = "idle"
	f.env.Snapshot = func(context.Context) ([]host.Agent, error) {
		return []host.Agent{{Name: "ben", Tab: f.slot("ben").PaneHandle(), Cwd: f.wt("ben"), Status: host.AgentStatus{State: "idle"}}}, nil
	}
	rep, err := f.env.Status(bg, f.root)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, row := range rep.Rows {
		if row.Name == "ben" {
			found = true
			if row.State != "blocked" || row.Event == nil || row.Event.Body != "Which next?" {
				t.Fatalf("unanswered question erased: %+v", row)
			}
		}
	}
	if !found {
		t.Fatal("status omitted the worker with an unanswered question")
	}
	if res, err := f.ws.Wait(bg, f.root, worker.WaitOpts{Slots: []string{"ben"}, Timeout: 20 * time.Millisecond}); err != nil || !res.TimedOut {
		t.Fatalf("delivered question woke again: %+v %v", res, err)
	}
	brief := filepath.Join(t.TempDir(), "answer.md")
	if err := os.WriteFile(brief, []byte("Use option A."), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := f.ws.DispatchRelay(bg, f.root, worker.DispatchOpts{Slot: "ben", BodyFile: brief}); err != nil {
		t.Fatal(err)
	}
	if ev := f.slot("ben").Event(); ev != nil {
		t.Fatalf("real relay did not answer question: %+v", ev)
	}
}

// A solo round has no relay: the orchestrator's own state report answers the
// question. A blocked report only repeats that the slot waits.
func TestSoloReportRetiresQuestion(t *testing.T) {
	f := soloAssign(t)
	if _, err := f.assign("12", "ben", nil); err != nil {
		t.Fatal(err)
	}
	slot := func() *worker.Slot { return worker.LoadRegistryTolerant(f.root).Slot("ben") }
	report := func(o ReportOpts) {
		t.Helper()
		o.Slot = "ben"
		if _, err := f.env.ReportSlot(bg, f.root, o); err != nil {
			t.Fatal(err)
		}
	}
	report(ReportOpts{Event: worker.EventQuestion, Body: "Which next?"})
	report(ReportOpts{State: "blocked"})
	if !worker.HasQuestion(slot()) {
		t.Fatal("a blocked report erased the question it repeats")
	}
	report(ReportOpts{State: "done"})
	if s := slot(); worker.HasQuestion(s) || s.State() != "done" {
		t.Fatalf("solo done left the question standing: state=%s event=%+v", s.State(), s.Event())
	}
	report(ReportOpts{Event: worker.EventQuestion, Body: "And now?"})
	if _, _, err := f.env.soloHandOff(bg, f.root, "ben", "12", "", "a new brief", 1); err != nil {
		t.Fatal(err)
	}
	if worker.HasQuestion(slot()) {
		t.Fatal("a new solo brief left the old question standing")
	}
}

// Assign must not free a slot by erasing the question it still holds, by name
// or by picking.
func TestAssignRefusesSlotWithQuestion(t *testing.T) {
	f := newMoveFx(t)
	f.finish(t, "ben", pr7)
	f.forge.states = map[int]string{7: "merged"}
	if _, err := f.env.ReportSlot(bg, f.root, ReportOpts{Slot: "ben", Event: worker.EventQuestion, Body: "Which next?"}); err != nil {
		t.Fatal(err)
	}
	if ok, _ := f.env.parkable(bg, f.root, f.be, f.slot("ben")); ok {
		t.Error("slot picking would park the question")
	}
	if _, err := f.assign("13", "ben"); err == nil || !strings.Contains(err.Error(), "question") {
		t.Errorf("assign --agent ben: %v, want a refusal that names the question", err)
	}
	if s := f.slot("ben"); !worker.HasQuestion(s) || s.HeldID() != "12" {
		t.Errorf("the question is gone: holds %s, event %+v", s.HeldID(), s.Event())
	}
}

// Status can be the only reader between a watch that returned the question and
// the next one: the rest it sees makes the later work a new turn.
func TestStatusRestLetsLaterWorkRetireQuestion(t *testing.T) {
	for native, wantRetired := range map[string]bool{"idle": true, "working": false} {
		t.Run(native, func(t *testing.T) {
			f := newMoveFx(t)
			h := &relayRoundHost{hostFake: f.host}
			f.ws.NewHost = func(host.Kind) host.Host { return h }
			f.env = f.env.WithWorkerEnv(f.ws)
			wait := func() worker.WaitResult {
				res, err := f.ws.Wait(bg, f.root, worker.WaitOpts{Slots: []string{"ben"}, Timeout: 30 * time.Millisecond})
				if err != nil {
					t.Fatal(err)
				}
				return res
			}
			if _, err := f.env.ReportSlot(bg, f.root, ReportOpts{Slot: "ben", Event: worker.EventQuestion, Body: "Which next?"}); err != nil {
				t.Fatal(err)
			}
			if res := wait(); res.Evidence != "Which next?" {
				t.Fatalf("delivery: %+v", res)
			}
			f.env.Snapshot = func(context.Context) ([]host.Agent, error) {
				return []host.Agent{{Name: "ben", Tab: f.slot("ben").PaneHandle(), Cwd: f.wt("ben"), Status: host.AgentStatus{State: native}}}, nil
			}
			if _, err := f.env.Status(bg, f.root); err != nil {
				t.Fatal(err)
			}
			f.host.status = "working"
			if res := wait(); !res.TimedOut {
				t.Fatalf("working slot woke the watch: %+v", res)
			}
			if got := !worker.HasQuestion(f.slot("ben")); got != wantRetired {
				t.Fatalf("retired = %v after a status read of %q, want %v", got, native, wantRetired)
			}
		})
	}
}
