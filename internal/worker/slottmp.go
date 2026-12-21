package worker

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/l4ci/rota/internal/rotatree"
)

// SlotsTmpDir is the entry of the project temp root that holds every slot's
// own temp dir.
const SlotsTmpDir = "slots"

// SlotTmpDir is the slot's own temp dir under the project temp root
// (<root>/slots/<slot>), the TMPDIR its session runs with so two workers on one
// machine never share a scratch file name (#3164). "" when slot is not a plain
// directory name.
func SlotTmpDir(tempRoot, slot string) string {
	if slot == "" || slot == "." || slot == ".." || filepath.Base(slot) != slot {
		return ""
	}
	return filepath.Join(tempRoot, SlotsTmpDir, slot)
}

// slotTmpEnv creates private attempt scratch when identity is known, otherwise
// preserves the legacy shared slot path, and returns the TMPDIR entry for its
// session. It returns nothing outside a rota project (no temp root), where the
// session keeps the harness's own temp dir.
// The second result is the attempt bound to the returned private allocation.
// A shared fallback never proves that an assignment has replaced its session.
func (e Env) slotTmpEnv(ctx context.Context, root, slot string) ([]string, string, error) {
	tr, ok, err := rotatree.TempRootVia(ctx, e.Git, root)
	if err != nil || !ok {
		return nil, "", err
	}
	dir := SlotTmpDir(tr, slot)
	if dir == "" {
		return nil, "", nil
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, "", err
	}
	reg, err := LoadRegistry(root)
	if err != nil {
		return []string{"TMPDIR=" + dir}, "", nil
	}
	s := reg.Slot(slot)
	if s != nil {
		owner := e.ScratchOwner(root, gateSlot(s))
		// Worker scratch belongs to the assignment across pushes, including
		// a redispatch after the PR was opened. It has no verified PR head.
		owner.PR, owner.Head = "", ""
		if owner.Valid() {
			// Never claim the shared slot root, or reuse an earlier allocation.
			private, err := os.MkdirTemp(dir, "rota-item-")
			if err != nil {
				if e.Stderr != nil {
					fmt.Fprintf(e.Stderr, "rota: scratch attribution: %v\n", err)
				}
				return []string{"TMPDIR=" + dir}, "", nil
			}
			if err := rotatree.MarkScratch(private, "worker", []rotatree.ScratchOwner{owner}); err != nil {
				_ = os.Remove(private) // attribution is additive; leave legacy scratch alone
				if e.Stderr != nil {
					fmt.Fprintf(e.Stderr, "rota: scratch attribution: %v\n", err)
				}
			} else {
				return []string{"TMPDIR=" + private}, owner.Attempt, nil
			}
		}
	}
	return []string{"TMPDIR=" + dir}, "", nil
}

// SystemTmpEnviron is environ without a TMPDIR that points into a slot's temp
// dir (<tempRoot>/slots/...). A test process there would put its t.TempDir()
// fixtures inside the project's own git repo, where helpers that walk up find
// the real .rota and .git (#3317); without TMPDIR it falls back to the system
// temp dir, as the merge gate does. Any other TMPDIR is kept.
func SystemTmpEnviron(environ []string, tempRoot string) []string {
	slots := filepath.Join(tempRoot, SlotsTmpDir)
	out := make([]string, 0, len(environ))
	for _, kv := range environ {
		if v, ok := strings.CutPrefix(kv, "TMPDIR="); ok && (v == slots || strings.HasPrefix(v, slots+string(filepath.Separator))) {
			continue
		}
		out = append(out, kv)
	}
	return out
}
