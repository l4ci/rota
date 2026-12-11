package verdict

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/l4ci/rota/internal/tracker"
)

// roundTripForge is an in-memory PR forge for the report round trip: it keeps
// comments, edits them in place and speaks as one authenticated user.
type roundTripForge struct {
	tracker.Forge
	notes []tracker.Comment
}

func (f *roundTripForge) MRNotes(context.Context, int) ([]tracker.Comment, error) {
	return f.notes, nil
}
func (f *roundTripForge) AuthenticatedUser(context.Context) (string, error) { return "me", nil }
func (f *roundTripForge) AddMRNote(_ context.Context, _ int, body string) (string, error) {
	id := fmt.Sprint(len(f.notes) + 1)
	f.notes = append(f.notes, tracker.Comment{ID: id, Body: body, Author: "me", CreatedAt: recAt.Add(time.Duration(len(f.notes)) * time.Second)})
	return id, nil
}
func (f *roundTripForge) EditMRNote(_ context.Context, _ int, id, body string) error {
	for i := range f.notes {
		if f.notes[i].ID == id {
			f.notes[i].Body = body
		}
	}
	return nil
}

// Cross reviews from two harnesses coexist at a head. Delivery and the PR
// upsert must keep both, so a fresh clone blocks where the original clone does.
func TestCrossHarnessReportRoundTrip(t *testing.T) {
	const head = "abcdef1234567890123456789012345678901234"
	ctx := context.Background()
	local := t.TempDir()
	rec := func(kind, v, harness string) {
		r := NewRecord(kind, v, head, Body{}, recAt)
		r.Harness = harness
		if _, err := AddBranch(local, "b", r); err != nil {
			t.Fatal(err)
		}
	}
	rec(ReviewSpec, Pass, "")
	rec(ReviewQuality, Pass, "")
	rec(ReviewCross, Fail, "reviewer-a")
	rec(ReviewCross, Pass, "reviewer-b")

	forge := &roundTripForge{}
	post := func() {
		for _, r := range DeliveryBranchRecords(Load(local).Branches["b"]) {
			if err := tracker.PostReport(ctx, forge, 9, RenderReport(r, nil)); err != nil {
				t.Fatal(err)
			}
		}
	}
	post()
	post() // identical repost is idempotent
	if len(forge.notes) != 4 {
		t.Fatalf("posted reports = %d, want 4 (spec, quality, two cross)", len(forge.notes))
	}

	fresh := t.TempDir()
	if err := RecoverPR(ctx, fresh, "b", head, 9, forge); err != nil {
		t.Fatal(err)
	}
	for name, root := range map[string]string{"local": local, "recovered": fresh} {
		list := Load(root).Branches["b"]
		if d := BlockingGate(list, head, false); !d.Blocked || d.Record.Harness != "reviewer-a" {
			t.Errorf("%s: decision %+v, want blocked by reviewer-a", name, d)
		}
		need := Need{Depth: "full", HasSpec: true, Cross: true}
		if cov := CoverageAt(list, head, need); !cov.Covered() {
			t.Errorf("%s: coverage %+v", name, cov)
		}
	}

	// A later PASS from the same harness replaces only that harness's report.
	rec(ReviewCross, Pass, "reviewer-a")
	post()
	if len(forge.notes) != 4 {
		t.Fatalf("repost grew the thread to %d", len(forge.notes))
	}
	if !strings.Contains(forge.notes[2].Body, "Verdict: **PASS**") {
		t.Fatalf("reviewer-a report not updated:\n%s", forge.notes[2].Body)
	}
}
