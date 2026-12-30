package cli

import (
	"io"
	"path/filepath"
	"testing"

	"github.com/l4ci/rota/internal/gittest"
	"github.com/l4ci/rota/internal/worker"
)

// An item landed on the forge is on the base although this clone has not
// fetched it: the tick assigns it. Observation fetches nothing and holds it.
func TestTickAssignsAnItemOnlyTheFetchedBaseHolds(t *testing.T) {
	f := newScopeFx(t, "warn", "")
	write(t, filepath.Join(f.root, ".rota", "config.json"), `{"forge":{"provider":"github"},"round":{"scope":"open","architectureEvery":0},"autonomy":{"level":"auto"}}`)
	f.deps.Getwd = func() (string, error) { return f.root, nil }
	const empty = "# TODO\n\n## Bugs\n\n## Features\n\n## Tasks\n"
	backlog := func(dir, item string) {
		write(t, filepath.Join(dir, ".rota", "BACKLOG.md"), empty+item+"\n## Completed\n")
		write(t, filepath.Join(dir, ".rota", "tasks", "T02.md"), "## Acceptance\n- [ ] works\n")
	}
	const item = "- **[T02] [Minor] Captured task.** Detail: .rota/tasks/T02.md\n"
	backlog(f.root, "")
	gittest.Run(t, f.root, "add", "-f", ".rota/BACKLOG.md")
	gittest.Run(t, f.root, "commit", "-q", "-m", "backlog")
	origin := filepath.Join(gittest.TempDir(t), "origin.git")
	gittest.Run(t, f.root, "init", "-q", "--bare", origin)
	gittest.Run(t, f.root, "remote", "add", "origin", origin)
	gittest.Run(t, f.root, "push", "-q", "origin", "feat/x")
	clone := filepath.Join(gittest.TempDir(t), "clone")
	gittest.Run(t, f.root, "clone", "-q", "-b", "feat/x", origin, clone)
	backlog(clone, item)
	gittest.Run(t, clone, "add", "-f", ".rota/BACKLOG.md", ".rota/tasks/T02.md")
	gittest.Run(t, clone, "commit", "-q", "-m", "capture")
	gittest.Run(t, clone, "push", "-q", "origin", "feat/x")
	backlog(f.root, item)

	set, err := f.deps.roundSettings(f.root, roundConfigRequired)
	if err != nil {
		t.Fatal(err)
	}
	for _, observe := range []bool{true, false} {
		c := &Ctx{Path: "rota round tick", Deps: f.deps, Stderr: io.Discard}
		r, err := runAutopilotTick(c, f.root, set, "", scopePID, observe)
		if err != nil {
			t.Fatal(err)
		}
		held := false
		for _, it := range r.NeedsYou {
			held = held || it.Kind == "candidate-hold" && it.Target == "T02"
		}
		if held != observe {
			t.Errorf("observe %v: T02 held %v, needs you %+v", observe, held, r.NeedsYou)
		}
	}
	if s := worker.LoadRegistryTolerant(f.root).Slot("dana"); s.Task() != "T02" {
		t.Errorf("dana holds %q, want T02", s.Task())
	}
}
