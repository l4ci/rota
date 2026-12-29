package worker

import (
	"fmt"
	"testing"

	"github.com/l4ci/rota/internal/host"

	"github.com/l4ci/rota/internal/gittest"
)

// TestClassifyBlockedBeforeRelayIsNotBlocked pins #1096: a relay that answers a
// ROTA-BLOCKED question lands under that line, which stays in the pane. The
// question predates the relay, so the slot is not blocked until the worker
// prints a blocked line after it.
func TestClassifyBlockedBeforeRelayIsNotBlocked(t *testing.T) {
	relay := "--- ORCHESTRATOR (round 29) ---\n[ORCHESTRATOR RELAY — forwarded.]\n[relay 1]\n\nUse option 1.\n\n"
	pane := "● ROTA-BLOCKED ben: which option?\n\n" + relay
	for i := 0; i < 2; i++ { // two watch ticks over the same scrollback
		if st, ev := ClassifyFor("", pane, false, 60, host.AgentStatus{State: "idle"}); st == StateBlocked {
			t.Fatalf("tick %d: answered question read as blocked: %s %q", i, st, ev)
		}
	}
	// A different question after the relay is reported.
	other := pane + "● thinking\n● ROTA-BLOCKED ben: another question\n"
	if st, ev := ClassifyFor("", other, false, 60, host.AgentStatus{State: "idle"}); st != StateBlocked || ev != "another question" {
		t.Errorf("new question: %s %q", st, ev)
	}
	// The worker re-asking the same question after the relay is blocked again.
	again := pane + "● ROTA-BLOCKED ben: which option?\n"
	if st, ev := ClassifyFor("", again, false, 60, host.AgentStatus{State: "idle"}); st != StateBlocked || ev != "which option?" {
		t.Errorf("re-asked question: %s %q", st, ev)
	}
}

// TestDispatchRelayAnswersBlockedSlot pins #1096: a relay to a blocked slot
// drops the blocked event and marks the slot busy.
func TestDispatchRelayAnswersBlockedSlot(t *testing.T) {
	dir := gittest.Project(t, `{}`)
	goInit(t, dir, InitOpts{Slots: 1, Base: "main"})
	f := tmuxFake()
	e := envWith(f)
	if _, err := e.Dispatch(bg, dir, DispatchOpts{Slot: "w1", BodyFile: writeBrief(t, "task\n"), Task: "T1"}); err != nil {
		t.Fatal(err)
	}
	if _, err := UpdateSlot(dir, "w1", func(s *Slot) {
		s.SetEvent(EventBlocked, "which option?", "2026-10-02T15:00:00Z")
		s.MarkState(StateBlocked, "2026-10-02T15:00:00Z")
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Dispatch(bg, dir, DispatchOpts{Slot: "w1", BodyFile: writeBrief(t, "use 1\n"), Relay: true}); err != nil {
		t.Fatal(err)
	}
	s := LoadRegistryTolerant(dir).Slot("w1")
	if s.State() != "busy" || s.Event() != nil {
		t.Errorf("after the relay: state %q, event %+v", s.State(), s.Event())
	}
}

func TestRefusedRelayKeepsStandingQuestion(t *testing.T) {
	for _, refusal := range []error{host.ErrDialogOpen, host.ErrDraftOnPrompt} {
		t.Run(refusal.Error(), func(t *testing.T) {
			dir := gittest.Project(t, `{}`)
			goInit(t, dir, InitOpts{Slots: 1, Base: "main"})
			h := tmuxFake()
			e := envWith(h)
			if _, err := e.Dispatch(bg, dir, DispatchOpts{Slot: "w1", Task: "T1", BodyFile: writeBrief(t, "task")}); err != nil {
				t.Fatal(err)
			}
			if _, err := UpdateSlot(dir, "w1", func(s *Slot) {
				s.SetEvent(EventQuestion, "Which next?", "2026-10-02T15:00:00Z")
				s.MarkState("blocked", "2026-10-02T15:00:00Z")
			}); err != nil {
				t.Fatal(err)
			}
			h.sendErr = refusal
			if _, err := e.DispatchRelay(bg, dir, DispatchOpts{Slot: "w1", Relay: true, BodyFile: writeBrief(t, "answer")}); err == nil {
				t.Fatal("expected refusal")
			}
			news, _, err := TakeQuestion(dir, nil)
			if err != nil || news == nil || news.Evidence != "Which next?" {
				t.Fatalf("refusal erased question: %+v %v", news, err)
			}
			h.sendErr = nil
			if _, err := e.DispatchRelay(bg, dir, DispatchOpts{Slot: "w1", Relay: true, BodyFile: writeBrief(t, "answer")}); err != nil {
				t.Fatal(err)
			}
			if ev := LoadRegistryTolerant(dir).Slot("w1").Event(); ev != nil {
				t.Fatalf("successful relay kept question: %+v", ev)
			}
		})
	}
}

func TestRelayDoesNotRetireANewerQuestion(t *testing.T) {
	dir := gittest.Project(t, `{}`)
	goInit(t, dir, InitOpts{Slots: 1, Base: "main"})
	h := tmuxFake()
	e := envWith(h)
	if _, err := e.Dispatch(bg, dir, DispatchOpts{Slot: "w1", Task: "T1", BodyFile: writeBrief(t, "task")}); err != nil {
		t.Fatal(err)
	}
	if _, err := UpdateSlot(dir, "w1", func(s *Slot) { s.SetEvent(EventQuestion, "First?", "2026-10-02T15:00:00Z") }); err != nil {
		t.Fatal(err)
	}
	h.onSend = func() {
		if _, err := UpdateSlot(dir, "w1", func(s *Slot) { s.SetEvent(EventQuestion, "Second?", "2026-10-02T15:01:00Z") }); err != nil {
			t.Error(err)
		}
	}
	if _, err := e.DispatchRelay(bg, dir, DispatchOpts{Slot: "w1", Relay: true, BodyFile: writeBrief(t, "answer first")}); err != nil {
		t.Fatal(err)
	}
	news, _, err := TakeQuestion(dir, nil)
	if err != nil || news == nil || news.Evidence != "Second?" {
		t.Fatalf("newer question lost during relay: %+v %v", news, err)
	}
}

func TestReleaseRetiresQuestion(t *testing.T) {
	s := NewSlot("w1", "b", "wt", "main", "h")
	s.SetEvent(EventQuestion, "Which?", "2026-10-02T15:00:00Z")
	s.SetSeen("delivered")
	s.Release("2026-10-02T15:01:00Z")
	if HasQuestion(s) || s.Seen() != "" {
		t.Fatalf("released question retained: event=%+v seen=%q", s.Event(), s.Seen())
	}
}

func TestCoreRelayRetryAnswersOnlyItsOriginalQuestion(t *testing.T) {
	for _, newer := range []bool{false, true} {
		t.Run(fmt.Sprint("newer=", newer), func(t *testing.T) {
			dir := gittest.Project(t, `{"round":{"dispatch":"herdr-core"}}`)
			goInit(t, dir, InitOpts{Slots: 1, Base: "main"})
			h := &fakeHost{receipts: true, name: host.HerdrCore}
			e := envWith(h)
			if _, err := e.Dispatch(bg, dir, DispatchOpts{Slot: "w1", Task: "T1", BodyFile: writeBrief(t, "task")}); err != nil {
				t.Fatal(err)
			}
			if _, err := UpdateSlot(dir, "w1", func(s *Slot) { s.SetEvent(EventQuestion, "First?", "2026-10-02T15:00:00Z") }); err != nil {
				t.Fatal(err)
			}
			o := DispatchOpts{Slot: "w1", Relay: true, BodyFile: writeBrief(t, "answer first")}
			h.sendErr = host.ErrDeliveryUnknown
			if _, err := e.DispatchRelay(bg, dir, o); err == nil {
				t.Fatal("expected uncertain send")
			}
			if newer {
				if _, err := UpdateSlot(dir, "w1", func(s *Slot) { s.SetEvent(EventQuestion, "Second?", "2026-10-02T15:01:00Z") }); err != nil {
					t.Fatal(err)
				}
			}
			h.sendErr = nil
			if _, err := e.DispatchRelay(bg, dir, o); err != nil {
				t.Fatal(err)
			}
			s := LoadRegistryTolerant(dir).Slot("w1")
			if HasQuestion(s) != newer {
				t.Fatalf("retry retired the wrong question: newer=%v event=%+v", newer, s.Event())
			}
		})
	}
}
