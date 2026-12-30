package backlog

import (
	"context"
	"errors"
	"fmt"
	"github.com/l4ci/rota/internal/itemid"
	"os"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/l4ci/rota/internal/counter"
	"github.com/l4ci/rota/internal/fsio"
	"github.com/l4ci/rota/internal/git"
	"github.com/l4ci/rota/internal/rotatree"
	"github.com/l4ci/rota/internal/section"
)

// File is the backlog kept in .rota/BACKLOG.md, with finished items in
// .rota/ARCHIVE.md (ported from the retired Python FileBackend).
type File struct {
	Root string // project root, the directory that holds .rota/
	// CountProof counts the proof rows in an item's detail text. The row format
	// belongs to the proof package, which imports backlog, so it is injected;
	// Open wires it. Completing an item as done needs it.
	CountProof func(text string) int
	// Today stamps dated rows (comments); nil is time.Now. The cli injects
	// Deps.Today so a pinned test clock reaches the write.
	Today func() time.Time
	// Warn receives notices: failures after a write has committed (a milestone
	// sync), and an ID that two items share; nil drops them.
	Warn func(string)

	sharedIDs sync.Once // the shared-ID notice is given once
}

// Name is "file".
func (f *File) Name() string { return "file" }

// Capabilities: BACKLOG.md bullets, no tracker.
func (f *File) Capabilities() Capabilities { return Capabilities{} }

// Rows reads every open bullet of an item that is not closed, indented ones
// too, as the helpers do.
func (f *File) Rows() ([]Row, error) {
	md, err := f.openMarkdown()
	if err != nil {
		return nil, err
	}
	var rows []Row
	for _, e := range OpenBullets(md) {
		b, _ := ParseOpen(e.Line)
		rows = append(rows, Row{ID: e.ID, Key: e.ID, Type: e.ID[:1], Tag: b.Tag, Title: b.Title,
			Section: e.Section, Raw: e.Line, Fields: e.Fields})
	}
	return rows, nil
}

// Listed reports whether ref has an open bullet under one of OpenSections. A
// missing BACKLOG.md wraps ErrNotFound.
func (f *File) Listed(ref string) (bool, error) {
	rows, err := f.Rows()
	if err != nil {
		return false, err
	}
	return slices.ContainsFunc(rows, func(r Row) bool { return r.ID == ref }), nil
}

func (f *File) rota(parts ...string) string {
	return rotatree.File(f.Root, parts...)
}

// Corpus is BACKLOG.md through DropClosed with its trailing newlines trimmed, a
// newline, then ARCHIVE.md: the text an item ID is looked up in
// (load_backlog_corpus). A missing or unreadable file counts as empty.
func (f *File) Corpus() string {
	_, primary, _ := f.readBacklog()
	archive, _ := fsio.ReadText(f.rota(rotatree.ArchiveFile))
	return strings.TrimRight(primary, "\n") + "\n" + archive
}

// Get looks up an item by its exact ID ("B07"; B7 does not find B07), in the
// backlog or the archive. Fields come from the origin line; Closed, Reason and
// Note from the done line. Title is the full bullet title, as in issue mode;
// the old helpers' title cut at the first "." is FindOrigin's, for the verbs
// that must print it.
func (f *File) Get(ref string) (*Item, error) {
	it, ok := itemFromCorpus(f.Corpus(), ref)
	if !ok {
		return nil, fmt.Errorf("%w: %s", ErrNotFound, ref)
	}
	return it, nil
}

// itemFromCorpus builds the Item for ref from the BACKLOG+ARCHIVE text; Get
// and List share it.
func itemFromCorpus(corpus, ref string) (*Item, bool) {
	line, title, ok := FindOrigin(corpus, ref)
	if !ok {
		return nil, false
	}
	it := &Item{ID: ref, Fields: ParseFields(line), Line: line, Title: title}
	if r, _ := utf8.DecodeRuneInString(ref); strings.ContainsRune(itemid.ItemLetters, r) {
		it.Type = string(r)
	}
	if b, ok := ParseOpen("- " + line); ok {
		it.Tag, it.Title = b.Tag, b.Title
	}
	// The closure reason lives on the done marker, which FindOrigin strips.
	doneLine := doneLine(ref).FindString(corpus)
	// An open bullet that DropClosed kept is another item than the done line's.
	if d, ok := ParseDone(doneLine); ok && len(activeBullets(corpus, ref)) == 0 {
		it.Closed, it.Reason, it.Note, it.ClosedAt = true, d.Reason, d.Note, d.Date
	}
	return it, true
}

// Absent is the ids that a branch cut from commit would not hold, counting the
// repo-relative files in swept, which the caller commits there first. Only items
// in files that git tracks can differ between commits, so an issue backend and
// an untracked backlog lack none. r.Dir is the project root.
func Absent(ctx context.Context, r git.Repo, be Backend, commit string, swept, ids []string) ([]string, error) {
	if be.Capabilities().IssueIDs {
		return nil, nil
	}
	prefix, _, err := r.Output(ctx, "rev-parse", "--show-prefix")
	if err != nil {
		return nil, err
	}
	primary := prefix + rotatree.Rel(rotatree.BacklogFile)
	if tracked, _, err := r.Output(ctx, "ls-files", "--", rotatree.Rel(rotatree.BacklogFile)); err != nil {
		return nil, err
	} else if tracked == "" && !slices.Contains(swept, primary) {
		return nil, nil
	}
	var corpus strings.Builder
	for _, name := range rotatree.DoneSources() {
		var text string
		var err error
		if rel := prefix + rotatree.Rel(name); slices.Contains(swept, rel) {
			text, _ = fsio.ReadText(rotatree.File(r.Dir, name))
		} else if text, _, err = r.Output(ctx, "show", commit+":"+rel); err != nil {
			return nil, err
		}
		corpus.WriteString(text + "\n")
	}
	var absent []string
	for _, id := range ids {
		if _, _, ok := FindOrigin(corpus.String(), id); !ok {
			absent = append(absent, id)
		}
	}
	return absent, nil
}

// List returns the open items in BACKLOG.md order, then, with includeClosed,
// the done lines of its ## Completed section and of ARCHIVE.md, newest first.
// Both files append, so a later line is newer: the order is by close date,
// and completions that share a date list the later line first, Completed
// before ARCHIVE.md. An ID that occurs more than once is listed once, at its
// newest position. A bullet whose origin line Get cannot find (an indented
// bullet) is left out, so that List()[i] always equals Get(List()[i].ID). A
// missing BACKLOG.md wraps ErrNotFound; a missing ARCHIVE.md is empty.
func (f *File) List(includeClosed bool) ([]Item, error) {
	md, err := f.openMarkdown()
	if err != nil {
		return nil, err
	}
	archive, _ := fsio.ReadText(f.rota(rotatree.ArchiveFile))
	corpus := strings.TrimRight(md, "\n") + "\n" + archive

	var out []Item
	seen := map[string]bool{}
	add := func(ids []string) {
		for _, id := range ids {
			if seen[id] {
				continue
			}
			seen[id] = true
			if it, ok := itemFromCorpus(corpus, id); ok {
				out = append(out, *it)
			}
		}
	}
	var open []string
	for _, e := range OpenBullets(md) {
		open = append(open, e.ID)
	}
	add(open)
	if includeClosed {
		// Oldest to newest, then reversed: the archive holds what left
		// Completed earlier.
		done := append(doneIDs(archive), doneIDs(section.Body(md, "Completed"))...)
		slices.Reverse(done)
		n := len(out)
		add(done)
		slices.SortStableFunc(out[n:], func(a, b Item) int { return strings.Compare(b.ClosedAt, a.ClosedAt) })
	}
	return out, nil
}

// doneIDs is the IDs of the done lines in text, in order.
func doneIDs(text string) []string {
	var ids []string
	for _, l := range scanDone(text) {
		if l.ID != "" {
			ids = append(ids, l.ID)
		}
	}
	return ids
}

// Markdown returns BACKLOG.md verbatim; closedLimit is ignored.
func (f *File) Markdown(int) (string, error) {
	raw, _, err := f.readBacklog()
	return raw, missingBacklog(err)
}

// openMarkdown is Markdown through DropClosed.
func (f *File) openMarkdown() (string, error) {
	_, open, err := f.readBacklog()
	return open, missingBacklog(err)
}

func missingBacklog(err error) error {
	if errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("%w: .rota/BACKLOG.md does not exist", ErrNotFound)
	}
	return err
}

// Detail returns the content of the item's detail file,
// .rota/<kind>/<ID>.md. ok is false when the ID has no type or the file is
// missing; any other read failure is returned as the error.
func (f *File) Detail(ref string) (string, bool, error) {
	path := DetailPath(f.Root, ref)
	if path == "" {
		return "", false, nil
	}
	text, err := fsio.ReadText(path)
	if errors.Is(err, os.ErrNotExist) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	return text, true, nil
}

// NextID bumps the counter for kind (bugs, features, tasks or milestones) in
// .rota/counters.json and returns the new zero-padded ID such as "B07"; see
// counter.Next.
func (f *File) NextID(kind string) (string, error) { return counter.Next(f.Root, kind) }
