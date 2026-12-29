package worker

import (
	"fmt"
	"slices"

	"github.com/l4ci/rota/internal/exitcode"
	"github.com/l4ci/rota/internal/ledger"
)

// Worker event kinds: what `rota worker send`, `worker done` and `worker reply`
// record on the slot.
const (
	EventBlocked     = "blocked"
	EventQuestion    = "question"
	EventDone        = "done"
	EventReviewReply = "review-reply"
	// EventHeartbeat is a send kind only: it is recorded by Heartbeat and
	// never stands as a slot's event.
	EventHeartbeat = "heartbeat"
)

// EventSpec is everything one event kind means, read by every consumer: the
// slot state it records, its ledger row, the poll row it decides and whether
// `worker send` takes it.
type EventSpec struct {
	Kind string
	// State is the slot state the event records; "" is no change (a heartbeat
	// proves the worker alive; a reply posted mid-fix does not finish the work,
	// so a busy slot stays busy).
	State string
	// Ledger is the ledger kind the event writes, "" for none. Without
	// EveryRow it is written only on the edge into State.
	Ledger string
	// EveryRow writes the ledger row for every event, not only on a state edge.
	EveryRow bool
	// RowBody puts the event kind and body in the ledger row's detail.
	RowBody bool
	// Poll is the poll state a live event decides over a static pane (see
	// Decide), "" when it never decides.
	Poll string
	// Send is set when `worker send` takes the kind; SendBody when its text is required.
	Send, SendBody bool
	// Help is the `worker send` flag's usage text.
	Help string
}

// Events is the one table of event kinds, in declaration order.
var Events = []EventSpec{
	{Kind: EventBlocked, State: "blocked", Ledger: ledger.KindBlocked, EveryRow: true, RowBody: true, Poll: StateBlocked, Send: true, SendBody: true, Help: "the one question the worker is blocked on"},
	{Kind: EventQuestion, State: "blocked", Ledger: ledger.KindBlocked, EveryRow: true, RowBody: true, Poll: StateBlocked, Send: true, SendBody: true, Help: "a question for the orchestrator; the worker waits for the answer"},
	{Kind: EventDone, State: "done", Ledger: ledger.KindDone, Poll: StateDone},
	{Kind: EventReviewReply, Ledger: ledger.KindReviewReply, EveryRow: true, Poll: StateDone},
	{Kind: EventHeartbeat, Send: true, Help: "alive, not progress: restarts the stall clock, writes no ledger row"},
}

// EventKinds are the kinds SetEvent accepts.
var EventKinds = func() []string {
	kinds := make([]string, len(Events))
	for i, e := range Events {
		kinds[i] = e.Kind
	}
	return kinds
}()

// EventSpecFor returns the table row of a kind.
func EventSpecFor(kind string) (EventSpec, bool) {
	for _, e := range Events {
		if e.Kind == kind {
			return e, true
		}
	}
	return EventSpec{}, false
}

// questionOf returns a live typed question and the shared wait delivery key.
// Host notifications have their own cursor; only Seen records delivery to a
// watch or wait. In particular, finishing the send command is not an answer.
func questionOf(s *Slot) (PollRow, string, bool) {
	ev := s.Event()
	if ev == nil {
		return PollRow{}, "", false
	}
	spec, _ := EventSpecFor(ev.Kind)
	if spec.Poll != StateBlocked {
		return PollRow{}, "", false
	}
	t := slotTarget(s)
	row, used := decide(ev, PollRow{Name: s.Name(), State: StateIdle}, t.lastChange)
	if !used {
		return PollRow{}, "", false
	}
	t.evSeq = ev.Seq
	return row, rowKey(t, row), true
}

// HasQuestion reports a standing unanswered question, independently of delivery
// and the most recent pane state. Only an explicit answer retires the event.
func HasQuestion(s *Slot) bool {
	if s == nil {
		return false
	}
	_, _, ok := questionOf(s)
	return ok
}

// TakeQuestion atomically returns one undelivered typed question, including
// slots without a host session, and marks the same key Wait uses as seen.
// Typed lists all live question slots, including already delivered ones, so
// an autopilot does not report them again through a generic tick state item.
// An empty selection means every slot. No new question means no write.
func TakeQuestion(root string, selection []string) (news *WaitResult, typed []string, err error) {
	var invalid error
	err = Update(root, func(d *Doc) {
		for _, name := range selection {
			if d.Slot(name) == nil {
				invalid = fail(exitcode.ExitResolution, fmt.Sprintf("slot '%s' is not in the pool", name))
				return
			}
		}
		for _, s := range d.Slots() {
			if len(selection) > 0 && !slices.Contains(selection, s.Name()) {
				continue
			}
			row, key, ok := questionOf(s)
			if !ok {
				continue
			}
			typed = append(typed, s.Name())
			if news == nil && s.Seen() != key {
				s.SetSeen(key)
				news = &WaitResult{Slot: row.Name, State: row.State, Evidence: row.Evidence, Source: SourceRegistry}
			}
		}
	})
	if err != nil {
		return nil, nil, err
	}
	if invalid != nil {
		return nil, nil, invalid
	}
	return news, typed, nil
}
