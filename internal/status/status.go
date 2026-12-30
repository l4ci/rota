// Package status owns .rota/status.json, the record of active work streams and
// the loop timestamp. It ports the retired status-add, status-remove,
// status-repo-for, resolve-handoff and loop-stamp helpers. The sub-repo
// registry in .rota/repos.json is owned by package repos; this package only
// holds helpers that compare names against it (Missing, HasCode).
//
// status.json is read and written as a jsonx tree, so keys the helpers do not
// know and the order of the ones they do survive a round trip, and a file rota
// writes is byte for byte what the Python helpers write.
package status

import (
	"errors"
	"github.com/l4ci/rota/internal/stamp"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/l4ci/rota/internal/fsio"
	"github.com/l4ci/rota/internal/jsonx"
	"github.com/l4ci/rota/internal/pystr"
	"github.com/l4ci/rota/internal/rotatree"
)

// Path is the status.json of the project rooted at root.
func Path(root string) string { return rotatree.Status(root) }

// Entry is one active work stream.
type Entry struct {
	Branch    string
	Repo      string // "" for a null or missing repo
	Items     []string
	Worktree  string // "" for null or missing
	StartedAt string
	Raw       *jsonx.Object
}

// ActiveItems is active_items: the entry's "items" as a list, or the CSV
// string split and stripped. Anything else, and non-string elements, give
// nothing.
func ActiveItems(o *jsonx.Object) []string {
	raw, _ := o.Get("items")
	out := []string{}
	switch v := raw.(type) {
	case []any:
		for _, x := range v {
			if s, ok := x.(string); ok {
				out = append(out, s)
			}
		}
	case string:
		for _, p := range strings.Split(v, ",") {
			if p = pystr.Strip(p); p != "" {
				out = append(out, p)
			}
		}
	}
	return out
}

func entryOf(o *jsonx.Object) Entry {
	return Entry{
		Branch: jsonx.Str(o, "branch"), Repo: jsonx.Str(o, "repo"), Items: ActiveItems(o),
		Worktree: jsonx.Str(o, "worktree"), StartedAt: jsonx.Str(o, "startedAt"), Raw: o,
	}
}

// Entries lists the active entries of status.json; a missing or corrupt file,
// or an "active" that is not a list, gives none. Entries that are not
// objects are skipped.
func Entries(root string) []Entry { return entriesIn(Path(root)) }

// Unread lists the entries in root's own status.json that no verb reads, because
// root uses the main checkout's file and that one does not have them. file is
// their path. Rota wrote them before cycle worktrees shared the file.
func Unread(root string) (file string, left []Entry) {
	if file = rotatree.File(root, rotatree.StatusFile); file == Path(root) {
		return file, nil
	}
	shared := Entries(root)
	for _, e := range entriesIn(file) {
		if !slices.ContainsFunc(shared, func(s Entry) bool { return s.Branch == e.Branch && s.Repo == e.Repo }) {
			left = append(left, e)
		}
	}
	return file, left
}

func entriesIn(path string) []Entry {
	doc, ok := fsio.LoadJSON(path, nil).(*jsonx.Object)
	if !ok {
		return nil
	}
	list, _ := doc.Get("active")
	arr, _ := list.([]any)
	var out []Entry
	for _, e := range arr {
		if o, ok := e.(*jsonx.Object); ok {
			out = append(out, entryOf(o))
		}
	}
	return out
}

// ActiveBranches maps item IDs to the branch of the first active entry that
// lists them. For removal diagnostics, a missing branch is "(unknown)" and a
// non-string branch is its compact JSON representation.
func ActiveBranches(root string) map[string]string {
	out := map[string]string{}
	for _, entry := range Entries(root) {
		branch := "(unknown)"
		if raw, has := entry.Raw.Get("branch"); has {
			if s, ok := raw.(string); ok {
				branch = s
			} else {
				b, _ := jsonx.MarshalCompact(raw)
				branch = string(b)
			}
		}
		for _, id := range entry.Items {
			if _, seen := out[id]; !seen {
				out[id] = branch
			}
		}
	}
	return out
}

// ErrShape is wrapped by the error for a status.json that parses but is not
// the {"active": [...]} document the helpers expect.
var ErrShape = errors.New("status.json has an unexpected shape")

func fresh() any {
	d := jsonx.NewObject()
	d.Set("active", []any{})
	return d
}

// update is a locked read-modify-write of status.json. fn edits the document
// and says whether to write it back; a missing or blank file starts as
// {"active": []}. A file that exists but does not parse is refused with
// fsio.ErrUnreadable and left untouched, since replacing it would lose every
// active entry.
func update(root string, fn func(doc *jsonx.Object) (write bool, err error)) error {
	path := Path(root)
	return fsio.Locked(path, fsio.LockTimeout, func() error {
		cur, err := fsio.ReadJSONStrictBlank(path, fresh())
		if err != nil {
			return err
		}
		doc, ok := cur.(*jsonx.Object)
		if !ok {
			return ErrShape
		}
		write, err := fn(doc)
		if err != nil || !write {
			return err
		}
		return fsio.WriteJSONAtomic(path, doc)
	})
}

// activeList is doc["active"] after setdefault("active", []).
func activeList(doc *jsonx.Object) ([]any, error) {
	v, ok := doc.Get("active")
	if !ok {
		doc.Set("active", []any{})
		return []any{}, nil
	}
	arr, ok := v.([]any)
	if !ok {
		return nil, ErrShape
	}
	return arr, nil
}

func isEntry(v any, branch, repo string) bool {
	o, ok := v.(*jsonx.Object)
	if !ok {
		return false
	}
	return jsonx.Str(o, "branch") == branch && jsonx.Str(o, "repo") == repo
}

// Add records (branch, repo) as active with items, replacing an entry for the
// same pair. With ifAbsent an existing entry is left alone and changed is
// false. The new entry is {branch, repo, items, worktree, startedAt}, the
// helpers' key order, with null for an empty repo or worktree.
func Add(root string, now time.Time, branch, repo string, items []string, worktree string, ifAbsent bool) (changed bool, err error) {
	err = update(root, func(doc *jsonx.Object) (bool, error) {
		arr, err := activeList(doc)
		if err != nil {
			return false, err
		}
		keep := make([]any, 0, len(arr)+1)
		for _, e := range arr {
			if isEntry(e, branch, repo) {
				if ifAbsent {
					return false, nil
				}
				continue
			}
			keep = append(keep, e)
		}
		e := jsonx.NewObject()
		e.Set("branch", branch)
		e.Set("repo", nullable(repo))
		e.Set("items", append([]string{}, items...))
		e.Set("worktree", nullable(worktree))
		e.Set("startedAt", stamp.Format(now))
		doc.Set("active", append(keep, e))
		changed = true
		return true, nil
	})
	return changed, err
}

func nullable(s string) any {
	if s == "" {
		return nil
	}
	return s
}

// Remove deletes the entries for (branch, repo) and reports how many went.
// With repo "" only entries with no repo match: umbrella entries stay. Nothing
// is written when no entry matched, and a missing file is no work.
func Remove(root, branch, repo string) (removed int, err error) {
	if _, serr := os.Stat(Path(root)); serr != nil {
		return 0, nil
	}
	err = update(root, func(doc *jsonx.Object) (bool, error) {
		v, _ := doc.Get("active")
		arr, ok := v.([]any)
		if !ok {
			return false, nil
		}
		keep := make([]any, 0, len(arr))
		for _, e := range arr {
			if isEntry(e, branch, repo) {
				removed++
				continue
			}
			keep = append(keep, e)
		}
		if removed == 0 {
			return false, nil
		}
		doc.Set("active", keep)
		return true, nil
	})
	return removed, err
}

// Find is the first entry for branch. With repo given the entry's repo must
// match too; without it any repo does (the retired status-repo-for took the first
// entry by branch).
func Find(root, branch, repo string) (Entry, bool) {
	for _, e := range Entries(root) {
		if e.Branch == branch && (repo == "" || e.Repo == repo) {
			return e, true
		}
	}
	return Entry{}, false
}

// ---- handoff -----------------------------------------------------------------

// ErrEscapes is returned for a branch whose handoff path would leave
// .rota/handoff.
var ErrEscapes = errors.New("branch name escapes .rota/handoff")

// HandoffPath is the canonical handoff note path, relative to the project
// root (rotatree.StateRoot) with forward slashes: .rota/handoff/<branch>[@<repo>].md. A "/" in the
// branch stays literal.
func HandoffPath(branch, repo string) (string, error) {
	name := branch
	if repo != "" {
		name += "@" + repo
	}
	p := rotatree.Rel(rotatree.HandoffDir, name+".md")
	if _, ok := fsio.RelUnderRoot(rotatree.Rel(rotatree.HandoffDir), filepath.FromSlash(p)); !ok {
		return "", ErrEscapes
	}
	return p, nil
}

func isFile(root, rel string) bool {
	fi, err := os.Stat(filepath.Join(rotatree.StateRoot(root), filepath.FromSlash(rel)))
	return err == nil && fi.Mode().IsRegular()
}

// Handoff resolves the handoff note of branch. Read mode (canonical false)
// probes: the repo-keyed note first, then the flat one, "" when neither is a
// file. Canonical mode returns the write path without probing. exists is
// whether the returned path is a file.
func Handoff(root, branch, repo string, canonical bool) (path string, exists bool, err error) {
	flat, err := HandoffPath(branch, "")
	if err != nil {
		return "", false, err
	}
	if repo != "" {
		keyed, err := HandoffPath(branch, repo)
		if err != nil {
			return "", false, err
		}
		if canonical {
			return keyed, isFile(root, keyed), nil
		}
		if isFile(root, keyed) {
			return keyed, true, nil
		}
	}
	if canonical {
		return flat, isFile(root, flat), nil
	}
	if isFile(root, flat) {
		return flat, true, nil
	}
	return "", false, nil
}

// RemoveHandoff deletes the canonical handoff note of (branch, repo), if any.
// handoffRemoved is whether a note was there and is gone.
func RemoveHandoff(root, branch, repo string) (removed bool, err error) {
	rel, err := HandoffPath(branch, repo)
	if err != nil {
		return false, err
	}
	p := filepath.Join(rotatree.StateRoot(root), filepath.FromSlash(rel))
	if _, err := os.Lstat(p); err != nil {
		return false, nil
	}
	if err := os.Remove(p); err != nil {
		return false, err
	}
	return true, nil
}
