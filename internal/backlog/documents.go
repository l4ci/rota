package backlog

import (
	"errors"
	"os"
	"strings"

	"github.com/l4ci/rota/internal/fsio"
	"github.com/l4ci/rota/internal/pystr"
	"github.com/l4ci/rota/internal/section"
)

// withDocuments serializes the two-document lifecycle. Always acquire BACKLOG
// before ARCHIVE and retain both locks through the last write. Single-document
// backlog writers take only BACKLOG, so they cannot interleave with a transfer.
func (f *File) withDocuments(fn func(*documents) error) error {
	return fsio.Locked(f.backlogPath(), fsio.LockTimeout, func() error {
		return fsio.Locked(f.archivePath(), fsio.LockTimeout, func() error {
			d, err := f.readDocuments()
			if err != nil {
				return err
			}
			return fn(d)
		})
	})
}

type documents struct {
	f                *File
	raw              string // BACKLOG.md as the file holds it
	backlog, archive string // backlog is raw through DropClosed
	archiveExists    bool
}

// ClosedIDs is the one rule for "closed" on the file backend: the IDs with a
// done line in ## Completed of backlog or in archive.
func ClosedIDs(backlog, archive string) map[string]bool {
	closed := map[string]bool{}
	for _, id := range append(doneIDs(archive), doneIDs(section.Body(backlog, "Completed"))...) {
		closed[id] = true
	}
	return closed
}

// DropClosed is backlog without the open bullets of closed items. A squash
// merge leaves such a bullet: git keeps the one the base recorded beside the
// done line the branch brought. Every reader goes through here, so a writer
// that starts from this text also removes the bullet from the file.
func DropClosed(backlog, archive string) string {
	closed := ClosedIDs(backlog, archive)
	cs, ce, _ := section.Find(backlog, "Completed")
	spans := pystr.SplitlinesSpans(backlog)
	var b strings.Builder
	copied := 0
	for i, sp := range spans {
		open, ok := ParseOpen(pystr.Strip(backlog[sp[0]:sp[1]]))
		if !ok || !closed[open.ID] || (sp[0] >= cs && sp[0] < ce) {
			continue
		}
		b.WriteString(backlog[copied:sp[0]])
		copied = len(backlog)
		if i+1 < len(spans) {
			copied = spans[i+1][0]
		}
	}
	return b.String() + backlog[copied:]
}

// readBacklog is BACKLOG.md as the file holds it, and through DropClosed.
func (f *File) readBacklog() (raw, open string, err error) {
	raw, err = fsio.ReadText(f.backlogPath())
	if err != nil {
		return "", "", err
	}
	archive, _ := fsio.ReadText(f.archivePath())
	return raw, DropClosed(raw, archive), nil
}

func (f *File) readDocuments() (*documents, error) {
	read := func(path string) (string, bool, error) {
		text, err := fsio.ReadText(path)
		if errors.Is(err, os.ErrNotExist) {
			return "", false, nil
		}
		return text, err == nil, err
	}
	raw, _, err := read(f.backlogPath())
	if err != nil {
		return nil, err
	}
	archive, archiveExists, err := read(f.archivePath())
	if err != nil {
		return nil, err
	}
	return &documents{f: f, raw: raw, backlog: DropClosed(raw, archive), archive: archive, archiveExists: archiveExists}, nil
}

// writeAtomic is the transfer write; a seam for tests, which fail a chosen path.
var writeAtomic = fsio.WriteFileAtomic

// write persists the destination before removing the source. An interruption
// can leave two copies, never zero. Callers recognize those copies on retry:
// Archive skips identical archived lines; Reopen starts over, since the
// archived done line still closes the item. Remove uses the same locks and
// writes, but intentionally deletes rather than transfers entries.
func (d *documents) write(backlog, archive string, toArchive bool) error {
	write := func(path, old, next string) error {
		if old == next {
			return nil
		}
		return writeAtomic(path, []byte(next))
	}
	if toArchive {
		if err := write(d.f.archivePath(), d.archive, archive); err != nil {
			return err
		}
		return write(d.f.backlogPath(), d.raw, backlog)
	}
	if err := write(d.f.backlogPath(), d.raw, backlog); err != nil {
		return err
	}
	return write(d.f.archivePath(), d.archive, archive)
}
