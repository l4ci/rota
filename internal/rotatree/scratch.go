package rotatree

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
)

// ScratchMarker records ownership only inside a freshly allocated private dir.
const ScratchMarker = ".rota-scratch.json"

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
	_, err = f.Write(b)
	closeErr := f.Close()
	if err != nil {
		return err
	}
	return closeErr
}
