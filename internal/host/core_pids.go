package host

import (
	"fmt"
)

func (h *coreHost) pidStore(v coreHandle) (evidenceStore, error) {
	p, e := h.recordPath(v)
	if e != nil {
		return evidenceStore{}, e
	}
	return evidenceStore{fs: h.d.FS, path: p + ".pids"}, nil
}

// readCorePIDs loads the .pids file. Core uses only its recorded incarnations:
// legacy bare pids (no start time) are trusted only through the live terminal's
// tree.
func readCorePIDs(s evidenceStore) (evidenceFile, error) {
	f, err := s.Load()
	if err != nil {
		return evidenceFile{}, fmt.Errorf("Core process evidence corrupt")
	}
	return f, nil
}

// killEvidence refreshes and persists the complete set a kill must prove gone.
// Legacy bare pids are trusted only through the live terminal's tree.
func (h *coreHost) killEvidence(v coreHandle, t coreTerminal) (processEvidence, error) {
	s, e := h.pidStore(v)
	if e != nil {
		return nil, e
	}
	var evidence processEvidence
	e = s.Locked(func() error {
		file, e := readCorePIDs(s)
		if e != nil {
			return e
		}
		var observed []int
		if t.State == "live" && t.PID > 0 {
			observed, e = h.d.processTree(t.PID)
			if e != nil {
				return fmt.Errorf("refusing Core kill without process evidence: %w", e)
			}
		}
		// Without a live tree, only a saved file proves what was observed.
		// Bare handle PIDs carry no start identities and cannot fill this gap.
		if !file.Found && len(observed) == 0 {
			return fmt.Errorf("refusing Core kill without process evidence")
		}
		evidence, e = processEvidence(file.Procs).retain(h.d, observed).refresh(h.d)
		if e != nil {
			return fmt.Errorf("refusing Core kill without process evidence: %w", e)
		}
		if e = s.Save(evidence); e != nil {
			return fmt.Errorf("Core pre-close process evidence could not persist: %w", e)
		}
		return nil
	})
	return evidence, e
}

// rememberPIDs persists the live terminal's tree with start times beside the
// immutable identity, so later descendants stay provable after their root
// exits. Entries that are dead or whose pid now has a different start time are
// dropped, which keeps a long-lived slot's list bounded to live processes.
func (h *coreHost) rememberPIDs(v coreHandle, observed []int) error {
	s, e := h.pidStore(v)
	if e != nil {
		return e
	}
	return s.Locked(func() error {
		file, e := readCorePIDs(s)
		if e != nil {
			return e
		}
		return s.Save(processEvidence(file.Procs).retain(h.d, observed))
	})
}
