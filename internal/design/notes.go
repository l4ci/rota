package design

import (
	"github.com/l4ci/rota/internal/artifact"
	"github.com/l4ci/rota/internal/backlog"
	"github.com/l4ci/rota/internal/exitcode"
	"github.com/l4ci/rota/internal/itemid"
)

// notes keeps each design as the `design` note of the item's issue.
type notes struct {
	locks artifact.NoteLocks
	open  func() (artifact.Notes, error)
}

// NewNotes is the issue-mode store. open resolves the item's notes on first
// use, so an ID the module rejects never reaches the tracker. Every
// mutation locks the design under locks, shared through the git common
// state directory. open must refresh cached reads when called under the lock.
func NewNotes(locks artifact.NoteLocks, open func() (artifact.Notes, error)) Store {
	return notes{locks, open}
}

// CheckID: the item references the issue backend resolves, a number, a lettered
// number or a tracker key, or an umbrella's <repo>:<number>.
func (notes) CheckID(id string) error {
	if _, err := backlog.CanonicalRef(id); err != nil {
		return exitcode.Errf(exitcode.ExitUsage, "ID must be an issue number or tracker key: N, #N, [%s]N, PROJ-123 or <repo>:N (e.g. 233, #233, B7, web:7); designs are per-item, not per-slice or per-milestone, got %q", itemid.ItemLetters, id)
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
	}, LockPath: func(id string) (string, error) { return s.locks.Path(normID(id), "design") }}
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
