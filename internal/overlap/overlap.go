// Package overlap owns footprint matching. It holds two predicates that answer
// different questions about different inputs; pick by what you are comparing:
//
//   - Both compares two lists of CHANGED files (git diff output of two
//     branches) by exact path equality, minus round.sharedPaths. The merge
//     gate and the train use it for advisory shared paths, not Git conflict
//     detection: disjoint changed paths can still conflict. Globs and
//     directories have no meaning in these changed-file lists.
//   - Paths compares two declared FOOTPRINTS (an issue's pointers, an open
//     PR's files) where an entry may be a glob or a trailing-`/` directory.
//     The readiness check uses it to warn before work starts, when only the
//     declarations exist. Dirs reports which clashes came from a directory
//     rather than an identical entry.
//
// Merging them would be wrong both ways: Both on footprints misses globs and
// directories; Paths on diffs would treat a changed file named `a[1].go` or
// `*.md` as a pattern.
//
// Every entry goes through Clean first: leading `./` (repeated) is dropped,
// in Shared, Paths, Dirs and round's footprint alike. One rule differs on
// purpose. Shared takes a configured entry (round.sharedPaths), where a
// slashless entry is also a directory, so a trailing `/` is optional. Paths
// and Dirs take item footprints, where only a trailing `/` marks a directory
// and a slashless entry is a file.
package overlap

import (
	"sort"
	"strings"

	"github.com/l4ci/rota/internal/pathglob"
)

// Clean drops any leading `./` from a footprint or configured entry. A
// trailing `/` is kept: Paths and Dirs read it as the directory marker.
func Clean(entry string) string { return pathglob.Clean(entry) }

// Shared reports whether file matches any of the shared entries, by the
// pathglob entry rules with the SingleLevel flavour: ** is one level, because
// sharedPaths exempts files from clashes and widening it would hide overlaps.
func Shared(shared []string, file string) bool {
	for _, g := range shared {
		if pathglob.MatchEntry(pathglob.SingleLevel, g, file) {
			return true
		}
	}
	return false
}

// Filter drops the paths that match a shared entry, keeping order.
func Filter(paths, shared []string) []string {
	var kept []string
	for _, p := range paths {
		if !Shared(shared, p) {
			kept = append(kept, p)
		}
	}
	return kept
}

// Both returns the sorted paths present in both lists that no shared entry
// covers: the shared portion of two branches' changes. It compares
// changed files by exact equality; see the package doc for Paths.
func Both(a, b, shared []string) []string {
	inA := map[string]bool{}
	for _, p := range a {
		inA[p] = true
	}
	seen := map[string]bool{}
	var both []string
	for _, p := range b {
		if inA[p] && !seen[p] && !Shared(shared, p) {
			seen[p] = true
			both = append(both, p)
		}
	}
	sort.Strings(both)
	return both
}

// dirCover reports whether x or y is a directory entry (trailing `/`) that
// the other lies under, returning that directory and the covered entry. x is
// tried first. It is the one place the directory-prefix rule lives.
func dirCover(x, y string) (dir, covered string, ok bool) {
	switch {
	case strings.HasSuffix(x, "/") && strings.HasPrefix(y, x):
		return x, y, true
	case strings.HasSuffix(y, "/") && strings.HasPrefix(x, y):
		return y, x, true
	}
	return "", "", false
}

// Paths lists the paths two declared footprints share: equal paths, a path
// matching the other's glob (pathglob.MatchLiteral: `**` as a whole segment spans
// any number of directories, unlike Shared's single-level flavour), or a file under the other's directory. For
// changed-file lists use Both.
func Paths(a, b []string) []string { return paths(a, b, true) }

// Exact is Paths minus the clashes that come only from a directory entry:
// one covering a file, or an identical directory. Equal files and glob matches stay. The readiness check refuses
// on these; a directory-only clash is a vague pointer and only warns.
func Exact(a, b []string) []string { return paths(a, b, false) }

func paths(a, b []string, withDirs bool) []string {
	hit := map[string]bool{}
	for _, x := range a {
		x = Clean(x)
		for _, y := range b {
			y = Clean(y)
			if x == y {
				// An identical directory is a directory overlap: Dirs reports it.
				if withDirs || !strings.HasSuffix(x, "/") {
					hit[x] = true
				}
			} else if _, covered, ok := dirCover(x, y); ok {
				if withDirs {
					hit[covered] = true
				}
			} else if pathglob.MatchLiteral(x, y) {
				hit[y] = true
			} else if pathglob.MatchLiteral(y, x) {
				hit[x] = true
			}
		}
	}
	var out []string
	for p := range hit {
		out = append(out, p)
	}
	sort.Strings(out)
	return out
}

// Dirs lists the directory entries (trailing slash) that made a and b
// overlap, including an identical directory entry. A clash that comes from
// one of these is a vague pointer, not two issues editing the same file.
func Dirs(a, b []string) []string {
	hit := map[string]bool{}
	for _, x := range a {
		x = Clean(x)
		for _, y := range b {
			y = Clean(y)
			if x == y {
				if strings.HasSuffix(x, "/") {
					hit[x] = true
				}
			} else if dir, _, ok := dirCover(x, y); ok {
				hit[dir] = true
			}
		}
	}
	var out []string
	for d := range hit {
		out = append(out, d)
	}
	sort.Strings(out)
	return out
}
