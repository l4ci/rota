package roundwatch

import (
	"context"
	"testing"
	"time"

	"github.com/l4ci/rota/internal/roundtick"
)

// fakeLanding runs until left reads of Running have passed; negative means
// until it is cancelled.
type fakeLanding struct {
	left      int
	cancelled bool
	settles   int
}

func (l *fakeLanding) Running() bool {
	if l.cancelled || l.left == 0 {
		return false
	}
	l.left--
	return true
}
func (l *fakeLanding) Cancel() { l.cancelled = true }
func (l *fakeLanding) Settle() roundtick.Result {
	l.settles++
	return roundtick.Result{Did: []roundtick.Action{{Action: roundtick.ActionMerge, Target: "#9"}}}
}

func watchWith(t *testing.T, ctx context.Context, l *fakeLanding, wait func(time.Duration) (*SlotNews, error), ticks ...func() (roundtick.Result, error)) (AutopilotResult, int) {
	t.Helper()
	fc := &fakeClock{now: time.Unix(0, 0)}
	calls := 0
	res, err := RunAutopilot(ctx, fc.env(wait, empty, empty), Opts{Heartbeat: time.Hour, Poll: time.Minute}, AutopilotOpts{
		Tick: func() (roundtick.Result, error) {
			f := ticks[min(calls, len(ticks)-1)]
			calls++
			return f()
		},
		Poll: time.Minute, Landing: l,
	})
	if err != nil {
		t.Fatal(err)
	}
	return res, calls
}

func quietWait(time.Duration) (*SlotNews, error) { return nil, nil }

func landingTick(items ...roundtick.Item) func() (roundtick.Result, error) {
	return func() (roundtick.Result, error) {
		return roundtick.Result{Landing: &roundtick.Landing{ID: "1"}, New: items, NeedsYou: items}, nil
	}
}

// AC-3: a watch that returns to report leaves the landing to the next one.
func TestWatchReportsAndLeavesTheLandingRunning(t *testing.T) {
	l := &fakeLanding{left: -1}
	res, _ := watchWith(t, context.Background(), l, quietWait, landingTick(roundtick.Item{Kind: "awaiting-review", Target: "dana"}))
	if res.Reason != ReasonChange || len(res.Tick.New) != 1 || res.Tick.Landing == nil {
		t.Fatalf("res %+v", res)
	}
	if l.cancelled || l.settles != 0 {
		t.Fatalf("the report touched the landing: %+v", l)
	}
}

// The end of a landing wakes the loop, also when it falls between the tick and
// the wait's baseline.
func TestWatchTicksWhenTheLandingEnds(t *testing.T) {
	for _, left := range []int{0, 2} {
		l := &fakeLanding{left: left}
		merged := roundtick.Item{Kind: "gate-failed", Target: "ben"}
		res, calls := watchWith(t, context.Background(), l, quietWait, landingTick(), func() (roundtick.Result, error) {
			return roundtick.Result{New: []roundtick.Item{merged}}, nil
		})
		if res.Reason != ReasonChange || calls != 2 {
			t.Fatalf("left %d: reason %s after %d ticks, want the outcome on the second", left, res.Reason, calls)
		}
	}
}

// AC-5: an interrupt stops the landing and reports what it did.
func TestInterruptedWatchCancelsTheLanding(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	l := &fakeLanding{left: -1}
	res, _ := watchWith(t, ctx, l, func(time.Duration) (*SlotNews, error) { cancel(); return nil, nil }, landingTick())
	if res.Reason != ReasonInterrupt || !l.cancelled || l.settles != 1 {
		t.Fatalf("reason %s landing %+v", res.Reason, l)
	}
	if len(res.Tick.Did) != 1 || res.Tick.Landing != nil {
		t.Fatalf("tick %+v, want the outcome and no running landing", res.Tick)
	}
}

// AC-5: a wind-down waits for the running landing and does not cancel it.
func TestStoppedWatchWaitsForTheLanding(t *testing.T) {
	l := &fakeLanding{left: 3}
	res, _ := watchWith(t, context.Background(), l, quietWait, func() (roundtick.Result, error) { return roundtick.Result{}, roundtick.ErrStopped })
	if res.Reason != ReasonStopped || l.cancelled || l.left != 0 || l.settles != 1 {
		t.Fatalf("reason %s landing %+v", res.Reason, l)
	}
	if res.Tick == nil || len(res.Tick.Did) != 1 {
		t.Fatalf("tick %+v, want the outcome", res.Tick)
	}
}

// Without train fill a merge does not wake the orchestrator; the watch still
// reports it when it returns, once.
func TestQuietMergeIsReportedWhenTheWatchReturns(t *testing.T) {
	merged := func() (roundtick.Result, error) {
		return roundtick.Result{Did: []roundtick.Action{{Action: roundtick.ActionMerge, Target: "#7"}}}, nil
	}
	res, _ := watchWith(t, context.Background(), &fakeLanding{}, quietWait, merged, func() (roundtick.Result, error) { return roundtick.Result{}, nil })
	if res.Reason != ReasonHeartbeat || len(res.Tick.Did) != 1 || res.Tick.Did[0].Target != "#7" {
		t.Fatalf("reason %s tick %+v", res.Reason, res.Tick)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	res, _ = watchWith(t, ctx, &fakeLanding{}, func(time.Duration) (*SlotNews, error) { cancel(); return nil, nil }, merged)
	if n := len(res.Tick.Did); n != 2 { // its own merge and the settled one
		t.Fatalf("interrupted: did %+v", res.Tick.Did)
	}
}
