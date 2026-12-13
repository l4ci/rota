package design

import (
	"github.com/l4ci/rota/internal/itemid"

	"github.com/l4ci/rota/internal/artifact"
	"github.com/l4ci/rota/internal/exitcode"
)

// notes keeps each design as the `design` note of the item's issue.
type notes struct {
	lockDir string
	open    func() (artifact.Notes, error)
	warn    func(string)
}

// NewNotes is the issue-mode store. open resolves the item's notes on first
// use, so an ID the module rejects never reaches the tracker. warn receives
// notices, for example that List cannot list designs from a tracker. Every
// mutation locks the design under lockDir, shared through the git common
// state directory. open must refresh cached reads when called under the lock.
func NewNotes(lockDir string, open func() (artifact.Notes, error), warn func(string)) Store {
	return notes{lockDir, open, warn}
}

// List warns and returns no designs: they live on their issues and the notes
// seam cannot enumerate them.
func (s notes) List() ([]Entry, error) {
	if s.warn != nil {
		s.warn("designs live on their issues (issues.source is a tracker) and cannot be listed from one")
	}
	return []Entry{}, nil
}

// CheckID: the item references the issue backend resolves, a number, a lettered
// number or a tracker key.
func (notes) CheckID(id string) error {
	if _, err := itemid.ParseIssueRef(id); err != nil {
		return exitcode.Errf(exitcode.ExitUsage, "ID must be an issue number or tracker key: N, #N, [%s]N or PROJ-123 (e.g. 233, #233, B7); designs are per-item, not per-slice or per-milestone, got %q", itemid.ItemLetters, id)
	}
	return nil
}

// docs resolves the item's notes on first use and keeps the design in its
// `design` note.
func (s notes) docs() artifact.NoteDocs {
	return artifact.NoteDocs{Kind: "design", Open: func(id string) (artifact.NoteSlot, string, error) {
		id = normID(id)
		n, err := s.open()
		if err != nil {
			return nil, "", err
		}
		return artifact.ItemNote{Notes: n, Ref: id, Kind: "design"}, id, nil
	}, LockPath: func(id string) string { return artifact.NoteLockPath(s.lockDir, normID(id), "design") }}
}

func (s notes) Create(id, text string) error { return s.docs().Create(id, text) }

func (s notes) Read(id string) (string, error) { return s.docs().Read(id) }

func (s notes) Replace(id, text string) (bool, error) { return s.docs().Replace(id, text) }

func (s notes) Remove(id string) error { return s.docs().Remove(id) }

// Update reads the note, applies fn and writes the result back, all under the
// item's note lock: two amends of one design run one
// after the other and both land. A missing design is exit 3, as for Replace.
func (s notes) Update(id string, fn func(string) (string, error)) (bool, error) {
	return s.docs().Update(id, fn)
}
