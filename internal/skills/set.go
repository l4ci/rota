// Package skills installs the skill set embedded in the rota binary for Claude
// Code and Codex (docs/contributing/contract/, F6a). Each skill becomes a
// self-contained directory: its markdown files plus the references it cites,
// so a `references/x.md` link resolves against the skill's own directory.
// A manifest per root records what rota wrote, and rota touches nothing outside it.
package skills

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"regexp"
	"sort"
	"strings"
	"sync"

	rota "github.com/l4ci/rota"
)

// Set is a skill set in its installed layout.
type Set struct {
	files  map[string][]byte // "<skill>/<path>" to content
	srcs   map[string]string // "<skill>/<path>" to its path under the source tree
	paths  []string          // sorted keys of files
	skills []string          // sorted skill names
	digest string
}

var (
	embeddedOnce sync.Once
	embedded     *Set
	embeddedErr  error
)

// Embedded is the set compiled into the binary.
func Embedded() (*Set, error) {
	embeddedOnce.Do(func() { embedded, embeddedErr = loadEmbedded() })
	return embedded, embeddedErr
}

func loadEmbedded() (*Set, error) {
	sub, err := fs.Sub(rota.FS, "skills")
	if err != nil {
		return nil, err
	}
	return Load(sub)
}

// refMention finds `references/<name>.md` in any spelling (`../references/x.md`
// and `references/x.md` alike); bareMention finds a sibling named without a
// directory, as one reference does for another.
var (
	refMention  = regexp.MustCompile(`references/([A-Za-z0-9][A-Za-z0-9._-]*\.md)`)
	bareMention = regexp.MustCompile(siblingPattern)
	flatSibling = regexp.MustCompile(`^` + siblingPattern + `$`)
)

// siblingPattern is a markdown file name with no directory: the one definition
// of a flat sibling, shared by bareMention and FlatSibling.
const siblingPattern = `[A-Za-z0-9][A-Za-z0-9._-]*\.md`

// FlatSibling reports whether a link target names a markdown file next to the
// linking one (a.md), not a path (references/a.md, ../a.md).
func FlatSibling(target string) bool { return flatSibling.MatchString(target) }

// Load builds a Set from a tree with rota-*/*.md skills and references/*.md.
func Load(fsys fs.FS) (*Set, error) {
	refs := map[string][]byte{}
	entries, err := fs.ReadDir(fsys, "references")
	if err != nil {
		return nil, fmt.Errorf("skills: %w", err)
	}
	for _, e := range entries {
		if e.IsDir() || path.Ext(e.Name()) != ".md" {
			continue
		}
		b, err := fs.ReadFile(fsys, path.Join("references", e.Name()))
		if err != nil {
			return nil, fmt.Errorf("skills: %w", err)
		}
		refs[e.Name()] = b
	}
	top, err := fs.ReadDir(fsys, ".")
	if err != nil {
		return nil, fmt.Errorf("skills: %w", err)
	}
	s := &Set{files: map[string][]byte{}, srcs: map[string]string{}}
	for _, d := range top {
		if !d.IsDir() || !strings.HasPrefix(d.Name(), "rota-") {
			continue
		}
		files := map[string][]byte{}
		list, err := fs.ReadDir(fsys, d.Name())
		if err != nil {
			return nil, fmt.Errorf("skills: %w", err)
		}
		for _, f := range list {
			if f.IsDir() || !SupportedFile(f.Name()) {
				continue
			}
			b, err := fs.ReadFile(fsys, path.Join(d.Name(), f.Name()))
			if err != nil {
				return nil, fmt.Errorf("skills: %w", err)
			}
			files[f.Name()] = b
		}
		if _, ok := files["SKILL.md"]; !ok {
			continue
		}
		// agents/*.yaml is Codex's per-skill policy (allow_implicit_invocation).
		// Only a missing directory means "no policy"; any other failure would
		// yield an incomplete inventory.
		ay, err := fs.ReadDir(fsys, path.Join(d.Name(), "agents"))
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return nil, fmt.Errorf("skills: %w", err)
		}
		for _, f := range ay {
			if f.IsDir() || !SupportedFile("agents/"+f.Name()) {
				continue
			}
			b, err := fs.ReadFile(fsys, path.Join(d.Name(), "agents", f.Name()))
			if err != nil {
				return nil, fmt.Errorf("skills: %w", err)
			}
			files["agents/"+f.Name()] = b
		}
		src := map[string]string{}
		for p := range files {
			src[p] = d.Name() + "/" + p
		}
		for name := range closure(files, refs) {
			files["references/"+name] = refs[name]
			src["references/"+name] = "references/" + name
		}
		for p, b := range files {
			s.files[d.Name()+"/"+p] = b
			s.srcs[d.Name()+"/"+p] = src[p]
		}
		s.skills = append(s.skills, d.Name())
	}
	if len(s.skills) == 0 {
		return nil, fmt.Errorf("skills: no rota-* skill found")
	}
	for p := range s.files {
		s.paths = append(s.paths, p)
	}
	sort.Strings(s.paths)
	sort.Strings(s.skills)
	s.digest = digestOf(s.paths, s.File)
	return s, nil
}

// digestOf is the sha256 of the sorted "path NUL sha256(content) NL" lines.
// file supplies each path's content; unavailable files contribute no line.
func digestOf(paths []string, file func(string) ([]byte, bool)) string {
	h := sha256.New()
	for _, p := range paths {
		if b, ok := file(p); ok {
			fmt.Fprintf(h, "%s\x00%s\n", p, hashBytes(b))
		}
	}
	return hex.EncodeToString(h.Sum(nil))
}

// closure is the names of the references a skill's own files cite, plus the
// ones those references cite in turn. It is deliberately a superset of Links:
// a reference named in prose (not in a link, or inside a code span) still
// installs, so dropping a link never strips a file a skill reads.
func closure(skillFiles, refs map[string][]byte) map[string]bool {
	need := map[string]bool{}
	var queue []string
	add := func(name string) {
		if _, ok := refs[name]; ok && !need[name] {
			need[name] = true
			queue = append(queue, name)
		}
	}
	for _, b := range skillFiles {
		for _, m := range refMention.FindAllSubmatch(b, -1) {
			add(string(m[1]))
		}
	}
	for len(queue) > 0 {
		name := queue[0]
		queue = queue[1:]
		if name == "README.md" {
			continue // the index links every reference; installing it must not
		}
		b := refs[name]
		for _, m := range refMention.FindAllSubmatch(b, -1) {
			add(string(m[1]))
		}
		for _, m := range bareMention.FindAll(b, -1) {
			// README.md in prose means the project's README; only a
			// `references/README.md` citation installs the index.
			if string(m) != "README.md" {
				add(string(m))
			}
		}
	}
	return need
}

// Digest identifies the set without a version: the sha256 of the sorted
// "path NUL sha256(content) NL" lines over the files one install writes.
func (s *Set) Digest() string { return s.digest }

// Paths are the installed paths ("<skill>/<file>"), sorted.
func (s *Set) Paths() []string { return append([]string(nil), s.paths...) }

// Source is where an installed path lives in the source tree Load read: a
// skill's own file under its folder, a reference in the shared references/
// folder. It is empty for a path the set does not hold, and for a set built
// by Stubbed, whose files have no source file.
func (s *Set) Source(p string) string { return s.srcs[p] }

// Skills are the skill names, sorted.
func (s *Set) Skills() []string { return append([]string(nil), s.skills...) }

// File is the content of an installed path.
func (s *Set) File(p string) ([]byte, bool) {
	b, ok := s.files[p]
	return b, ok
}

func hashBytes(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}
