package round

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/l4ci/rota/internal/marker"
	"github.com/l4ci/rota/internal/worker"
)

// deliverFixtures are the four items AC-3 names, set up on issue 13 before it
// is assigned. want is what the brief and accept must both say.
var deliverFixtures = map[string]struct {
	setup func(f *moveFx, t *testing.T)
	want  Deliverable
}{
	"unminted review-shaped title": {func(f *moveFx, t *testing.T) { f.be.items["13"].Title = ReviewTitle("cli") }, DeliverPR},
	"local mint": {func(f *moveFx, t *testing.T) {
		f.be.items["13"].Title = ReviewTitle("cli")
		if err := worker.Update(f.root, func(d *worker.Doc) { RecordReviewItems(d, []string{"13"}) }); err != nil {
			t.Fatal(err)
		}
	}, DeliverReview},
	"trusted mint on a support machine": {func(f *moveFx, t *testing.T) {
		f.be.items["13"].Title = ReviewTitle("cli")
		f.be.comments["13"] = append(f.be.comments["13"], marker.ReviewMintedLine(37)+"\nMinted by main in round 37.")
		f.be.authors = map[string][]string{"13": make([]string, len(f.be.comments["13"]))}
		f.be.authors["13"][len(f.be.comments["13"])-1] = "maintainer"
	}, DeliverReview},
	"research item": {func(f *moveFx, t *testing.T) { f.be.items["13"].Labels = []string{"decision:research"} }, DeliverFinding},
}

// The brief an assignment writes and the slot's accept verdict come from one
// answer, so a worker is never told to skip a PR that accept then refuses.
func TestBriefAndAcceptAgreeOnWhatAnItemDelivers(t *testing.T) {
	for name, tc := range deliverFixtures {
		t.Run(name, func(t *testing.T) {
			f := newMoveFx(t)
			tc.setup(f, t)
			res, err := f.assign("13", "dana")
			if err != nil {
				t.Fatal(err)
			}
			brief := res.Brief
			if got := strings.Contains(brief, "architecture-review item"); got != (tc.want == DeliverReview) {
				t.Errorf("review brief = %v, want %v:\n%s", got, tc.want == DeliverReview, brief)
			}
			if got := strings.Contains(brief, "research item"); got != (tc.want == DeliverFinding) {
				t.Errorf("research brief = %v, want %v", got, tc.want == DeliverFinding)
			}
			if got := f.env.acceptable(bg, f.root, f.be, f.slot("dana")); got != (tc.want != DeliverPR) {
				t.Errorf("acceptable = %v, brief delivers %v", got, tc.want)
			}
			if got, err := f.env.Deliverable(bg, f.root, f.be, f.be.items["13"]); err != nil || got != tc.want {
				t.Errorf("Deliverable = %v, %v, want %v", got, err, tc.want)
			}
		})
	}
}

// failingTrustForge cannot say who may push.
type failingTrustForge struct{ Forge }

func (failingTrustForge) CanPush(context.Context, string) (bool, error) {
	return false, errors.New("permission lookup failed")
}

// A failed permission lookup is an error, not "unminted": no brief is written.
func TestAssignReportsFailedMintLookup(t *testing.T) {
	f := newMoveFx(t)
	deliverFixtures["trusted mint on a support machine"].setup(f, t)
	f.env.Forge = failingTrustForge{f.env.Forge}
	_, err := f.assign("13", "dana")
	if err == nil || !strings.Contains(err.Error(), "permission lookup failed") {
		t.Fatalf("err = %v, want the lookup failure", err)
	}
	if f.slot("dana").Task() != "" {
		t.Error("a failed lookup leaves the slot unassigned")
	}
}

// An ordinary title starts no tracker read for the mint check.
func TestDeliverableOrdinaryItemReadsNoComments(t *testing.T) {
	f := newMoveFx(t)
	f.env.Forge = failingTrustForge{f.env.Forge}
	if got, err := f.env.Deliverable(bg, f.root, f.be, f.be.items["13"]); err != nil || got != DeliverPR {
		t.Fatalf("%v %v", got, err)
	}
}
