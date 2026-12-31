package worker

import (
	"fmt"
	"slices"
	"strings"

	"github.com/l4ci/rota/internal/exitcode"
	"github.com/l4ci/rota/internal/host"
)

// A worker's typed question (`worker send --question` or `--blocked`) and what
// its pane shows are two channels. TakeQuestion returns the question from the
// registry, once, by the mark on the event itself. Pane rows keep the `seen`
// cursor. The question claims only the pane text that is the asking turn's own
// (questionRow); every other row is decided as if no question stood.
//
// The question stands until a sent relay or a dispatch, a newer event, release,
// a solo report, or a pane that proves a later turn (questionSpent).

// IsQuestion says the event waits for an answer. A nil event does not.
func (ev *Event) IsQuestion() bool {
	if ev == nil {
		return false
	}
	spec, _ := EventSpecFor(ev.Kind)
	return spec.Poll == StateBlocked
}

// HasQuestion reports a standing question, returned by a watch or not.
func HasQuestion(s *Slot) bool { return s != nil && s.Event().IsQuestion() }

// TakeQuestion returns one question no watch or wait has returned yet and marks
// it returned, under the registry lock. It needs no host session. typed lists
// every selected slot with a standing question, so an autopilot does not report
// one again as a generic state item. An empty selection means every slot.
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
			if !HasQuestion(s) || len(selection) > 0 && !slices.Contains(selection, s.Name()) {
				continue
			}
			typed = append(typed, s.Name())
			if ev := s.Event(); news == nil && !ev.Returned {
				s.markEvent("returned", true)
				news = &WaitResult{Slot: s.Name(), State: StateBlocked, Evidence: ev.Body, Source: SourceRegistry}
			}
		}
	})
	if err == nil {
		err = invalid
	}
	return news, typed, err
}

// observeTurn records what one capture proves about the turn, before the event
// and the relay gate change the row. A sentinel outranks movement in the row,
// so the host's own `working` is read beside it: the asked line stays on screen
// while the answered worker runs. A pane that only redraws under a native idle
// proves nothing.
func (t *pollTarget) observeTurn(st, ev string, moved bool, native string) {
	t.reading = seenKey(st, ev)
	if t.fault {
		t.rested, t.working = false, false
		return
	}
	atRest := native == host.StatusIdle || native == host.StatusDone
	t.working = native == host.StatusWorking || st == StateBusy && !atRest
	t.rested = !t.working && !moved && (st == StateDone || st == StateBlocked || st == StateIdle)
}

// weigh merges the slot's standing event into the pane row and says whether the
// event decided it.
func (t pollTarget) weigh(row PollRow) (PollRow, bool) {
	if t.ev.IsQuestion() {
		return t.questionRow(row)
	}
	return decide(t.ev, row, t.lastChange)
}

// questionRow reads a pane row beside a standing question. Text the asking turn
// left on screen is the question itself: a rest with no sentinel, its own
// ROTA-BLOCKED line, a done reported before it asked. Any other row, a provider
// fault included, is the pane's own.
func (t pollTarget) questionRow(row PollRow) (PollRow, bool) {
	own := false
	switch row.State {
	case StateIdle, StateUnknown:
		own = true
	case StateBusy:
		own = row.Evidence == relayEchoEvidence
	case StateBlocked:
		own = !t.fault && (t.ev.Rested == "" || row.Evidence == t.ev.Body || seenKey(row.State, row.Evidence) == t.ev.Rested)
	case StateDone: // past a pending relay's echo it is always newer
		own = t.relayPending == 0 && (sameReport(row.Evidence, t.ev.Reported) || t.seen == rowKey(t, row))
	}
	if own {
		return PollRow{t.name, StateBlocked, t.ev.Body}, true
	}
	return row, false
}

// reportUnread is Event.Reported of a question from a done slot whose report no
// poll or wait had read: `worker done` records no issues. The first done row
// read beside the question is returned, and recorded here in its place.
const reportUnread = "?"

// reportedDone is the evidence of the done the slot reported before now, "" for
// none. A PR can be recorded without a report, issues and a finding cannot.
func reportedDone(s *Slot) string {
	if s.PR() != "" && (IsDone(s.State()) || len(s.Relays()) > 0) {
		return s.PR()
	}
	if r := s.ReviewResult(); r.NoFindings() {
		return "issues:none"
	} else if r.Complete() {
		return "issues:" + strings.Join(r.Issues(), ",")
	}
	if id := s.Finding(); id != "" {
		return "finding:" + id
	}
	if IsDone(s.State()) {
		return reportUnread
	}
	return ""
}

// sameReport: evidence names what reported does, however the worker spelled it.
func sameReport(evidence, reported string) bool {
	if r := ParseReviewResult(evidence); r.Complete() {
		return r.Equal(ParseReviewResult(reported))
	}
	if id, ok := ParseFindingDone(evidence); ok {
		old, _ := ParseFindingDone(reported)
		return id == old
	}
	return evidence == reported
}

// MarkQuestionRest records that the host reports the session of before at rest,
// with pane as its text, for the question before holds.
func MarkQuestionRest(root string, before *Slot, pane, native string) error {
	t := slotTarget(before)
	st, ev, fault := classifyFor(t.kind, pane, false, 60, host.AgentStatus{State: native})
	t.fault = fault
	if t.observeTurn(st, ev, false, native); !t.rested {
		return nil
	}
	_, err := UpdateSlot(root, t.name, func(s *Slot) {
		if ev := s.Event(); ev != nil && ev.Seq == t.ev.Seq && s.PaneHandle() == t.handle {
			s.MarkQuestionRested(t.reading)
		}
	})
	return err
}

// questionSpent: the row proves a turn after the one that asked, so the question
// was answered where rota could not see it (typed into the pane). That is a
// sentinel the asking turn did not print, or work after its rest; work with no
// rest before it may still be the asking turn. A question no watch has returned
// is never spent this way, and a done that may predate the question is no proof.
func (t pollTarget) questionSpent(r PollRow) bool {
	newSentinel := t.evSeq == 0 && (r.State == StateDone && t.ev.Reported != reportUnread || r.State == StateBlocked && !t.fault)
	return t.ev.Returned && (newSentinel || t.ev.Rested != "" && t.working)
}
