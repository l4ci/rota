package round

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/l4ci/rota/internal/gittest"
)

func (f *moveFx) has(slot, file string) bool {
	_, err := os.Stat(filepath.Join(f.wt(slot), file))
	return err == nil
}

// divergeMilestone gives origin's milestone/M01 and main one commit each that
// the other lacks: the files "milestone-only" and "main-only".
func (f *moveFx) divergeMilestone(t *testing.T) {
	t.Helper()
	gittest.Run(t, f.root, "switch", "-q", "-c", "ms-tmp", "main")
	writeFile(t, filepath.Join(f.root, "milestone-only"), "m")
	gittest.Run(t, f.root, "add", "milestone-only")
	gittest.Run(t, f.root, "commit", "-q", "-m", "milestone work")
	gittest.Run(t, f.root, "push", "-q", "origin", "ms-tmp:refs/heads/milestone/M01")
	gittest.Run(t, f.root, "switch", "-q", "main")
	gittest.Run(t, f.root, "branch", "-q", "-D", "ms-tmp")
	writeFile(t, filepath.Join(f.root, "main-only"), "a")
	gittest.Run(t, f.root, "add", "main-only")
	gittest.Run(t, f.root, "commit", "-q", "-m", "main work")
	gittest.Run(t, f.root, "push", "-q", "origin", "main")
}

// A transfer with no work branch to continue cuts the receiver's branch from the
// base it routes the receiver to, as assign does.
func TestTransferCutsAFreshBranchFromTheMilestone(t *testing.T) {
	f := newMoveFx(t)
	f.divergeMilestone(t)
	f.needsHuman("13", 13)
	if _, err := f.transfer("13", "dana", nil); err != nil {
		t.Fatal(err)
	}
	if !f.has("dana", "milestone-only") || f.has("dana", "main-only") {
		t.Errorf("branch start: milestone work %v, main-only work %v; want true, false", f.has("dana", "milestone-only"), f.has("dana", "main-only"))
	}
	if b := f.slot("dana").Base(); b != "milestone/M01" {
		t.Errorf("receiver base = %q", b)
	}
}
