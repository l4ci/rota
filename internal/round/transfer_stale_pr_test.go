package round

import (
	"errors"
	"strings"
	"testing"

	"github.com/l4ci/rota/internal/exitcode"
	"github.com/l4ci/rota/internal/worker"
)

// #4561 AC-1: a queued PR the forge shows merged or closed is not handed to
// the receiver: the transfer reports that no open PR exists and moves nothing.
func TestTransferDoesNotBindTheReceiverToAMergedOrClosedQueuedPR(t *testing.T) {
	for _, state := range []string{"merged", "closed"} {
		t.Run(state, func(t *testing.T) {
			f := newMoveFx(t)
			f.queueBen(t)
			f.forge.states = map[int]string{7: state}
			_, err := f.transfer("12", "dana", nil)
			if err == nil {
				t.Fatal("transfer must refuse")
			}
			var ee *exitcode.Error
			if !errors.As(err, &ee) || ee.Exit != exitcode.ExitResolution || !strings.Contains(err.Error(), "no open PR exists") || !strings.Contains(err.Error(), state) {
				t.Errorf("refusal: %v", err)
			}
			if s := f.slot("dana"); s.Task() != "" || s.PR() != "" {
				t.Errorf("dana bound to %q, PR %q", s.Task(), s.PR())
			}
			if worker.LoadRegistryTolerant(f.root).QueuedIssue("12") == nil {
				t.Error("the queued record must stay")
			}
			if f.be.claims["12"] != "ben@1" {
				t.Errorf("claim %q", f.be.claims["12"])
			}
		})
	}
}

// #4561 AC-2: an open queued PR and its relay log still go to the receiver.
func TestTransferHandsAnOpenQueuedPRAndItsRelaysToTheReceiver(t *testing.T) {
	f := newMoveFx(t)
	f.queueBen(t)
	f.forge.states = map[int]string{7: "open"}
	if err := worker.Update(f.root, func(doc *worker.Doc) {
		q := doc.QueuedIssue("12")
		q.Relays = []any{"relay one"}
		doc.QueuePR(*q)
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.transfer("12", "dana", nil); err != nil {
		t.Fatal(err)
	}
	s := f.slot("dana")
	if s.Task() != "12" || s.PR() != "https://github.com/o/r/pull/7" {
		t.Errorf("dana holds %q with PR %q", s.Task(), s.PR())
	}
	if len(s.Relays()) == 0 {
		t.Error("the relay log must move with the PR")
	}
	if worker.LoadRegistryTolerant(f.root).QueuedIssue("12") != nil {
		t.Error("the queued record must go")
	}
	if !strings.Contains(f.host.sent, "is already open") {
		t.Errorf("brief must name the open PR: %q", f.host.sent)
	}
}
