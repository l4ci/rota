package round

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/l4ci/rota/internal/blockedby"
	"github.com/l4ci/rota/internal/gittest"
	"github.com/l4ci/rota/internal/tracker"
	"github.com/l4ci/rota/internal/worker"
)

const orphanURL = "https://github.com/o/r/pull/7"

func orphanPR12(branch string) tracker.PR {
	return tracker.PR{Number: 7, Branch: branch, Base: "main", URL: orphanURL, Body: "Closes #12", SameRepository: true}
}

// reapedBen is ben done with open PR #7 on the pushed branch of issue 12, one
// bounce counted, then reaped: the branch, the PR and ben@1 stay behind.
func (f *moveFx) reapedBen(t *testing.T) string {
	t.Helper()
	branch := f.slot("ben").Branch()
	gitIn(t, f.wt("ben"), "push", "-q", "origin", branch)
	if _, err := worker.UpdateSlot(f.root, "ben", func(s *worker.Slot) { s.SetPR(orphanURL); _ = s.MarkState("done", "") }); err != nil {
		t.Fatal(err)
	}
	if _, err := recordBounceVia(f.ws, f.root, "12", "ben", "abc1234"); err != nil {
		t.Fatal(err)
	}
	f.forge.prs = []tracker.PR{orphanPR12(branch)}
	if _, err := f.ws.Reap(f.root, []string{"ben"}, false); err != nil {
		t.Fatal(err)
	}
	f.host.sent = ""
	return branch
}

// assertAdopted: dana holds issue 12 with the orphaned PR, branch and claim,
// ben's claim is gone and the bounce count is what it was.
func (f *moveFx) assertAdopted(t *testing.T, branch string) {
	t.Helper()
	s := f.slot("dana")
	if s.Task() != "12" || s.PR() != orphanURL || s.Branch() != branch {
		t.Errorf("dana holds %q on %q with PR %q", s.Task(), s.Branch(), s.PR())
	}
	if cur := gitIn(t, f.wt("dana"), "symbolic-ref", "--short", "HEAD"); cur != branch {
		t.Errorf("dana is on %s", cur)
	}
	if got := f.be.held("12"); len(got) != 1 || got[0] != "dana@1" {
		t.Errorf("claims %v", got)
	}
	if n := worker.LoadRegistryTolerant(f.root).Bounces("12"); n != 1 {
		t.Errorf("bounces %d", n)
	}
	if s.ReviewSeen() == "" {
		t.Error("dana has no review cursor")
	}
	if worker.LoadRegistryTolerant(f.root).QueuedIssue("12") != nil {
		t.Error("no queued record may stay")
	}
	if !strings.Contains(f.host.sent, "Its PR "+orphanURL+" is already open") {
		t.Errorf("brief must name the open PR: %q", f.host.sent)
	}
}

// #4666 AC-1, AC-3.
func TestTransferAdoptsTheOpenPROfAReapedSlot(t *testing.T) {
	f := newMoveFx(t)
	branch := f.reapedBen(t)
	res, err := f.transfer("12", "dana", nil)
	if err != nil {
		t.Fatal(err)
	}
	if res.From != "ben" || res.ClaimID != "dana@1" || res.Branch != branch || !res.Dispatched {
		t.Errorf("%+v", res)
	}
	f.assertAdopted(t, branch)
}

// #4666: a failed dispatch leaves the adoption resumable by the same call.
func TestTransferAdoptsAgainAfterAFailedDispatch(t *testing.T) {
	f := newMoveFx(t)
	branch := f.reapedBen(t)
	f.host.sendErr = errors.New("no pane")
	if _, err := f.transfer("12", "dana", nil); err == nil {
		t.Fatal("dispatch must fail")
	}
	f.host.sendErr = nil
	if _, err := f.transfer("12", "dana", nil); err != nil {
		t.Fatal(err)
	}
	f.assertAdopted(t, branch)
}

// #4666 AC-2: a claim of a live slot refuses and moves nothing.
func TestTransferAdoptsNothingAnotherLiveSlotClaims(t *testing.T) {
	f := newMoveFxN(t, 3)
	f.reapedBen(t)
	f.be.claims["12"] = "nia@1"
	_, err := f.transfer("12", "dana", nil)
	if err == nil || blockedBy(t, err) != blockedby.Claimed || !strings.Contains(err.Error(), "claimed by nia@1") {
		t.Fatalf("%v", err)
	}
	f.assertNothingMoved(t, "nia@1")
}

func (f *moveFx) assertNothingMoved(t *testing.T, claim string) {
	t.Helper()
	if s := f.slot("dana"); s.Task() != "" || s.PR() != "" {
		t.Errorf("dana bound to %q, PR %q", s.Task(), s.PR())
	}
	if f.be.claims["12"] != claim {
		t.Errorf("claim %q", f.be.claims["12"])
	}
	if worker.LoadRegistryTolerant(f.root).QueuedIssue("12") != nil {
		t.Error("no record may be written")
	}
}

// #4666 AC-6: an orphaned bundle lead and two orphaned PRs refuse, both verbs.
func TestTransferAdoptsNeitherABundleNorTwoPRs(t *testing.T) {
	for _, tc := range []struct {
		name, by string
		prs      func(branch string) []tracker.PR
	}{
		{"bundle", blockedby.Bundle, func(b string) []tracker.PR {
			pr := orphanPR12(b)
			pr.Body = "Closes #12\nCloses #13"
			return []tracker.PR{pr}
		}},
		{"two PRs", blockedby.BestOf, func(b string) []tracker.PR {
			other := orphanPR12("nia/12-other")
			other.Number, other.URL = 8, "https://github.com/o/r/pull/8"
			return []tracker.PR{orphanPR12(b), other}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newMoveFx(t)
			branch := f.reapedBen(t)
			f.forge.prs = tc.prs(branch)
			_, terr := f.transfer("12", "dana", nil)
			_, aerr := f.env.Assign(bg, f.root, f.be, AssignOpts{ID: "12", Agent: "dana", AcceptOpenPR: true})
			for verb, err := range map[string]error{"transfer": terr, "assign": aerr} {
				if err == nil || blockedBy(t, err) != tc.by {
					t.Errorf("%s: %v", verb, err)
				}
			}
			f.assertNothingMoved(t, "ben@1")
		})
	}
}

// supportPR is open PR #7 on a support branch of issue 13 that only origin
// has: the main checkout never fetched it.
func (f *moveFx) supportPR(t *testing.T) string {
	t.Helper()
	f.env.Round.Support = "mac"
	branch := "mac-w1/13-second-issue"
	clone := filepath.Join(t.TempDir(), "support")
	gittest.Run(t, f.root, "clone", "-q", f.origin, clone)
	gittest.Quiet(t, clone)
	gittest.Run(t, clone, "switch", "-q", "-c", branch)
	gittest.Run(t, clone, "commit", "-q", "--allow-empty", "-m", "support work")
	gittest.Run(t, clone, "push", "-q", "origin", branch)
	pr := orphanPR12(branch)
	pr.Body = "Closes #13"
	f.forge.prs = []tracker.PR{pr}
	return branch
}

// #4666 AC-4.
func TestTransferAdoptsAReleasedSupportPR(t *testing.T) {
	f := newMoveFx(t)
	branch := f.supportPR(t)
	if _, err := f.transfer("13", "dana", nil); err != nil {
		t.Fatal(err)
	}
	s := f.slot("dana")
	if s.Task() != "13" || s.PR() != orphanURL {
		t.Errorf("dana holds %q with PR %q", s.Task(), s.PR())
	}
	if got, want := gitIn(t, f.wt("dana"), "rev-parse", "HEAD"), gitIn(t, f.origin, "rev-parse", branch); got != want {
		t.Errorf("dana is at %s, want %s", got, want)
	}
	if f.be.claims["13"] != "dana@1" || f.be.bstates["13"] != "in-progress" {
		t.Errorf("claim %q state %q", f.be.claims["13"], f.be.bstates["13"])
	}
}

// #4666 AC-2: the support machine's open claim refuses.
func TestTransferAdoptsNoSupportPRWhoseClaimIsOpen(t *testing.T) {
	f := newMoveFx(t)
	f.supportPR(t)
	f.be.claims["13"] = "mac-w1@3"
	_, err := f.transfer("13", "dana", nil)
	if err == nil || blockedBy(t, err) != blockedby.Claimed || !strings.Contains(err.Error(), "claimed by mac-w1@3") {
		t.Fatalf("%v", err)
	}
	if f.slot("dana").Task() != "" || f.be.claims["13"] != "mac-w1@3" {
		t.Errorf("dana %q claim %q", f.slot("dana").Task(), f.be.claims["13"])
	}
}

// #4666 AC-6.
func TestAssignAcceptOpenPRAdoptsAnOrphanedPR(t *testing.T) {
	f := newMoveFx(t)
	branch := f.reapedBen(t)
	_, err := f.env.Assign(bg, f.root, f.be, AssignOpts{ID: "12", Agent: "dana"})
	if err == nil {
		t.Fatal("assign without --accept-open-pr must refuse")
	}
	res, err := f.env.Assign(bg, f.root, f.be, AssignOpts{ID: "12", Agent: "dana", AcceptOpenPR: true})
	if err != nil {
		t.Fatal(err)
	}
	if res.ID != "12" || res.Agent != "dana" || res.Branch != branch || !res.Dispatched || !res.Changed || res.Kind == "" || res.Tier == "" {
		t.Errorf("%+v", res)
	}
	f.assertAdopted(t, branch)
}

// #4666: the assign that failed at dispatch is resumed by repeating it.
func TestAssignAcceptOpenPRResumesAfterAFailedDispatch(t *testing.T) {
	f := newMoveFx(t)
	branch := f.reapedBen(t)
	o := AssignOpts{ID: "12", Agent: "dana", AcceptOpenPR: true}
	f.host.sendErr = errors.New("no pane")
	if _, err := f.env.Assign(bg, f.root, f.be, o); err == nil {
		t.Fatal("dispatch must fail")
	}
	f.host.sendErr = nil
	if _, err := f.env.Assign(bg, f.root, f.be, o); err != nil {
		t.Fatal(err)
	}
	f.assertAdopted(t, branch)
}

// #4666: a live owner keeps the hint that names transfer.
func TestAssignAcceptOpenPRKeepsTheHintForALiveOwner(t *testing.T) {
	f := newMoveFx(t)
	f.forge.prs = []tracker.PR{orphanPR12(f.slot("ben").Branch())}
	_, err := f.env.Assign(bg, f.root, f.be, AssignOpts{ID: "12", Agent: "dana", AcceptOpenPR: true})
	if err == nil || !strings.Contains(err.Error(), "owned by another agent: rota round transfer 12 --to dana") {
		t.Fatalf("%v", err)
	}
}
