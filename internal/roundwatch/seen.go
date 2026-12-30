package roundwatch

import (
	"encoding/json"
	"os"
	"path/filepath"

	"github.com/l4ci/rota/internal/fsio"
	"github.com/l4ci/rota/internal/rotastate"
)

// SeenFile keeps what the support and review entries said when a watch last
// returned them, and the escalation timeouts it returned (Env.Seen); it lives beside
// the watch marker.
const SeenFile = "round-watch-seen.json"

// SeenStore is the record behind Env.Seen and Env.Mark, kept under a common dir.
type SeenStore struct{ path string }

// NewSeenStore returns the store for the common dir cd.
func NewSeenStore(cd string) *SeenStore { return &SeenStore{path: rotastate.File(cd, SeenFile)} }

// Seen returns the recorded entries; a missing or unreadable record is empty.
func (s *SeenStore) Seen() Snapshot {
	if m, found, err := fsio.ReadJSON[Snapshot](s.path); err == nil && found && m != nil {
		return m
	}
	return Snapshot{}
}

// Mark merges m into the record. It never drops an entry: one that vanishes
// for a poll and comes back unchanged is not news.
func (s *SeenStore) Mark(m Snapshot) {
	cur := s.Seen()
	for k, v := range m {
		cur[k] = v
	}
	// A failed write only repeats a wake.
	if b, err := json.Marshal(cur); err == nil && os.MkdirAll(filepath.Dir(s.path), 0o755) == nil {
		_ = fsio.WriteFileAtomic(s.path, append(b, '\n'))
	}
}
