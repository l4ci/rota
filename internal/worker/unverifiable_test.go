package worker

import (
	"context"
	"errors"
	"fmt"
	"github.com/l4ci/rota/internal/git"
	"github.com/l4ci/rota/internal/gittest"
	"github.com/l4ci/rota/internal/ledger"
	"github.com/l4ci/rota/internal/stamp"
	"github.com/l4ci/rota/internal/tracker"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/l4ci/rota/internal/host"
)

// unreadableHost fails every pane read with err, like a herdr that answers
// `agent get` but cannot read the pane.
type unreadableHost struct {
	*fakeHost
	err error
}

func (u unreadableHost) Capabilities() host.Capabilities { return host.CapabilitiesOf(u) }
func (u unreadableHost) ReadPane(context.Context, string, string, int) (host.PaneRead, error) {
	return host.PaneRead{Text: "", History: true, Unwrapped: true}, u.err
}

func TestClassifyUnverifiableHostStatus(t *testing.T) {
	for _, reason := range []string{host.ReasonHostUnreachable, host.ReasonStaleHandle, host.ReasonPaneUnreadable} {
		native := host.AgentStatus{State: host.StatusUnverifiable, Reason: reason}
		if st, ev := ClassifyFor("", "  claude ready\n> \n", false, 60, native); st != "UNVERIFIABLE" || ev != reason {
			t.Errorf("%v: %s %q, want UNVERIFIABLE %q", native, st, ev, reason)
		}
	}
	// A printed sentinel is still read.
	if st, _ := ClassifyFor("", "ROTA-DONE w1 https://github.com/o/r/pull/9\n", false, 60, host.AgentStatus{State: host.StatusUnverifiable, Reason: "host-unreachable"}); st != StateDone {
		t.Errorf("sentinel under unverifiable: %s", st)
	}
}

func TestPollRecordsUnverifiableWithItsReason(t *testing.T) {
	dir, f := pollRegistry(t, "herdr")
	f.panes["w1"] = []string{"x\n", "x\n"}
	f.status["w1"] = host.AgentStatus{State: host.StatusUnverifiable, Reason: "stale-handle"}
	res, err := envWith(f).Poll(bg, dir, PollOpts{Lines: 60, Slot: "w1"})
	if err != nil || len(res.Slots) != 1 || res.Slots[0] != (PollRow{"w1", "UNVERIFIABLE", "stale-handle"}) {
		t.Fatalf("%+v %v", res, err)
	}
	if got := slotField(t, dir, "w1", "state"); got != "unverifiable" {
		t.Errorf("state = %s, want unverifiable", got)
	}
	// The reason is the slot's own field: status and reclaim read it, and it
	// does not ride on `seen`, which is the wait's already-returned marker.
	if got := slotField(t, dir, "w1", "reason"); got != "stale-handle" {
		t.Errorf("reason = %s", got)
	}
	if got := slotField(t, dir, "w1", "seen"); got != "<null>" {
		t.Errorf("seen = %s, must stay empty for an unverifiable slot", got)
	}
}

func TestPollReadsAFailedPaneRead(t *testing.T) {
	for name, tc := range map[string]struct {
		native string
		err    error
		want   PollRow
	}{
		"idle agent, unreadable pane":      {"idle", errors.New("read failed"), PollRow{"w1", "UNVERIFIABLE", "pane-unreadable"}},
		"no status, unreadable pane":       {"", errors.New("read failed"), PollRow{"w1", "UNVERIFIABLE", "pane-unreadable"}},
		"a dialog the host reports":        {"blocked", errors.New("read failed"), PollRow{"w1", "NEEDS-PERMISSION", "herdr: agent blocked on a dialog — answer it in the slot's tab, or widen round.commands.claude"}},
		"a working agent the host reports": {"working", errors.New("read failed"), PollRow{"w1", "BUSY", "herdr: agent working"}},
		"a window the host says is gone":   {"", fmt.Errorf("window: %w", host.ErrPaneGone), PollRow{"w1", "DEAD", "herdr: no agent in the slot's tab — the session exited"}},
	} {
		t.Run(name, func(t *testing.T) {
			dir, f := pollRegistry(t, "herdr")
			f.status["w1"] = host.AgentStatus{State: tc.native}
			res, err := envWith(unreadableHost{f, tc.err}).Poll(bg, dir, PollOpts{Lines: 60, Slot: "w1"})
			if err != nil || len(res.Slots) != 1 || res.Slots[0] != tc.want {
				t.Fatalf("%+v %v, want %+v", res, err, tc.want)
			}
		})
	}
}

func TestWaitKeepsWaitingThroughAnUnverifiableSlotAndRecordsIt(t *testing.T) {
	dir := waitProject(t, 1, map[string]string{"w1": "w9:t1"})
	h := newWaitHost("herdr")
	h.set("w1", "", host.AgentStatus{State: host.StatusUnverifiable, Reason: "host-unreachable"})
	e := envWith(watcherHost{h})
	for i := 0; i < 2; i++ {
		res, err := e.Wait(bg, dir, WaitOpts{Timeout: 60 * time.Millisecond})
		if err != nil || !res.TimedOut {
			t.Fatalf("an unverifiable slot is not news: %+v %v", res, err)
		}
	}
	if got := seenField(dir, "w1", "state"); got != "unverifiable" {
		t.Errorf("state = %q: status and reclaim read the registry, not the wait", got)
	}
	if got := seenField(dir, "w1", "reason"); got != "host-unreachable" {
		t.Errorf("reason = %q", got)
	}
	if got := seenField(dir, "w1", "seen"); got != "" {
		t.Errorf("seen = %q: the reason must not be rewritten into the returned marker", got)
	}
	h.set("w1", "working...\n", host.AgentStatus{State: "working"})
	if res, err := e.Wait(bg, dir, WaitOpts{Timeout: 60 * time.Millisecond}); err != nil || !res.TimedOut {
		t.Fatalf("%+v %v", res, err)
	}
	if got := seenField(dir, "w1", "state"); got != "busy" {
		t.Errorf("state = %q after the host answered again", got)
	}
	if got := seenField(dir, "w1", "reason"); got != "" {
		t.Errorf("reason = %q survived the recovery", got)
	}
}

// Persistent contact loss must reach the orchestrator once (like a stalled
// report); the first minutes stay quiet.
func TestWaitReturnsALongUnverifiableSlotOnce(t *testing.T) {
	dir := waitProject(t, 1, map[string]string{"w1": "w9:t1"})
	h := newWaitHost("herdr")
	h.set("w1", "", host.AgentStatus{State: host.StatusUnverifiable, Reason: "host-unreachable"})
	e := envWith(watcherHost{h})
	after := 30 * time.Minute
	// The slot was busy for a long time. That is not time spent out of contact.
	if _, err := UpdateSlot(dir, "w1", func(s *Slot) {
		s.Raw().Set("activeAt", stamp.Format(e.Now().Add(-40*time.Minute)))
	}); err != nil {
		t.Fatal(err)
	}
	if res, err := e.Wait(bg, dir, WaitOpts{Timeout: 60 * time.Millisecond, UnverifiableAfter: after}); err != nil || !res.TimedOut {
		t.Fatalf("the first minutes are quiet: %+v %v", res, err)
	}
	if err := Update(dir, func(d *Doc) { // contact has been lost for 40 minutes
		d.Slot("w1").Raw().Set("activeAt", stamp.Format(e.Now().Add(-40*time.Minute)))
	}); err != nil {
		t.Fatal(err)
	}
	res, err := e.Wait(bg, dir, WaitOpts{Timeout: time.Second, UnverifiableAfter: after})
	if err != nil || res.State != StateUnverifiable || res.Evidence != "host-unreachable" {
		t.Fatalf("past the threshold: %+v %v", res, err)
	}
	if res, err = e.Wait(bg, dir, WaitOpts{Timeout: 60 * time.Millisecond, UnverifiableAfter: after}); err != nil || !res.TimedOut {
		t.Fatalf("returned twice: %+v %v", res, err)
	}
}

// A herdr slot that is unverifiable emits no status event, so an indefinite
// wait blocked on events must still come due when the threshold passes.
func TestWaitOnEventsReturnsAnUnverifiableSlotWhenItComesDue(t *testing.T) {
	dir := waitProject(t, 1, map[string]string{"w1": "w9:t1"})
	h := newWaitHost("herdr") // never emits
	h.set("w1", "", host.AgentStatus{State: host.StatusUnverifiable, Reason: "stale-handle"})
	e := envWith(watcherHost{h})
	// A clock that starts at its first read, which is the wait's own: a
	// scheduler stall between the registry write and the wait cannot make the
	// slot overdue before the event wait begins.
	base := time.Date(2026, 10, 2, 15, 4, 5, 0, time.UTC)
	var first sync.Once
	var began time.Time
	e.Now = func() time.Time {
		first.Do(func() { began = time.Now() })
		return base.Add(time.Since(began))
	}
	if err := Update(dir, func(d *Doc) {
		s := d.Slot("w1")
		s.Raw().Set("state", "unverifiable")
		s.Raw().Set("reason", "stale-handle")
		s.Raw().Set("activeAt", stamp.Format(base.Add(-1*time.Second))) // due in about a second
	}); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	res, err := e.Wait(bg, dir, WaitOpts{Timeout: 20 * time.Second, UnverifiableAfter: 2 * time.Second})
	if err != nil || res.State != StateUnverifiable || res.Evidence != "stale-handle" || res.Source != SourceEvent && res.Source != SourcePoll {
		t.Fatalf("%+v %v", res, err)
	}
	if took := time.Since(start); took > 5*time.Second {
		t.Errorf("returned after %s: the event wait was not bounded by the deadline", took)
	}
}

// flakyStatusHost answers its first Status call as unverifiable and every
// later one as set: one probe lost contact, the next one did not.
type flakyStatusHost struct {
	watcherHost
	mu    sync.Mutex
	calls int
	lost  string // what the pane reads until contact is back
}

func (f *flakyStatusHost) ReadPane(ctx context.Context, slot, handle string, lines int) (host.PaneRead, error) {
	read, err := f.watcherHost.ReadPane(ctx, slot, handle, lines)
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.calls == 0 {
		read.Text = f.lost
	}
	return read, err
}

func (f *flakyStatusHost) Capabilities() host.Capabilities { return host.CapabilitiesOf(f) }
func (f *flakyStatusHost) Status(ctx context.Context, slot, handle string) host.AgentStatus {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	if f.calls == 1 {
		return host.AgentStatus{State: host.StatusUnverifiable, Reason: "host-unreachable"}
	}
	return f.watcherHost.Status(ctx, slot, handle)
}

const lostAfter = 30 * time.Minute

// lostSlot is a slot out of contact for longer than lostAfter, whose host
// answers again on the second probe with the given native status.
func lostSlot(t *testing.T, text string, native host.AgentStatus, before func(*Slot)) (string, *flakyStatusHost, Env) {
	t.Helper()
	dir := waitProject(t, 1, map[string]string{"w1": "w9:t1"})
	h := &flakyStatusHost{watcherHost: watcherHost{newWaitHost("herdr")}}
	h.set("w1", text, native)
	e := envWith(h)
	if err := Update(dir, func(d *Doc) {
		s := d.Slot("w1")
		if before != nil {
			before(s)
		}
		s.Raw().Set("state", "unverifiable")
		s.Raw().Set("activeAt", stamp.Format(e.Now().Add(-40*time.Minute)))
	}); err != nil {
		t.Fatal(err)
	}
	return dir, h, e
}

// #5369 AC-3: a slot one probe reports unverifiable past the threshold is
// probed again before the wait returns it; a live second read ends it.
func TestWaitProbesAnOverdueUnverifiableSlotAgainBeforeReturningIt(t *testing.T) {
	dir, h, e := lostSlot(t, "working...\n", working, nil)
	res, err := e.Wait(bg, dir, WaitOpts{Timeout: 200 * time.Millisecond, UnverifiableAfter: lostAfter})
	if err != nil || !res.TimedOut {
		t.Fatalf("one lost probe was reported: %+v %v", res, err)
	}
	if h.calls < 2 {
		t.Errorf("status probed %d times, want a second probe before reporting", h.calls)
	}
}

// The second probe's row and what it proves about the question belong together:
// a returned question that the live pane still shows is neither news nor answered.
func TestWaitSecondProbeKeepsAReturnedQuestion(t *testing.T) {
	ask := func(s *Slot) {
		s.SetEvent(EventQuestion, "Which next?", stamp.Format(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)))
		s.markEvent("returned", true)
	}
	for name, text := range map[string]string{"idle": "", "asked line": askedLine} {
		t.Run(name, func(t *testing.T) {
			dir, h, e := lostSlot(t, text, resting, ask)
			res, err := e.Wait(bg, dir, WaitOpts{Timeout: 200 * time.Millisecond, UnverifiableAfter: lostAfter})
			if err != nil || !res.TimedOut {
				t.Errorf("a returned question woke the wait again: %+v %v", res, err)
			}
			if h.calls < 2 {
				t.Errorf("status probed %d times, want a second probe", h.calls)
			}
			if s := LoadRegistryTolerant(dir).Slot("w1"); !HasQuestion(s) || s.Event().Body != "Which next?" {
				t.Errorf("the open question is gone: %+v", s.Event())
			}
		})
	}
	t.Run("new sentinel", func(t *testing.T) {
		dir, h, e := lostSlot(t, "ROTA-DONE w1 "+newPRURL+"\n", resting, ask)
		res, err := e.Wait(bg, dir, WaitOpts{Timeout: 5 * time.Second, UnverifiableAfter: lostAfter})
		if err != nil || res.State != StateDone || res.Evidence != newPRURL {
			t.Errorf("a new done must wake the wait: %+v %v", res, err)
		}
		if h.calls < 2 {
			t.Errorf("status probed %d times, want a second probe", h.calls)
		}
		if HasQuestion(LoadRegistryTolerant(dir).Slot("w1")) {
			t.Error("a new done did not retire the question")
		}
	})
}

// The outage a live read ended is over in the registry too, also when that read
// is no news. Else the next outage inherits the old start and is due at once.
func TestWaitEndsAnOutageOnAReturnedQuestion(t *testing.T) {
	dir, h, e := lostSlot(t, askedLine, resting, func(s *Slot) {
		s.SetEvent(EventQuestion, "Which next?", stamp.Format(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)))
		s.markEvent("returned", true)
	})
	quiet := func(when string) {
		t.Helper()
		res, err := e.Wait(bg, dir, WaitOpts{Timeout: 100 * time.Millisecond, UnverifiableAfter: lostAfter})
		if err != nil || !res.TimedOut {
			t.Fatalf("%s: %+v %v, want no news", when, res, err)
		}
	}
	quiet("contact back")
	if s := LoadRegistryTolerant(dir).Slot("w1"); s.State() != "blocked" || !HasQuestion(s) || !s.Event().Returned {
		t.Errorf("state = %q, event %+v, want blocked by the returned question", s.State(), s.Event())
	}
	h.set("w1", "", host.AgentStatus{State: host.StatusUnverifiable, Reason: "host-unreachable"})
	quiet("a new short outage")
}

// A done that ends the outage as news still enters the round ledger: the row must
// not be recorded before the wake compares it with the state it replaces.
func TestWaitLedgersADoneThatEndsAnOutage(t *testing.T) {
	dir, _, e := lostSlot(t, "ROTA-DONE w1 "+newPRURL+"\n", resting, nil)
	res, err := e.Wait(bg, dir, WaitOpts{Timeout: 5 * time.Second, UnverifiableAfter: lostAfter})
	if err != nil || res.State != StateDone {
		t.Fatalf("%+v %v, want the done", res, err)
	}
	entries, err := ledger.Load(dir)
	if err != nil || !slices.ContainsFunc(entries, func(x ledger.Entry) bool { return x.Kind == ledger.KindDone && x.Slot == "w1" }) {
		t.Errorf("no done entry for w1: %+v %v", entries, err)
	}
}

// A done or idle slot whose PR is merged is no news, but its outage ends. A
// failed lookup leaves the row undecided, so the slot must stay watched: a
// recorded idle would drop it from the next wait.
func TestWaitEndsAnOutageOnASettledSlot(t *testing.T) {
	const pr = "https://github.com/o/r/pull/9"
	for name, tc := range map[string]struct {
		text  string
		forge Forge
		want  string
	}{
		"done, merged":        {"ROTA-DONE w1 " + pr + "\n", stateForge{state: "MERGED"}, "done"},
		"idle, merged":        {"finished\n", stateForge{state: "MERGED"}, "idle"},
		"done, lookup failed": {"ROTA-DONE w1 " + pr + "\n", errForge{}, "unverifiable"},
	} {
		t.Run(name, func(t *testing.T) {
			dir, _, e := lostSlot(t, tc.text, resting, func(s *Slot) { s.SetPR(pr) })
			gittest.Run(t, dir, "remote", "add", "origin", "https://github.com/o/r.git")
			e.Forge = func(string, string, tracker.Settings) (Forge, error) { return tc.forge, nil }
			e.Git = func(ctx context.Context, d string, args ...string) (git.Result, error) {
				if len(args) >= 2 && args[0] == "remote" && args[1] == "get-url" {
					return git.Result{Stdout: "https://github.com/o/r.git\n"}, nil
				}
				return git.Exec(ctx, d, args...)
			}
			res, err := e.Wait(bg, dir, WaitOpts{Timeout: 200 * time.Millisecond, UnverifiableAfter: lostAfter})
			if err != nil || !res.TimedOut {
				t.Fatalf("%+v %v, want no news", res, err)
			}
			if got := LoadRegistryTolerant(dir).Slot("w1").State(); got != tc.want {
				t.Errorf("state = %q, want %q", got, tc.want)
			}
		})
	}
}

// A slot that owes a relay report stays watched after an outage, although its
// recorded PR is merged and its pane rests: a recorded idle would hide the answer.
func TestWaitKeepsWatchingAPendingRelayAfterAnOutage(t *testing.T) {
	sent := time.Now()
	dir, h, _ := lostSlot(t, "finished\n", resting, func(s *Slot) {
		s.SetPR("https://github.com/o/r/pull/9")
		s.AppendRelay(newRelayEntry(27, sent, "REVIEW"))
		s.SetRelayPending(1, stamp.Format(sent))
	})
	e := mergedWaitEnv(t, dir, h)
	o := WaitOpts{Timeout: 200 * time.Millisecond, UnverifiableAfter: lostAfter}
	if res, err := e.Wait(bg, dir, o); err != nil || !res.TimedOut {
		t.Fatalf("%+v %v, want no news", res, err)
	}
	if s := LoadRegistryTolerant(dir).Slot("w1"); s.State() != "busy" || s.RelayPending() != 1 {
		t.Errorf("state = %q, pending relay = %d, want busy and 1", s.State(), s.RelayPending())
	}
	h.set("w1", relayEcho(1)+"ROTA-DONE w1 "+newPRURL+"\n", resting)
	o.Timeout = 5 * time.Second
	if res, err := e.Wait(bg, dir, o); err != nil || res.State != StateDone || res.Evidence != newPRURL {
		t.Errorf("the answer to the relay is lost: %+v %v", res, err)
	}
}

// A pane that moves during the second probe under an idle status sends no event
// when it rests, so the wait must classify it again by itself (#211).
func TestWaitRechecksAPaneThatMovedOnTheSecondProbe(t *testing.T) {
	dir, h, e := lostSlot(t, "", resting, nil)
	captures := 0
	h.onCapture = func(string) {
		if captures++; captures == 4 { // the second probe's second read
			h.set("w1", "finished\n", resting)
		}
	}
	res, err := e.Wait(bg, dir, WaitOpts{Timeout: 2 * time.Second, UnverifiableAfter: lostAfter})
	if err != nil || res.State != StateIdle || res.Source != SourcePoll {
		t.Errorf("want IDLE from a re-check, got %+v %v", res, err)
	}
}

// A relay line only the first probe saw was still seen in this pass.
func TestWaitSecondProbeKeepsASeenRelayLine(t *testing.T) {
	dir, h, e := lostSlot(t, "scrolled past it\n", working, nil)
	relayRaceSlot(t, dir, 1)
	if err := Update(dir, func(d *Doc) {
		s := d.Slot("w1")
		s.Raw().Set("state", "unverifiable")
		s.Raw().Set("activeAt", stamp.Format(e.Now().Add(-40*time.Minute)))
	}); err != nil {
		t.Fatal(err)
	}
	h.lost = relayEcho(1)
	if res, err := e.Wait(bg, dir, WaitOpts{Timeout: 200 * time.Millisecond, UnverifiableAfter: lostAfter}); err != nil || !res.TimedOut {
		t.Fatalf("%+v %v", res, err)
	}
	if h.calls < 2 || !LoadRegistryTolerant(dir).Slot("w1").RelayMarkerSeen() {
		t.Errorf("after %d probes the seen relay line was not recorded", h.calls)
	}
}
