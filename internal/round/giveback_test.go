package round

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/l4ci/rota/internal/backlog"
	"github.com/l4ci/rota/internal/backlog/trackertest"
	"github.com/l4ci/rota/internal/marker"
	"github.com/l4ci/rota/internal/tracker"
	"github.com/l4ci/rota/internal/worker"
)

func TestWindDownClearsReviewState(t *testing.T) {
	f := newAssignFixture(t)
	if _, err := f.assign("12", "ben", nil); err != nil {
		t.Fatal(err)
	}
	remote := &trackertest.Fake{Issues: []tracker.Issue{{Key: tracker.NumKey(12), Title: "Returned work", State: "open", Labels: []string{"needs-review"}}}}
	be := &backlog.Issues{Tracker: remote, Cfg: map[string]any{}}
	if won, _, err := be.Claim("12", "ben@1"); err != nil || !won {
		t.Fatalf("claim: %v %v", won, err)
	}
	if _, err := be.SetState("12", "needs-review"); err != nil {
		t.Fatal(err)
	}
	f.verifyWith(t, `["true"]`)
	res, err := f.env.WindDown(bg, f.root, be, WindDownOpts{Settings: f.set})
	if err != nil || outcomes(res)["ben"] != OutcomeParked {
		t.Fatalf("wind-down: %+v %v", res, err)
	}
	if slices.Contains(remote.Issues[0].Labels, "needs-review") {
		t.Fatalf("parked issue retains needs-review: %v", remote.Issues[0].Labels)
	}
}

func TestWindDownUsesReleaseRecoveryRules(t *testing.T) {
	for _, mode := range []string{"sweep", "sibling", "undo"} {
		t.Run(mode, func(t *testing.T) {
			f := newAssignFixture(t)
			if _, err := f.assign("12", "ben", nil); err != nil {
				t.Fatal(err)
			}
			switch mode {
			case "sweep":
				f.be.more = map[string][]string{"12": {"ben@9"}}
			case "sibling":
				if won, _, err := f.be.ClaimShared("12", "dana@1", 2); err != nil || !won {
					t.Fatalf("sibling claim: %v %v", won, err)
				}
				if err := worker.Update(f.root, func(d *worker.Doc) {
					d.SetBestOf(worker.BestOf{Issue: "12", Attempts: []worker.BestOfAttempt{{Slot: "ben", ClaimID: "ben@1"}, {Slot: "dana", ClaimID: "dana@1"}}})
				}); err != nil {
					t.Fatal(err)
				}
			case "undo":
				f.be.failState = errors.New("tracker down")
			}
			_, err := f.windDown(func(o *WindDownOpts) { o.NoVerify = true })
			if mode == "undo" {
				if err == nil || !strings.Contains(err.Error(), "tracker down") {
					t.Fatalf("want tracker failure: %v", err)
				}
				if f.be.claims["12"] != "ben@1" || f.be.bstates["12"] != "in-progress" || worker.LoadRegistryTolerant(f.root).Slot("ben").Task() != "12" {
					t.Fatal("failed wind-down must restore the claim and keep the slot bound")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if mode == "sibling" {
				if f.be.claims["12"] != "dana@1" || f.be.bstates["12"] != "in-progress" {
					t.Fatalf("sibling lost its state or claim: %v %v", f.be.claims, f.be.bstates)
				}
			} else if claims := f.be.held("12"); len(claims) != 0 {
				t.Fatalf("stray claims remain: %v", claims)
			}
		})
	}
}

// Cover the release seam through its callers. Expectations describe persisted
// effects, rather than the private step names or their implementation.
func TestGiveBackReasonParts(t *testing.T) {
	for _, tc := range []struct {
		name, id           string
		run                func(*testing.T, *moveFx) error
		parked, comment    bool
		claim, state, task string
		clock              bool
	}{
		{name: "return", id: "12", parked: true, comment: true,
			run: func(t *testing.T, f *moveFx) error { _, err := f.ret("ben", "stuck", nil); return err }},
		{name: "reclaim", id: "12", parked: true, comment: true,
			run: func(t *testing.T, f *moveFx) error { f.agents(); _, err := f.reclaim("ben", nil); return err }},
		{name: "wind-down", id: "12", parked: true,
			run: func(t *testing.T, f *moveFx) error {
				gitIn(t, f.root, "merge", "--ff-only", f.slot("ben").Branch())
				_, err := f.env.WindDown(bg, f.root, f.be, WindDownOpts{Settings: f.set, NoVerify: true})
				return err
			}},
		{name: "merged", id: "12", parked: true, claim: "ben@1", state: "in-progress",
			run: func(t *testing.T, f *moveFx) error {
				if err := editSlot(f.root, "ben", func(s *worker.Slot) error { return s.MarkState("done", "") }); err != nil {
					return err
				}
				return f.env.parkMerged(bg, f.root, "ben")
			}},
		{name: "to human", id: "12", parked: true, comment: true,
			run: func(t *testing.T, f *moveFx) error { _, err := f.transfer("12", HumanTarget, nil); return err }},
		{name: "to slot", id: "12", parked: true, comment: true, claim: "dana@1", state: "in-progress", clock: true,
			run: func(t *testing.T, f *moveFx) error { _, err := f.transfer("12", "dana", nil); return err }},
		{name: "bundle member to human", id: "15", comment: true, task: "12",
			run: func(t *testing.T, f *moveFx) error { _, err := f.transfer("15", HumanTarget, nil); return err }},
		{name: "bundle lead to human", id: "12", comment: true, task: "15",
			run: func(t *testing.T, f *moveFx) error { _, err := f.transfer("12", HumanTarget, nil); return err }},
		{name: "no PR", id: "12", parked: true, comment: true,
			run: func(t *testing.T, f *moveFx) error {
				f.mintReview(t, "12")
				f.reportIssues(t, "ben", "#139")
				return f.env.closeReview(bg, f.root, f.be, f.slot("ben"))
			}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newMoveFx(t)
			if strings.HasPrefix(tc.name, "bundle") {
				f.bundled(t, "15")
			}
			branch := f.slot("ben").Branch()
			at := f.now.Add(-72 * time.Hour).UTC().Truncate(time.Second)
			if err := worker.ClearItemStart(f.root, tc.id); err != nil {
				t.Fatal(err)
			}
			for _, id := range []string{tc.id, "99"} {
				if err := worker.RecordItemStart(f.root, id, at); err != nil {
					t.Fatal(err)
				}
			}
			if err := tc.run(t, f); err != nil {
				t.Fatal(err)
			}
			wantBranch := branch
			if tc.parked {
				wantBranch = "park/ben"
			}
			if got := gitIn(t, f.wt("ben"), "branch", "--show-current"); got != wantBranch {
				t.Errorf("worktree: got %q, want %q", got, wantBranch)
			}
			hasComment := false
			for _, c := range f.be.comments[tc.id] {
				hasComment = hasComment || marker.HasHandoff(c) || strings.HasPrefix(c, "Review done:")
			}
			if hasComment != tc.comment {
				t.Errorf("comment: got %v, want %v", hasComment, tc.comment)
			}
			if got := f.be.claims[tc.id]; got != tc.claim {
				t.Errorf("claim: got %q, want %q", got, tc.claim)
			}
			if got := f.be.bstates[tc.id]; got != tc.state {
				t.Errorf("state: got %q, want %q", got, tc.state)
			}
			reg := worker.LoadRegistryTolerant(f.root)
			if got := reg.Slot("ben").Task(); got != tc.task {
				t.Errorf("slot: got %q, want %q", got, tc.task)
			}
			got, ok := reg.ItemStart(tc.id)
			if ok != tc.clock || ok && !got.Equal(at) {
				t.Errorf("clock: got %v %v, want retained %v", got, ok, tc.clock)
			}
			if got, ok := reg.ItemStart("99"); !ok || !got.Equal(at) {
				t.Error("unrelated clock changed")
			}
		})
	}
}
