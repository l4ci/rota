package round

import (
	"errors"
	"testing"
	"time"

	"github.com/l4ci/rota/internal/tracker"
	"github.com/l4ci/rota/internal/worker"
)

// A comment that arrived while the PR was in rework is still relayed after the
// issue moved to another slot, also when the first dispatch failed: the
// receiver goes on from the sender's cursor.
func TestTransferKeepsTheSendersReviewCursor(t *testing.T) {
	for _, tc := range []struct {
		name string
		fail bool
	}{{"dispatched", false}, {"resumed after a failed dispatch", true}} {
		t.Run(tc.name, func(t *testing.T) {
			f, fg, o := reviewFx(t)
			// "please rename x" was relayed; the later comment reached ben mid-fix.
			const relayed = "2026-10-08T10:00:00Z#n1"
			fg.notes = append(fg.notes, tracker.Comment{ID: "2", Author: "rev", Body: "also drop y", CreatedAt: time.Date(2026, 10, 8, 11, 0, 0, 0, time.UTC)})
			if _, err := worker.UpdateSlot(f.root, "ben", func(s *worker.Slot) {
				s.SetReviewSeen(relayed)
				_ = s.MarkState("busy", "")
			}); err != nil {
				t.Fatal(err)
			}
			if tc.fail {
				f.host.sendErr = errors.New("no pane")
				if _, err := f.transfer("12", "dana", nil); err == nil {
					t.Fatal("dispatch must fail")
				}
				f.host.sendErr = nil
				if _, err := worker.UpdateSlot(f.root, "dana", func(s *worker.Slot) { _ = s.MarkState("idle", "") }); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := f.transfer("12", "dana", nil); err != nil {
				t.Fatal(err)
			}
			if _, err := worker.UpdateSlot(f.root, "dana", func(s *worker.Slot) {
				if s.PR() != "" || !s.AwaitingDone() {
					t.Errorf("dana must wait for its own done: PR %q, awaitingDone %v", s.PR(), s.AwaitingDone())
				}
				s.SetPR("https://github.com/o/r/pull/9")
				s.BaselineReview(time.Now())
				_ = s.MarkState("done", "")
			}); err != nil {
				t.Fatal(err)
			}
			o.Slot = "dana"
			got, err := f.env.ReviewRelay(bg, f.root, o)
			if err != nil {
				t.Fatal(err)
			}
			if got.Items != 1 {
				t.Errorf("relayed %d comments, want the one that arrived during the rework: %+v", got.Items, got)
			}
		})
	}
}

// A new assignment, also of the issue the slot held before, starts with no
// cursor, PR or relays of the last one.
func TestAssignStartsWithoutTheLastAssignmentsReviewState(t *testing.T) {
	f, _, o := reviewFx(t)
	if _, err := f.env.ReviewRelay(bg, f.root, o); err != nil {
		t.Fatal(err)
	}
	if s := f.slot("ben"); s.ReviewSeen() == "" || len(s.Relays()) != 1 {
		t.Fatalf("fixture: seen %q relays %d", s.ReviewSeen(), len(s.Relays()))
	}
	if _, err := f.ret("ben", "try again", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := f.assign("12", "ben"); err != nil {
		t.Fatal(err)
	}
	if s := f.slot("ben"); s.Task() != "12" || s.PR() != "" || s.ReviewSeen() != "" || len(s.Relays()) != 0 {
		t.Errorf("task %q PR %q seen %q relays %v", s.Task(), s.PR(), s.ReviewSeen(), s.Relays())
	}
}

// A PR taken from the review queue by hand goes on from the record's cursor,
// so a comment made during the rework is still relayed after the receiver's
// done, as after a transfer from a slot.
func TestTransferOfAQueuedPRKeepsItsReviewCursor(t *testing.T) {
	f, fg := followFx(t)
	seen := f.queued()[0].ReviewSeen
	if _, err := f.transfer("12", "dana", nil); err != nil {
		t.Fatal(err)
	}
	fg.notes = []tracker.Comment{{ID: "2", Author: "alice", Body: "also drop the log", CreatedAt: f.later(time.Hour)}}
	if _, err := worker.UpdateSlot(f.root, "dana", func(s *worker.Slot) {
		s.BaselineReview(f.later(2 * time.Hour))
		_ = s.MarkState("done", "")
	}); err != nil {
		t.Fatal(err)
	}
	if got := f.slot("dana").ReviewSeen(); got != seen {
		t.Errorf("dana's cursor is %q, want the queued record's %q", got, seen)
	}
	got, err := f.env.ReviewRelay(bg, f.root, ReviewOpts{Slot: "dana", Forge: fg, MaxBounces: 3})
	if err != nil {
		t.Fatal(err)
	}
	if got.Items != 1 {
		t.Errorf("relayed %d comments, want the one made during the rework: %+v", got.Items, got)
	}
}
