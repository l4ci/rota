package worker

import (
	"context"
	"errors"
	"fmt"
	"github.com/l4ci/rota/internal/exitcode"
	"strconv"
	"strings"
	"time"

	"github.com/l4ci/rota/internal/host"
	"github.com/l4ci/rota/internal/ledger"
)

// WaitOpts are the flags of `rota round wait`.
type WaitOpts struct {
	Slots   []string      // empty: every slot with a handle whose recorded state is not idle
	Timeout time.Duration // 0 waits indefinitely
	Settle  time.Duration // gap between the two captures of one classification
	Lines   int
	// UnverifiableAfter: how long a slot may stay unverifiable before the wait
	// returns it once, with its reason. 0 never returns it.
	UnverifiableAfter time.Duration
	// RememberPrompts makes a permission prompt already returned count as seen,
	// like a blocked question: it comes back when the slot shows other evidence
	// or was observed busy. `round watch` sets it, since it re-arms after every
	// wake; one-shot `round wait` callers keep the every-time rule. DEAD stays
	// news every time either way.
	RememberPrompts bool
}

// maxResubscribe is how many times in a row the herdr event stream may be lost
// (or fail to re-open) before Wait gives up on events and polls instead. A
// delivered event resets the count.
const maxResubscribe = 3

// Wait sources: what made the slot come back.
const (
	SourceSnapshot = "snapshot"
	SourceEvent    = "herdr-event"
	SourcePoll     = "poll"
	SourceRegistry = "registry" // a typed question, or solo recorded state
)

// WaitResult is the first slot that needs attention, or, with TimedOut, the
// state of every watched slot when the timeout passed.
type WaitResult struct {
	Slot, State, Evidence, Source string
	Note                          string // set when the state did not come from a sentinel
	Waited                        time.Duration
	TimedOut                      bool
	Slots                         []PollRow
}

// Wait returns undelivered typed questions through the registry cursor first.
// For other attention, the host only wakes it:
// every wake re-classifies through the same code as `rota worker poll`, so
// sentinels, LIMITED and DEAD outrank the host's native status. It reads the
// registry and persists observed slot state, events and notification bookkeeping.
//
// herdr (Watcher): subscribe, classify, then block on events. Subscribing
// FIRST means a change during the classification is already queued, so no
// event is lost. tmux has no event stream: it re-classifies in a loop, and
// each classification's settle gap is the poll interval.
//
// One exception on herdr (#211): a slot that is BUSY only because its pane
// moved while herdr did not say `working` is re-classified at once, without
// waiting. herdr sends one event per status change and none when the pane of
// an idle or done agent comes to rest, so blocking on the next event there
// would wait for an event that never comes. Right after a turn, two of
// herdr's scrollback reads can differ for a moment, which is how a finished
// worker reads as moving. The re-check is a poll and is reported as one.
func (e Env) Wait(ctx context.Context, root string, o WaitOpts) (WaitResult, error) {
	memo := &widenMemo{}
	e = e.WithDefaults()
	if o.Lines <= 0 {
		o.Lines = 60
	}
	start := e.Now()
	if IsSolo(root) {
		return soloWait(root, o)
	}
	if ctx.Err() != nil {
		return WaitResult{}, fail(exitcode.ExitFailed, "interrupted")
	}
	if news, _, err := TakeQuestion(root, o.Slots); err != nil {
		return WaitResult{}, err
	} else if news != nil {
		news.Waited = e.Now().Sub(start)
		return *news, nil
	}
	h := e.NewHost(e.hostKind(root))
	if err := h.Require(); err != nil {
		return WaitResult{}, fail(exitcode.ExitUnavailable, err.Error())
	}
	reg, err := LoadRegistry(root)
	if err != nil {
		return WaitResult{}, err
	}
	targets, err := waitTargets(reg, o.Slots)
	if err != nil {
		return WaitResult{}, err
	}

	if o.Timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, o.Timeout)
		defer cancel()
	}

	// stop ends the wait when ctx did: the timeout is an answer, a signal is
	// not. A classification cut short by ctx read cancelled captures, so the
	// slot list reports the last complete one.
	var last []PollRow
	stop := func() (WaitResult, error) {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return WaitResult{TimedOut: true, Waited: e.Now().Sub(start), Slots: last}, nil
		}
		return WaitResult{}, fail(exitcode.ExitFailed, "interrupted")
	}
	var w host.Watch
	var wh host.Watcher
	var wt []host.WatchTarget
	if cw := h.Capabilities().Watcher; cw != nil {
		wh = cw
		wt = watchTargets(targets)
		var err error
		if w, err = wh.Watch(ctx, wt); err != nil {
			if ctx.Err() != nil {
				return stop()
			}
			return WaitResult{}, fail(exitcode.ExitUnavailable, err.Error())
		}
		defer func() {
			if w != nil {
				w.Close()
			}
		}()
	}
	// resubscribe replaces a lost stream. The loop's next classification runs
	// after it, so a change while disconnected is read from current state
	// (the seen dedupe keeps it from being reported twice). After
	// maxResubscribe losses in a row it drops to polling and says so once.
	// A nil cause is a stale-handle re-watch (the slot moved to a new
	// session), not a lost stream: it tries once without spending the budget,
	// and a failed attempt is then handled as a loss.
	lost := 0
	resubscribe := func(cause error) {
		w.Close()
		w = nil
		if cause == nil {
			nw, err := wh.Watch(ctx, wt)
			if err == nil {
				w = nw
				return
			}
			if ctx.Err() != nil {
				return
			}
			cause = err
		}
		for lost++; lost <= maxResubscribe; lost++ {
			nw, err := wh.Watch(ctx, wt)
			if err == nil {
				w = nw
				return
			}
			cause = err
			if ctx.Err() != nil {
				return
			}
			e.pollPause(ctx, time.Duration(lost)*time.Second)
			if ctx.Err() != nil {
				return
			}
		}
		fmt.Fprintf(e.Stderr, "rota: herdr event stream lost (%s); polling instead\n", strings.TrimSpace(cause.Error()))
	}

	// seen is one snapshot of the registry; clears are kept in memory.
	seen := map[string]string{}
	for _, t := range targets {
		if t.seen != "" {
			seen[t.name] = t.seen
		}
	}
	source := SourceSnapshot
	// A done or idle slot whose PR is merged has nothing left for the
	// orchestrator but a park (`round reconcile --apply`), so it is not news.
	// Merged is final, so each slot is asked about once per wait.
	merged := map[string]bool{}
	// held: slots whose merge lookup failed in this pass, so their row is undecided.
	held := map[string]bool{}
	// reprobed: slots already probed a second time for an overdue unverifiable read.
	reprobed := map[string]bool{}
	// overdue: the slot has been unverifiable for o.UnverifiableAfter, read
	// from the activeAt its change to that state stamped (after it was recorded
	// below). Contact lost for that long is news once; a short outage is not.
	overdue := func(name string) bool {
		if o.UnverifiableAfter <= 0 {
			return false
		}
		s := LoadRegistryTolerant(root).Slot(name)
		if s == nil {
			return false
		}
		at := parseStamp(s.ActiveAt())
		return !at.IsZero() && e.Now().Sub(at) >= o.UnverifiableAfter
	}
	// untilOverdue: how long until the first unverifiable slot not yet returned
	// crosses o.UnverifiableAfter. A slot in that state emits no event, so the
	// event wait is bounded by it and a pass then returns the slot.
	untilOverdue := func(rows []PollRow) (time.Duration, bool) {
		if o.UnverifiableAfter <= 0 {
			return 0, false
		}
		reg := LoadRegistryTolerant(root)
		var best time.Duration
		found := false
		for _, r := range rows {
			s := reg.Slot(r.Name)
			if r.State != StateUnverifiable || s == nil || seen[r.Name] == rowKey(targetOf(targets, r.Name), r) {
				continue
			}
			at := parseStamp(s.ActiveAt())
			if at.IsZero() {
				continue
			}
			d := max(at.Add(o.UnverifiableAfter).Sub(e.Now()), 10*time.Millisecond)
			if !found || d < best {
				best, found = d, true
			}
		}
		return best, found
	}
	settled := func(r PollRow) bool {
		if r.State != StateDone && r.State != StateIdle {
			return false
		}
		// Classification already proved this DONE answers the pending relay.
		// Its reported PR may differ from the old merged one still on the slot.
		if t := targetOf(targets, r.Name); r.State == StateDone && t.relayPending > 0 && !t.promoted && r.Evidence != relayEchoEvidence {
			return false
		}
		m, asked := merged[r.Name]
		if !asked {
			s := LoadRegistryTolerant(root).Slot(r.Name) // Wait read the registry strictly up front; the closure cannot fail
			if s == nil {
				return false
			}
			var known bool
			m, known = e.prMergedKnown(ctx, root, s)
			if ctx.Err() != nil {
				// A cancelled lookup says nothing about the PR (#1843).
				return true
			}
			if !known {
				// A failed lookup (forge error, auth, rate limit) is no news on
				// a guess: the slot is held back this pass and asked again next.
				held[r.Name] = true
				return true
			}
			merged[r.Name] = m
		}
		return m
	}
wait:
	for {
		if ctx.Err() != nil {
			return stop()
		}
		// The event and the stamps it is weighed against are read again on every
		// pass: a `worker send` during a long wait must be seen by it.
		refreshEvents(LoadRegistryTolerant(root), targets)
		rows, settling, slept := e.classify(ctx, h, targets, o.Settle, o.Lines, memo)
		if ctx.Err() != nil {
			return stop()
		}
		rows, notes := e.promoteIdleWithPR(ctx, root, rows, nil)
		if ctx.Err() != nil {
			return stop()
		}
		for i := range targets {
			_, targets[i].promoted = notes[targets[i].name]
		}
		// Finish the interruptible reads before updating any slot. A slow
		// merge check must not consume a question or clear a previous wake.
		last = rows
		clear(held)
		wake := -1
		for i, r := range rows {
			// One probe is not proof: a slot about to be reported as lost
			// contact is probed once more first, and a live read ends it. The
			// target is probed in place: the row means nothing without its facts.
			if r.State == StateUnverifiable && !reprobed[r.Name] && overdue(r.Name) {
				reprobed[r.Name] = true
				again, moving, _ := e.classify(ctx, h, targets[i:i+1], o.Settle, o.Lines, memo)
				if ctx.Err() != nil {
					return stop()
				}
				if len(again) == 1 {
					r = again[0]
					rows[i] = r
				}
				settling = settling || moving
			}
			// The question's own row: TakeQuestion returns it, never the pane.
			if targets[i].evSeq > 0 && targets[i].ev.IsQuestion() {
				continue
			}
			// A transition to unverifiable starts a new outage clock when
			// recorded below. A long-running busy state cannot make it due.
			if r.State == StateBusy || (r.State == StateUnverifiable && (!IsUnverifiable(targets[i].prev) || !overdue(r.Name))) {
				continue
			}
			if seen[r.Name] == rowKey(targets[i], r) && !o.alwaysNews(r.State) {
				continue
			}
			if !settled(r) {
				wake = i
				break
			}
			if ctx.Err() != nil {
				return stop()
			}
		}
		if ctx.Err() != nil {
			return stop()
		}
		if news, _, err := TakeQuestion(root, o.Slots); err != nil {
			return WaitResult{}, err
		} else if news != nil {
			news.Waited = e.Now().Sub(start)
			return *news, nil
		}
		e.noteRelayEcho(root, targets, e.Now())
		for i, r := range rows {
			t := targets[i]
			key := rowKey(t, r)
			answered := t.answered(r)
			if answered || t.rested && t.ev.IsQuestion() && t.ev.Rested == "" || (seen[r.Name] != "" && seen[r.Name] != key) {
				if _, err := UpdateSlot(root, r.Name, func(s *Slot) {
					if t.sameRelay(s) {
						rearm(s, r, t)
						seen[r.Name] = s.Seen()
					}
				}); err != nil {
					return WaitResult{}, err
				}
			}
			if answered { // an idle pane later must not read the event as news again
				for i := range targets {
					if targets[i].name == r.Name {
						targets[i].ev, targets[i].evSeq = nil, 0
					}
				}
			}
			// An unverifiable slot is not news, but the state is the registry's
			// record of it (`round status`, `round reclaim`): write it, and write
			// any row that ends it, or the next outage inherits this one's start.
			// The wake row is written below; a held row is asked again first. A
			// busy read also ends a recorded blocked or needs-permission (#3835):
			// the round digest reads the registry, and would call a working slot
			// blocked until the next `worker poll`.
			if t := targetOf(targets, r.Name); r.State == StateUnverifiable || (IsUnverifiable(t.prev) && i != wake && !held[r.Name]) || (r.State == StateBusy && (IsBlocked(t.prev) || strings.EqualFold(t.prev, StateNeedsPermission))) {
				row := r
				if t.relayPending > 0 && (r.State == StateIdle || r.State == StateDone) {
					// Settled by the merged PR, but it owes a relay report: idle
					// would drop it from the next wait, done would end the relay.
					row = PollRow{r.Name, StateBusy, relayEchoEvidence}
				}
				if _, err := UpdateSlotDoc(root, r.Name, func(d *Doc, s *Slot) {
					if s.PaneHandle() == t.handle {
						recordRow(s, row, t, e.Now(), d.Registry)
					}
				}); err != nil {
					return WaitResult{}, err
				}
			}
			// A returned done read again is no news, but two cases still write it.
			// A `worker poll` that read one flicker left the slot recorded busy.
			// And the worker's own done after a promoted one has the promoted
			// row's key when it names the same PR; it still answers the saved
			// Core delivery the promotion kept (#3320).
			if t := targetOf(targets, r.Name); r.State == StateDone && r.Evidence != relayEchoEvidence && seen[r.Name] == key && (IsBusy(t.prev) || t.donePromoted && !t.promoted) {
				var rowErr error
				if _, err := UpdateSlotDoc(root, r.Name, func(d *Doc, s *Slot) {
					if s.PaneHandle() == t.handle && (IsBusy(s.State()) || s.DonePromoted()) {
						_, rowErr = recordRow(s, r, t, e.Now(), d.Registry)
					}
				}); err != nil {
					return WaitResult{}, err
				}
				if rowErr != nil {
					return WaitResult{}, rowErr
				}
			}
			if i == wake {
				// Rearming may have refreshed seen from a concurrent wait.
				if seen[r.Name] == key && !o.alwaysNews(r.State) {
					continue wait
				}
				var rowErr error
				var done *ledger.Entry
				stale := false
				if _, err := UpdateSlotDoc(root, r.Name, func(d *Doc, s *Slot) {
					// The row was read from the handle this wait started with.
					// A dispatch since then moved the slot to a new session,
					// and the old pane's death says nothing about it (#707).
					if s.PaneHandle() != handleOf(targets, r.Name) {
						stale = true
						return
					}
					prev := s.State()
					var skipped bool
					if skipped, rowErr = recordRow(s, r, targetOf(targets, r.Name), e.Now(), d.Registry); skipped {
						stale = true
						return
					}
					if rowErr == nil && !o.alwaysNews(r.State) {
						s.SetSeen(key)
					}
					if d, ok := paneDone(prev, s, r); ok && rowErr == nil {
						done = &d
					}
				}); err != nil {
					return WaitResult{}, err
				}
				if stale {
					if targets, err = waitTargets(LoadRegistryTolerant(root), o.Slots); err != nil {
						return WaitResult{}, err
					}
					// The replacement may already have returned a wake of its own.
					// The old session's deduplication and probe results no longer apply.
					for _, fresh := range targets {
						seen[fresh.name] = fresh.seen
					}
					clear(merged)
					clear(reprobed)
					if w != nil {
						wt = watchTargets(targets)
						resubscribe(nil)
						if ctx.Err() != nil {
							return stop()
						}
					}
					continue wait
				}
				if done != nil {
					LedgerDone(e, ctx, e.Accounts, root, *done)
				}
				if rowErr != nil {
					return WaitResult{}, rowErr
				}
				e.syncChanged(ctx, h, root, []PollRow{r}, targets)
				return WaitResult{Slot: r.Name, State: r.State, Evidence: r.Evidence, Note: notes[r.Name],
					Source: source, Waited: e.Now().Sub(start)}, nil
			}
		}
		if w == nil || settling {
			source = SourcePoll
			// The classification's settle is the poll interval; one that
			// read only finished turns did not settle, so pause here.
			switch {
			case o.Settle <= 0:
				e.pollPause(ctx, time.Second)
			case !slept:
				e.pollPause(ctx, o.Settle)
			}
			continue
		}
		source = SourceEvent
		nctx, cancelNext := ctx, context.CancelFunc(func() {})
		if d, ok := untilOverdue(rows); ok {
			nctx, cancelNext = context.WithTimeout(ctx, d)
		}
		_, err := w.Next(nctx)
		cancelNext()
		if err != nil {
			if ctx.Err() != nil {
				return stop()
			}
			if errors.Is(err, context.DeadlineExceeded) { // an unverifiable slot came due: classify again
				continue
			}
			if errors.Is(err, host.ErrStreamLost) {
				resubscribe(err)
				if ctx.Err() != nil {
					return stop()
				}
				continue
			}
			return WaitResult{}, fail(exitcode.ExitUnavailable, strings.TrimSpace(err.Error()))
		}
		lost = 0
	}
}

// soloWait is Wait for a solo round. Nothing but `round report` changes a solo
// slot's state, so waiting would never end: it answers at once with the first
// watched slot whose recorded state is not busy and not already returned (`seen`), else timed out. Watched slots
// are the named ones, or every registered slot that is not idle; a solo slot
// has no handle to require.
func soloWait(root string, o WaitOpts) (WaitResult, error) {
	if news, _, err := TakeQuestion(root, o.Slots); err != nil {
		return WaitResult{}, err
	} else if news != nil {
		news.State = strings.ToLower(news.State)
		return *news, nil
	}
	reg, err := LoadRegistry(root)
	if err != nil {
		return WaitResult{}, err
	}
	var watched []*Slot
	if len(o.Slots) > 0 {
		for _, name := range o.Slots {
			s := reg.Slot(name)
			if s == nil {
				return WaitResult{}, fail(exitcode.ExitResolution, fmt.Sprintf("slot '%s' is not in the pool", name))
			}
			watched = append(watched, s)
		}
	} else {
		for _, s := range reg.Slots() {
			if !s.IsExternal() && !IsIdle(s.State()) {
				watched = append(watched, s)
			}
		}
	}
	if len(watched) == 0 {
		return WaitResult{}, fail(exitcode.ExitResolution, "no slot to watch: every slot is idle")
	}
	var rows []PollRow
	for _, s := range watched {
		st := strings.ToLower(s.State())
		key := seenKey(st, "")
		if ev := s.Event(); ev != nil && ev.Kind != EventHeartbeat {
			key += "\t#" + strconv.Itoa(ev.Seq) // a second event of the same state is news
		}
		if news := o.alwaysNews(strings.ToUpper(st)); st != "busy" && !(IsBlocked(st) && HasQuestion(s)) && (news || key != s.Seen()) {
			name := s.Name()
			if _, err := UpdateSlot(root, name, func(s *Slot) {
				if !news {
					s.SetSeen(key)
				}
			}); err != nil {
				return WaitResult{}, err
			}
			res := WaitResult{Slot: name, State: st, Source: SourceRegistry}
			// A reported outcome reads beside the state: the done event's body
			// carries it with its three summary lines.
			if k, _ := s.Outcome(); k != "" {
				if ev := s.Event(); ev != nil && ev.Kind == EventDone {
					res.Evidence = ev.Body
				}
			}
			return res, nil
		}
		rows = append(rows, PollRow{s.Name(), st, ""})
	}
	return WaitResult{TimedOut: true, Slots: rows}, nil
}

// waitTargets picks the slots a wait classifies, from one registry snapshot.
// Named slots must exist and hold a session. Otherwise every slot with a
// session that is not recorded idle: pool init seeds every slot idle and gives
// a tmux slot a nominal handle (`rota:w1`) before anything runs in it, and a
// recorded `idle` is "already reported or never started" (see Poll), so it is
// not watched, or a parked slot would end every wait at once. Dispatch records
// busy, which arms the slot.
func waitTargets(reg Registry, names []string) ([]pollTarget, error) {
	var targets []pollTarget
	if len(names) > 0 {
		for _, name := range names {
			s := reg.Slot(name)
			if s == nil {
				return nil, fail(exitcode.ExitResolution, fmt.Sprintf("slot '%s' is not in the pool", name))
			}
			t := slotTarget(s)
			if t.handle == "" {
				return nil, fail(exitcode.ExitResolution, fmt.Sprintf("slot '%s' has no session to watch", name))
			}
			targets = append(targets, t)
		}
	} else {
		for _, s := range reg.Slots() {
			if t := slotTarget(s); t.handle != "" && !IsIdle(t.prev) {
				targets = append(targets, t)
			}
		}
	}
	if len(targets) == 0 {
		return nil, fail(exitcode.ExitResolution, "no slot with a session to watch")
	}
	return targets, nil
}

func watchTargets(targets []pollTarget) []host.WatchTarget {
	wt := make([]host.WatchTarget, len(targets))
	for i, t := range targets {
		wt[i] = host.WatchTarget{Slot: t.name, Handle: t.handle}
	}
	return wt
}

// handleOf is the handle a slot was classified through.
func handleOf(targets []pollTarget, name string) string {
	for _, t := range targets {
		if t.name == name {
			return t.handle
		}
	}
	return ""
}

// alwaysNews reports whether a row in state is returned every time this wait
// sees it.
func (o WaitOpts) alwaysNews(state string) bool {
	if o.RememberPrompts && state == StateNeedsPermission {
		return false
	}
	return alwaysNews(state)
}

// ClearPromptSeen forgets the returned permission prompts of every slot, so
// the next `round watch` returns one still unanswered. The watch calls it at
// its heartbeat: an orchestrator must not lose a worker stuck on a prompt.
func ClearPromptSeen(root string) error {
	return UpdateSlots(root, func(s *Slot) {
		if strings.HasPrefix(s.Seen(), seenKey(StateNeedsPermission, "")) {
			s.ClearSeen()
		}
	})
}
