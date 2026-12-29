package rotatree

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// ScratchMarker records ownership only inside a freshly allocated private dir.
const ScratchMarker = ".rota-scratch.json"

// The scratch kinds. Each owns its name prefixes and its parent directory, so
// writers and the landed cleanup cannot drift apart. The shell writers
// (test/gate.sh, custom gates) stay separate; a test pins the gate script's
// prefixes to this list.
const (
	ScratchWorker = "worker"
	ScratchReview = "review"
	ScratchGate   = "gate"
)

// ReviewPrefix names the dirs `rota review prepare` makes.
const ReviewPrefix = "rota-review-"

// SlotsTmpDir is the entry of the project temp root that holds every slot's
// own temp dir.
const SlotsTmpDir = "slots"

// The first prefix of a kind is the one NewScratch allocates.
var scratchPrefixes = map[string][]string{
	ScratchWorker: {"rota-item-"},
	ScratchReview: {ReviewPrefix},
	ScratchGate:   {"rota-gate-logs-", "rota-gate-bin-"},
}

// ScratchKinds lists every kind, in a stable order.
func ScratchKinds() []string {
	kinds := make([]string, 0, len(scratchPrefixes))
	for kind := range scratchPrefixes {
		kinds = append(kinds, kind)
	}
	sort.Strings(kinds)
	return kinds
}

// ScratchName reports whether name is an allocation of kind.
func ScratchName(kind, name string) bool {
	for _, p := range scratchPrefixes[kind] {
		if strings.HasPrefix(name, p) && len(name) > len(p) {
			return true
		}
	}
	return false
}

// ScratchParent is the only dir under the temp root where the landed cleanup
// looks for kind: the slot's own dir for worker scratch, else the root itself.
func ScratchParent(root, kind, slot string) string {
	if kind == ScratchWorker {
		return filepath.Join(root, SlotsTmpDir, slot)
	}
	return root
}

// NewScratch allocates a private dir of kind in parent and records its owners;
// with no owners it stays unmarked, which grants cleanup no authority. A failed
// record removes the dir again, so no partial marker is left to hold cleanup.
func NewScratch(parent, kind string, owners []ScratchOwner) (string, error) {
	prefixes := scratchPrefixes[kind]
	if len(prefixes) == 0 {
		return "", fmt.Errorf("unknown scratch kind: %q", kind)
	}
	dir, err := os.MkdirTemp(parent, prefixes[0])
	if err != nil {
		return "", err
	}
	if len(owners) == 0 {
		return dir, nil
	}
	if err := MarkScratch(dir, kind, owners); err != nil {
		err = fmt.Errorf("record scratch ownership: %w", err)
		if cleanErr := os.RemoveAll(dir); cleanErr != nil {
			err = fmt.Errorf("%w; cleanup failed for %s: %v", err, dir, cleanErr)
		}
		return "", err
	}
	return dir, nil
}

// ScratchOwner identifies an assignment, independently of a reused worker slot.
// PR and Head are absent for worker scratch allocated before a PR exists.
type ScratchOwner struct {
	Round   int    `json:"round"`
	Slot    string `json:"slot"`
	Attempt string `json:"attempt"`
	Issue   string `json:"issue"`
	Branch  string `json:"branch"`
	PR      string `json:"pr,omitempty"`
	Head    string `json:"head,omitempty"`
}

func (o ScratchOwner) Valid() bool {
	return o.Round > 0 && o.Slot != "" && o.Attempt != "" && o.Issue != "" && o.Branch != ""
}

type ScratchRecord struct {
	Version int            `json:"version"`
	Path    string         `json:"path"`
	Kind    string         `json:"kind"`
	Owners  []ScratchOwner `json:"owners"`
}

// writeMarker is a var only for tests: a full disk cannot be staged otherwise.
var writeMarker = (*os.File).Write

// MarkScratch never claims an existing record or a shared/public directory.
// Callers must pass only their own new private allocation, never user paths.
func MarkScratch(dir, kind string, owners []ScratchOwner) error {
	if len(owners) == 0 {
		return fmt.Errorf("scratch ownership is unknown")
	}
	for _, o := range owners {
		if !o.Valid() {
			return fmt.Errorf("scratch ownership is incomplete")
		}
	}
	info, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	real, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return err
	}
	if !filepath.IsAbs(dir) || real != dir || !info.IsDir() || info.Mode().Perm() != 0700 || !mine(info) {
		return fmt.Errorf("scratch directory is not private: %s", dir)
	}
	b, err := json.Marshal(ScratchRecord{Version: 1, Path: dir, Kind: kind, Owners: owners})
	if err != nil {
		return err
	}
	f, err := os.OpenFile(filepath.Join(dir, ScratchMarker), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	_, err = writeMarker(f, b)
	closeErr := f.Close()
	if err != nil {
		return err
	}
	return closeErr
}
