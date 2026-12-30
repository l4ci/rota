package round

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/l4ci/rota/internal/gittest"
	"github.com/l4ci/rota/internal/roundcfg"
	"github.com/l4ci/rota/internal/worker"
)

// servedMilestone is milestoneFixture in an open-scope round where ben took the
// M01 issue 12 and gave it back.
func servedMilestone(t *testing.T) (*assignFixture, string) {
	t.Helper()
	f, origin := milestoneFixture(t)
	if _, err := f.env.Start(bg, f.root, startOpts(roundcfg.ScopeOpen)); err != nil {
		t.Fatal(err)
	}
	f.be.add("60", "Untagged issue", "", false, "## Acceptance\n- [ ] ok\n\nedits a.go")
	if _, err := f.assign("12", "ben", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := f.env.Return(bg, f.root, f.be, ReturnOpts{Slot: "ben", Reason: "later", InSlot: true}); err != nil {
		t.Fatal(err)
	}
	return f, origin
}

func milestoneFile(f *assignFixture, slot string) bool {
	_, err := os.Stat(filepath.Join(f.root, ".worktrees", slot, "milestone-only"))
	return err == nil
}

// A slot that served a milestone issue is free for any other issue: it parks on
// its registered base, so the milestone's landed commits are not its own work.
func TestAssignTakesAnUntaggedIssueAfterAMilestoneIssue(t *testing.T) {
	f, _ := servedMilestone(t)
	s := worker.LoadRegistryTolerant(f.root).Slot("ben")
	if _, tagged := s.RoutedTag(); s.Base() != "main" || s.HomeBase() != "" || tagged {
		t.Errorf("a parked slot is on its registered base: base %q home %q tagged %v", s.Base(), s.HomeBase(), tagged)
	}
	if _, err := f.assign("60", "ben", nil); err != nil {
		t.Fatalf("a parked slot holds nothing: %v", err)
	}
	if milestoneFile(f, "ben") {
		t.Error("the untagged issue's branch must not carry the milestone's work")
	}
}

// The next issue can belong to another active milestone.
func TestAssignTakesAnIssueOfAnotherMilestoneAfterAMilestoneIssue(t *testing.T) {
	f, _ := servedMilestone(t)
	milestoneDoc(t, f.root, "M02", "active")
	pushMilestoneBranch(t, f, "M02")
	f.be.items["60"].Fields.Milestone = "M02"
	if _, err := f.assign("60", "ben", nil); err != nil {
		t.Fatalf("a parked slot holds nothing: %v", err)
	}
	if milestoneFile(f, "ben") {
		t.Error("the M02 branch must not carry M01's work")
	}
}

// parkOnRoute puts a freed ben where an earlier release left it: parked on the
// milestone branch and still routed to it.
func parkOnRoute(t *testing.T, f *assignFixture) string {
	t.Helper()
	wt := filepath.Join(f.root, ".worktrees", "ben")
	// The fixture's origin is a clone of the whole repository; a round never pushes a park branch.
	gittest.Run(t, f.root, "push", "-q", "origin", "--delete", "park/ben")
	gittest.Run(t, wt, "switch", "-q", "-C", "park/ben", "milestone/M01")
	if err := editSlot(f.root, "ben", func(s *worker.Slot) error {
		s.RouteBase("milestone/M01")
		s.SetRoutedTag("M01")
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return wt
}

func TestAssignTakesASlotAlreadyParkedOnAMilestone(t *testing.T) {
	f, _ := servedMilestone(t)
	parkOnRoute(t, f)
	if _, err := f.assign("60", "ben", nil); err != nil {
		t.Fatalf("the parked slot carries only landed milestone work: %v", err)
	}
	if milestoneFile(f, "ben") {
		t.Error("the untagged issue's branch must not carry the milestone's work")
	}
}

// Work the milestone lacks still refuses, and stays where it is.
func TestAssignRefusesUnmergedWorkOnASlotParkedOnAMilestone(t *testing.T) {
	f, _ := servedMilestone(t)
	wt := parkOnRoute(t, f)
	writeFile(t, filepath.Join(wt, "mine"), "x")
	gittest.Run(t, wt, "add", "mine")
	gittest.Run(t, wt, "commit", "-q", "-m", "my own work")
	head := gittest.Run(t, wt, "rev-parse", "HEAD")
	if _, err := f.assign("60", "ben", nil); err == nil {
		t.Fatal("unmerged work must refuse")
	}
	if got := gittest.Run(t, wt, "rev-parse", "HEAD"); got != head {
		t.Errorf("HEAD moved from %s to %s", head, got)
	}
}

// Wind-down judges the slot by its milestone and parks it on its registered base.
func TestWindDownParksAMilestoneSlotOnItsRegisteredBase(t *testing.T) {
	f, origin := milestoneFixture(t)
	// main holds a commit the milestone lacks, as the activation commit is.
	writeFile(t, filepath.Join(f.root, "activation"), "a")
	gittest.Run(t, f.root, "add", "activation")
	gittest.Run(t, f.root, "commit", "-q", "-m", "activate M01")
	gittest.Run(t, f.root, "push", "-q", origin, "main")
	if _, err := f.assign("12", "ben", nil); err != nil {
		t.Fatal(err)
	}
	res, err := f.windDown(func(o *WindDownOpts) { o.NoVerify = true })
	if err != nil {
		t.Fatal(err)
	}
	if got := outcomes(res)["ben"]; got != OutcomeParked {
		t.Fatalf("ben = %q, want %q", got, OutcomeParked)
	}
	s := worker.LoadRegistryTolerant(f.root).Slot("ben")
	if s.Base() != "main" || s.HomeBase() != "" || milestoneFile(f, "ben") {
		t.Errorf("base %q home %q, milestone work in the checkout: %v", s.Base(), s.HomeBase(), milestoneFile(f, "ben"))
	}
}

// Reconcile frees a merged slot by its own switch; the park base is the same.
func TestParkMergedPutsAMilestoneSlotOnItsRegisteredBase(t *testing.T) {
	f, _ := milestoneFixture(t)
	if _, err := f.assign("12", "ben", nil); err != nil {
		t.Fatal(err)
	}
	if err := editSlot(f.root, "ben", func(s *worker.Slot) error { return s.MarkState("done", "") }); err != nil {
		t.Fatal(err)
	}
	if err := f.env.parkMerged(bg, f.root, "ben"); err != nil {
		t.Fatal(err)
	}
	if s := worker.LoadRegistryTolerant(f.root).Slot("ben"); s.Base() != "main" || milestoneFile(f, "ben") {
		t.Errorf("base %q, milestone work in the checkout: %v", s.Base(), milestoneFile(f, "ben"))
	}
}

// A milestone that landed and lost its branch cannot judge the slot any more:
// its registered base does.
func TestAssignTakesASlotRoutedToADeletedMilestone(t *testing.T) {
	for _, local := range []string{"local branch kept", "local branch deleted"} {
		t.Run(local, func(t *testing.T) {
			f, _ := servedMilestone(t)
			parkOnRoute(t, f)
			gittest.Run(t, f.root, "merge", "-q", "--ff-only", "milestone/M01")
			gittest.Run(t, f.root, "push", "-q", "origin", "main")
			tracking := gittest.Run(t, f.root, "rev-parse", "origin/milestone/M01")
			gittest.Run(t, f.root, "push", "-q", "origin", "--delete", "milestone/M01")
			if local == "local branch kept" { // another clone deleted it: the tracking ref stays
				gittest.Run(t, f.root, "update-ref", "refs/remotes/origin/milestone/M01", tracking)
			} else {
				gittest.Run(t, f.root, "branch", "-q", "-D", "milestone/M01")
			}
			if _, err := f.assign("60", "ben", nil); err != nil {
				t.Fatalf("the slot's commits are on main: %v", err)
			}
		})
	}
}
