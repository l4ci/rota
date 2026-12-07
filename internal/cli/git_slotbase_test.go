package cli

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/l4ci/rota/internal/gittest"
	"github.com/l4ci/rota/internal/worker"
)

// A worker slot the round routed to a milestone branch reads that branch as
// its base; any other caller, and a slot on the round base, reads the repo's.
func TestGitBaseAndFeatureGuardHonourSlotMilestone(t *testing.T) {
	t.Setenv("ROTA_SLOT", "ben")
	d := t.TempDir()
	repo := newRepo(t, d, "repo", "main")
	slot := worker.NewSlot("ben", "ben/1-x", filepath.Join(repo, ".worktrees", "ben"), "main", "")
	if err := worker.Update(repo, func(doc *worker.Doc) { doc.SetSlots([]*worker.Slot{slot}) }); err != nil {
		t.Fatal(err)
	}
	asSlot := func() *Deps {
		deps := testDeps()
		deps.Getenv = func(k string) string {
			if k == "ROTA_SLOT" {
				return "ben"
			}
			return ""
		}
		return deps
	}
	base := func(deps *Deps) string {
		code, out, errOut := rotaInWith(t, deps, repo, "git", "base")
		if code != 0 {
			t.Fatalf("exit %d %s %s", code, out, errOut)
		}
		return strings.TrimSpace(out)
	}
	if got := base(asSlot()); got != "main" {
		t.Errorf("slot on the round base: %q", got)
	}
	slot.RouteBase("milestone/M01")
	if err := worker.Update(repo, func(doc *worker.Doc) { doc.SetSlots([]*worker.Slot{slot}) }); err != nil {
		t.Fatal(err)
	}
	if got := base(asSlot()); got != "milestone/M01" {
		t.Errorf("slot routed to a milestone: %q", got)
	}
	gittest.Run(t, repo, "branch", "milestone/M01")
	gittest.Run(t, repo, "branch", "ben/1-x")
	for _, branch := range []string{"milestone/M01", "main", "ben/1-x"} {
		gittest.Run(t, repo, "checkout", "-q", branch)
		code, out, errs := rotaInWith(t, asSlot(), repo, "git", "guard", "feature-branch", "--json")
		d := data(t, out)
		wantCode := 1
		if branch == "ben/1-x" {
			wantCode = 0
		}
		if code != wantCode || d["base"] != base(asSlot()) || d["feature"] != (wantCode == 0) {
			t.Errorf("%s: guard %d %s %s; git base says milestone/M01", branch, code, out, errs)
		}
		if wantCode == 1 && d["reason"] != "base" {
			t.Errorf("%s: reason %v", branch, d["reason"])
		}
	}
	// A routed slot still reports a broken project base configuration.
	write(t, filepath.Join(repo, ".rota", "config.json"), `{"git":{"baseBranch":"missing-base"}}`)
	if code, out, errs := rotaInWith(t, asSlot(), repo, "git", "guard", "feature-branch"); code != 3 {
		t.Errorf("bad project base: %d %s %s", code, out, errs)
	}
	write(t, filepath.Join(repo, ".rota", "config.json"), `{}`)
	orchestrator := testDeps()
	orchestrator.Getenv = func(string) string { return "" }
	if got := base(orchestrator); got != "main" {
		t.Errorf("the orchestrator is not a slot: %q", got)
	}
}

// {files} with no --base diffs a milestone-routed slot against its milestone
// branch, not main, so sibling slices already merged there are not its own.
func TestChangedFilesUsesTheSlotMilestoneBase(t *testing.T) {
	repo := newRepo(t, t.TempDir(), "repo", "main")
	write(t, filepath.Join(repo, ".gitignore"), ".rota/\n")
	gittest.Run(t, repo, "add", ".gitignore")
	gittest.Run(t, repo, "commit", "-q", "-m", "ignore rota state")
	gittest.Run(t, repo, "checkout", "-q", "-b", "milestone/M01")
	write(t, filepath.Join(repo, "sibling.go"), "package x\n")
	gittest.Run(t, repo, "add", "sibling.go")
	gittest.Run(t, repo, "commit", "-q", "-m", "sibling slice")
	gittest.Run(t, repo, "checkout", "-q", "-b", "ben/1-x")
	write(t, filepath.Join(repo, "mine.go"), "package x\n")
	gittest.Run(t, repo, "add", "mine.go")
	gittest.Run(t, repo, "commit", "-q", "-m", "mine")

	ctxFor := func(slot string) *Ctx {
		deps := testDeps()
		deps.Getwd = func() (string, error) { return repo, nil }
		deps.Getenv = func(k string) string {
			if k == "ROTA_SLOT" {
				return slot
			}
			return ""
		}
		return &Ctx{Deps: deps}
	}
	route := func(base string) {
		s := worker.NewSlot("ben", "ben/1-x", filepath.Join(repo, ".worktrees", "ben"), "main", "")
		if base != "" {
			s.RouteBase(base)
		}
		if err := worker.Update(repo, func(doc *worker.Doc) { doc.SetSlots([]*worker.Slot{s}) }); err != nil {
			t.Fatal(err)
		}
	}
	files := func(c *Ctx, base string) string {
		got, err := changedFiles(c, repo, base)
		if err != nil {
			t.Fatal(err)
		}
		return strings.Join(got, ",")
	}

	route("milestone/M01")
	if got := files(ctxFor("ben"), ""); got != "mine.go" {
		t.Errorf("routed slot: got %q, want mine.go only", got)
	}
	if got := files(ctxFor("ben"), "main"); got != "mine.go,sibling.go" {
		t.Errorf("explicit --base must win: got %q", got)
	}
	if got := files(ctxFor(""), ""); got != "mine.go,sibling.go" {
		t.Errorf("not a slot: got %q", got)
	}
	route("")
	if got := files(ctxFor("ben"), ""); got != "mine.go,sibling.go" {
		t.Errorf("slot on the round base: got %q", got)
	}
}
