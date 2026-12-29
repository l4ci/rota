package worker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/l4ci/rota/internal/exitcode"
	"github.com/l4ci/rota/internal/git"
	"github.com/l4ci/rota/internal/gittest"
	"github.com/l4ci/rota/internal/host"
	"github.com/l4ci/rota/internal/jsonx"
	"github.com/l4ci/rota/internal/tracker"
	"os"
	"strings"
	"sync"
	"testing"
	"time"
)

// waitHost is a host whose panes and native status the test steers. With
// events set it is also a host.Watcher; each value sent is one status change
// of the named slot.
type waitHost struct {
	*fakeHost
	mu      sync.Mutex
	text    map[string]string // pane text per slot, "" is a static idle pane
	events  chan string
	watched []host.WatchTarget
	watchOK error
	// watchFn, when set, supplies the Nth (1-based) subscription.
	watchFn func(n int) (host.Watch, error)
	watches int
	// steps run on each Capture of a slot, to script a pane that changes.
	onCapture func(slot string)
}

func (h *waitHost) ReadPane(_ context.Context, slot, _ string, _ int) (host.PaneRead, error) {
	if h.onCapture != nil {
		h.onCapture(slot)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	return host.PaneRead{Text: h.text[slot], History: true, Unwrapped: true}, nil
}

func (h *waitHost) Status(_ context.Context, slot, _ string) host.AgentStatus {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.status[slot]
}

func (h *waitHost) set(slot, text string, native host.AgentStatus) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.text[slot], h.status[slot] = text, native
}

type waitWatch struct{ h *waitHost }

func (w waitWatch) Next(ctx context.Context) (string, error) {
	select {
	case s, ok := <-w.h.events:
		if !ok {
			return "", fmt.Errorf("%w: closed", host.ErrStreamLost)
		}
		return s, nil
	case <-ctx.Done():
		return "", ctx.Err()
	}
}
func (waitWatch) Close() {}

// doneOnNext runs arm on its first Next, which arm answers with an event.
type doneOnNext struct {
	h   *waitHost
	arm func()
}

func (d doneOnNext) Next(ctx context.Context) (string, error) {
	d.arm()
	return waitWatch{d.h}.Next(ctx)
}
func (doneOnNext) Close() {}

// watcherHost adds Watch; tmux-style tests use waitHost alone.
type watcherHost struct{ *waitHost }

func (h watcherHost) Watch(_ context.Context, t []host.WatchTarget) (host.Watch, error) {
	h.watched = t
	h.waitHost.watched = t
	if h.watchFn != nil {
		h.waitHost.watches++
		return h.watchFn(h.waitHost.watches)
	}
	return waitWatch{h.waitHost}, h.watchOK
}

func newWaitHost(name host.Kind) *waitHost {
	f := tmuxFake()
	f.name = name
	f.status = map[string]host.AgentStatus{}
	return &waitHost{fakeHost: f, text: map[string]string{}, events: make(chan string, 8)}
}

func withHandles(t *testing.T, dir string, handles map[string]string) {
	t.Helper()
	if err := Update(dir, func(d *Doc) {
		for _, s := range d.Slots() {
			if h, ok := handles[s.Name()]; ok {
				s.SetHandle(h)
				s.MarkState("busy", "")
			} else {
				s.SetHandle("") // a slot never dispatched has no session
			}
		}
	}); err != nil {
		t.Fatal(err)
	}
}

func waitProject(t *testing.T, slots int, handles map[string]string) string {
	t.Helper()
	dir := gittest.Project(t, `{}`)
	goInit(t, dir, InitOpts{Slots: slots, Base: "main"})
	withHandles(t, dir, handles)
	return dir
}

func TestWaitReturnsASlotThatAlreadyNeedsAttention(t *testing.T) {
	dir := waitProject(t, 2, map[string]string{"w1": "w9:t1", "w2": "w9:t2"})
	h := newWaitHost("herdr")
	h.set("w1", "working...\n", host.AgentStatus{State: "working"})
	h.set("w2", "ROTA-BLOCKED w2: A or B?\n", host.AgentStatus{State: "idle"})
	res, err := envWith(watcherHost{h}).Wait(bg, dir, WaitOpts{Timeout: 5 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	if res.Slot != "w2" || res.State != StateBlocked || res.Evidence != "A or B?" || res.Source != SourceSnapshot {
		t.Errorf("%+v", res)
	}
	if len(h.watched) != 2 {
		t.Errorf("watched = %v, want both slots", h.watched)
	}
}

func TestWaitWakesOnAnEventAndReclassifies(t *testing.T) {
	dir := waitProject(t, 1, map[string]string{"w1": "w9:t1"})
	h := newWaitHost("herdr")
	h.set("w1", "working...\n", host.AgentStatus{State: "working"})
	go func() {
		time.Sleep(20 * time.Millisecond)
		h.events <- "w1" // status changed, but the pane still moves: nothing to return
		time.Sleep(20 * time.Millisecond)
		h.set("w1", "ROTA-DONE w1 https://github.com/o/r/pull/9\n", host.AgentStatus{State: "done"})
		h.events <- "w1"
	}()
	res, err := envWith(watcherHost{h}).Wait(bg, dir, WaitOpts{Timeout: 5 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	if res.Slot != "w1" || res.State != StateDone || res.Source != SourceEvent {
		t.Errorf("%+v", res)
	}
}

func TestWaitOnAHostWithoutEventsPollsUntilTheSlotChanges(t *testing.T) {
	dir := waitProject(t, 1, map[string]string{"w1": "w9:t1"})
	h := newWaitHost("tmux")
	n := 0
	h.onCapture = func(string) { // the pane moves for two classifications, then settles on ROTA-DONE
		n++
		if n <= 4 {
			h.set("w1", strings.Repeat("x", n)+"\n", host.AgentStatus{})
		} else {
			h.set("w1", "ROTA-DONE w1 rota-worker/w1\n", host.AgentStatus{})
		}
	}
	res, err := envWith(h).Wait(bg, dir, WaitOpts{Settle: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	if res.State != StateDone || res.Source != SourcePoll {
		t.Errorf("%+v", res)
	}
}

func TestWaitTimeoutIsAnAnswerWithTheSlotStates(t *testing.T) {
	dir := waitProject(t, 1, map[string]string{"w1": "w9:t1"})
	h := newWaitHost("herdr")
	h.set("w1", "working...\n", host.AgentStatus{State: "working"})
	res, err := envWith(watcherHost{h}).Wait(bg, dir, WaitOpts{Timeout: 30 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	if !res.TimedOut || len(res.Slots) != 1 || res.Slots[0].State != StateBusy {
		t.Errorf("%+v", res)
	}
}

func TestWaitSkipsHandlelessSlotsUnlessNamed(t *testing.T) {
	dir := waitProject(t, 2, map[string]string{"w2": "w9:t2"})
	h := newWaitHost("herdr")
	h.set("w2", "ROTA-DONE w2 x\n", host.AgentStatus{State: "done"})
	res, err := envWith(watcherHost{h}).Wait(bg, dir, WaitOpts{Timeout: 5 * time.Second})
	if err != nil || res.Slot != "w2" {
		t.Fatalf("%+v %v", res, err)
	}
	if len(h.watched) != 1 || h.watched[0].Slot != "w2" {
		t.Errorf("watched = %v", h.watched)
	}
	for _, name := range []string{"w1", "nope"} {
		_, err := envWith(watcherHost{h}).Wait(bg, dir, WaitOpts{Slots: []string{name}, Timeout: 5 * time.Second})
		if exitOf(err) != exitcode.ExitResolution {
			t.Errorf("named %s: %v, want exit 3", name, err)
		}
	}
}

func TestWaitDoesNotWatchSlotsRecordedIdle(t *testing.T) {
	dir := waitProject(t, 2, map[string]string{"w1": "rota:w1", "w2": "rota:w2"})
	Update(dir, func(d *Doc) { // w1 was polled idle, w2 is running
		d.Slot("w1").MarkState("idle", "")
	})
	h := newWaitHost("herdr")
	h.set("w2", "ROTA-DONE w2 x\n", host.AgentStatus{State: "done"})
	res, err := envWith(watcherHost{h}).Wait(bg, dir, WaitOpts{Timeout: 5 * time.Second})
	if err != nil || res.Slot != "w2" || len(h.watched) != 1 {
		t.Fatalf("%+v %v watched=%v", res, err, h.watched)
	}
	// Naming a slot watches it whatever its recorded state.
	h.set("w1", "ROTA-DONE w1 x\n", host.AgentStatus{State: "done"})
	if res, err = envWith(watcherHost{h}).Wait(bg, dir, WaitOpts{Slots: []string{"w1"}, Timeout: 5 * time.Second}); err != nil || res.Slot != "w1" {
		t.Errorf("named: %+v %v", res, err)
	}
}

func TestWaitWithNothingToWatchIsAResolutionError(t *testing.T) {
	dir := waitProject(t, 1, nil)
	_, err := envWith(newWaitHost("tmux")).Wait(bg, dir, WaitOpts{Timeout: 5 * time.Second})
	if exitOf(err) != exitcode.ExitResolution {
		t.Errorf("%v, want exit 3", err)
	}
}

func TestWaitHostFailuresAreUnavailable(t *testing.T) {
	dir := waitProject(t, 1, map[string]string{"w1": "w9:t1"})
	h := newWaitHost("herdr")
	h.watchOK = host.ErrUnsupportedHerdr
	if _, err := envWith(watcherHost{h}).Wait(bg, dir, WaitOpts{Timeout: 5 * time.Second}); exitOf(err) != exitcode.ExitUnavailable {
		t.Errorf("watch failure: %v, want exit 5", err)
	}
	h = newWaitHost("herdr")
	h.requireErr = errors.New("herdr is not installed")
	if _, err := envWith(watcherHost{h}).Wait(bg, dir, WaitOpts{Timeout: 5 * time.Second}); exitOf(err) != exitcode.ExitUnavailable {
		t.Errorf("not installed: %v, want exit 5", err)
	}
}

func TestWaitCancelIsNotATimeout(t *testing.T) {
	dir := waitProject(t, 1, map[string]string{"w1": "w9:t1"})
	h := newWaitHost("herdr")
	h.set("w1", "working\n", host.AgentStatus{State: "working"})
	ctx, cancel := context.WithCancel(bg)
	go func() { time.Sleep(20 * time.Millisecond); cancel() }()
	res, err := envWith(watcherHost{h}).Wait(ctx, dir, WaitOpts{Timeout: 5 * time.Second})
	if exitOf(err) != exitcode.ExitFailed || res.TimedOut {
		t.Errorf("%+v %v", res, err)
	}
}

// #211: herdr sends one event per status change and none after `done`. Just
// after a turn ends, herdr's `agent read --source recent-unwrapped` rebuilds
// scrollback, and two reads a moment apart can return different windows (one
// recorded read carried 34 more history lines and a different prompt line).
// The classification that follows the last event then sees "movement" and
// reads busy, and no further event ever re-classifies it. Events and panes are
// herdr 0.9.3's own, recorded in the live re-check of the slot's tab.
//
// The recorded panes end on the worker's `● ROTA-DONE` reply, which the
// classifier sees at once (#210), so the event itself settles that case. A
// worker that finishes without a sentinel is the case only the re-check can
// settle: the same panes with the reply line removed.
func TestWaitAfterTheLastEventRechecksAPaneThatMovedOnce(t *testing.T) {
	read := func(name string) string {
		b, err := os.ReadFile("testdata/wait-211/" + name)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	var statuses []string
	for _, line := range strings.Split(strings.TrimSpace(read("frames.jsonl")), "\n") {
		var f struct {
			Event string `json:"event"`
			Data  struct {
				Status string `json:"agent_status"`
			} `json:"data"`
		}
		if err := json.Unmarshal([]byte(line), &f); err != nil || f.Event != "pane.agent_status_changed" {
			t.Fatalf("bad frame %q", line)
		}
		statuses = append(statuses, f.Data.Status)
	}
	if strings.Join(statuses, ",") != "working,done" {
		t.Fatalf("frames = %v", statuses)
	}
	const reply = "● ROTA-DONE lr2 lr2/f01-add-a-hello-line-to\n"
	scrollback, settled := read("pane-scrollback-read.txt"), read("pane-settled.txt")
	if !strings.Contains(scrollback, reply) || !strings.Contains(settled, reply) {
		t.Fatal("the recorded panes should end on the worker's ROTA-DONE reply")
	}
	noReply := func(s string) string { return strings.Replace(s, reply, "", 1) }

	for _, c := range []struct {
		name                string
		scrollback, settled string
		state, source       string
	}{
		{"recorded, sentinel seen at the event", scrollback, settled, StateDone, SourceEvent},
		{"no sentinel, settled by the re-check", noReply(scrollback), noReply(settled), StateIdle, SourcePoll},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir := waitProject(t, 1, map[string]string{"w1": "w9:t1"})
			h := newWaitHost("herdr")
			h.set("w1", "✻ Working…\n", host.AgentStatus{State: statuses[0]})
			captures, armed := 0, false
			h.onCapture = func(string) {
				h.mu.Lock()
				defer h.mu.Unlock()
				if armed {
					captures++
					if captures == 1 {
						h.text["w1"] = c.scrollback // first capture after the done event
					} else {
						h.text["w1"] = c.settled // later reads agree; no event says so
					}
				} else {
					h.text["w1"] += "." // a working pane moves between captures
				}
			}
			// The done event arrives only once Wait is blocked on the stream,
			// i.e. after its first classification read the working pane. A
			// timer raced that read under load, and the snapshot answered first.
			h.watchFn = func(int) (host.Watch, error) {
				return doneOnNext{h, func() {
					h.mu.Lock()
					h.status["w1"], armed = host.AgentStatus{State: statuses[1]}, true
					h.mu.Unlock()
					h.events <- "w1"
				}}, nil
			}
			// A hang guard only: the wait returns the moment the re-check
			// settles, so a loaded machine costs nothing, where a tight
			// deadline cut the re-check short.
			res, err := envWith(watcherHost{h}).Wait(bg, dir, WaitOpts{Timeout: 30 * time.Second})
			if err != nil {
				t.Fatal(err)
			}
			if res.TimedOut || res.Slot != "w1" || res.State != c.state || res.Source != c.source {
				t.Fatalf("want %s via %s, got %+v", c.state, c.source, res)
			}
		})
	}
}

func seenField(dir, slot, key string) string {
	return jsonx.Str(LoadRegistryTolerant(dir).Slot(slot).Raw(), key)
}

func TestWaitRecordsWhatItReturned(t *testing.T) {
	dir := waitProject(t, 1, map[string]string{"w1": "w9:t1"})
	h := newWaitHost("herdr")
	url := "https://github.com/o/r/pull/7"
	h.set("w1", "ROTA-DONE w1 "+url+"\n", host.AgentStatus{State: "done"})
	if _, err := envWith(watcherHost{h}).Wait(bg, dir, WaitOpts{Timeout: 5 * time.Second}); err != nil {
		t.Fatal(err)
	}
	if got := seenField(dir, "w1", "state"); got != "done" {
		t.Errorf("state = %q", got)
	}
	if got := seenField(dir, "w1", "pr"); got != url {
		t.Errorf("pr = %q", got)
	}
	if got := seenField(dir, "w1", "seen"); got != seenKey(StateDone, url) {
		t.Errorf("seen = %q", got)
	}
}

// armedWatch tells the test the wait reached its watch, which it does only
// after a full classification pass, then blocks like blockWatch.
type armedWatch struct{ armed chan<- struct{} }

func (a armedWatch) Next(ctx context.Context) (string, error) {
	select {
	case a.armed <- struct{}{}:
	default:
	}
	<-ctx.Done()
	return "", ctx.Err()
}
func (armedWatch) Close() {}

// waitPassThenStop runs a wait until it has classified the slots once and
// parked on its watch, then interrupts it. A short Timeout cannot stand in:
// under load it expires before the first pass and the pass never happens.
func waitPassThenStop(t *testing.T, h *waitHost, e Env, dir string) {
	t.Helper()
	armed := make(chan struct{}, 1)
	h.watchFn = func(int) (host.Watch, error) { return armedWatch{armed}, nil }
	defer func() { h.watchFn = nil }()
	ctx, cancel := context.WithCancel(bg)
	defer cancel()
	done := make(chan error, 1)
	go func() { _, err := e.Wait(ctx, dir, WaitOpts{Timeout: 5 * time.Second}); done <- err }()
	select {
	case <-armed:
	case err := <-done:
		t.Fatalf("wait ended before parking on its watch: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("wait never parked on its watch")
	}
	cancel()
	<-done
}

func TestWaitDoesNotReturnTheSameArrivalTwice(t *testing.T) {
	dir := waitProject(t, 1, map[string]string{"w1": "w9:t1"})
	h := newWaitHost("herdr")
	h.set("w1", "ROTA-DONE w1 x\n", host.AgentStatus{State: "done"})
	e := envWith(watcherHost{h})
	if res, err := e.Wait(bg, dir, WaitOpts{Timeout: 5 * time.Second}); err != nil || res.State != StateDone {
		t.Fatalf("first: %+v %v", res, err)
	}
	res, err := e.Wait(bg, dir, WaitOpts{Timeout: 30 * time.Millisecond})
	if err != nil || !res.TimedOut {
		t.Fatalf("second: %+v %v, want a timeout", res, err)
	}
	// The slot goes busy, then reports again with new evidence: it is news.
	h.set("w1", "working...\n", host.AgentStatus{State: "working"})
	waitPassThenStop(t, h, e, dir)
	h.set("w1", "ROTA-DONE w1 y\n", host.AgentStatus{State: "done"})
	if res, err = e.Wait(bg, dir, WaitOpts{Timeout: 5 * time.Second}); err != nil || res.State != StateDone {
		t.Fatalf("third: %+v %v", res, err)
	}
}

// A prompt answered by typing in the pane re-arms nothing, so a second one
// that wait never saw go busy in between must still come back (#29 review).
func TestWaitReturnsPromptsAndNewQuestions(t *testing.T) {
	dir := waitProject(t, 1, map[string]string{"w1": "w9:t1"})
	h := newWaitHost("herdr")
	e := envWith(watcherHost{h})
	h.set("w1", "Do you want to proceed?\n", host.AgentStatus{State: "idle"})
	if res, err := e.Wait(bg, dir, WaitOpts{Timeout: 5 * time.Second}); err != nil || res.State != StateNeedsPermission {
		t.Fatalf("first prompt: %+v %v", res, err)
	}
	h.set("w1", "Allow bash to run go test?\n", host.AgentStatus{State: "idle"})
	if res, err := e.Wait(bg, dir, WaitOpts{Timeout: time.Second}); err != nil || res.State != StateNeedsPermission {
		t.Fatalf("second prompt, no busy between: %+v %v", res, err)
	}
	if got := seenField(dir, "w1", "seen"); got != "" {
		t.Errorf("a permission prompt is never remembered: seen = %q", got)
	}
	// A blocked worker comes back once per question.
	h.set("w1", "ROTA-BLOCKED w1: keep the old flag?\n", host.AgentStatus{State: "idle"})
	if res, err := e.Wait(bg, dir, WaitOpts{Timeout: 5 * time.Second}); err != nil || res.State != StateBlocked {
		t.Fatalf("first question: %+v %v", res, err)
	}
	if res, err := e.Wait(bg, dir, WaitOpts{Timeout: 30 * time.Millisecond}); err != nil || !res.TimedOut {
		t.Fatalf("same question again: %+v %v, want a timeout", res, err)
	}
	h.set("w1", "ROTA-BLOCKED w1: which default?\n", host.AgentStatus{State: "idle"})
	if res, err := e.Wait(bg, dir, WaitOpts{Timeout: time.Second}); err != nil || res.State != StateBlocked || res.Evidence != "which default?" {
		t.Fatalf("new question, no busy between: %+v %v", res, err)
	}
}

// `round watch` re-arms after every wake, so a prompt it already returned must
// not end the next watch (#3088): it comes back once the slot was seen busy in
// between. The prompt's evidence is generic, so a second prompt answered and
// re-asked between two polls is the accepted gap. DEAD stays news every time.
func TestWaitRememberPromptsReturnsAPromptOnce(t *testing.T) {
	dir := waitProject(t, 1, map[string]string{"w1": "w9:t1"})
	h := newWaitHost("herdr")
	e := envWith(watcherHost{h})
	o := WaitOpts{Timeout: 5 * time.Second, RememberPrompts: true}
	h.set("w1", "Do you want to proceed?\n", host.AgentStatus{State: "idle"})
	if res, err := e.Wait(bg, dir, o); err != nil || res.State != StateNeedsPermission {
		t.Fatalf("first prompt: %+v %v", res, err)
	}
	quiet := WaitOpts{Timeout: 30 * time.Millisecond, RememberPrompts: true}
	if res, err := e.Wait(bg, dir, quiet); err != nil || !res.TimedOut {
		t.Fatalf("same prompt again: %+v %v, want a timeout", res, err)
	}
	// The slot goes busy (answered), then shows the same prompt again: news.
	h.set("w1", "working...\n", host.AgentStatus{State: "working"})
	waitPassThenStop(t, h, e, dir)
	h.set("w1", "Do you want to proceed?\n", host.AgentStatus{State: "idle"})
	if res, err := e.Wait(bg, dir, o); err != nil || res.State != StateNeedsPermission {
		t.Fatalf("same prompt after busy: %+v %v", res, err)
	}
	// Without the option `round wait` still returns it every time.
	if res, err := e.Wait(bg, dir, WaitOpts{Timeout: time.Second}); err != nil || res.State != StateNeedsPermission {
		t.Fatalf("one-shot wait: %+v %v", res, err)
	}
}

// AC-3 (#3088): w1 stays on a prompt the watch already returned; w2 changing
// still wakes the next wait. The heartbeat's ClearPromptSeen then makes the
// unanswered prompt news again.
func TestWaitRememberPromptsOtherSlotStillWakes(t *testing.T) {
	dir := waitProject(t, 2, map[string]string{"w1": "w9:t1", "w2": "w9:t2"})
	h := newWaitHost("herdr")
	e := envWith(watcherHost{h})
	o := WaitOpts{Timeout: 5 * time.Second, RememberPrompts: true}
	h.set("w1", "Do you want to proceed?\n", host.AgentStatus{State: "idle"})
	h.set("w2", "working...\n", host.AgentStatus{State: "working"})
	if res, err := e.Wait(bg, dir, o); err != nil || res.Slot != "w1" || res.State != StateNeedsPermission {
		t.Fatalf("w1 prompt: %+v %v", res, err)
	}
	h.set("w2", "ROTA-DONE w2 x\n", host.AgentStatus{State: "done"})
	if res, err := e.Wait(bg, dir, o); err != nil || res.Slot != "w2" || res.State != StateDone {
		t.Fatalf("w2 change with w1 still prompting: %+v %v", res, err)
	}
	if err := ClearPromptSeen(dir); err != nil {
		t.Fatal(err)
	}
	if res, err := e.Wait(bg, dir, o); err != nil || res.Slot != "w1" || res.State != StateNeedsPermission {
		t.Fatalf("w1 prompt after the heartbeat clear: %+v %v", res, err)
	}
}

func TestDispatchAndPollClearSeen(t *testing.T) {
	dir := waitProject(t, 1, map[string]string{"w1": "w9:t1"})
	set := func() {
		UpdateSlot(dir, "w1", func(s *Slot) { s.MarkState("done", ""); s.SetSeen(seenKey(StateDone, "x")) })
	}
	set()
	if err := recordDispatch(dir, "w1", "w9:t1", "", "", nil, 0, "now", ""); err != nil {
		t.Fatal(err)
	}
	if got := seenField(dir, "w1", "seen"); got != seenKey(StateDone, "x") {
		t.Errorf("relay preparation changed delivery before sending = %q", got)
	}
	set()
	if err := recordDispatch(dir, "w1", "w9:t1", "#5", "", nil, 0, "now", ""); err != nil {
		t.Fatal(err)
	}
	if got := seenField(dir, "w1", "seen"); got != "" {
		t.Errorf("dispatch kept seen = %q", got)
	}
	// Poll recording a different state drops it; the same state keeps it.
	set()
	h := newWaitHost("herdr")
	h.set("w1", "ROTA-DONE w1 x\n", host.AgentStatus{State: "done"})
	if _, err := envWith(h).Poll(bg, dir, PollOpts{}); err != nil {
		t.Fatal(err)
	}
	if got := seenField(dir, "w1", "seen"); got != seenKey(StateDone, "x") {
		t.Errorf("poll of the same state dropped seen: %q", got)
	}
	h.set("w1", "ROTA-DONE w1 y\n", host.AgentStatus{State: "done"})
	if _, err := envWith(h).Poll(bg, dir, PollOpts{}); err != nil {
		t.Fatal(err)
	}
	if got := seenField(dir, "w1", "seen"); got != "" {
		t.Errorf("poll of a new done kept seen = %q", got)
	}
}

// A done held back by the relay echo gate reads busy, but the pane has not
// moved: it answers no event, for either writer of a pane's state.
func TestRecordRowKeepsTheEventOnARelayEchoRow(t *testing.T) {
	for evidence, wantKept := range map[string]bool{relayEchoEvidence: true, "pane is moving": false} {
		s := NewSlot("w1", "b", "", "main", "")
		s.SetEvent(EventHeartbeat, "testing", "2026-10-16T12:00:00Z")
		if _, err := recordRow(s, PollRow{"w1", StateBusy, evidence}, slotTarget(s), time.Now(), Registry{}); err != nil {
			t.Fatal(err)
		}
		if kept := s.Event() != nil; kept != wantKept {
			t.Errorf("%q: event kept = %v, want %v", evidence, kept, wantKept)
		}
	}
}

// #4749: a manual poll that reads a returned done as busy must not make the
// next watch return the same done, with or without the worker's done event.
// The poll still records busy; the watch that reads the done again writes it
// back. A new done after it is still news.
func TestPollFlickerThenWaitDoesNotReturnTheSameDone(t *testing.T) {
	const url = "https://github.com/o/r/pull/7"
	const done = "ROTA-DONE w1 " + url + "\n"
	for name, withEvent := range map[string]bool{"pane": false, "event": true} {
		t.Run(name, func(t *testing.T) {
			dir := waitProject(t, 1, map[string]string{"w1": "w9:t1"})
			h := newWaitHost("herdr")
			h.set("w1", done, host.AgentStatus{State: "done"})
			sendDone := func(at time.Duration) {
				if _, err := UpdateSlot(dir, "w1", func(s *Slot) {
					s.SetEvent(EventDone, url, time.Now().UTC().Add(at).Format("2006-01-02T15:04:05Z"))
				}); err != nil {
					t.Fatal(err)
				}
			}
			if withEvent {
				sendDone(time.Minute)
			}
			e := envWith(watcherHost{h})
			if res, err := e.Wait(bg, dir, WaitOpts{Timeout: 5 * time.Second}); err != nil || res.State != StateDone {
				t.Fatalf("first: %+v %v", res, err)
			}
			h.set("w1", "working...\n", host.AgentStatus{State: "working"})
			if _, err := e.Poll(bg, dir, PollOpts{}); err != nil {
				t.Fatal(err)
			}
			if got := LoadRegistryTolerant(dir).Slot("w1").State(); !IsBusy(got) {
				t.Fatalf("state after the busy poll = %q, want busy", got)
			}
			h.set("w1", done, host.AgentStatus{State: "done"})
			if res, err := e.Wait(bg, dir, WaitOpts{Timeout: 30 * time.Millisecond}); err != nil || !res.TimedOut {
				t.Fatalf("after the poll flicker: %+v %v, want a timeout", res, err)
			}
			if got := LoadRegistryTolerant(dir).Slot("w1").State(); !IsDone(got) {
				t.Errorf("state after the watch read the done again = %q, want done", got)
			}
			sendDone(2 * time.Minute)
			if res, err := e.Wait(bg, dir, WaitOpts{Timeout: 5 * time.Second}); err != nil || res.TimedOut || res.State != StateDone {
				t.Fatalf("new done event: %+v %v, want it returned", res, err)
			}
		})
	}
}

func TestSoloWaitReturnsAnArrivalOnce(t *testing.T) {
	dir := soloProject(t)
	setState(t, dir, "w1", "done")
	res, err := soloWait(dir, WaitOpts{Slots: []string{"w1"}, Timeout: 5 * time.Second})
	if err != nil || res.Slot != "w1" || res.State != "done" {
		t.Fatalf("first: %+v %v", res, err)
	}
	if res, err = soloWait(dir, WaitOpts{Slots: []string{"w1"}, Timeout: 5 * time.Second}); err != nil || !res.TimedOut {
		t.Fatalf("second: %+v %v, want timed out", res, err)
	}
}

// stateForge answers PRView with a fixed state; the rest of Forge is unused.
type stateForge struct {
	Forge
	state string
}

func (f stateForge) PRView(context.Context, int) (tracker.PRInfo, error) {
	return tracker.PRInfo{State: f.state}, nil
}

// A done slot whose PR is merged is not news: the orchestrator has nothing to
// review, so every re-armed watch would end at once on it (#327).
func TestWaitIgnoresADoneSlotWhoseRecordedPRIsMerged(t *testing.T) {
	for state, wantNews := range map[string]bool{"MERGED": false, "OPEN": true} {
		dir := waitProject(t, 1, map[string]string{"w1": "w9:t1"})
		gittest.Run(t, dir, "remote", "add", "origin", "https://github.com/o/r.git")
		if _, err := UpdateSlot(dir, "w1", func(s *Slot) { s.SetPR("https://github.com/o/r/pull/9") }); err != nil {
			t.Fatal(err)
		}
		h := newWaitHost("herdr")
		h.set("w1", "ROTA-DONE w1 https://github.com/o/r/pull/9\n", host.AgentStatus{State: "done"})
		e := envWith(watcherHost{h})
		e.Forge = func(string, string, tracker.Settings) (Forge, error) { return stateForge{state: state}, nil }
		// The origin lookup answers without running git: under a real git call
		// the Wait deadline could expire first, the lookup would fall back to
		// local, and the merged PR would read as unknown, hence as news.
		realGit := e.Git
		if realGit == nil {
			realGit = git.Exec
		}
		e.Git = func(ctx context.Context, d string, args ...string) (git.Result, error) {
			if len(args) >= 2 && args[0] == "remote" && args[1] == "get-url" {
				return git.Result{Stdout: "https://github.com/o/r.git\n"}, nil
			}
			return realGit(ctx, d, args...)
		}
		res, err := e.Wait(bg, dir, WaitOpts{Timeout: 30 * time.Millisecond})
		if err != nil {
			t.Fatal(err)
		}
		if got := !res.TimedOut; got != wantNews {
			t.Errorf("PR %s: news = %v, want %v (%+v)", state, got, wantNews, res)
		}
	}
}

// slowForge answers a PR lookup only when its context ends, as a forge that
// outlasts the Wait deadline does.
type slowForge struct{ Forge }

func (slowForge) PRView(ctx context.Context, _ int) (tracker.PRInfo, error) {
	<-ctx.Done()
	return tracker.PRInfo{}, ctx.Err()
}

// #1843: a lookup the Wait deadline cut short says nothing about the PR. The
// slot recorded its PR as "#225"; reading the cut lookup as "not merged" made
// the done slot news on every watch that happened to have a slow forge.
func TestWaitDoesNotReadADeadlineCutLookupAsAnOpenPR(t *testing.T) {
	dir := waitProject(t, 2, map[string]string{"w1": "w9:t1", "w2": "w9:t2"})
	gittest.Run(t, dir, "remote", "add", "origin", "https://github.com/o/r.git")
	previous := seenKey(StateBlocked, "earlier question")
	if _, err := UpdateSlot(dir, "w1", func(s *Slot) {
		s.SetPR("#225")
		s.SetSeen(previous)
	}); err != nil {
		t.Fatal(err)
	}
	h := newWaitHost("herdr")
	h.set("w1", "ROTA-DONE w1 #225\n", host.AgentStatus{State: "done"})
	h.set("w2", "ROTA-BLOCKED w2: which path?", host.AgentStatus{})
	e := envWith(watcherHost{h})
	e.Forge = func(string, string, tracker.Settings) (Forge, error) { return slowForge{}, nil }
	realGit := e.Git
	if realGit == nil {
		realGit = git.Exec
	}
	e.Git = func(ctx context.Context, d string, args ...string) (git.Result, error) {
		if len(args) >= 2 && args[0] == "remote" && args[1] == "get-url" {
			return git.Result{Stdout: "https://github.com/o/r.git\n"}, nil
		}
		return realGit(ctx, d, args...)
	}
	res, err := e.Wait(bg, dir, WaitOpts{Timeout: 100 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	if !res.TimedOut {
		t.Errorf("a lookup cut by the deadline returned the slot as news: %+v", res)
	}

	if got := LoadRegistryTolerant(dir).Slot("w1").Seen(); got != previous {
		t.Errorf("timeout changed the previous wake from %q to %q", previous, got)
	}
	if s := LoadRegistryTolerant(dir).Slot("w2"); !IsBusy(s.State()) || s.Seen() != "" {
		t.Errorf("timeout consumed w2: state=%q seen=%q", s.State(), s.Seen())
	}
	res, err = e.Wait(bg, dir, WaitOpts{Slots: []string{"w2"}, Timeout: time.Second})
	if err != nil || res.Slot != "w2" || res.State != StateBlocked {
		t.Fatalf("retry missed pending question: %+v, %v", res, err)
	}
}

// lostWatch is a subscription whose first Next reports the loss.
type lostWatch struct {
	err   error
	onGap func() // runs as the stream drops
}

func (w lostWatch) Next(context.Context) (string, error) {
	if w.onGap != nil {
		w.onGap()
	}
	return "", w.err
}
func (lostWatch) Close() {}

// blockWatch never delivers; Next ends with its context.
type blockWatch struct{}

func (blockWatch) Next(ctx context.Context) (string, error) { <-ctx.Done(); return "", ctx.Err() }
func (blockWatch) Close()                                   {}

// #510: events_lost and a closed stream re-subscribe instead of ending the
// wait, and a transition during the gap is read from current state, once.
func TestWaitResubscribesAfterALostStream(t *testing.T) {
	for name, cause := range map[string]error{
		"events_lost": fmt.Errorf("%w: events_lost", host.ErrStreamLost),
		"eof":         fmt.Errorf("%w: herdr closed the event stream", host.ErrStreamLost),
	} {
		t.Run(name, func(t *testing.T) {
			dir := waitProject(t, 1, map[string]string{"w1": "w9:t1"})
			h := newWaitHost("herdr")
			h.set("w1", "working\n", host.AgentStatus{State: "working"})
			h.watchFn = func(n int) (host.Watch, error) {
				if n == 1 {
					return lostWatch{cause, func() { h.set("w1", "ROTA-DONE w1 https://x/pr/1\n", host.AgentStatus{State: "idle"}) }}, nil // changes while disconnected
				}
				return blockWatch{}, nil
			}
			var errBuf strings.Builder
			e := envWith(watcherHost{h})
			e.Stderr = &errBuf
			res, err := e.Wait(bg, dir, WaitOpts{Timeout: 5 * time.Second})
			if err != nil || res.Slot != "w1" || res.State != StateDone {
				t.Fatalf("%+v %v", res, err)
			}
			if h.watches != 2 || errBuf.Len() != 0 {
				t.Errorf("watches = %d, stderr = %q; want one re-subscribe and silence", h.watches, errBuf.String())
			}
			// Reported once: the same state is not news on the next wait.
			again, err := e.Wait(bg, dir, WaitOpts{Timeout: 50 * time.Millisecond})
			if err != nil || !again.TimedOut {
				t.Errorf("second wait = %+v %v, want timed out", again, err)
			}
		})
	}
}

// Repeated loss falls back to the poll path, says so once, and never spins on
// the socket.
func TestWaitFallsBackToPollingAfterRepeatedLoss(t *testing.T) {
	dir := waitProject(t, 1, map[string]string{"w1": "w9:t1"})
	h := newWaitHost("herdr")
	h.set("w1", "working\n", host.AgentStatus{State: "working"})
	h.watchFn = func(n int) (host.Watch, error) {
		if n == 1 {
			return lostWatch{err: host.ErrStreamLost}, nil
		}
		return nil, errors.New("herdr socket: connection refused")
	}
	captures := 0
	h.onCapture = func(string) {
		if captures++; captures == 8 {
			h.set("w1", "ROTA-DONE w1 https://x/pr/1\n", host.AgentStatus{State: "idle"})
		}
	}
	var errBuf strings.Builder
	e := envWith(watcherHost{h})
	e.Stderr = &errBuf
	res, err := e.Wait(bg, dir, WaitOpts{Timeout: 5 * time.Second})
	if err != nil || res.State != StateDone || res.Source != SourcePoll {
		t.Fatalf("%+v %v", res, err)
	}
	if h.watches != 1+maxResubscribe {
		t.Errorf("watches = %d, want %d", h.watches, 1+maxResubscribe)
	}
	if n := strings.Count(errBuf.String(), "polling instead"); n != 1 {
		t.Errorf("fallback notice printed %d times: %q", n, errBuf.String())
	}
}

// #707: a dispatch that replaces a slot's session while a wait is classifying
// it must not leave the old pane's death on the new session.
func TestWaitIgnoresADeathReadFromAReplacedHandle(t *testing.T) {
	dir := waitProject(t, 1, map[string]string{"w1": "w9:old"})
	h := newWaitHost("herdr")
	h.set("w1", "", host.AgentStatus{State: host.StatusGone}) // the killed pane
	captures := 0
	h.onCapture = func(string) {
		captures++
		switch captures {
		case 1: // dispatch lands mid-classification: new handle, same pane read
			if err := recordDispatch(dir, "w1", "w9:new", "42", "", nil, 0, "2026-10-02T15:04:05Z", ""); err != nil {
				t.Error(err)
			}
		case 3: // the next classification reads the new, live session
			h.mu.Lock()
			h.text["w1"], h.status["w1"] = "working...\n", host.AgentStatus{State: "working"}
			h.mu.Unlock()
		}
	}
	res, err := envWith(watcherHost{h}).Wait(bg, dir, WaitOpts{Timeout: 30 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	if !res.TimedOut {
		t.Fatalf("a replaced session's death was reported: %+v", res)
	}
	if s := LoadRegistryTolerant(dir).Slot("w1"); s.State() != "busy" || s.Handle() != "w9:new" {
		t.Errorf("slot = %s on %s, want busy on w9:new", s.State(), s.Handle())
	}
}

// #4985: a stale-handle re-watch is not a lost stream. After the full budget
// of lost streams, a handle change must neither panic nor spend more budget.
func TestWaitStaleHandleRewatchAfterLostStreamsDoesNotPanic(t *testing.T) {
	dir := waitProject(t, 1, map[string]string{"w1": "w9:old"})
	h := newWaitHost("herdr")
	h.set("w1", "working\n", host.AgentStatus{State: "working"})
	h.watchFn = func(n int) (host.Watch, error) {
		if n <= maxResubscribe {
			return lostWatch{err: host.ErrStreamLost}, nil
		}
		// The last lost stream is replaced: the old pane is now gone.
		h.set("w1", "", host.AgentStatus{State: host.StatusGone})
		return blockWatch{}, nil
	}
	dispatched := false
	h.onCapture = func(string) {
		switch {
		case h.watches == maxResubscribe+1 && !dispatched:
			// A dispatch moves the slot to a new session while the old
			// pane's death is being read.
			dispatched = true
			if err := recordDispatch(dir, "w1", "w9:new", "42", "", nil, 0, "2026-10-02T15:04:05Z", ""); err != nil {
				t.Error(err)
			}
		case dispatched && h.watches > maxResubscribe+1: // after the stale re-watch
			h.set("w1", "working\n", host.AgentStatus{State: "working"})
		}
	}
	var errBuf strings.Builder
	e := envWith(watcherHost{h})
	e.Stderr = &errBuf
	res, err := e.Wait(bg, dir, WaitOpts{Timeout: 100 * time.Millisecond})
	if err != nil || !res.TimedOut {
		t.Fatalf("%+v %v", res, err)
	}
	if h.watches != maxResubscribe+2 {
		t.Errorf("watches = %d, want %d (one re-watch for the stale handle)", h.watches, maxResubscribe+2)
	}
	if errBuf.Len() != 0 {
		t.Errorf("stderr = %q, want silence: a stale handle is not a lost stream", errBuf.String())
	}
}

func TestPollIgnoresADeathReadFromAReplacedHandle(t *testing.T) {
	dir := waitProject(t, 1, map[string]string{"w1": "w9:old"})
	h := newWaitHost("herdr")
	h.set("w1", "", host.AgentStatus{State: host.StatusGone})
	var once sync.Once
	h.onCapture = func(string) {
		once.Do(func() {
			if err := recordDispatch(dir, "w1", "w9:new", "42", "", nil, 0, "2026-10-02T15:04:05Z", ""); err != nil {
				t.Error(err)
			}
		})
	}
	if _, err := envWith(watcherHost{h}).Poll(bg, dir, PollOpts{}); err != nil {
		t.Fatal(err)
	}
	if s := LoadRegistryTolerant(dir).Slot("w1"); s.State() != "busy" || s.Handle() != "w9:new" {
		t.Errorf("slot = %s on %s, want busy on w9:new", s.State(), s.Handle())
	}
}

// spawnProbe reads the registry at the moment the new session is spawned.
type spawnProbe struct {
	*fakeHost
	dir    string
	handle *string
}

func (p spawnProbe) Spawn(ctx context.Context, o host.SpawnOpts) (string, error) {
	*p.handle = LoadRegistryTolerant(p.dir).Slot(o.Slot).Handle()
	return p.fakeHost.Spawn(ctx, o)
}

// #707: between the kill and the new session's record, the registry must not
// hold the killed pane's handle, or a watch tick reads it as a dead slot.
func TestDispatchDropsTheKilledHandleBeforeSpawning(t *testing.T) {
	dir := waitProject(t, 1, map[string]string{"w1": "w9:old"})
	seen := "unset"
	h := spawnProbe{tmuxFake(), dir, &seen}
	if _, err := envWith(h).Dispatch(bg, dir, DispatchOpts{Slot: "w1", BodyFile: writeBrief(t, "task\n"), Task: "T1"}); err != nil {
		t.Fatal(err)
	}
	if seen != "" {
		t.Errorf("handle during spawn = %q, want none", seen)
	}
	if got := LoadRegistryTolerant(dir).Slot("w1").Handle(); got != "w9:t7" {
		t.Errorf("handle after dispatch = %q, want w9:t7", got)
	}
}

func (h watcherHost) Capabilities() host.Capabilities { return host.CapabilitiesOf(h) }

func (p spawnProbe) Capabilities() host.Capabilities { return host.CapabilitiesOf(p) }

func TestSoloWaitReturnsEachBlockedEventOnce(t *testing.T) {
	dir := soloProject(t)
	send := func() {
		if err := Update(dir, func(d *Doc) {
			s := d.Slot("w1")
			s.SetEvent(EventBlocked, "A or B?", "2026-10-16T12:00:00Z")
			s.MarkState("blocked", "")
			s.ClearSeen()
		}); err != nil {
			t.Fatal(err)
		}
	}
	send()
	w := WaitOpts{Slots: []string{"w1"}, Timeout: 5 * time.Second}
	if res, err := soloWait(dir, w); err != nil || res.State != "blocked" {
		t.Fatalf("first: %+v %v", res, err)
	}
	if res, err := soloWait(dir, w); err != nil || !res.TimedOut {
		t.Fatalf("the same event twice: %+v %v", res, err)
	}
	// A report clears seen today; a second event must be news even so, by its seq.
	Update(dir, func(d *Doc) { d.Slot("w1").SetEvent(EventBlocked, "C or D?", "2026-10-16T12:01:00Z") })
	if res, err := soloWait(dir, w); err != nil || res.State != "blocked" {
		t.Fatalf("second event: %+v %v", res, err)
	}
}

// errForge fails every PR lookup, as an auth or rate-limit error does.
type errForge struct{ Forge }

func (errForge) PRView(context.Context, int) (tracker.PRInfo, error) {
	return tracker.PRInfo{}, errors.New("rate limited")
}

// A lookup that fails with ctx alive says nothing about the PR: the done slot
// is not reported on that guess.
func TestWaitDoesNotReportADoneSlotWhenTheForgeErrors(t *testing.T) {
	dir := waitProject(t, 1, map[string]string{"w1": "w9:t1"})
	gittest.Run(t, dir, "remote", "add", "origin", "https://github.com/o/r.git")
	if _, err := UpdateSlot(dir, "w1", func(s *Slot) { s.SetPR("https://github.com/o/r/pull/9") }); err != nil {
		t.Fatal(err)
	}
	h := newWaitHost("herdr")
	h.set("w1", "ROTA-DONE w1 https://github.com/o/r/pull/9\n", host.AgentStatus{State: "done"})
	e := envWith(watcherHost{h})
	e.Forge = func(string, string, tracker.Settings) (Forge, error) { return errForge{}, nil }
	realGit := e.Git
	if realGit == nil {
		realGit = git.Exec
	}
	e.Git = func(ctx context.Context, d string, args ...string) (git.Result, error) {
		if len(args) >= 2 && args[0] == "remote" && args[1] == "get-url" {
			return git.Result{Stdout: "https://github.com/o/r.git\n"}, nil
		}
		return realGit(ctx, d, args...)
	}
	res, err := e.Wait(bg, dir, WaitOpts{Timeout: 100 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	if !res.TimedOut {
		t.Errorf("a failed lookup returned the slot as news: %+v", res)
	}
}

// #2058: a second done from the same slot for the same PR, after a bounce, is
// news even when no wait saw the slot busy in between and the pane still shows
// the first sentinel.
func TestWaitReturnsASecondDoneEventForTheSamePR(t *testing.T) {
	dir := waitProject(t, 1, map[string]string{"w1": "w9:t1"})
	h := newWaitHost("herdr")
	h.set("w1", "ROTA-DONE w1 https://github.com/o/r/pull/7\n", host.AgentStatus{State: "done"})
	e := envWith(watcherHost{h})
	if res, err := e.Wait(bg, dir, WaitOpts{Timeout: 5 * time.Second}); err != nil || res.State != StateDone {
		t.Fatalf("first: %+v %v", res, err)
	}
	if res, err := e.Wait(bg, dir, WaitOpts{Timeout: 30 * time.Millisecond}); err != nil || !res.TimedOut {
		t.Fatalf("quiet: %+v %v, want a timeout", res, err)
	}
	// The worker reports done again (bounce, fix, done) while the pane is unchanged.
	if _, err := UpdateSlot(dir, "w1", func(s *Slot) {
		s.SetEvent(EventDone, "done again", time.Now().UTC().Add(time.Minute).Format("2006-01-02T15:04:05Z"))
	}); err != nil {
		t.Fatal(err)
	}
	res, err := e.Wait(bg, dir, WaitOpts{Timeout: 5 * time.Second})
	if err != nil || res.TimedOut || res.State != StateDone {
		t.Fatalf("second done: %+v %v, want it returned", res, err)
	}
	if res, err = e.Wait(bg, dir, WaitOpts{Timeout: 30 * time.Millisecond}); err != nil || !res.TimedOut {
		t.Fatalf("third: %+v %v, want it reported once", res, err)
	}
}

// #3324: a parked done slot whose pane reads busy for one pass (a redraw, a
// scrollback read that differs) and then done again, with the same PR and no
// relay or new event, is not news: the watch re-armed hours apart must not
// wake on it again.
func TestWaitDoesNotWakeOnADoneSlotThatFlickersBusyOnTheSamePR(t *testing.T) {
	dir := waitProject(t, 1, map[string]string{"w1": "w9:t1"})
	h := newWaitHost("herdr")
	const done = "ROTA-DONE w1 https://github.com/o/r/pull/7\n"
	h.set("w1", done, host.AgentStatus{State: "done"})
	e := envWith(watcherHost{h})
	if res, err := e.Wait(bg, dir, WaitOpts{Timeout: 5 * time.Second}); err != nil || res.State != StateDone {
		t.Fatalf("first: %+v %v", res, err)
	}
	h.set("w1", "working...\n", host.AgentStatus{State: "working"})
	waitPassThenStop(t, h, e, dir)
	h.set("w1", done, host.AgentStatus{State: "done"})
	res, err := e.Wait(bg, dir, WaitOpts{Timeout: 30 * time.Millisecond})
	if err != nil || !res.TimedOut {
		t.Fatalf("after the flicker: %+v %v, want a timeout", res, err)
	}
}

// #2058: the done lands before any wait starts and nothing was seen yet: the
// first wait reports it.
func TestWaitReportsADoneRecordedBeforeTheWaitStarted(t *testing.T) {
	dir := waitProject(t, 1, map[string]string{"w1": "w9:t1"})
	h := newWaitHost("herdr")
	h.set("w1", "ROTA-DONE w1 https://github.com/o/r/pull/7\n", host.AgentStatus{State: "done"})
	if _, err := UpdateSlot(dir, "w1", func(s *Slot) {
		s.SetEvent(EventDone, "done", time.Now().UTC().Add(time.Minute).Format("2006-01-02T15:04:05Z"))
	}); err != nil {
		t.Fatal(err)
	}
	res, err := envWith(watcherHost{h}).Wait(bg, dir, WaitOpts{Timeout: 5 * time.Second})
	if err != nil || res.State != StateDone {
		t.Fatalf("%+v %v, want done", res, err)
	}
}

// #2058: a brief marked unsent (a Codex submit that was only slow) must not
// hide a done the worker recorded after the dispatch.
func TestWaitReportsDoneOverAStaleUnsentAlarm(t *testing.T) {
	dir := waitProject(t, 1, map[string]string{"w1": "w9:t1"})
	h := newWaitHost("herdr")
	h.set("w1", "ROTA-DONE w1 https://github.com/o/r/pull/7\n", host.AgentStatus{State: "done"})
	if _, err := UpdateSlot(dir, "w1", func(s *Slot) {
		s.SetUnsent(true)
		s.SetEvent(EventDone, "done", time.Now().UTC().Add(time.Minute).Format("2006-01-02T15:04:05Z"))
	}); err != nil {
		t.Fatal(err)
	}
	res, err := envWith(watcherHost{h}).Wait(bg, dir, WaitOpts{Timeout: 5 * time.Second})
	if err != nil || res.State != StateDone {
		t.Fatalf("%+v %v, want done over the unsent alarm", res, err)
	}
	if UnsentOf(t, dir) {
		t.Errorf("unsent still set after the worker reported")
	}
}

func UnsentOf(t *testing.T, dir string) bool {
	t.Helper()
	return LoadRegistryTolerant(dir).Slot("w1").Unsent()
}

// #3324: a done reported by the worker's event keys the seen record with the
// event's seq. The busy flicker clears that event, and the pane then reads the
// same done without it: the same arrival, not news.
func TestWaitDoesNotWakeOnADoneEventTheFlickerCleared(t *testing.T) {
	dir := waitProject(t, 1, map[string]string{"w1": "w9:t1"})
	h := newWaitHost("herdr")
	const done = "ROTA-DONE w1 https://github.com/o/r/pull/7\n"
	h.set("w1", done, host.AgentStatus{State: "done"})
	if _, err := UpdateSlot(dir, "w1", func(s *Slot) {
		s.SetEvent(EventDone, "https://github.com/o/r/pull/7", time.Now().UTC().Add(time.Minute).Format("2006-01-02T15:04:05Z"))
	}); err != nil {
		t.Fatal(err)
	}
	e := envWith(watcherHost{h})
	if res, err := e.Wait(bg, dir, WaitOpts{Timeout: 5 * time.Second}); err != nil || res.State != StateDone {
		t.Fatalf("first: %+v %v", res, err)
	}
	h.set("w1", "working...\n", host.AgentStatus{State: "working"})
	waitPassThenStop(t, h, e, dir)
	h.set("w1", done, host.AgentStatus{State: "done"})
	res, err := e.Wait(bg, dir, WaitOpts{Timeout: 30 * time.Millisecond})
	if err != nil || !res.TimedOut {
		t.Fatalf("after the flicker: %+v %v, want a timeout", res, err)
	}
}

// #3835: a slot recorded blocked (its event was returned as news) whose pane
// is working again must read busy in the registry too, or the round digest
// keeps printing "blocked (needs you)" while `worker poll` says busy.
func TestWaitRecordsABusyReadOverAStaleBlockedState(t *testing.T) {
	dir := waitProject(t, 1, map[string]string{"w1": "w9:t1"})
	h := newWaitHost("herdr")
	if err := Update(dir, func(d *Doc) {
		s := d.Slot("w1")
		s.SetEvent(EventBlocked, "A or B?", "2026-10-16T12:00:00Z")
		s.MarkState(StateBlocked, "2026-10-16T12:00:00Z")
		s.markEvent("returned", true)
	}); err != nil {
		t.Fatal(err)
	}
	h.set("w1", "working...\n", host.AgentStatus{State: "working"})
	e := envWith(watcherHost{h})
	if res, err := e.Wait(bg, dir, WaitOpts{Timeout: 30 * time.Millisecond}); err != nil || !res.TimedOut {
		t.Fatalf("wait: %+v %v, want a timeout", res, err)
	}
	if got := LoadRegistryTolerant(dir).Slot("w1").State(); !IsBusy(got) {
		t.Fatalf("stored state = %q, want busy", got)
	}
}

type redispatchForge struct {
	Forge
	replace func()
}

func (f redispatchForge) PRView(context.Context, int) (tracker.PRInfo, error) {
	f.replace()
	return tracker.PRInfo{State: "OPEN"}, nil
}

func TestWaitPreservesReplacementWakeDuringMergeLookup(t *testing.T) {
	dir := waitProject(t, 1, map[string]string{"w1": "w9:old"})
	gittest.Run(t, dir, "remote", "add", "origin", "https://github.com/o/r.git")
	if _, err := UpdateSlot(dir, "w1", func(s *Slot) {
		s.SetPR("#225")
		s.SetSeen(seenKey(StateBlocked, "old question"))
	}); err != nil {
		t.Fatal(err)
	}
	h := newWaitHost("herdr")
	h.set("w1", "ROTA-DONE w1 #225", host.AgentStatus{State: host.StatusDone})
	e := envWith(watcherHost{h})
	seen := seenKey(StateBlocked, "new question")
	e.Forge = func(string, string, tracker.Settings) (Forge, error) {
		return redispatchForge{replace: func() {
			if _, err := UpdateSlot(dir, "w1", func(s *Slot) {
				s.Dispatch("w9:new", "", "", "2026-10-02T15:04:05Z")
				s.SetSeen(seen)
			}); err != nil {
				t.Fatal(err)
			}
			h.set("w1", "ROTA-BLOCKED w1: new question", host.AgentStatus{})
		}}, nil
	}
	res, err := e.Wait(bg, dir, WaitOpts{Timeout: 200 * time.Millisecond})
	s := LoadRegistryTolerant(dir).Slot("w1")
	if err != nil || !res.TimedOut || s.Handle() != "w9:new" || s.Seen() != seen {
		t.Fatalf("replayed replacement wake: %+v, %v, handle %q seen %q", res, err, s.Handle(), s.Seen())
	}
}

func TestWaitRelayCompletionReplacesMergedPR(t *testing.T) {
	dir := waitProject(t, 1, map[string]string{"w1": "w9:t1"})
	relayRaceSlot(t, dir, 1)
	const reported = "https://github.com/o/r/pull/8"
	if _, err := UpdateSlot(dir, "w1", func(s *Slot) {
		s.SetPR("https://github.com/o/r/pull/7")
		s.SetPRMerged(true)
		s.SetEvent(EventDone, reported, time.Now().UTC().Add(time.Minute).Format(time.RFC3339))
	}); err != nil {
		t.Fatal(err)
	}
	h := newWaitHost("tmux")
	h.set("w1", relayEcho(1)+"ROTA-DONE w1 "+reported+"\n", host.AgentStatus{State: "idle"})
	res, err := mergedWaitEnv(t, dir, h).Wait(bg, dir, WaitOpts{Timeout: 100 * time.Millisecond})
	if err != nil || res.TimedOut || res.State != StateDone || res.Evidence != reported {
		t.Fatalf("new relay completion hidden by old merged PR: %+v %v", res, err)
	}
	s := LoadRegistryTolerant(dir).Slot("w1")
	if s.PR() != reported || s.RelayPending() != 0 {
		t.Fatalf("completion was not recorded: pr=%s pending=%d", s.PR(), s.RelayPending())
	}
}

func TestWaitReviewReplyAnswersPendingRelay(t *testing.T) {
	dir := waitProject(t, 1, map[string]string{"w1": "w9:t1"})
	relayRaceSlot(t, dir, 1)
	if _, err := UpdateSlot(dir, "w1", func(s *Slot) {
		s.SetEvent(EventReviewReply, "replied", time.Now().UTC().Add(time.Minute).Format(time.RFC3339))
	}); err != nil {
		t.Fatal(err)
	}
	h := newWaitHost("tmux")
	h.set("w1", relayEcho(1), host.AgentStatus{State: "idle"})
	res, err := envWith(h).Wait(bg, dir, WaitOpts{Timeout: 100 * time.Millisecond})
	if err != nil || res.TimedOut || res.State != StateDone || res.Evidence != "replied" {
		t.Fatalf("review reply held behind relay guard: %+v %v", res, err)
	}
}

// mergedWaitEnv puts the recorded PR behind a real forge boundary; prMerged
// alone is only a digest cache, not the proof Wait uses to settle a row.
func mergedWaitEnv(t *testing.T, dir string, h host.Host) Env {
	t.Helper()
	gittest.Run(t, dir, "remote", "add", "origin", "https://github.com/o/r.git")
	e := envWith(h)
	e.Forge = func(string, string, tracker.Settings) (Forge, error) { return stateForge{state: "MERGED"}, nil }
	e.Git = func(ctx context.Context, d string, args ...string) (git.Result, error) {
		if len(args) >= 2 && args[0] == "remote" && args[1] == "get-url" {
			return git.Result{Stdout: "https://github.com/o/r.git\n"}, nil
		}
		return git.Exec(ctx, d, args...)
	}
	return e
}

func TestWaitDoesNotReplayQuestionTakenDuringCapture(t *testing.T) {
	dir := waitProject(t, 1, map[string]string{"w1": "w9:t1"})
	if _, err := UpdateSlot(dir, "w1", func(s *Slot) { s.SetPR("https://github.com/o/r/pull/7") }); err != nil {
		t.Fatal(err)
	}
	h := newWaitHost("tmux")
	h.set("w1", "ROTA-DONE w1 https://github.com/o/r/pull/7\n", host.AgentStatus{State: "idle"})
	taken := false
	h.onCapture = func(string) {
		if taken {
			return
		}
		taken = true
		if _, err := UpdateSlot(dir, "w1", func(s *Slot) {
			at := time.Now().UTC().Format(time.RFC3339)
			s.SetEvent(EventQuestion, "Which next?", at)
			s.MarkState("blocked", at)
		}); err != nil {
			t.Fatal(err)
		}
		if news, _, err := TakeQuestion(dir, nil); err != nil || news == nil {
			t.Fatalf("other consumer: %+v %v", news, err)
		}
	}
	res, err := mergedWaitEnv(t, dir, h).Wait(bg, dir, WaitOpts{Timeout: 100 * time.Millisecond})
	if err != nil || !res.TimedOut {
		t.Fatalf("replayed question already returned by another consumer: %+v %v", res, err)
	}
}
