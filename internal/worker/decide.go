package worker

import (
	"fmt"
	"time"

	"github.com/l4ci/rota/internal/stamp"
)

// Decide merges a worker event with the current pane observation. A busy,
// dead, limited or permission state wins this observation without answering
// a question. Questions stand until explicitly retired; lastChange only
// expires completion events. A heartbeat never decides a row.
func Decide(ev *Event, row PollRow, lastChange time.Time) PollRow {
	out, _ := decide(ev, row, lastChange)
	return out
}

// decide is Decide that also says whether the event decided the row.
func decide(ev *Event, row PollRow, lastChange time.Time) (PollRow, bool) {
	if ev == nil {
		return row, false
	}
	spec, _ := EventSpecFor(ev.Kind)
	if spec.Poll == "" { // a heartbeat, or a kind the table does not know
		return row, false
	}
	switch row.State {
	case StateBusy, StateDead, StateLimited, StateNeedsPermission:
		return row, false
	}
	if ev.TS == "" {
		return row, false
	}
	ts, err := stamp.Parse(ev.TS)
	if err != nil {
		// A drifted format must not turn the event into a silent no-op.
		return PollRow{row.Name, StateBlocked, fmt.Sprintf("worker event %d has an unreadable ts %q: %v", ev.Seq, ev.TS, err)}, true
	}
	if spec.Poll != StateBlocked && ts.Before(lastChange) {
		return row, false
	}
	switch spec.Poll {
	case StateBlocked:
		// Whatever sentinel the pane shows is older than the event: a relay
		// and a rest left it in scrollback.
		return PollRow{row.Name, StateBlocked, ev.Body}, true
	case StateDone:
		if row.State == StateDone {
			// The sentinel says the same, with the PR. The event still keys the
			// row: a second done for the same PR reads the same sentinel, and
			// without the seq `round wait` would take it for the one it returned.
			return row, true
		}
		evidence := ev.Body
		if evidence == "" {
			evidence = noPREvidence
		}
		return PollRow{row.Name, StateDone, evidence}, true
	}
	return row, false
}

// noPREvidence is the evidence of a done event that knew no PR: `worker done`
// runs before the PR is opened.
const noPREvidence = "worker done (recorded event), no PR recorded yet"
