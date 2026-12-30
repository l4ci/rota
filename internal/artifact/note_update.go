package artifact

import (
	"path/filepath"
	"strings"

	"github.com/l4ci/rota/internal/itemid"
)

// CountedNoteKind is a note kind whose rows gate completion: proof and
// acceptance. Only the parts whose author counts are read or rewritten for it.
func CountedNoteKind(kind string) bool { return kind == "proof" || kind == "acceptance" }

// TrustedText is the text of the `kind` note that a write rewrites, and that a
// count reads: for a counted kind the trusted parts only (ignored names the
// authors left out), for any other kind the whole note. A Notes without
// TrustedNotes is read whole.
func TrustedText(n Notes, ref, kind string) (text string, ok bool, ignored []string, err error) {
	if t, can := n.(TrustedNotes); can && CountedNoteKind(kind) {
		return t.NoteGetTrusted(ref, kind)
	}
	text, ok, err = n.NoteGet(ref, kind)
	return text, ok, nil, err
}

// NoteLockPath is the lockfile of one item's `kind` note inside lockDir. The
// item is named the way the tracker names it, so "#7", "F7" and "7" take one
// lock; a reference the grammar does not read keeps its own spelling.
func NoteLockPath(lockDir, ref, kind string) string {
	key := ref
	if k, _, err := itemid.ResolveKey(ref); err == nil {
		key = string(k)
	}
	return filepath.Join(lockDir, strings.ReplaceAll(kind, ":", "-")+"-"+key+".notes")
}

// NoteLocks says where note lockfiles live and which item a reference is.
type NoteLocks struct {
	Dir string
	// Resolve gives the ID the backend knows ref by, for a backend where the
	// spelling alone does not settle it (an umbrella's "1" and "api:1"). Nil
	// locks ref as spelled.
	Resolve func(ref string) (string, error)
}

// Path is NoteLockPath for the item ref resolves to.
func (l NoteLocks) Path(ref, kind string) (string, error) {
	if l.Resolve != nil {
		id, err := l.Resolve(ref)
		if err != nil {
			return "", err
		}
		ref = id
	}
	return NoteLockPath(l.Dir, ref, kind), nil
}

// UpdateNote is the one way to change a tracker note from its old text: it
// takes the item's lock, opens the notes under it, reads the text a write
// rewrites (TrustedText), applies fn and writes the result back. Two updates
// of one note, under any spelling of the item and from any checkout that
// shares locks.Dir, run one after the other and keep each other's edits.
//
// locks.Dir must be shared by every checkout of the repository, so the caller
// passes the rotastate dir under the git common dir. open runs once the lock
// is held, so it is the place to drop a cached read. found is false when the
// note does not exist yet. fn returns the new text and whether to write it.
// changed is NotePut's answer. The tracker calls run while the lock is held; a
// call slower than fsio.LockTimeout makes a waiting update fail with
// fsio.ErrLockTimeout, and it is not retried.
func UpdateNote(locks NoteLocks, ref, kind string, open func() (Notes, error), fn func(old string, found bool) (text string, write bool, err error)) (changed bool, err error) {
	d := NoteDocs{LockPath: func(string) (string, error) { return locks.Path(ref, kind) },
		Open: func(string) (NoteSlot, string, error) {
			n, err := open()
			return trustedItemNote{ItemNote{Notes: n, Ref: ref, Kind: kind}}, ref, err
		},
	}
	return d.update(ref, func(old string, found bool, _ string) (string, bool, error) {
		return fn(old, found)
	})
}

// Counted notes rewrite trusted parts only; document notes read the whole text.
type trustedItemNote struct{ ItemNote }

func (n trustedItemNote) Get() (string, bool, error) {
	text, found, _, err := TrustedText(n.Notes, n.Ref, n.Kind)
	return text, found, err
}
