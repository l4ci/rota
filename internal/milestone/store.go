package milestone

import (
	"strings"
	"time"

	"github.com/l4ci/rota/internal/labels"
)

// Store is where milestones live. FileStore keeps them under .rota/milestones;
// the issue and umbrella adapters live in package backlog, which imports this
// package and so can satisfy Store without a cycle. Minting an ID is part of
// Add: file mode bumps a persistent counter, issue mode reads the highest
// native milestone, so a bare NextID would not mean one thing across stores.
type Store interface {
	// Add mints the next milestone ID and creates the milestone as planned,
	// born with the given kind. A kind outside Kinds is refused.
	Add(title, summary string, depends []string, kind string) (id string, err error)
	// List is every milestone in ID order, with Ready set from its depends.
	List() ([]Entry, error)
	// Show is the milestone text with LF endings and one trailing newline.
	Show(id string) (string, error)
	// Put replaces the milestone text, which must carry frontmatter with
	// `id: <id>`. IDs are checked before existence, then the text ID. The
	// current status stays authoritative: use SetStatus for lifecycle changes.
	// Text is normalised as Show reads it; changed compares that form.
	Put(id, text string) (changed bool, err error)
	// Update rewrites the milestone text from what the store holds at write
	// time: fn gets it and returns the new text, under the rules of Put.
	// changed is as for Put, and false without a write when fn returns the
	// text it was given. An fn error aborts. A tracker has no lock, so there a
	// concurrent edit between its read and write is still last-writer-wins.
	Update(id string, fn func(old string) (string, error)) (changed bool, err error)
	// SetStatus moves the milestone to one of Statuses. changed is false when
	// it already has that status.
	SetStatus(id, status string) (changed bool, err error)
	// OnTracker reports that milestones live on an issue tracker, so the
	// MILESTONES.md index is derived from List alone (see IndexFrom).
	OnTracker() bool
}

// FileStore is the Store of file mode: detail files under root/.rota/milestones.
type FileStore struct {
	Root string
	// Today is the clock of the created date; nil is the wall clock.
	Today func() time.Time
	// ClosedItems reads authoritative closed child bullets under the milestone lock.
	// Nil records no closed items.
	ClosedItems func(id string) ([]string, error)
}

var _ Store = FileStore{}

// Add writes the detail file and appends the entry to MILESTONES.md.
func (s FileStore) Add(title, summary string, depends []string, kind string) (string, error) {
	return addFile(s.Root, title, summary, depends, kind, Day(s.Today))
}

// List reads the detail files; see List.
func (s FileStore) List() ([]Entry, error) { return List(s.Root) }

// Show is the normalised detail file.
func (s FileStore) Show(id string) (string, error) { return Show(s.Root, id) }

// Put replaces the detail file; see Put.
func (s FileStore) Put(id, text string) (bool, error) { return Put(s.Root, id, text) }

// Update edits the detail file under its lock; see Update.
func (s FileStore) Update(id string, fn func(string) (string, error)) (bool, error) {
	return Update(s.Root, id, fn)
}

// SetStatus changes status and records a shipped summary. Reindex regenerates the
// overview afterwards, for every store alike.
func (s FileStore) SetStatus(id, status string) (bool, error) {
	return setStatus(s.Root, id, status, s.ClosedItems)
}

// OnTracker is false: the detail files are the source of truth.
func (FileStore) OnTracker() bool { return false }

// ActiveIDs are the IDs of the active entries of list, in list order.
func ActiveIDs(list []Entry) []string {
	ids := []string{}
	for _, e := range list {
		if e.Status == "active" {
			ids = append(ids, e.ID)
		}
	}
	return ids
}

// Reindex regenerates the MILESTONES.md overview and the vision block from
// the store's milestones.
func Reindex(root string, s Store) (changed bool, err error) {
	items, err := s.List()
	if err != nil {
		return false, err
	}
	return IndexFrom(root, items, s.OnTracker())
}

// Branch is the long-lived branch the work of milestone id merges into.
func Branch(id string) string { return branchPrefix + id }

const branchPrefix = "milestone/"

// LandedLabel is the label an issue gets when its PR merged into base: on
// a milestone branch it marks work that is not on the project base yet. It is
// empty for any other base.
func LandedLabel(base string) string {
	if id, ok := strings.CutPrefix(base, branchPrefix); ok && id != "" {
		return labels.OnMilestonePrefix + id
	}
	return ""
}
