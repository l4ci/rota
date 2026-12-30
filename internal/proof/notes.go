package proof

import (
	"github.com/l4ci/rota/internal/artifact"
)

// notes keeps the rows in the item's `proof` note.
type notes struct {
	locks   artifact.NoteLocks
	open    func() (artifact.Notes, error)
	ignored []string // authors Read left out, from the last Read
}

// NewNotes is the issue-mode store. open resolves the item's notes on first use.
// The note is read, changed and written back as one step under a per-item
// lockfile in locks.Dir, so overlapping appends keep every row. The note is shared
// by every checkout of the repository, so that directory must be too: the caller passes
// the rotastate dir under the git common dir, not a per-worktree path.
//
// The tracker calls (open, NoteGet, NotePut) run while the lock is held. A call
// slower than fsio.LockTimeout (10s) makes a waiting append fail with
// fsio.ErrLockTimeout; the append is not retried and no row is lost silently.
func NewNotes(locks artifact.NoteLocks, open func() (artifact.Notes, error)) Store {
	return &notes{locks: locks, open: open}
}

func (s *notes) Update(id string, fn func(string) (string, bool, error)) error {
	_, err := artifact.UpdateNote(s.locks, id, "proof", s.open, func(old string, _ bool) (string, bool, error) {
		return fn(old)
	})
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
	text, found, ignored, err := artifact.TrustedText(n, id, "proof")
	s.ignored = ignored
	return text, found, err
}

// IgnoredAuthors names the authors whose proof parts the last Read left out.
func (s *notes) IgnoredAuthors() []string { return s.ignored }
