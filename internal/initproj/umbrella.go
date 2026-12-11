package initproj

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/l4ci/rota/internal/pathglob"
	"github.com/l4ci/rota/internal/repos"
	"github.com/l4ci/rota/internal/rotatree"
)

// ErrNoCandidates: the directory has no immediate child with a .git entry
// (hv-umbrella-init exit 1).
var ErrNoCandidates = errors.New("no immediate git children found")

// candidates lists the immediate children of root that hold a .git entry (a
// directory, or the file a git worktree has), sorted. Like the old `for child
// in */` glob, hidden children are skipped and a symlink to a directory counts.
func candidates(root string) ([]string, error) {
	entries, err := os.ReadDir(root)
	if err != nil {
		return nil, err
	}
	var found []string
	for _, e := range entries {
		name := e.Name()
		if strings.HasPrefix(name, ".") {
			continue
		}
		if fi, err := os.Stat(filepath.Join(root, name)); err != nil || !fi.IsDir() {
			continue
		}
		if _, err := os.Stat(filepath.Join(root, name, ".git")); err == nil {
			found = append(found, name)
		}
	}
	sort.Strings(found)
	return found, nil
}

// Listing is `rota init umbrella --list`: what the register prompt needs.
type Listing struct {
	Candidates []string
	IsGitRepo  bool // root itself has a .git entry
}

// List is read-only. No candidates is not an error here: the caller decides
// what an empty list means.
func List(root string) (Listing, error) {
	c, err := candidates(root)
	if err != nil {
		return Listing{}, err
	}
	return Listing{Candidates: c, IsGitRepo: exists(filepath.Join(root, ".git"))}, nil
}

// UmbrellaOptions selects what to register: every candidate (All) or the named
// ones. Names is empty for "none registered".
type UmbrellaOptions struct {
	All   bool
	Names []string
}

// UmbrellaResult is the data of `rota init umbrella`.
type UmbrellaResult struct {
	Created    []string // paths under root that did not exist before, relative, sorted
	Registered []string
	IsGitRepo  bool
	Changed    bool
	Warnings   []string
}

// Umbrella is hv-bootstrap followed by hv-umbrella-init. seed runs the base
// seeding (what plain `rota init` does) and reports whether it changed anything,
// migrations of existing files included; it is called after the candidate check,
// so ErrNoCandidates leaves nothing behind. Re-running never overwrites: the
// registry is rebuilt from the selection plus prior registrations still on
// disk, and the .gitignore block only appends missing lines.
func Umbrella(root string, opts UmbrellaOptions, seed func() (bool, error)) (UmbrellaResult, error) {
	found, err := candidates(root)
	if err != nil {
		return UmbrellaResult{}, err
	}
	if len(found) == 0 {
		return UmbrellaResult{}, ErrNoCandidates
	}
	before := snapshot(root)
	reposPath := rotatree.Repos(root)
	oldRegistry, _ := os.ReadFile(reposPath)

	seeded := false
	if seed != nil {
		var err error
		if seeded, err = seed(); err != nil {
			return UmbrellaResult{}, err
		}
	}

	var res UmbrellaResult
	foundSet := map[string]bool{}
	for _, n := range found {
		foundSet[n] = true
	}
	var requested []string
	if opts.All {
		requested = found
	} else {
		for _, raw := range opts.Names {
			n := strings.TrimSpace(raw)
			switch {
			case n == "":
			case foundSet[n]:
				requested = append(requested, n)
			default:
				res.Warnings = append(res.Warnings, fmt.Sprintf("ignoring unknown name '%s' (not an immediate git child)", n))
			}
		}
	}

	// Keep prior registrations that are still git children, as the old helper did.
	inRun := map[string]bool{}
	for _, n := range requested {
		inRun[n] = true
	}
	prior := priorNames(root)
	var kept []string
	for _, n := range prior {
		if foundSet[n] && !inRun[n] {
			kept = append(kept, n)
		}
	}
	sort.Strings(kept)
	if len(kept) > 0 {
		res.Warnings = append(res.Warnings, "keeping prior registrations not in this run: "+strings.Join(kept, ", "))
	}

	names := sortedUnion(requested, kept)
	if err := os.MkdirAll(rotatree.Dir(root), 0o755); err != nil {
		return UmbrellaResult{}, err
	}
	if err := repos.SetTopLevel(root, names); err != nil {
		return UmbrellaResult{}, err
	}
	for _, n := range names {
		if err := os.MkdirAll(rotatree.File(root, rotatree.KnowledgeDir, n), 0o755); err != nil {
			return UmbrellaResult{}, err
		}
	}

	res.IsGitRepo = exists(filepath.Join(root, ".git"))
	ignored := false
	if res.IsGitRepo {
		if ignored, err = ignoreBlock(root, names); err != nil {
			return UmbrellaResult{}, err
		}
	}

	res.Registered = names
	if res.Registered == nil {
		res.Registered = []string{}
	}
	after := snapshot(root)
	for p := range after {
		if !before[p] {
			res.Created = append(res.Created, p)
		}
	}
	sort.Strings(res.Created)
	if res.Created == nil {
		res.Created = []string{}
	}
	newRegistry, _ := os.ReadFile(reposPath)
	res.Changed = seeded || len(res.Created) > 0 || !bytes.Equal(oldRegistry, newRegistry) || ignored
	return res, nil
}

// priorNames are the entry names of an existing repos.json; a missing or
// corrupt file has none.
func priorNames(root string) []string {
	var out []string
	for _, r := range repos.Load(root) {
		out = append(out, r.Name)
	}
	return out
}

func sortedUnion(a, b []string) []string {
	set := map[string]bool{}
	for _, n := range a {
		set[n] = true
	}
	for _, n := range b {
		set[n] = true
	}
	var out []string
	for n := range set {
		out = append(out, n)
	}
	sort.Strings(out)
	return out
}

// ignoreBlock merges the umbrella lines into .gitignore for every wanted line
// that is missing, through the same merge as project init. It reports whether
// it wrote.
func ignoreBlock(root string, names []string) (bool, error) {
	wanted := []string{".claude/", rotatree.RelPrefix}
	for _, n := range names {
		wanted = append(wanted, "/"+n+"/")
	}
	return mergeIgnoreFile(filepath.Join(root, ".gitignore"), func(text string, exists bool) string {
		return mergeIgnore(text, exists, umbrellaHeader, wanted)
	})
}

// snapshot is `find .rota .gitignore`: every path under .rota and the .gitignore,
// relative to root.
func snapshot(root string) map[string]bool {
	out := map[string]bool{}
	for _, top := range []string{rotatree.DirName, ".gitignore"} {
		base := filepath.Join(root, top)
		_ = filepath.WalkDir(base, func(p string, _ fs.DirEntry, err error) error {
			if err != nil {
				return nil
			}
			if rel, err := filepath.Rel(root, p); err == nil {
				out[filepath.ToSlash(rel)] = true
			}
			return nil
		})
	}
	return out
}

func exists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

// Seed is what registering one sub-repo leaves behind outside repos.json, as
// Umbrella does for each name: its knowledge directory, and a .gitignore line
// for its directory (rel, below root) when root is itself a git repo. It
// reports whether it wrote the .gitignore.
func Seed(root, name, rel string) (bool, error) {
	if err := os.MkdirAll(rotatree.File(root, rotatree.KnowledgeDir, name), 0o755); err != nil {
		return false, err
	}
	if !exists(filepath.Join(root, ".git")) {
		return false, nil
	}
	return ignoreBlock(root, []string{strings.TrimSuffix(pathglob.Clean(filepath.ToSlash(rel)), "/")})
}
