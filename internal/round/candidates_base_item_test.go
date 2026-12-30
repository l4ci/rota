package round

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/l4ci/rota/internal/backlog"
	"github.com/l4ci/rota/internal/git"
	"github.com/l4ci/rota/internal/gittest"
	"github.com/l4ci/rota/internal/landing"
	"github.com/l4ci/rota/internal/roundcfg"
	"github.com/l4ci/rota/internal/worker"
)

func listed(t *testing.T, f *assignFixture, be backlog.Backend, id string) Candidate {
	t.Helper()
	cs, err := f.env.Candidates(bg, f.root, be, CandidateOpts{Scope: roundcfg.ScopeOpen})
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(cs, func(c Candidate) bool { return c.ID == id })
	if i < 0 {
		t.Fatalf("%s is not listed: %+v", id, cs)
	}
	return cs[i]
}

func mustHoldAbsent(t *testing.T, c Candidate, wants ...string) {
	t.Helper()
	if c.Ready() || !c.OnlyOffBase() {
		t.Fatalf("%s is ready %v, but the worker's base does not hold it: %+v", c.ID, c.Ready(), c.Checks)
	}
	why := strings.Join(c.NotReady(), "; ")
	for _, want := range append(wants, c.ID) {
		if !strings.Contains(why, want) {
			t.Errorf("the check does not name %q: %s", want, why)
		}
	}
}

func pushedOrigin(t *testing.T, root string, refs ...string) {
	t.Helper()
	origin := gittest.TempDir(t)
	gittest.Run(t, origin, "init", "-q", "--bare")
	gittest.Run(t, root, "remote", "add", "origin", origin)
	gittest.Run(t, root, append([]string{"push", "-q", "origin"}, refs...)...)
}

// The listing and assign answer alike: assign refuses what the listing holds.
func TestCandidatesHoldAnItemTheWorkersBaseLacks(t *testing.T) {
	f, be := fileAssignFixture(t)
	mustHoldAbsent(t, listed(t, f, be, "T02"), "the backlog on main", "commit the .rota/ backlog files on main")
	if c := listed(t, f, be, "T01"); !c.Ready() {
		t.Errorf("a committed item is ready: %+v", c.Checks)
	}
	commitBacklog(t, f.root)
	if c := listed(t, f, be, "T02"); !c.Ready() {
		t.Errorf("the item is committed now: %+v", c.Checks)
	}
}

// The slots of a round started with --base are cut from that branch, not from
// the project's.
func TestCandidatesCompareAgainstTheRoundsBase(t *testing.T) {
	f, be := fileAssignFixture(t)
	gittest.Run(t, f.root, "checkout", "-q", "-b", "dev")
	commitBacklog(t, f.root)
	mustHoldAbsent(t, listed(t, f, be, "T02"), "main")
	o := startOpts(roundcfg.ScopeOpen)
	o.Base = "dev"
	if _, err := f.env.Start(bg, f.root, o); err != nil {
		t.Fatal(err)
	}
	if c := listed(t, f, be, "T02"); !c.Ready() {
		t.Errorf("the round's base holds the item: %+v", c.Checks)
	}
}

func TestCandidatesFindAnItemOnlyOriginsBaseHolds(t *testing.T) {
	f, be := fileAssignFixture(t)
	commitBacklog(t, f.root)
	pushedOrigin(t, f.root, "main")
	gittest.Run(t, f.root, "reset", "-q", "--soft", "HEAD~1")
	if c := listed(t, f, be, "T02"); !c.Ready() {
		t.Errorf("the slot is cut from origin's copy: %+v", c.Checks)
	}
}

func TestCandidatesCompareAMilestoneItemWithItsBranch(t *testing.T) {
	f, be := fileAssignFixture(t)
	path := filepath.Join(f.root, ".rota", "BACKLOG.md")
	text, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	gittest.Write(t, f.root, ".rota/BACKLOG.md", strings.Replace(string(text), "Detail: .rota/tasks/T02.md", "Milestone: M01. Detail: .rota/tasks/T02.md", 1))
	commitBacklog(t, f.root)
	pushedOrigin(t, f.root, "main", "main~1:refs/heads/milestone/M01")
	mustHoldAbsent(t, listed(t, f, be, "T02"), "origin/milestone/M01")
	gittest.Run(t, f.root, "push", "-q", "origin", "main:refs/heads/milestone/M01")
	if c := listed(t, f, be, "T02"); !c.Ready() {
		t.Errorf("the milestone branch holds the item: %+v", c.Checks)
	}
}

// Rota files these two in the main checkout and assigns them from there.
func TestCandidatesOfferTheItemsRotaFiled(t *testing.T) {
	f, be := fileAssignFixture(t)
	ids, err := f.env.MintReview(bg, f.root, be, Architecture{Areas: []string{"cli"}, Since: ReviewSince(f.root)}, 1)
	if err != nil || len(ids) != 1 {
		t.Fatalf("mint: %v %v", ids, err)
	}
	if err := worker.RecordIntegration(f.root, landing.Integration{Name: "a", Branch: "integration/r1-a", Round: 1, Base: "main", Items: []string{"T02"}}); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{ids[0], "T02"} {
		if c := listed(t, f, be, id); !c.Ready() {
			t.Errorf("%s stays assignable: %+v", id, c.Checks)
		}
	}
}

// A listing runs on every tick: it fetches nothing and reads a base once,
// however many items it holds.
func TestCandidatesReadABaseOnce(t *testing.T) {
	f, be := fileAssignFixture(t)
	commitBacklog(t, f.root)
	pushedOrigin(t, f.root, "main")
	reads, inner := 0, f.env.Git
	f.env.Git = func(ctx context.Context, dir string, args ...string) (git.Result, error) {
		switch args[0] {
		case "fetch", "ls-remote":
			t.Errorf("the listing asked the remote: %v", args)
		case "show":
			if strings.HasSuffix(args[1], ":.rota/BACKLOG.md") {
				reads++
			}
		}
		return inner(ctx, dir, args...)
	}
	f.wire(func(w *worker.Env) { w.Git = f.env.Git })
	listed(t, f, be, "T02")
	if reads != 1 {
		t.Errorf("the base's backlog was read %d times, want 1", reads)
	}
}
