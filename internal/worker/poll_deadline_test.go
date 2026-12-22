package worker

import (
	"context"
	"testing"
	"time"

	"github.com/l4ci/rota/internal/exitcode"
	"github.com/l4ci/rota/internal/gittest"
	"github.com/l4ci/rota/internal/host"
	"github.com/l4ci/rota/internal/tracker"
)

func TestWaitDeadlineInterruptsPollPauses(t *testing.T) {
	for _, tc := range []struct {
		name      string
		settle    time.Duration
		wantReads int
	}{
		{"between captures", 3 * time.Second, 1},
		{"between polls", 0, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := waitProject(t, 1, map[string]string{"w1": "w9:t1"})
			h := newWaitHost("tmux")
			h.set("w1", "working", host.AgentStatus{State: host.StatusWorking})
			reads := 0
			h.onCapture = func(string) { reads++ }
			e := envWith(h)
			e.Sleep, e.Now = nil, nil // Exercise the production timer.
			res, err := e.Wait(bg, dir, WaitOpts{Timeout: 100 * time.Millisecond, Settle: tc.settle})
			if err != nil || !res.TimedOut || reads != tc.wantReads {
				t.Fatalf("wait = %+v, %v, captures = %d", res, err, reads)
			}
			if res.Waited >= time.Second {
				t.Errorf("100ms deadline waited through the pause (%v)", res.Waited)
			}
			if tc.settle == 0 {
				if len(res.Slots) != 1 || res.Slots[0].State != StateBusy {
					t.Fatalf("missing last complete poll: %+v", res.Slots)
				}
			} else if len(res.Slots) != 0 {
				t.Fatalf("reported partial poll: %+v", res.Slots)
			}
		})
	}
}

func TestPollCancelledDuringSettleLeavesCompletionForRetry(t *testing.T) {
	dir := waitProject(t, 1, map[string]string{"w1": "w9:t1"})
	h := newWaitHost("tmux")
	h.set("w1", "ROTA-DONE w1 https://github.com/o/r/pull/42", host.AgentStatus{})
	ctx, cancel := context.WithCancel(bg)
	defer cancel()
	e := envWith(h)
	e.Sleep = func(time.Duration) { cancel() }
	before := ChangeCount(dir)
	result, err := e.Poll(ctx, dir, PollOpts{Settle: time.Second})
	if exitOf(err) != exitcode.ExitFailed || len(result.Slots) != 0 || ChangeCount(dir) != before {
		t.Fatalf("interrupted poll = %+v, %v, count %d -> %d", result, err, before, ChangeCount(dir))
	}
	result, err = envWith(h).Poll(bg, dir, PollOpts{})
	if err != nil || len(result.Slots) != 1 || result.Slots[0].State != StateDone || !result.Changed {
		t.Fatalf("retry = %+v, %v", result, err)
	}
}

func TestWaitCancelStopsStreamRetries(t *testing.T) {
	dir := waitProject(t, 1, map[string]string{"w1": "w9:t1"})
	h := newWaitHost("herdr")
	h.set("w1", "working", host.AgentStatus{State: host.StatusWorking})
	h.watchFn = func(n int) (host.Watch, error) {
		if n == 1 {
			return lostWatch{err: host.ErrStreamLost}, nil
		}
		return nil, host.ErrStreamLost
	}
	ctx, cancel := context.WithCancel(bg)
	defer cancel()
	e := envWith(watcherHost{h})
	e.Sleep = func(d time.Duration) {
		if d == time.Second {
			cancel() // First backoff after a failed subscription.
		}
	}
	res, err := e.Wait(ctx, dir, WaitOpts{Timeout: 5 * time.Second})
	if exitOf(err) != exitcode.ExitFailed || res.TimedOut || h.watches != 2 {
		t.Fatalf("cancelled retry = %+v, %v, subscriptions = %d", res, err, h.watches)
	}
}

type cancelListingForge struct {
	Forge
	cancel context.CancelFunc
}

func (f cancelListingForge) OpenPRs(ctx context.Context) ([]tracker.PR, error) {
	f.cancel()
	return nil, ctx.Err()
}

func TestPollCancelledDuringPRListing(t *testing.T) {
	dir := waitProject(t, 1, map[string]string{"w1": "w9:t1"})
	gittest.Run(t, dir, "remote", "add", "origin", "https://github.com/o/r.git")
	if _, err := UpdateSlot(dir, "w1", func(s *Slot) { s.SetBranch("w1") }); err != nil {
		t.Fatal(err)
	}
	h := newWaitHost("tmux")
	h.set("w1", "ROTA-DONE w1 "+ghURL, host.AgentStatus{})
	ctx, cancel := context.WithCancel(bg)
	defer cancel()
	e := envWith(h)
	e.Forge = func(string, string, tracker.Settings) (Forge, error) { return cancelListingForge{cancel: cancel}, nil }
	before := ChangeCount(dir)
	result, err := e.Poll(ctx, dir, PollOpts{})
	if ctx.Err() == nil || exitOf(err) != exitcode.ExitFailed || len(result.Slots) != 0 || ChangeCount(dir) != before {
		t.Fatalf("interrupted listing returned %+v, %v, count %d -> %d", result, err, before, ChangeCount(dir))
	}
	calls := 0
	e.Forge = func(string, string, tracker.Settings) (Forge, error) { return listCountForge{n: &calls}, nil }
	result, err = e.Poll(bg, dir, PollOpts{})
	if err != nil || !result.Changed || len(result.Slots) != 1 || result.Slots[0].State != StateDone || LoadRegistryTolerant(dir).Slot("w1").PR() != ghURL {
		t.Fatalf("retry = %+v, %v", result, err)
	}
}

type cancellingNotifier struct {
	*waitHost
	cancel context.CancelFunc
}

func (h cancellingNotifier) Capabilities() host.Capabilities {
	return host.Capabilities{Notifier: h}
}

func (h cancellingNotifier) Notify(context.Context, string, string) { h.cancel() }

func TestPollCancelledDuringNotificationLeavesRelayUnchanged(t *testing.T) {
	dir := waitProject(t, 2, map[string]string{"w1": "w9:t1", "w2": "w9:t2"})
	relayRaceSlot(t, dir, 1)
	h := newWaitHost("herdr")
	h.set("w1", relayEcho(1), host.AgentStatus{State: host.StatusWorking})
	h.set("w2", "ROTA-BLOCKED w2: which path?", host.AgentStatus{})
	ctx, cancel := context.WithCancel(bg)
	defer cancel()
	before := ChangeCount(dir)
	_, err := envWith(cancellingNotifier{h, cancel}).Poll(ctx, dir, PollOpts{})
	if exitOf(err) != exitcode.ExitFailed || ChangeCount(dir) != before || LoadRegistryTolerant(dir).Slot("w1").RelayMarkerSeen() {
		t.Fatalf("interrupted notification: %v, count %d -> %d", err, before, ChangeCount(dir))
	}
	res, err := envWith(h).Poll(bg, dir, PollOpts{})
	if err != nil || len(res.Slots) != 2 || res.Slots[1].State != StateBlocked || !LoadRegistryTolerant(dir).Slot("w1").RelayMarkerSeen() {
		t.Fatalf("retry = %+v, %v", res, err)
	}
}
