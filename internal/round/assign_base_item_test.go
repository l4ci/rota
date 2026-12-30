package round

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/l4ci/rota/internal/backlog"
	"github.com/l4ci/rota/internal/blockedby"
	"github.com/l4ci/rota/internal/gittest"
	"github.com/l4ci/rota/internal/landing"
	"github.com/l4ci/rota/internal/roundcfg"
	"github.com/l4ci/rota/internal/worker"
)

// fileAssignFixture is an assignFixture on the real file backend. The commit on
// main holds T01; T02 is captured in the main checkout only.
func fileAssignFixture(t *testing.T) (*assignFixture, backlog.Backend) {
	t.Helper()
	f := newAssignFixture(t)
	const committed = "# TODO\n\n## Bugs\n\n## Features\n\n## Tasks\n- **[T01] [Minor] Committed task.** Detail: .rota/tasks/T01.md\n"
	body := "## Acceptance\n- [ ] works\n"
	gittest.Write(t, f.root, ".rota/BACKLOG.md", committed+"\n## Completed\n")
	gittest.Write(t, f.root, ".rota/tasks/T01.md", body)
	gittest.Run(t, f.root, "add", "--", ".rota/BACKLOG.md", ".rota/tasks/T01.md")
	gittest.Run(t, f.root, "commit", "-q", "-m", "backlog")
	gittest.Write(t, f.root, ".rota/BACKLOG.md", committed+"- **[T02] [Minor] Captured task.** Detail: .rota/tasks/T02.md\n\n## Completed\n")
	gittest.Write(t, f.root, ".rota/tasks/T02.md", body)
	be, err := backlog.Open(bg, f.root, nil, backlog.Options{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.env.Start(bg, f.root, startOpts(roundcfg.ScopeSlate, "T01", "T02")); err != nil {
		t.Fatal(err)
	}
	return f, be
}

func commitBacklog(t *testing.T, root string) {
	t.Helper()
	gittest.Run(t, root, "add", "--", ".rota/BACKLOG.md", ".rota/tasks")
	gittest.Run(t, root, "commit", "-q", "-m", "capture")
}

func mustRefuseAbsent(t *testing.T, f *assignFixture, err error, id string) {
	t.Helper()
	if err == nil {
		t.Fatalf("assign of %s passed, but the worker's branch does not hold it", id)
	}
	if by := blockedBy(t, err); by != blockedby.NotReady || !strings.Contains(err.Error(), id) {
		t.Fatalf("blockedBy %q: %v", by, err)
	}
	if s := worker.LoadRegistryTolerant(f.root).Slot("ben"); s.Task() != "" || s.ClaimID() != "" || s.Branch() != worker.ParkBranch("ben") {
		t.Errorf("a refused assign moved the slot: task %q claim %q branch %q", s.Task(), s.ClaimID(), s.Branch())
	}
	if len(f.host.sents) != 0 {
		t.Errorf("a refused assign sent a brief: %q", f.host.sents)
	}
}

func TestAssignRefusesAnItemTheWorkersBaseLacks(t *testing.T) {
	f, be := fileAssignFixture(t)
	_, err := f.env.Assign(bg, f.root, be, AssignOpts{ID: "T02", Agent: "ben"})
	mustRefuseAbsent(t, f, err, "T02")

	commitBacklog(t, f.root)
	res, err := f.env.Assign(bg, f.root, be, AssignOpts{ID: "T02", Agent: "ben"})
	if err != nil || !res.Dispatched {
		t.Fatalf("a committed item is assigned: %+v %v", res, err)
	}
	wt := worker.LoadRegistryTolerant(f.root).Slot("ben").Worktree()
	if _, err := os.Stat(filepath.Join(wt, ".rota", "tasks", "T02.md")); err != nil {
		t.Errorf("the worker cannot read its item: %v", err)
	}
}

func TestAssignRefusesABundleMemberTheWorkersBaseLacks(t *testing.T) {
	f, be := fileAssignFixture(t)
	_, err := f.env.Assign(bg, f.root, be, AssignOpts{ID: "T01", Agent: "ben", Bundle: []string{"T02"}})
	mustRefuseAbsent(t, f, err, "T02")
}

// The slot's branch is cut already, so what the base holds now does not matter.
func TestAssignResumesAnItemTheBaseNoLongerHolds(t *testing.T) {
	f, be := fileAssignFixture(t)
	commitBacklog(t, f.root)
	for range 2 {
		if _, err := f.env.Assign(bg, f.root, be, AssignOpts{ID: "T02", Agent: "ben"}); err != nil {
			t.Fatal(err)
		}
		gittest.Run(t, f.root, "reset", "-q", "--soft", "HEAD~1")
	}
}

// A slot whose base is behind origin is cut from origin's copy, so the check
// reads that copy and not the local branch.
func TestAssignFindsAnItemOnlyOriginsBaseHolds(t *testing.T) {
	f, be := fileAssignFixture(t)
	commitBacklog(t, f.root)
	origin := gittest.TempDir(t)
	gittest.Run(t, origin, "init", "-q", "--bare")
	gittest.Run(t, f.root, "remote", "add", "origin", origin)
	gittest.Run(t, f.root, "push", "-q", "origin", "main")
	gittest.Run(t, f.root, "reset", "-q", "--soft", "HEAD~1")
	if _, err := f.env.Assign(bg, f.root, be, AssignOpts{ID: "T02", Agent: "ben"}); err != nil {
		t.Fatal(err)
	}
}

// The round mints a review and assigns it in one go, so no commit holds it yet.
// Its worker files findings and records no proof on it.
func TestAssignTakesAReviewTheRoundJustMinted(t *testing.T) {
	f, be := fileAssignFixture(t)
	ids, err := f.env.MintReview(bg, f.root, be, Architecture{Areas: []string{"cli"}, Since: ReviewSince(f.root)}, 1)
	if err != nil || len(ids) != 1 {
		t.Fatalf("mint: %v %v", ids, err)
	}
	if res, err := f.env.Assign(bg, f.root, be, AssignOpts{ID: ids[0], Agent: "ben"}); err != nil || !res.Dispatched {
		t.Fatalf("a minted review is assigned: %+v %v", res, err)
	}
}

// An item of an active milestone is cut from the milestone branch, so a commit
// on main alone is not enough.
func TestAssignRefusesAnItemTheMilestoneBranchLacks(t *testing.T) {
	f, be := fileAssignFixture(t)
	path := filepath.Join(f.root, ".rota", "BACKLOG.md")
	text, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	gittest.Write(t, f.root, ".rota/BACKLOG.md", strings.Replace(string(text), "Detail: .rota/tasks/T02.md", "Milestone: M01. Detail: .rota/tasks/T02.md", 1))
	commitBacklog(t, f.root)
	origin := gittest.TempDir(t)
	gittest.Run(t, origin, "init", "-q", "--bare")
	gittest.Run(t, f.root, "remote", "add", "origin", origin)
	gittest.Run(t, f.root, "push", "-q", "origin", "main", "main~1:refs/heads/milestone/M01")
	_, err = f.env.Assign(bg, f.root, be, AssignOpts{ID: "T02", Agent: "ben"})
	mustRefuseAbsent(t, f, err, "T02")
	if !strings.Contains(err.Error(), "origin/milestone/M01") {
		t.Errorf("the refusal names the milestone branch: %v", err)
	}
}

// The train files an interaction item in the main checkout and its slot is cut
// from the integration branch, which cannot hold it.
func TestAssignTakesAnInteractionItemTheTrainFiled(t *testing.T) {
	f, be := fileAssignFixture(t)
	const branch = "integration/r1-a"
	origin := gittest.TempDir(t)
	gittest.Run(t, origin, "init", "-q", "--bare")
	gittest.Run(t, f.root, "remote", "add", "origin", origin)
	gittest.Run(t, f.root, "push", "-q", "origin", "main", "main:refs/heads/"+branch)
	if err := worker.RecordIntegration(f.root, landing.Integration{Name: "a", Branch: branch, Round: 1, Base: "main", Items: []string{"T02"}}); err != nil {
		t.Fatal(err)
	}
	if res, err := f.env.Assign(bg, f.root, be, AssignOpts{ID: "T02", Agent: "ben"}); err != nil || !res.Dispatched {
		t.Fatalf("an interaction item is assigned: %+v %v", res, err)
	}
	if base := worker.LoadRegistryTolerant(f.root).Slot("ben").Base(); base != branch {
		t.Errorf("the slot's base is %q, want %s", base, branch)
	}
}
