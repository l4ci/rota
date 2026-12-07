package proof

import (
	"path/filepath"

	"github.com/l4ci/rota/internal/artifact"
	"github.com/l4ci/rota/internal/fsio"
	"github.com/l4ci/rota/internal/itemid"
)

// notes keeps the rows in the item's `proof` note.
type notes struct {
	lockDir string
	open    func() (artifact.Notes, error)
	ignored []string // authors Read left out, from the last Read
}

// NewNotes is the issue-mode store. open resolves the item's notes on first use.
// The note is read, changed and written back as one step under a per-item
// lockfile in lockDir, so overlapping appends keep every row. The note is shared
// by every checkout of the repository, so lockDir must be too: the caller passes
// the rotastate dir under the git common dir, not a per-worktree path.
//
// The tracker calls (open, NoteGet, NotePut) run while the lock is held. A call
// slower than fsio.LockTimeout (10s) makes a waiting append fail with
// fsio.ErrLockTimeout; the append is not retried and no row is lost silently.
func NewNotes(lockDir string, open func() (artifact.Notes, error)) Store {
	return &notes{lockDir: lockDir, open: open}
}

func (s *notes) Update(id string, fn func(string) (string, bool, error)) error {
	lock := filepath.Join(s.lockDir, "proof-"+lockKey(id)+".notes")
	return fsio.Locked(lock, fsio.LockTimeout, func() error { return s.update(id, fn) })
}

// lockKey names the item the way the tracker does, so "#7", "F7" and "7" take
// one lock. A reference the grammar does not read keeps its own spelling.
func lockKey(id string) string {
	if key, _, err := itemid.ResolveKey(id); err == nil {
		return string(key)
	}
	return id
}

func (s *notes) update(id string, fn func(string) (string, bool, error)) error {
	n, err := s.open()
	if err != nil {
		return err
	}
	// Read the trusted text only: NotePut rewrites just the trusted parts, so a
	// part from anyone else stays as it is and its rows never merge into ours.
	var content string
	if t, ok := n.(artifact.TrustedNotes); ok {
		content, _, _, err = t.NoteGetTrusted(id, "proof")
	} else {
		content, _, err = n.NoteGet(id, "proof")
	}
	if err != nil {
		return err
	}
	updated, changed, err := fn(content)
	if err != nil || !changed {
		return err
	}
	_, err = n.NotePut(id, "proof", updated)
	return err
}

// Read is the proof text from the parts whose author counts: the current user
// or an author with push access. Update reads the whole note, so an append
// keeps every part.
func (s *notes) Read(id string) (string, bool, error) {
	n, err := s.open()
	if err != nil {
		return "", false, err
	}
	s.ignored = nil
	if t, ok := n.(artifact.TrustedNotes); ok {
		text, found, ignored, err := t.NoteGetTrusted(id, "proof")
		s.ignored = ignored
		return text, found, err
	}
	return n.NoteGet(id, "proof")
}

// IgnoredAuthors names the authors whose proof parts the last Read left out.
func (s *notes) IgnoredAuthors() []string { return s.ignored }
