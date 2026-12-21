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
	edits int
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
	f.edits++
	for i := range f.notes {
		if f.notes[i].ID == id {
			f.notes[i].Body = body
			f.notes[i].UpdatedAt = recAt.Add(time.Duration(len(f.notes)+f.edits) * time.Second)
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

func TestCombinedReportRoundTrip(t *testing.T) {
	const head = "abcdef1234567890123456789012345678901234"
	ctx := context.Background()
	local := t.TempDir()
	r := NewRecord(ReviewSpec, Pass, head, Body{Summary: "Both axes checked."}, recAt)
	if _, err := AddBranch(local, "b", NewRecord(ReviewQuality, Fail, head, Body{}, recAt)); err != nil {
		t.Fatal(err)
	}
	if _, err := AddCombinedBranch(local, "b", r); err != nil {
		t.Fatal(err)
	}
	for _, axis := range CoreReviewsAtHead(Load(local).Branches["b"], head) {
		if axis.Combined != Pass {
			t.Fatalf("old FAIL tainted joint record: %+v", axis)
		}
	}
	forge := &roundTripForge{}
	post := func() {
		t.Helper()
		delivery := DeliveryBranchRecords(Load(local).Branches["b"])
		if len(delivery) != 1 {
			t.Fatalf("delivery: %+v", delivery)
		}
		if err := tracker.PostReport(ctx, forge, 9, RenderReport(delivery[0], nil)); err != nil {
			t.Fatal(err)
		}
	}
	// Resume after local persistence, then after remote delivery; neither retry edits.
	post()
	post()
	if _, err := AddCombinedBranch(local, "b", r); err != nil {
		t.Fatal(err)
	}
	post()
	if len(forge.notes) != 1 || forge.edits != 0 {
		t.Fatalf("notes=%d edits=%d", len(forge.notes), forge.edits)
	}
	for _, tc := range []struct {
		name, author, sha string
		want              int
	}{
		{"trusted", "me", head, 2}, {"untrusted", "outsider", head, 0}, {"stale", "me", "1111111111111111111111111111111111111111", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fresh := t.TempDir()
			note := forge.notes[0]
			note.Author = tc.author
			source := &lookupSource{self: "me", notes: []tracker.Comment{note}}
			if err := RecoverPR(ctx, fresh, "b", tc.sha, 9, source); err != nil {
				t.Fatal(err)
			}
			list := Load(fresh).Branches["b"]
			if len(list) != tc.want {
				t.Fatalf("records: %+v", list)
			}
			if tc.want == 2 && !CoverageAt(list, head, Need{Depth: "full", HasSpec: true}).Covered() {
				t.Fatalf("missing recovered coverage: %+v", list)
			}
		})
	}
	// Identical independently recorded bodies still publish as distinct reviews.
	independent := t.TempDir()
	for _, kind := range []string{ReviewSpec, ReviewQuality} {
		r.Kind = kind
		if _, err := AddBranch(independent, "b", r); err != nil {
			t.Fatal(err)
		}
	}
	if got := DeliveryBranchRecords(Load(independent).Branches["b"]); len(got) != 2 {
		t.Fatalf("independent reports: %+v", got)
	}
	// A later independent axis breaks the explicit pair.
	r.Kind = ReviewSpec
	r.Verdict = Fail
	if _, err := AddBranch(local, "b", r); err != nil {
		t.Fatal(err)
	}
	delivery := DeliveryBranchRecords(Load(local).Branches["b"])
	if len(delivery) != 2 || delivery[0].Joint != "" || delivery[1].Joint != "" {
		t.Fatalf("broken pair: %+v", delivery)
	}
}

func TestRecoverMixedReviewAfterEdit(t *testing.T) {
	const head = "abcdef1234567890123456789012345678901234"
	for _, axis := range []string{ReviewSpec, ReviewQuality} {
		t.Run(axis, func(t *testing.T) {
			ctx := context.Background()
			f := &roundTripForge{}
			root := t.TempDir()
			at := recAt
			post := func(kind, value string, joint bool) {
				t.Helper()
				at = at.Add(time.Second)
				r := NewRecord(kind, value, head, Body{}, at)
				if joint {
					r.Joint = jointIdentity(r)
				}
				if err := tracker.PostReport(ctx, f, 9, RenderReport(r, nil)); err != nil {
					t.Fatal(err)
				}
			}
			post(axis, Pass, false)
			post(ReviewSpec, Pass, true)
			if err := RecoverPR(ctx, root, "b", head, 9, f); err != nil {
				t.Fatal(err)
			}
			post(axis, Fail, false)
			if len(f.notes) != 2 || f.edits != 1 {
				t.Fatalf("notes %d edits %d", len(f.notes), f.edits)
			}
			for _, clone := range []string{root, t.TempDir()} {
				if err := RecoverPR(ctx, clone, "b", head, 9, f); err != nil {
					t.Fatal(err)
				}
				if d := BlockingGate(Load(clone).Branches["b"], head, false); !d.Blocked {
					t.Fatalf("new independent %s FAIL lost to older combined PASS", axis)
				}
			}
			// A combined review with unchanged prose still supersedes the
			// intervening independent failure. The original thread does not grow.
			post(ReviewSpec, Pass, true)
			if len(f.notes) != 2 || f.edits != 2 {
				t.Fatalf("repeat: notes %d edits %d", len(f.notes), f.edits)
			}
			if err := RecoverPR(ctx, root, "b", head, 9, f); err != nil {
				t.Fatal(err)
			}
			if d := BlockingGate(Load(root).Branches["b"], head, false); d.Blocked {
				t.Fatal("new combined PASS did not supersede independent FAIL")
			}
		})
	}
}

func TestRecoveredReviewsNeverReposted(t *testing.T) {
	const head = "abcdef1234567890123456789012345678901234"
	ctx := context.Background()
	f := &roundTripForge{}
	combined := NewRecord(ReviewSpec, Pass, head, Body{}, recAt.Add(-time.Minute))
	combined.Joint = jointIdentity(combined)
	if err := tracker.PostReport(ctx, f, 9, RenderReport(combined, nil)); err != nil {
		t.Fatal(err)
	}
	cache := t.TempDir()
	if err := RecoverPR(ctx, cache, "b", head, 9, f); err != nil {
		t.Fatal(err)
	}
	newer := NewRecord(ReviewSpec, Fail, head, Body{}, recAt.Add(time.Second))
	if err := tracker.PostReport(ctx, f, 9, RenderReport(newer, nil)); err != nil {
		t.Fatal(err)
	}
	for _, retry := range DeliveryBranchRecords(Load(cache).Branches["b"]) {
		if err := tracker.PostReport(ctx, f, 9, RenderReport(retry, nil)); err != nil {
			t.Fatal(err)
		}
	}
	fresh := t.TempDir()
	if err := RecoverPR(ctx, fresh, "b", head, 9, f); err != nil {
		t.Fatal(err)
	}
	if _, blocked := BlockingAtHead(Load(fresh).Branches["b"], head); !blocked || f.edits != 0 {
		t.Fatalf("cached PASS overrode FAIL, edits %d", f.edits)
	}
}

func TestRecoverMixedReviewTiePreservesBlockingEvidence(t *testing.T) {
	const head = "abcdef1234567890123456789012345678901234"
	for _, blocking := range []Body{
		{Findings: []Finding{{Severity: "major", Title: "must fix"}}},
		{Items: []ItemVerdict{{ID: "#12", Verdict: Fail}}},
	} {
		for _, swap := range []bool{false, true} {
			for _, jointBlocks := range []bool{false, true} {
				a := NewRecord(ReviewSpec, Concerns, head, blocking, recAt)
				b := NewRecord(ReviewSpec, Concerns, head, Body{Findings: []Finding{{Severity: "minor", Title: "advisory"}}}, recAt)
				if jointBlocks {
					a.Joint = jointIdentity(a)
				} else {
					b.Joint = jointIdentity(b)
				}
				if swap {
					a, b = b, a
				}
				f := &roundTripForge{notes: []tracker.Comment{
					{Author: "me", Body: RenderReport(a, nil), CreatedAt: recAt.Add(-time.Minute), UpdatedAt: recAt},
					{Author: "me", Body: RenderReport(b, nil), CreatedAt: recAt},
				}}
				root := t.TempDir()
				if err := RecoverPR(context.Background(), root, "b", head, 9, f); err != nil {
					t.Fatal(err)
				}
				if _, blocked := BlockingAtHead(Load(root).Branches["b"], head); !blocked {
					t.Errorf("lost blocking report with swap=%t jointBlocks=%t", swap, jointBlocks)
				}
			}
		}
	}
}
