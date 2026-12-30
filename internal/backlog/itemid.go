package backlog

import (
	"path"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"github.com/l4ci/rota/internal/itemid"
	ms "github.com/l4ci/rota/internal/milestone"
	"github.com/l4ci/rota/internal/rotatree"
)

// MilestonePattern and SlicePattern are the regexp sources of a milestone ID
// (M01) and of the slice part of a plan key (S1), unanchored like itemid.IDPattern.
const (
	MilestonePattern = ms.Pattern
	SlicePattern     = `S\p{Nd}+`
)

// DetailPath is the file-mode detail file of an item,
// <root>/.rota/<bugs|features|tasks>/<ID>.md, "" when the ID's prefix has no
// detail directory.
func DetailPath(root, id string) string {
	dir := detailDir(id)
	if dir == "" {
		return ""
	}
	return rotatree.Doc(root, dir, id)
}

// OwnsPath reports whether p, a slash path relative to the project root, is a
// tracked file the file backend's own writes leave dirty: the backlog, its
// archive, the counters, an item's detail file, and a milestone file, whose
// Items list a tagged item's create or close regenerates.
func OwnsPath(p string) bool {
	id := strings.TrimSuffix(path.Base(p), ".md")
	switch p {
	case rotatree.Rel(rotatree.BacklogFile), rotatree.Rel(rotatree.ArchiveFile), rotatree.Rel(rotatree.CountersFile):
		return true
	case rotatree.Rel(rotatree.MilestonesDir, id+".md"):
		return ms.ValidID(id)
	}
	return itemid.ValidID(id, itemid.FileIDDigits) && p == filepath.ToSlash(DetailPath("", id))
}

// ProofPath is the file-mode proof sidecar of an item,
// <root>/.rota/<bugs|features|tasks>/<ID>.proof, "" when the ID's prefix has
// no detail directory. It is gitignored, so a row does not dirty the worktree
// the dirty checks (worker done, assign, ship) read, and every worktree shares
// it: the main checkout closes an item whose proof ran in a cycle worktree.
func ProofPath(root, id string) string {
	dir := detailDir(id)
	if dir == "" {
		return ""
	}
	return rotatree.File(rotatree.MainRoot(root), dir, id+".proof")
}

// detailDir is the directory of an ID's upper-cased first rune. Registry
// entries without a detail kind (such as S) and empty IDs have no directory.
func detailDir(id string) string {
	if id == "" {
		return ""
	}
	r, _ := utf8.DecodeRuneInString(id)
	t, ok := TypeByLetter(strings.ToUpper(string(r)))
	if !ok || t.Kind == "" {
		return ""
	}
	return t.Kind
}
