package roundwatch

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/l4ci/rota/internal/escalation"
	"github.com/l4ci/rota/internal/roundtick"
	"github.com/l4ci/rota/internal/worker"
)

// ReasonStopped: the tick found no round to work for.
const ReasonStopped = "stopped"

// AutopilotOpts wires a watch to the autopilot tick.
type AutopilotOpts struct {
	Tick      func() (roundtick.Result, error)
	TrainFill bool          // a completed merge wakes the orchestrator
	Poll      time.Duration // pause after a wake Run reports but the tick does not
	// Landing is the background landing the ticks start (#5946); nil when they
	// land by themselves.
	Landing Landing
}

// Landing is the watch's hold on a background landing. The landing outlives a
// watch that returns to report something; only an interrupt or a stop ends the
// two together.
type Landing interface {
	// Running reports whether the landing's process still works on it.
	Running() bool
	// Cancel asks that process to stop.
	Cancel()
	// Settle reports a landing that ended and no tick reported; empty when
	// there is none.
	Settle() roundtick.Result
}

// landingKey marks a running landing in the snapshot a watch compares, so its
// end wakes the loop for the tick that reports it.
var landingKey = Key{Kind: "landing", ID: "background"}

// drainPoll is how often a stopping watch looks whether the landing ended.
const drainPoll = 200 * time.Millisecond

// AutopilotResult is a watch result plus the last tick. TickErr is set when
// the tick failed; Tick keeps its partial report. Tick is nil after a stop
// at tick entry. StopErr is the classified stop (roundtick.ErrStopped, ErrBaseRed
// or ErrNoLease). A stop seen mid-tick keeps the tick (Tick.Stopped is set),
// so its merges are reported.
type AutopilotResult struct {
	Result
	Tick    *roundtick.Result
	TickErr error
	StopErr error // set with ReasonStopped: the tick error, or Tick.Stopped
}

// RunAutopilot is `round watch --autopilot`: tick first, then wait, tick on
// every wake, and return for new attention, support or escalation news, a
// completed merge (under train fill), a stop, a failed tick or the heartbeat.
// Fill progress stays quiet.
//
// One switch classifies every tick, the closing one after the heartbeat
// included. An interrupted watch runs no closing tick: a tick can merge and
// assign, and its context is already cancelled.
//
// A watch that was interrupted cancels a background landing; one whose round
// stopped waits for it. Both report what it did. Any other return leaves the
// landing running for the next watch.
func RunAutopilot(ctx context.Context, env Env, o Opts, a AutopilotOpts) (AutopilotResult, error) {
	var quiet []roundtick.Action
	res, err := runAutopilot(ctx, env, o, a, &quiet)
	if len(quiet) > 0 {
		res.Tick = withTick(res.Tick, roundtick.Result{Did: quiet})
	}
	if a.Landing != nil && (ctx.Err() != nil || res.Reason == ReasonStopped) {
		res.Tick = withTick(res.Tick, drain(ctx, env, a.Landing))
		if res.Tick != nil {
			res.Tick.Landing = nil // it ended
		}
	}
	return res, err
}

// drain waits until the landing's process ended and settles its outcome. The
// wait ignores ctx: a cancelled landing still finishes the member it is on.
func drain(ctx context.Context, env Env, l Landing) roundtick.Result {
	cancelled := false
	for l.Running() {
		if ctx.Err() != nil && !cancelled {
			cancelled = true
			l.Cancel()
		}
		env.Sleep(context.WithoutCancel(ctx), drainPoll)
	}
	return l.Settle()
}

// withTick adds what more reports to a watch's last tick. Nothing to add
// leaves the tick as it is, nil included.
func withTick(tick *roundtick.Result, more roundtick.Result) *roundtick.Result {
	if len(more.Did)+len(more.NeedsYou)+len(more.Holds) == 0 && more.Deferred == "" {
		return tick
	}
	var t roundtick.Result
	if tick != nil {
		t = *tick
	}
	t.Did = slices.Concat(more.Did, t.Did)
	t.NeedsYou = slices.Concat(t.NeedsYou, more.NeedsYou)
	t.New = slices.Concat(t.New, more.New)
	t.Holds = slices.Concat(t.Holds, more.Holds)
	if more.Deferred != "" {
		t.Deferred = more.Deferred
	}
	return &t
}

// merges are the completed merges a tick reported.
func merges(tr roundtick.Result) []roundtick.Action {
	var out []roundtick.Action
	for _, a := range tr.Did {
		if a.Action == roundtick.ActionMerge {
			out = append(out, a)
		}
	}
	return out
}

// watchLanding adds the running landing to the local snapshot. The first read
// is the wait's baseline and takes the tick's word, so a landing that ended
// since the tick shows as a change.
func watchLanding(local func() Snapshot, l Landing, running bool) func() Snapshot {
	first := true
	return func() Snapshot {
		on := running
		if !first {
			on = l.Running()
		}
		first = false
		s := merge(local(), nil)
		if on {
			s[landingKey] = "running"
		}
		return s
	}
}

// runAutopilot is the loop. quiet collects the merges of ticks that did not
// wake the orchestrator, or their report would be dropped with the tick.
func runAutopilot(ctx context.Context, env Env, o Opts, a AutopilotOpts, quiet *[]roundtick.Action) (answer AutopilotResult, runErr error) {
	started := env.Now()
	deadline := started.Add(o.Heartbeat)
	// What Run consumed must survive every return below.
	var question *Result
	var news []Change
	defer func() {
		answer.Waited = env.Now().Sub(started)
		answer.Changes = news
		if question != nil {
			answer.Slot = question.Slot
		}
	}()
	for {
		tickedAt := env.Now()
		tr, err := a.Tick()
		var typed []string
		var qerr error
		if question == nil && env.Questions != nil {
			var asked *SlotNews
			if asked, typed, qerr = env.Questions(); asked != nil {
				question = &Result{Reason: ReasonSlot, Slot: asked}
			}
		}
		waking := tr
		waking.New = slices.DeleteFunc(slices.Clone(tr.New), func(it roundtick.Item) bool {
			return worker.IsBlocked(it.Kind) && slices.Contains(typed, it.Target)
		})
		left := deadline.Sub(env.Now())
		switch {
		case err != nil && roundtick.IsStopped(err):
			return AutopilotResult{Result: Result{Reason: ReasonStopped}, StopErr: err, TickErr: qerr}, nil
		case err != nil:
			if qerr != nil {
				err = errors.Join(err, qerr)
			}
			return AutopilotResult{Result: Result{Reason: ReasonChange}, Tick: &tr, TickErr: err}, nil
		case tr.Stopped != nil:
			return AutopilotResult{Result: Result{Reason: ReasonStopped}, Tick: &tr, StopErr: tr.Stopped, TickErr: qerr}, nil
		case qerr != nil:
			return AutopilotResult{Result: Result{Reason: ReasonChange}, Tick: &tr, TickErr: qerr}, nil
		case ctx.Err() != nil:
			return AutopilotResult{Result: Result{Reason: ReasonInterrupt}, Tick: &tr}, nil
		case question != nil:
			return AutopilotResult{Result: *question, Tick: &tr}, nil
		case wakes(waking, a.TrainFill) || len(news) > 0:
			return AutopilotResult{Result: Result{Reason: ReasonChange}, Tick: &tr}, nil
		case left <= 0:
			return AutopilotResult{Result: Result{Reason: ReasonHeartbeat}, Tick: &tr}, nil
		}
		*quiet = append(*quiet, merges(tr)...)
		wo := o
		wo.Heartbeat = left
		we := env
		// The train-fill hold ends by time alone, so wait only until then. An
		// end that passed during the tick is due at once; one from before the
		// tick adds nothing, or the watch would spin.
		if ends := tr.HoldEnds; ends.After(tickedAt) && ends.Before(deadline) {
			wo.Heartbeat = ends.Sub(env.Now())
			we.OnHeartbeat = nil // the watch goes on: keep what it has seen
		}
		if a.Landing != nil {
			we.Local = watchLanding(env.Local, a.Landing, tr.Landing != nil)
		}
		res, err := Run(ctx, we, wo)
		if err != nil {
			return AutopilotResult{}, err
		}
		switch res.Reason {
		case ReasonInterrupt:
			*quiet = (*quiet)[:len(*quiet)-len(merges(tr))] // tr itself is returned
			return AutopilotResult{Result: res, Tick: &tr}, nil
		case ReasonHeartbeat:
			// The deadline passed: tick once more, no pause.
			continue
		}
		if res.Slot != nil && worker.IsBlocked(res.Slot.State) {
			// Wait deduplicates by event sequence, whereas the tick deduplicates
			// by state. Keep the question and its text through the closing tick.
			question = &res
			continue
		}
		news = slices.DeleteFunc(res.Changes, func(c Change) bool { return !untickedNews(c) })
		if len(news) > 0 {
			continue
		}
		// A slot the orchestrator already knows about wakes Run at once: the
		// pause keeps the loop from spinning on it.
		env.Sleep(ctx, a.Poll)
	}
}

// untickedNews reports a change that no tick reports and the next wait would
// take as known: a support entry, or an escalation that was answered or timed
// out. The orchestrator's own send (to pending) and an entry a failed forge
// read left out (to nothing) are no news.
func untickedNews(c Change) bool {
	switch c.Key.Kind {
	case KindSupport:
		return true
	case KindEscalation, KindEscalationStatus:
		return c.To != "" && c.To != escalation.StatusPending
	}
	return false
}

// wakes is the tick's part of the wake rule: a new attention item, or a completed
// merge when train fill is on.
func wakes(tr roundtick.Result, trainFill bool) bool {
	return len(tr.New) > 0 || trainFill && len(merges(tr)) > 0
}
