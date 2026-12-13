package round

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/l4ci/rota/internal/gittest"
	"github.com/l4ci/rota/internal/tracker"
)

const renameSource = "internal/cli/round.go"
const renameDestination = "src/round.go"

func committedRename(t *testing.T) *moveFx {
	t.Helper()
	f := newMoveFx(t)
	f.be.details["12"] = "## Files\n- " + renameDestination + "\n"
	f.be.details["14"] = "## Files\n- " + renameSource + "\n"
	wt := f.wt("ben")
	if err := os.MkdirAll(filepath.Join(wt, "src"), 0o755); err != nil {
		t.Fatal(err)
	}
	gittest.Run(t, wt, "mv", renameSource, renameDestination)
	gittest.Run(t, wt, "commit", "-qm", "move round file")
	if status := gitIn(t, wt, "status", "--porcelain"); status != "" {
		t.Fatalf("rename fixture must be clean: %s", status)
	}
	return f
}

func assertRenameFootprint(t *testing.T, f *moveFx, slot string) {
	t.Helper()
	x := f.inFlightFor(t, "12")
	if x.Slot != slot || !hasKind(x.Paths, renameSource) || !hasKind(x.Paths, renameDestination) {
		t.Errorf("committed rename must touch both names in %s: %+v", slot, x)
	}
	if len(x.Scopes) != 0 {
		t.Fatalf("rename overlap must not depend on scope: %+v", x)
	}
	r := f.overlapWith(t)
	if len(r.Overlaps) != 1 || r.Overlaps[0].Slot != slot || !reflect.DeepEqual(r.Overlaps[0].Paths, []string{renameSource}) || r.Checks[2].OK {
		t.Errorf("exact rename source must refuse overlapping work in %s: %+v", slot, r)
	}
}

func TestInFlightCommittedRenameMatchesPROverlap(t *testing.T) {
	for _, mode := range []string{"slot", "queued-remote", "queued-local"} {
		t.Run(mode, func(t *testing.T) {
			f := committedRename(t)
			branch := f.slot("ben").Branch()
			slot := "ben"
			if mode != "slot" {
				f.queueBensPR(t)
				slot = "queue:ben"
				if mode == "queued-local" {
					gittest.Run(t, f.root, "update-ref", "-d", "refs/remotes/origin/"+branch)
				} else {
					// The pushed branch wins even when the local branch differs.
					gittest.Run(t, f.root, "update-ref", "refs/heads/"+branch, "main")
				}
			}
			if x := f.inFlightFor(t, "12"); x.FromPR {
				t.Fatal("fallback fixture unexpectedly has an open PR")
			}
			assertRenameFootprint(t, f, slot)
			f.forge.prs = []tracker.PR{{Number: 7, SameRepository: true, Branch: branch}}
			f.env.Forge = prFilesForge{Forge: f.forge.asForge(), files: map[int][]string{7: {renameDestination, renameSource}}}
			if x := f.inFlightFor(t, "12"); !x.FromPR {
				t.Fatal("PR fixture did not use PR files")
			}
			assertRenameFootprint(t, f, slot)
		})
	}
}
