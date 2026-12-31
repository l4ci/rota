package roundwatch

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/l4ci/rota/internal/roundtick"
)

func autopilotRun(t *testing.T, trainFill bool, results ...roundtick.Result) (AutopilotResult, int) {
	t.Helper()
	fc := &fakeClock{now: time.Unix(0, 0)}
	env := fc.env(func(time.Duration) (*SlotNews, error) { return nil, nil }, empty, empty)
	calls := 0
	res, err := RunAutopilot(context.Background(), env, Opts{Heartbeat: 3 * time.Minute, Poll: time.Minute}, AutopilotOpts{
		Tick: func() (roundtick.Result, error) {
			r := results[min(calls, len(results)-1)]
			calls++
			return r, nil
		},
		TrainFill: trainFill,
		Poll:      time.Minute,
	})
	if err != nil {
		t.Fatal(err)
	}
	return res, calls
}

// #2412 AC-1: the wake reason comes from the tick result inside roundwatch.
func TestAutopilotWakesOnANewItem(t *testing.T) {
	res, calls := autopilotRun(t, false, roundtick.Result{New: []roundtick.Item{{Kind: "slot", Target: "ben"}}})
	if res.Reason != ReasonChange || res.Tick == nil || len(res.Tick.New) != 1 || calls != 1 {
		t.Fatalf("res=%+v calls=%d", res, calls)
	}
}

func TestAutopilotWakesOnAMergeOnlyUnderTrainFill(t *testing.T) {
	merged := roundtick.Result{Did: []roundtick.Action{{Action: "merge", Target: "#9"}}}
	if res, _ := autopilotRun(t, true, merged); res.Reason != ReasonChange {
		t.Fatalf("train fill on: %+v", res)
	}
	if res, _ := autopilotRun(t, false, merged); res.Reason != ReasonHeartbeat {
		t.Fatalf("train fill off must stay quiet until the heartbeat: %+v", res)
	}
}

func TestAutopilotStopsAndFailsAsTypedResults(t *testing.T) {
	fc := &fakeClock{now: time.Unix(0, 0)}
	env := fc.env(func(time.Duration) (*SlotNews, error) { return nil, nil }, empty, empty)
	gone := roundtick.ErrNoLease
	run := func(err error) AutopilotResult {
		res, rerr := RunAutopilot(context.Background(), env, Opts{Heartbeat: time.Minute, Poll: time.Minute}, AutopilotOpts{
			Tick: func() (roundtick.Result, error) { return roundtick.Result{}, err },
			Poll: time.Minute,
		})
		if rerr != nil {
			t.Fatal(rerr)
		}
		return res
	}
	if res := run(gone); res.Reason != ReasonStopped || res.Tick != nil || !errors.Is(res.StopErr, roundtick.ErrNoLease) {
		t.Fatalf("stop: %+v", res)
	}
	boom := errors.New("boom")
	if res := run(boom); res.Reason != ReasonChange || res.TickErr != boom || res.Tick == nil {
		t.Fatalf("tick failure: %+v", res)
	}
}

// A stop seen mid-tick comes back as a nil error with Result.Stopped set: the
// watch stops at once and keeps that tick, so the merges it did are reported.
func TestAutopilotStopsOnAMidTickStop(t *testing.T) {
	fc := &fakeClock{now: time.Unix(0, 0)}
	env := fc.env(func(time.Duration) (*SlotNews, error) { return nil, nil }, empty, empty)
	ticks := 0
	res, err := RunAutopilot(context.Background(), env, Opts{Heartbeat: time.Minute, Poll: time.Minute}, AutopilotOpts{
		Tick: func() (roundtick.Result, error) {
			ticks++
			return roundtick.Result{Stopped: roundtick.ErrStopped, Did: []roundtick.Action{{Action: roundtick.ActionMerge, Target: "#7"}}}, nil
		},
		Poll: time.Minute,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !errors.Is(res.StopErr, roundtick.ErrStopped) {
		t.Fatalf("StopErr = %v, want ErrStopped", res.StopErr)
	}
	if res.Reason != ReasonStopped || res.Tick == nil || len(res.Tick.Did) != 1 || ticks != 1 {
		t.Fatalf("mid-tick stop: reason %q tick %+v after %d ticks", res.Reason, res.Tick, ticks)
	}
}

// closingRun runs a watch whose first tick is quiet, so Run waits out the
// heartbeat and the closing tick returns (r, err).
func closingRun(t *testing.T, r roundtick.Result, tickErr error) (AutopilotResult, int) {
	t.Helper()
	fc := &fakeClock{now: time.Unix(0, 0)}
	env := fc.env(func(time.Duration) (*SlotNews, error) { return nil, nil }, empty, empty)
	calls := 0
	res, err := RunAutopilot(context.Background(), env, Opts{Heartbeat: time.Minute, Poll: time.Minute}, AutopilotOpts{
		Tick: func() (roundtick.Result, error) {
			calls++
			if calls == 1 {
				return roundtick.Result{}, nil
			}
			return r, tickErr
		},
		Poll: time.Minute,
	})
	if err != nil {
		t.Fatal(err)
	}
	return res, calls
}

// #4322: the closing tick is classified by the loop's rule.
func TestAutopilotClassifiesTheClosingTick(t *testing.T) {
	boom := errors.New("boom")
	item := roundtick.Result{New: []roundtick.Item{{Kind: "slot", Target: "ben"}}}
	for _, tc := range []struct {
		name    string
		tick    roundtick.Result
		err     error
		reason  string
		stopErr error
		tickErr error
		noTick  bool
	}{
		{name: "quiet", reason: ReasonHeartbeat},
		{name: "mid-tick stop", tick: roundtick.Result{Stopped: roundtick.ErrStopped}, reason: ReasonStopped, stopErr: roundtick.ErrStopped},
		{name: "stop error", err: roundtick.ErrNoLease, reason: ReasonStopped, stopErr: roundtick.ErrNoLease, noTick: true},
		{name: "failed", tick: item, err: boom, reason: ReasonChange, tickErr: boom},
		{name: "new item", tick: item, reason: ReasonChange},
	} {
		res, calls := closingRun(t, tc.tick, tc.err)
		if res.Reason != tc.reason || !errors.Is(res.StopErr, tc.stopErr) || !errors.Is(res.TickErr, tc.tickErr) ||
			(res.Tick == nil) != tc.noTick || res.Tick != nil && !reflect.DeepEqual(*res.Tick, tc.tick) || res.Waited != time.Minute || calls != 2 {
			t.Errorf("%s: res=%+v calls=%d", tc.name, res, calls)
		}
	}
}

// #4322: an interrupted watch runs no closing tick (a tick can merge and
// assign) and reports the last tick it did run.
func TestAutopilotInterruptRunsNoClosingTick(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	fc := &fakeClock{now: time.Unix(0, 0)}
	env := fc.env(func(time.Duration) (*SlotNews, error) { cancel(); return nil, nil }, empty, empty)
	calls := 0
	res, err := RunAutopilot(ctx, env, Opts{Heartbeat: time.Hour, Poll: time.Minute}, AutopilotOpts{
		Tick: func() (roundtick.Result, error) {
			calls++
			return roundtick.Result{Capped: "first"}, nil
		},
		Poll: time.Minute,
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.Reason != ReasonInterrupt || res.Waited != time.Minute || res.Tick == nil || res.Tick.Capped != "first" || calls != 1 {
		t.Fatalf("res=%+v calls=%d", res, calls)
	}
}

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

// A fresh worker question must be delivered even if the tick already knows
// the slot is blocked: its state alone cannot identify a second question.
func TestAutopilotReturnsBlockedSlotEvidence(t *testing.T) {
	fc := &fakeClock{now: time.Unix(0, 0)}
	env := fc.env(func(time.Duration) (*SlotNews, error) {
		return &SlotNews{Slot: "ben", State: "blocked", Evidence: "Which next?", Source: "snapshot"}, nil
	}, empty, empty)
	res, err := RunAutopilot(context.Background(), env, Opts{Heartbeat: 3 * time.Minute, Poll: time.Minute}, AutopilotOpts{
		Tick: func() (roundtick.Result, error) { return roundtick.Result{}, nil }, Poll: time.Minute,
	})
	if err != nil || res.Reason != ReasonSlot || res.Slot == nil || res.Slot.Slot != "ben" || res.Slot.Evidence != "Which next?" {
		t.Fatalf("new question was not delivered: %+v, %v", res, err)
	}
}

func TestAutopilotKeepsQuestionAcrossClosingTickOutcomes(t *testing.T) {
	for _, outcome := range []string{"error", "stop", "mid-tick-stop", "interrupt"} {
		t.Run(outcome, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			fc := &fakeClock{now: time.Unix(0, 0)}
			env := fc.env(func(time.Duration) (*SlotNews, error) {
				return &SlotNews{Slot: "ben", State: "blocked", Evidence: "Which next?"}, nil
			}, empty, empty)
			calls := 0
			res, err := RunAutopilot(ctx, env, Opts{Heartbeat: 3 * time.Minute, Poll: time.Minute}, AutopilotOpts{Tick: func() (roundtick.Result, error) {
				calls++
				if calls == 1 {
					return roundtick.Result{}, nil
				}
				switch outcome {
				case "error":
					return roundtick.Result{}, errors.New("forge: 502")
				case "stop":
					return roundtick.Result{}, roundtick.ErrStopped
				case "mid-tick-stop":
					return roundtick.Result{Stopped: roundtick.ErrStopped}, nil
				default:
					cancel()
					return roundtick.Result{}, nil
				}
			}})
			if err != nil || res.Slot == nil || res.Slot.Slot != "ben" || res.Slot.Evidence != "Which next?" {
				t.Fatalf("consumed question lost on %s: %+v %v", outcome, res, err)
			}
		})
	}
}

func TestAutopilotKeepsQuestionWhenWaitIsInterrupted(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	fc := &fakeClock{now: time.Unix(0, 0)}
	env := fc.env(func(time.Duration) (*SlotNews, error) {
		cancel()
		return &SlotNews{Slot: "ben", State: "blocked", Evidence: "Which next?"}, nil
	}, empty, empty)
	res, err := RunAutopilot(ctx, env, Opts{Heartbeat: time.Minute, Poll: time.Minute}, AutopilotOpts{Tick: func() (roundtick.Result, error) { return roundtick.Result{}, nil }})
	if err != nil || res.Reason != ReasonInterrupt || res.Slot == nil || res.Slot.Evidence != "Which next?" {
		t.Fatalf("interrupted delivery lost: %+v %v", res, err)
	}
}

func TestTickQuestionReportsElapsedWait(t *testing.T) {
	fc := &fakeClock{now: time.Unix(0, 0)}
	env := fc.env(func(time.Duration) (*SlotNews, error) { return nil, nil }, empty, empty)
	calls := 0
	env.Questions = func() (*SlotNews, []string, error) {
		calls++
		if calls == 1 {
			return nil, nil, nil
		}
		return &SlotNews{Slot: "ben", State: "blocked", Evidence: "Which next?"}, []string{"ben"}, nil
	}
	res, err := RunAutopilot(context.Background(), env, Opts{Heartbeat: 5 * time.Minute, Poll: time.Minute}, AutopilotOpts{Tick: func() (roundtick.Result, error) { return roundtick.Result{}, nil }})
	if err != nil || res.Slot == nil || res.Waited != 5*time.Minute {
		t.Fatalf("elapsed wait lost: %+v %v", res, err)
	}
}

func TestQuestionReadErrorKeepsTickReport(t *testing.T) {
	fc := &fakeClock{now: time.Unix(0, 0)}
	env := fc.env(func(time.Duration) (*SlotNews, error) { return nil, nil }, empty, empty)
	env.Questions = func() (*SlotNews, []string, error) { return nil, nil, errors.New("registry unavailable") }
	res, err := RunAutopilot(context.Background(), env, Opts{Heartbeat: time.Minute, Poll: time.Minute}, AutopilotOpts{Tick: func() (roundtick.Result, error) {
		return roundtick.Result{Did: []roundtick.Action{{Action: roundtick.ActionMerge, Target: "#7"}}}, nil
	}})
	if err != nil || res.TickErr == nil || res.Tick == nil || len(res.Tick.Did) != 1 || res.Tick.Did[0].Target != "#7" {
		t.Fatalf("completed tick discarded: %+v %v", res, err)
	}
}

// A failed question read must not cover what the tick itself reported.
func TestQuestionReadErrorKeepsTickOutcome(t *testing.T) {
	unread, boom := errors.New("registry unavailable"), errors.New("forge: 502")
	for _, tc := range []struct {
		name          string
		tick          roundtick.Result
		err           error
		reason        string
		stop, tickErr error
	}{
		{"stop", roundtick.Result{}, roundtick.ErrNoLease, ReasonStopped, roundtick.ErrNoLease, unread},
		{"mid-tick stop", roundtick.Result{Stopped: roundtick.ErrStopped}, nil, ReasonStopped, roundtick.ErrStopped, unread},
		{"tick error", roundtick.Result{}, boom, ReasonChange, nil, boom},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fc := &fakeClock{now: time.Unix(0, 0)}
			env := fc.env(func(time.Duration) (*SlotNews, error) { return nil, nil }, empty, empty)
			env.Questions = func() (*SlotNews, []string, error) { return nil, nil, unread }
			res, err := RunAutopilot(context.Background(), env, Opts{Heartbeat: time.Minute, Poll: time.Minute}, AutopilotOpts{Tick: func() (roundtick.Result, error) { return tc.tick, tc.err }})
			if err != nil || res.Reason != tc.reason || !errors.Is(res.StopErr, tc.stop) || !errors.Is(res.TickErr, tc.tickErr) || !errors.Is(res.TickErr, unread) {
				t.Fatalf("got %+v %v", res, err)
			}
		})
	}
}

// newsRun runs an autopilot watch whose second forge poll moves the entry k
// from one value to another (empty is absent) and whose Seen and Mark share one record, as the CLI wires them.
func newsRun(t *testing.T, k Key, from, to string, second func() (roundtick.Result, error)) (AutopilotResult, int) {
	t.Helper()
	fc := &fakeClock{now: time.Unix(0, 0)}
	seen, polls := Snapshot{}, 0
	env := fc.env(quietWait, empty, func() Snapshot {
		v := to
		if polls++; polls == 1 {
			v = from
		}
		if v == "" {
			return Snapshot{}
		}
		return Snapshot{k: v}
	})
	env.Seen = func() Snapshot { return merge(seen, nil) }
	env.Mark = func(s Snapshot) { seen = merge(seen, s) }
	calls := 0
	res, err := RunAutopilot(context.Background(), env, Opts{Heartbeat: time.Hour, Poll: time.Minute, ForgeEvery: time.Minute}, AutopilotOpts{
		Tick: func() (roundtick.Result, error) {
			if calls++; calls == 2 {
				return second()
			}
			return roundtick.Result{}, nil
		},
		Poll: time.Minute,
	})
	if err != nil {
		t.Fatal(err)
	}
	return res, calls
}

// No tick reports support entries or escalation answers, and Run has already
// taken them as seen: the watch must return them or they are lost.
func TestAutopilotReturnsNewsNoTickReports(t *testing.T) {
	quiet := func() (roundtick.Result, error) { return roundtick.Result{}, nil }
	stored, checked := Key{Kind: KindEscalation, ID: "e1"}, EscalationStatusKey("e1")
	for _, c := range []Change{
		{Key: SupportKey("7", SupportPROpened), To: "aaa111"},
		{Key: checked, From: "pending", To: "answered"},
		{Key: checked, From: "pending", To: "timed-out"},
		{Key: stored, From: "pending", To: "answered"},
	} {
		res, calls := newsRun(t, c.Key, c.From, c.To, quiet)
		if want := []Change{c}; res.Reason != ReasonChange || !reflect.DeepEqual(res.Changes, want) || res.Waited != time.Minute || calls != 2 {
			t.Errorf("%s: reason %s changes %+v after %s and %d ticks, want %+v after the closing tick", c.Key, res.Reason, res.Changes, res.Waited, calls, want)
		}
	}
	for _, c := range []Change{
		// The tick acts on these itself.
		{Key: PRStateKey("ben"), To: "new"},
		{Key: Key{Kind: KindSlotPR, ID: "ben"}, To: "new"},
		{Key: ReviewKey("ben"), To: "new"},
		{Key: GateKey, From: "ben"},
		// The orchestrator's own send, and a forge read that failed.
		{Key: stored, To: "pending"},
		{Key: checked, To: "pending"},
		{Key: checked, From: "pending"},
	} {
		if res, _ := newsRun(t, c.Key, c.From, c.To, quiet); res.Reason != ReasonHeartbeat || len(res.Changes) != 0 {
			t.Errorf("%+v: reason %s changes %+v, want a quiet heartbeat", c, res.Reason, res.Changes)
		}
	}
}

func TestAutopilotKeepsNewsAcrossClosingTickOutcomes(t *testing.T) {
	k := SupportKey("7", SupportPROpened)
	for _, tc := range []struct {
		reason string
		tick   roundtick.Result
		err    error
	}{
		{reason: ReasonChange, err: errors.New("forge: 502")},
		{reason: ReasonStopped, err: roundtick.ErrStopped},
		{reason: ReasonStopped, tick: roundtick.Result{Stopped: roundtick.ErrStopped}},
	} {
		res, _ := newsRun(t, k, "", "aaa111", func() (roundtick.Result, error) { return tc.tick, tc.err })
		if res.Reason != tc.reason || len(res.Changes) != 1 || res.Changes[0].Key != k {
			t.Errorf("%s (%v): news lost: %+v", tc.reason, tc.err, res)
		}
	}
}

// The forge read that finds an answer also stores it, so only that read can
// report it. A slot that wakes the same wait must not hide the answer.
func TestAnswerFoundAtTheStartOfAWaitOutlivesASlotWake(t *testing.T) {
	want := []Change{{Key: EscalationStatusKey("e1"), From: "pending", To: "answered"}}
	setup := func() Env {
		fc := &fakeClock{now: time.Unix(0, 0)}
		stored := "pending"
		return fc.env(func(time.Duration) (*SlotNews, error) { return &SlotNews{Slot: "ben", State: "done"}, nil },
			func() Snapshot { return Snapshot{{Kind: KindEscalation, ID: "e1"}: stored} },
			func() Snapshot {
				if stored != "pending" { // escalation.Check reads open entries only
					return Snapshot{}
				}
				stored = "answered"
				return Snapshot{EscalationStatusKey("e1"): stored}
			})
	}
	o := Opts{Heartbeat: time.Hour, Poll: time.Minute, ForgeEvery: time.Minute}
	res, err := Run(context.Background(), setup(), o)
	if err != nil || res.Reason != ReasonChange || !reflect.DeepEqual(res.Changes, want) {
		t.Errorf("plain watch: %+v %v, want %+v", res, err, want)
	}
	auto, err := RunAutopilot(context.Background(), setup(), o, AutopilotOpts{
		Tick: func() (roundtick.Result, error) { return roundtick.Result{}, nil }, Poll: time.Minute,
	})
	if err != nil || auto.Reason != ReasonChange || !reflect.DeepEqual(auto.Changes, want) {
		t.Errorf("autopilot: %+v %v, want %+v", auto.Result, err, want)
	}
}

// A timeout is derived on read, so it can pass while the loop is between two
// waits: the next wait's first read is then the only one that shows it moved.
func TestTimeoutBetweenTwoWaitsWakesOnce(t *testing.T) {
	want := []Change{{Key: EscalationStatusKey("e1"), From: "pending", To: "timed-out"}}
	o := Opts{Heartbeat: time.Hour, Poll: time.Minute, ForgeEvery: 2 * time.Minute}
	store := NewSeenStore(t.TempDir())
	status, slotWakes := "pending", 1
	setup := func() Env {
		fc := &fakeClock{now: time.Unix(0, 0)}
		env := fc.env(func(time.Duration) (*SlotNews, error) {
			if slotWakes == 0 {
				return nil, nil
			}
			slotWakes--
			status = "timed-out" // the deadline passes as ben reports
			return &SlotNews{Slot: "ben", State: "done"}, nil
		}, func() Snapshot { return Snapshot{{Kind: KindEscalation, ID: "e1"}: "pending"} },
			func() Snapshot {
				if status == "" { // answered elsewhere: no longer open
					return Snapshot{}
				}
				return Snapshot{EscalationStatusKey("e1"): status}
			})
		env.Seen, env.Mark = store.Seen, store.Mark
		return env
	}
	auto := func() AutopilotResult {
		t.Helper()
		res, err := RunAutopilot(context.Background(), setup(), o, AutopilotOpts{
			Tick: func() (roundtick.Result, error) { return roundtick.Result{}, nil }, Poll: time.Minute,
		})
		if err != nil {
			t.Fatal(err)
		}
		return res
	}
	if res := auto(); res.Reason != ReasonChange || !reflect.DeepEqual(res.Changes, want) {
		t.Errorf("autopilot: %+v, want %+v", res.Result, want)
	}
	if res := auto(); res.Reason != ReasonHeartbeat {
		t.Errorf("a reported timeout woke the next autopilot watch: %+v", res.Result)
	}
	for _, s := range []string{"timed-out", ""} {
		status = s
		if res, err := Run(context.Background(), setup(), o); err != nil || res.Reason != ReasonHeartbeat {
			t.Errorf("status %q: a reported timeout woke the plain watch: %+v %v", s, res, err)
		}
	}

	// The plain watch loses it between two calls in the same way.
	store = NewSeenStore(t.TempDir())
	status = "timed-out"
	if res, err := Run(context.Background(), setup(), o); err != nil || res.Reason != ReasonChange || !reflect.DeepEqual(res.Changes, want) {
		t.Errorf("plain watch: %+v %v, want %+v", res, err, want)
	}

	// A timeout the wait saw happen is marked too.
	store = NewSeenStore(t.TempDir())
	status = "pending"
	env := setup()
	env.Wait = func(context.Context, time.Duration) (*SlotNews, error) {
		status = "timed-out"
		return nil, ErrNothingToWatch
	}
	if res, err := Run(context.Background(), env, o); err != nil || !reflect.DeepEqual(res.Changes, want) {
		t.Errorf("mid-wait timeout: %+v %v, want %+v", res, err, want)
	}
	if res, err := Run(context.Background(), setup(), o); err != nil || res.Reason != ReasonHeartbeat {
		t.Errorf("the mid-wait timeout woke the next watch: %+v %v", res, err)
	}
}

// holdRun runs an hour's watch over tick, which gets the clock and the call
// number. It returns how often the watch ended its own heartbeat.
func holdRun(t *testing.T, tick func(fc *fakeClock, call int) roundtick.Result) (res AutopilotResult, calls, heartbeats int) {
	t.Helper()
	fc := &fakeClock{now: time.Unix(0, 0)}
	env := fc.env(func(time.Duration) (*SlotNews, error) { return nil, nil }, empty, empty)
	env.OnHeartbeat = func() { heartbeats++ }
	res, err := RunAutopilot(context.Background(), env, Opts{Heartbeat: time.Hour, Poll: time.Minute}, AutopilotOpts{
		Tick: func() (roundtick.Result, error) {
			if calls++; calls > 5 {
				t.Fatal("the watch spins")
			}
			return tick(fc, calls), nil
		},
		TrainFill: true,
		Poll:      time.Minute,
	})
	if err != nil {
		t.Fatal(err)
	}
	return res, calls, heartbeats
}

// #5988 AC-1: the watch ticks when the hold ends, and that tick lands the PR.
func TestAutopilotTicksWhenTheHoldEnds(t *testing.T) {
	due := time.Unix(0, 0).Add(5 * time.Minute)
	res, calls, heartbeats := holdRun(t, func(fc *fakeClock, _ int) roundtick.Result {
		if fc.now.Before(due) {
			return roundtick.Result{HoldEnds: due}
		}
		return roundtick.Result{Did: []roundtick.Action{{Action: roundtick.ActionMerge, Target: "#9"}}}
	})
	if res.Reason != ReasonChange || res.Waited != 5*time.Minute || calls != 2 || heartbeats != 0 {
		t.Fatalf("res=%+v calls=%d heartbeats=%d", res, calls, heartbeats)
	}
}

// #5988 AC-2, AC-4: the extra tick is not the heartbeat, which keeps its
// deadline; a hold with no end, an ended one or a later one adds no tick.
func TestAutopilotHoldKeepsTheHeartbeat(t *testing.T) {
	start := time.Unix(0, 0)
	for _, tc := range []struct {
		name  string
		ends  time.Time
		calls int
	}{
		{"ends before the heartbeat", start.Add(5 * time.Minute), 3},
		{"no end", time.Time{}, 2},
		{"ended before the tick", start.Add(-time.Minute), 2},
		{"ends as the tick starts", start, 2},
		{"ends after the heartbeat", start.Add(2 * time.Hour), 2},
	} {
		res, calls, heartbeats := holdRun(t, func(_ *fakeClock, call int) roundtick.Result {
			if call == 1 || tc.calls == 2 {
				return roundtick.Result{HoldEnds: tc.ends}
			}
			return roundtick.Result{}
		})
		if res.Reason != ReasonHeartbeat || res.Waited != time.Hour || calls != tc.calls || heartbeats != 1 {
			t.Errorf("%s: res=%+v calls=%d heartbeats=%d", tc.name, res, calls, heartbeats)
		}
	}
}

// #5988: a hold that ends while the tick still runs is due at once.
func TestAutopilotTicksAgainWhenTheHoldEndedDuringTheTick(t *testing.T) {
	res, calls, _ := holdRun(t, func(fc *fakeClock, call int) roundtick.Result {
		if call == 1 {
			due := fc.now.Add(time.Second)
			fc.now = fc.now.Add(time.Minute)
			return roundtick.Result{HoldEnds: due}
		}
		return roundtick.Result{Did: []roundtick.Action{{Action: roundtick.ActionMerge, Target: "#9"}}}
	})
	if res.Reason != ReasonChange || res.Waited != time.Minute || calls != 2 {
		t.Fatalf("res=%+v calls=%d", res, calls)
	}
}
