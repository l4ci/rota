package worker

import (
	"github.com/l4ci/rota/internal/stamp"
	"strings"
	"testing"
	"time"

	"github.com/l4ci/rota/internal/host"
)

func TestDecide(t *testing.T) {
	base := time.Date(2026, 10, 16, 12, 0, 0, 0, time.UTC)
	at := func(d time.Duration) string { return stamp.Format(base.Add(d)) }
	idle := PollRow{"w1", StateIdle, "static pane, no sentinel"}
	blocked := &Event{Seq: 1, Kind: EventBlocked, Body: "A or B?", TS: at(0)}
	done := &Event{Seq: 2, Kind: EventDone, Body: "https://github.com/o/r/pull/7", TS: at(0)}
	for _, c := range []struct {
		name       string
		ev         *Event
		row        PollRow
		lastChange time.Time
		want       PollRow
	}{
		{"no event reads the pane", nil, idle, base, idle},
		{"a blocked event beats a static pane", blocked, idle, base, PollRow{"w1", StateBlocked, "A or B?"}},
		{"a question reads as blocked", &Event{Seq: 1, Kind: EventQuestion, Body: "Which?", TS: at(0)}, idle, base, PollRow{"w1", StateBlocked, "Which?"}},
		{"a done event beats a static pane", done, idle, base, PollRow{"w1", StateDone, done.Body}},
		{"a done event with no PR still says done", &Event{Seq: 2, Kind: EventDone, TS: at(0)}, idle, base,
			PollRow{"w1", StateDone, noPREvidence}},
		{"a review reply reads as done", &Event{Seq: 3, Kind: EventReviewReply, Body: "u", TS: at(0)}, idle, base, PollRow{"w1", StateDone, "u"}},
		{"an unknown native state is not a pulse either", blocked, PollRow{"w1", StateUnknown, "x"}, base, PollRow{"w1", StateBlocked, "A or B?"}},
		{"a pane that moved after the event wins", blocked, PollRow{"w1", StateBusy, "pane changed between captures"}, base,
			PollRow{"w1", StateBusy, "pane changed between captures"}},
		{"an old DONE sentinel in scrollback loses to a newer blocked event", blocked, PollRow{"w1", StateDone, "https://github.com/o/r/pull/7"}, base,
			PollRow{"w1", StateBlocked, "A or B?"}},
		{"an old BLOCKED sentinel loses to a newer blocked event", blocked, PollRow{"w1", StateBlocked, "old question"}, base,
			PollRow{"w1", StateBlocked, "A or B?"}},
		{"a DONE sentinel keeps its PR over a done event", done, PollRow{"w1", StateDone, "https://github.com/o/r/pull/8"}, base,
			PollRow{"w1", StateDone, "https://github.com/o/r/pull/8"}},
		{"activity does not answer a question over old scrollback", blocked, PollRow{"w1", StateDone, "x"}, base.Add(time.Second),
			PollRow{"w1", StateBlocked, "A or B?"}},
		{"a dead session wins", done, PollRow{"w1", StateDead, "gone"}, base, PollRow{"w1", StateDead, "gone"}},
		{"a limit wins", blocked, PollRow{"w1", StateLimited, "l"}, base, PollRow{"w1", StateLimited, "l"}},
		{"a permission prompt wins", blocked, PollRow{"w1", StateNeedsPermission, "p"}, base, PollRow{"w1", StateNeedsPermission, "p"}},
		{"activity does not answer a standing question", blocked, idle, base.Add(time.Second), PollRow{"w1", StateBlocked, "A or B?"}},
		{"a completion older than the last change is ignored", done, idle, base.Add(time.Second), idle},
		{"an event with no stamp is ignored", &Event{Seq: 1, Kind: EventBlocked, Body: "x"}, idle, base, idle},
		{"a heartbeat never decides", &Event{Seq: 4, Kind: EventHeartbeat, TS: at(0)}, idle, base, idle},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := Decide(c.ev, c.row, c.lastChange); got != c.want {
				t.Errorf("Decide = %+v, want %+v", got, c.want)
			}
		})
	}
}

func TestSlotEventSeqSurvivesClear(t *testing.T) {
	s := NewSlot("w1", "b", "wt", "main", "")
	s.SetEvent(EventBlocked, "q", "2026-10-16T12:00:00Z")
	s.ClearEvent()
	if s.Event() != nil {
		t.Fatal("event not cleared")
	}
	s.SetEvent(EventBlocked, "q", "2026-10-16T12:00:05Z")
	if ev := s.Event(); ev.Seq != 2 {
		t.Errorf("seq = %d: an acknowledged event must never share an id with the next", ev.Seq)
	}
}

func TestDispatchClearsEvent(t *testing.T) {
	dir := waitProject(t, 1, map[string]string{"w1": "w9:t1"})
	if err := Update(dir, func(d *Doc) {
		d.Slot("w1").SetEvent(EventBlocked, "old question", "2026-10-16T12:00:00Z")
	}); err != nil {
		t.Fatal(err)
	}
	if err := recordDispatch(dir, "w1", "w9:t1", "42", "", nil, 0, "2026-10-16T12:05:00Z", ""); err != nil {
		t.Fatal(err)
	}
	s := LoadRegistryTolerant(dir).Slot("w1")
	if s.Event() != nil {
		t.Errorf("a stale event from the previous issue survived the dispatch: %+v", s.Event())
	}
	// Preparing a relay (no task) is not proof that its answer was sent.
	Update(dir, func(d *Doc) { d.Slot("w1").SetEvent(EventBlocked, "q", "2026-10-16T12:06:00Z") })
	if err := recordDispatch(dir, "w1", "w9:t1", "", "", nil, 0, "2026-10-16T12:07:00Z", ""); err != nil {
		t.Fatal(err)
	}
	if LoadRegistryTolerant(dir).Slot("w1").Event() == nil {
		t.Error("relay preparation erased the question before sending")
	}
}

func TestWaitReturnsAnEventOnceUntilTheNext(t *testing.T) {
	dir := waitProject(t, 1, map[string]string{"w1": "w9:t1"})
	send := func(body string) {
		if err := Update(dir, func(d *Doc) {
			s := d.Slot("w1")
			now := stamp.Format(time.Now())
			s.SetEvent(EventBlocked, body, now)
			s.MarkState("blocked", now)
			s.ClearSeen()
		}); err != nil {
			t.Fatal(err)
		}
	}
	h := newWaitHost("herdr")
	h.set("w1", "", host.AgentStatus{State: "idle"})
	e := envWith(watcherHost{h})

	send("A or B?")
	res, err := e.Wait(bg, dir, WaitOpts{})
	if err != nil || res.State != StateBlocked || res.Evidence != "A or B?" {
		t.Fatalf("first: %+v %v", res, err)
	}
	if res, err = e.Wait(bg, dir, WaitOpts{Timeout: 30 * time.Millisecond}); err != nil || !res.TimedOut {
		t.Fatalf("returned the same event twice: %+v %v", res, err)
	}
	// The same question again is a new event, so it is news again.
	send("A or B?")
	if res, err = e.Wait(bg, dir, WaitOpts{}); err != nil || res.State != StateBlocked {
		t.Fatalf("a new event of the same text: %+v %v", res, err)
	}
	if got := seenField(dir, "w1", "seen"); got != seenKey(StateBlocked, "A or B?")+"\t#2" {
		t.Errorf("seen = %q, want the key to carry the event seq", got)
	}
}

func TestWaitKeepsQuestionThroughSendingTurn(t *testing.T) {
	dir := waitProject(t, 1, map[string]string{"w1": "w9:t1"})
	if err := Update(dir, func(d *Doc) {
		s := d.Slot("w1")
		now := stamp.Format(time.Now())
		s.SetEvent(EventBlocked, "A or B?", now)
		s.MarkState("blocked", now)
	}); err != nil {
		t.Fatal(err)
	}
	h := newWaitHost("herdr")
	h.set("w1", "", host.AgentStatus{State: "idle"})
	e := envWith(watcherHost{h})
	if res, err := e.Wait(bg, dir, WaitOpts{Timeout: time.Second}); err != nil || res.Evidence != "A or B?" {
		t.Fatalf("deliver before resuming: %+v %v", res, err)
	}
	h.set("w1", "working...\n", host.AgentStatus{State: "working"}) // the sending turn is still running
	if res, err := e.Wait(bg, dir, WaitOpts{Timeout: 30 * time.Millisecond}); err != nil || !res.TimedOut {
		t.Fatalf("busy: %+v %v", res, err)
	}
	if !HasQuestion(LoadRegistryTolerant(dir).Slot("w1")) {
		t.Error("activity erased the unanswered question")
	}
	// Resting does not redeliver the question, but a newer report replaces it.
	h.set("w1", "", host.AgentStatus{State: "idle"})
	if res, err := e.Wait(bg, dir, WaitOpts{Timeout: 30 * time.Millisecond}); err != nil || !res.TimedOut {
		t.Fatalf("seen question woke again: %+v %v", res, err)
	}
	if _, err := UpdateSlot(dir, "w1", func(s *Slot) { s.SetEvent(EventDone, "new report", stamp.Format(time.Now())) }); err != nil {
		t.Fatal(err)
	}
	if res, err := e.Wait(bg, dir, WaitOpts{Timeout: time.Second}); err != nil || res.State != StateDone || res.Evidence != "new report" {
		t.Errorf("new report did not replace question: %+v %v", res, err)
	}
}

// AC-2 as the issue means it: an old ROTA-DONE in the pane, a relay, a rest,
// then a `--blocked` event. The wait must report the question, not the old PR.
func TestWaitReportsABlockedEventOverAnOldDoneSentinel(t *testing.T) {
	dir := waitProject(t, 1, map[string]string{"w1": "w9:t1"})
	if err := Update(dir, func(d *Doc) {
		s := d.Slot("w1")
		now := stamp.Format(time.Now())
		s.SetEvent(EventBlocked, "A or B?", now)
		s.MarkState("blocked", now)
		s.ClearSeen()
	}); err != nil {
		t.Fatal(err)
	}
	h := newWaitHost("herdr")
	h.set("w1", "ROTA-DONE w1 https://github.com/o/r/pull/7\n--- ORCHESTRATOR (round 1) ---\nplease fix\n", host.AgentStatus{State: "idle"})
	res, err := envWith(watcherHost{h}).Wait(bg, dir, WaitOpts{})
	if err != nil || res.State != StateBlocked || res.Evidence != "A or B?" {
		t.Fatalf("%+v %v, want BLOCKED with the question", res, err)
	}
	if got := LoadRegistryTolerant(dir).Slot("w1"); got.PR() != "" || got.State() != "blocked" {
		t.Errorf("slot = %s pr %q: the old PR was recorded", got.State(), got.PR())
	}
}

// A `worker send` after Wait started, while the pane was still busy, must be
// read by that wait once the pane rests.
func TestWaitSeesAnEventSentWhileItWaits(t *testing.T) {
	dir := waitProject(t, 1, map[string]string{"w1": "w9:t1"})
	h := newWaitHost("herdr")
	h.set("w1", "working...\n", host.AgentStatus{State: "working"})
	captures := 0
	h.onCapture = func(string) {
		captures++
		if captures != 2 {
			return
		}
		if err := Update(dir, func(d *Doc) {
			s := d.Slot("w1")
			now := stamp.Format(time.Now())
			s.SetEvent(EventBlocked, "A or B?", now)
			s.MarkState("blocked", now)
			s.ClearSeen()
		}); err != nil {
			t.Error(err)
		}
		h.mu.Lock()
		h.text["w1"], h.status["w1"] = "", host.AgentStatus{State: "idle"}
		h.mu.Unlock()
	}
	res, err := envWith(watcherHost{h}).Wait(bg, dir, WaitOpts{Timeout: 5 * time.Second})
	if err != nil || res.TimedOut || res.State != StateBlocked || res.Evidence != "A or B?" {
		t.Fatalf("%+v %v, want BLOCKED with the question", res, err)
	}
	if ev := LoadRegistryTolerant(dir).Slot("w1").Event(); ev == nil {
		t.Error("the event was killed by the pane read that raced it")
	}
}

// recordRow of a busy row read before an event arrived must not delete it.
func TestRecordRowKeepsAnEventNewerThanTheRead(t *testing.T) {
	s := NewSlot("w1", "b", "wt", "main", "h")
	s.MarkState("busy", "2026-10-16T12:00:00Z")
	read := slotTarget(s) // the snapshot the pane was read against: no event
	s.SetEvent(EventBlocked, "A or B?", "2026-10-16T12:00:05Z")
	skipped, err := recordRow(s, PollRow{"w1", StateBusy, "pane changed between captures"}, read, time.Now(), Registry{})
	if err != nil || !skipped {
		t.Fatalf("skipped=%v err=%v: a row read before the event must not be recorded", skipped, err)
	}
	if s.Event() == nil || s.State() != "busy" {
		t.Errorf("event %+v state %s", s.Event(), s.State())
	}
	// Delivery is not an answer; even a delivered question survives this read.
	s.SetSeen("blocked\tA or B?\t#1")
	read = slotTarget(s)
	if skipped, err = recordRow(s, PollRow{"w1", StateBusy, "pane changed between captures"}, read, time.Now(), Registry{}); err != nil || skipped {
		t.Fatalf("skipped=%v err=%v", skipped, err)
	}
	if !HasQuestion(s) {
		t.Error("activity erased a delivered question")
	}
}

// The live gap: `worker done` recorded the slot done before its PR existed, the
// pane is static with no sentinel, and the next wait re-recorded it as idle. The
// done event keeps it done, and the open-PR lookup by branch head still runs.
func TestWaitKeepsWorkerDoneOverAnIdlePane(t *testing.T) {
	w := newWorld(t, "")
	w.forge("listed", "1")
	if err := Update(w.dir, func(d *Doc) {
		s := d.Slot("w1")
		now := stamp.Format(time.Now())
		s.SetHandle("w9:t1")
		s.SetEvent(EventDone, "", now)
		s.MarkState("done", now)
		s.ClearSeen()
	}); err != nil {
		t.Fatal(err)
	}
	h := newWaitHost("herdr")
	h.set("w1", "", host.AgentStatus{State: "idle"})
	e := w.env(false)
	e.NewHost = func(host.Kind) host.Host { return watcherHost{h} }
	res, err := e.Wait(bg, w.dir, WaitOpts{})
	if err != nil {
		t.Fatal(err)
	}
	if res.State != StateDone || res.Evidence != ghURL || res.Note != missingSentinelNote {
		t.Errorf("%+v, want DONE with the PR found by branch head", res)
	}
	if got := LoadRegistryTolerant(w.dir).Slot("w1"); got.State() != "done" || got.PR() != ghURL {
		t.Errorf("slot = %s pr %q", got.State(), got.PR())
	}
}

func TestDecideSurfacesUnreadableEventTS(t *testing.T) {
	const bad = "2026-10-16 12:00"
	ev := &Event{Seq: 5, Kind: EventDone, TS: bad}
	row, used := decide(ev, PollRow{"w1", StateIdle, "static"}, time.Now())
	if !used || row.State != StateBlocked || !strings.Contains(row.Evidence, bad) || !strings.Contains(row.Evidence, "ts") {
		t.Errorf("decide = %+v, used %v; want a blocked row naming the ts", row, used)
	}
}

func TestRecordRowKeepsActiveAtParseableAfterBadEventTS(t *testing.T) {
	s := NewSlot("w1", "b", "wt", "main", "")
	s.SetEvent(EventDone, "x", "garbage")
	ev := s.Event()
	now := time.Date(2026, 10, 16, 12, 0, 0, 0, time.UTC)
	row := PollRow{"w1", StateBlocked, "unreadable ts"}
	if _, err := recordRow(s, row, pollTarget{name: "w1", ev: ev, evSeq: ev.Seq}, now, Registry{}); err != nil {
		t.Fatal(err)
	}
	if _, err := stamp.Parse(s.ActiveAt()); err != nil || s.ActiveAt() != stamp.Format(now) {
		t.Errorf("activeAt = %q, want %q", s.ActiveAt(), stamp.Format(now))
	}
}

func TestPollKeepsUndeliveredQuestionDuringOwnTurn(t *testing.T) {
	for _, kind := range []string{EventQuestion, EventBlocked} {
		t.Run(kind, func(t *testing.T) {
			dir := waitProject(t, 1, map[string]string{"w1": "w9:t1"})
			now := time.Now().UTC()
			if _, err := UpdateSlot(dir, "w1", func(s *Slot) {
				s.SetPR("https://github.com/o/r/pull/7")
				s.SetPRMerged(true)
				s.SetRelayPending(1, stamp.Format(now.Add(-time.Minute)))
				s.SetEvent(kind, "Which next?", stamp.Format(now))
				s.MarkState("blocked", stamp.Format(now))
			}); err != nil {
				t.Fatal(err)
			}
			h := newWaitHost("tmux")
			h.set("w1", "still finishing the send command", host.AgentStatus{State: "working"})
			e := mergedWaitEnv(t, dir, h)
			e.Now = func() time.Time { return now.Add(time.Second) }
			if _, err := e.Poll(bg, dir, PollOpts{Slot: "w1"}); err != nil {
				t.Fatal(err)
			}
			s := LoadRegistryTolerant(dir).Slot("w1")
			if s.Event() == nil || s.Event().Body != "Which next?" {
				t.Fatalf("own turn erased an undelivered question: state=%s event=%+v", s.State(), s.Event())
			}
			h.set("w1", "", host.AgentStatus{State: "idle"})
			res, err := e.Wait(bg, dir, WaitOpts{Timeout: time.Second})
			if err != nil || res.TimedOut || res.State != StateBlocked || res.Evidence != "Which next?" {
				t.Fatalf("resting question: %+v %v", res, err)
			}
		})
	}
}

func TestQuestionSurvivesEveryPollStateUntilAnswered(t *testing.T) {
	for _, tc := range []struct{ name, pane, native, want string }{
		{"permission", "Do you want to proceed?", "blocked", StateNeedsPermission},
		{"limited", "You've hit your limit\nAdd funds to continue\n", "idle", StateLimited},
		{"dead", "", "gone", StateDead},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := waitProject(t, 1, map[string]string{"w1": "w9:t1"})
			now := time.Now().UTC()
			if _, err := UpdateSlot(dir, "w1", func(s *Slot) {
				s.SetEvent(EventQuestion, "Which next?", stamp.Format(now))
				s.MarkState("blocked", stamp.Format(now))
			}); err != nil {
				t.Fatal(err)
			}
			h := newWaitHost("tmux")
			h.set("w1", tc.pane, host.AgentStatus{State: tc.native})
			e := envWith(h)
			e.Now = func() time.Time { return now.Add(time.Second) }
			res, err := e.Poll(bg, dir, PollOpts{Slot: "w1"})
			if err != nil || res.Slots[0].State != tc.want {
				t.Fatalf("poll: %+v %v", res, err)
			}
			news, _, err := TakeQuestion(dir, nil)
			if err != nil || news == nil || news.Evidence != "Which next?" {
				t.Fatalf("%s made question undeliverable: %+v %v", tc.name, news, err)
			}
		})
	}
}
