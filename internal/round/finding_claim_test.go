package round

import (
	"errors"
	"strconv"
	"testing"

	"github.com/l4ci/rota/internal/backlog"
	"github.com/l4ci/rota/internal/backlog/trackertest"
	"github.com/l4ci/rota/internal/marker"
	"github.com/l4ci/rota/internal/tracker"
	"github.com/l4ci/rota/internal/worker"
)

func TestFindingSinceAssignCurrentClaim(t *testing.T) {
	finding := marker.CommentHeader("finding") + "answer"
	legacy := marker.CommentHeader("feedback") + assignNote("ben", "ben/12-work")
	for _, tc := range []struct {
		name   string
		bodies []string
		want   bool
	}{
		{"fresh", []string{marker.Claim("ben@1"), finding}, true},
		{"stale before claim", []string{finding, marker.Claim("ben@1")}, false},
		{"same slot reassign", []string{marker.Claim("ben@1"), finding, marker.Release("ben@1"), marker.Claim("ben@1")}, false},
		{"handoff", []string{marker.Claim("dana@1"), finding, marker.Release("dana@1"), marker.Claim("ben@1")}, false},
		{"released", []string{marker.Claim("ben@1"), finding, marker.Release("ben@1")}, false},
		{"retry", []string{marker.Claim("ben@1"), finding, marker.Claim("ben@1")}, true},
		{"legacy", []string{marker.Claim("ben@1"), legacy, finding}, true},
		{"legacy stale", []string{marker.Claim("ben@1"), legacy, finding, marker.Release("ben@1"), marker.Claim("ben@1")}, false},
		{"competing", []string{marker.Claim("dana@1"), marker.Claim("ben@1"), finding}, false},
		{"no claim", []string{finding}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var cs []tracker.Comment
			for i, body := range tc.bodies {
				cs = append(cs, tracker.Comment{ID: strconv.Itoa(i + 1), Body: body})
			}
			for i, j := 0, len(cs)-1; i < j; i, j = i+1, j-1 {
				cs[i], cs[j] = cs[j], cs[i]
			}
			tr := &trackertest.Fake{Issues: []tracker.Issue{{Key: tracker.NumKey(12), State: "open", Comments: cs}}}
			be := &backlog.Issues{Tracker: tr}
			// The slot's exact claim is supplied by the acceptance path.
			got, err := be.FindingSinceClaim("12", "ben@1")
			if err != nil || got != tc.want {
				t.Fatalf("finding=%v err=%v want %v", got, err, tc.want)
			}
		})
	}
}

// A backend without a claim reader (file mode) uses a durable local log offset.
func TestAssignFindingBoundaryWithoutClaimReader(t *testing.T) {
	f := newAssignFixture(t)
	f.be.items["12"].Labels = []string{"decision:research"}
	if _, err := f.be.AddComment("12", "finding", "old answer"); err != nil {
		t.Fatal(err)
	}
	be := struct{ Board }{f.be}
	if _, err := f.env.Assign(bg, f.root, be, AssignOpts{ID: "12", Agent: "ben"}); err != nil {
		t.Fatal(err)
	}
	slot := worker.LoadRegistryTolerant(f.root).Slot("ben")
	if got, ok := slot.FindingStart(); !ok || got != 1 {
		t.Fatalf("boundary %v %v", got, ok)
	}
	if got, err := findingForSlot(be, "12", slot); err != nil || got {
		t.Fatalf("stale finding %v %v", got, err)
	}
	if _, err := f.be.AddComment("12", "finding", "new answer"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.env.Assign(bg, f.root, be, AssignOpts{ID: "12", Agent: "ben"}); err != nil {
		t.Fatal(err)
	}
	slot = worker.LoadRegistryTolerant(f.root).Slot("ben")
	if got, err := findingForSlot(be, "12", slot); err != nil || !got {
		t.Fatalf("resume lost fresh finding %v %v", got, err)
	}
}

func TestFindingBoundaryMissingOrUnreadable(t *testing.T) {
	f := newAssignFixture(t)
	_, _ = f.be.AddComment("12", "finding", "old answer")
	be := struct{ Board }{f.be}
	slot := worker.NewSlot("ben", "ben/12-work", "/unused", "main", "")
	if got, err := findingForSlot(be, "12", slot); err != nil || got {
		t.Fatalf("missing boundary accepted %v %v", got, err)
	}
	slot.SetFindingStart(-1)
	if got, err := findingForSlot(be, "12", slot); err != nil || got {
		t.Fatalf("invalid boundary accepted %v %v", got, err)
	}
	slot.SetFindingStart(2)
	if got, err := findingForSlot(be, "12", slot); err != nil || got {
		t.Fatalf("truncated history accepted %v %v", got, err)
	}
	f.be.commentsErr = errors.New("offline")
	if got, err := findingForSlot(be, "12", slot); err == nil || got {
		t.Fatalf("unreadable history accepted %v %v", got, err)
	}
}

func TestSlotFindingBoundaryLifecycle(t *testing.T) {
	s := worker.NewSlot("ben", "ben/12-work", "/unused", "main", "")
	s.Bind(worker.Binding{Task: "12", ClaimID: "ben@1", Attempt: "first"})
	s.SetFindingStart(0)
	if n, ok := s.FindingStart(); !ok || n != 0 {
		t.Fatalf("zero boundary %v %v", n, ok)
	}
	binding := worker.Binding{Task: s.Task(), ClaimID: s.ClaimID(), Attempt: s.Attempt()}
	s.Bind(binding)
	if _, ok := s.FindingStart(); !ok {
		t.Fatal("resume lost boundary")
	}
	binding.Attempt = "new-attempt"
	s.Bind(binding)
	if _, ok := s.FindingStart(); ok {
		t.Fatal("new attempt retained old boundary")
	}
	s.SetFindingStart(2)
	s.Unbind()
	if _, ok := s.FindingStart(); ok {
		t.Fatal("unbind retained boundary")
	}
}

// assignNote reproduces the legacy feedback format for compatibility fixtures.
func assignNote(agent, branch string) string {
	return "In progress: agent **" + agent + "** on branch `" + branch + "`."
}
