package cli

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/l4ci/rota/internal/blockedby"
	"github.com/l4ci/rota/internal/git"
	"github.com/l4ci/rota/internal/worker"
)

// A slot that picks up work between assign's plan and its dispatch is stopped
// by the reset guard: exit 4, and the envelope names the blocker and whether
// the verb changed anything, through the real round assign path.
func TestRoundAssignResetGuardEnvelopeNamesBlockedByAndChanged(t *testing.T) {
	f := newScopeFx(t, "warn", "")
	slot := worker.LoadRegistryTolerant(f.root).Slot("dana")
	realGit := f.deps.Git
	fired := false
	checks := 0 // the slot's reset checks seen so far
	f.deps.Git = func(ctx context.Context, dir string, args ...string) (git.Result, error) {
		// Assign has reset the slot onto the task branch. Move it off and dirty
		// it before the dispatch stage checks it again.
		if strings.HasSuffix(dir, "dana") && strings.Join(args, " ") == "symbolic-ref --short -q HEAD" {
			checks++
		}
		if !fired && checks == 2 {
			fired = true
			// Off the task branch, so the check is no retry, which a dirty slot would keep.
			if _, err := realGit(ctx, slot.Worktree(), "switch", "-q", "-c", "other"); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(slot.Worktree(), "wip.txt"), []byte("wip"), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		return realGit(ctx, dir, args...)
	}
	code, out, errOut := rotaInWith(t, f.deps, f.root, "--json", "round", "assign", "2", "--agent", "dana", "--holder-pid", "4242")
	if !fired {
		t.Fatal("worktree was never dirtied")
	}
	if code != 4 {
		t.Fatalf("exit %d, want 4: %s %s", code, out, errOut)
	}
	d := data(t, out)
	if d["blockedBy"] != blockedby.ResetGuard {
		t.Errorf("blockedBy = %v, want %q (data %v)", d["blockedBy"], blockedby.ResetGuard, d)
	}
	// The claim stays after a dispatch-stage failure, so the verb changed state
	// even though the reset itself changed nothing.
	if d["changed"] != true {
		t.Errorf("changed = %v, want true (data %v)", d["changed"], d)
	}
}
