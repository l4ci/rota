// Package artifact holds what the document verbs (milestone, plan, design,
// spike, proof, debug counter) share: item-file ownership, the keyed-doc stores (FileDocs for
// .rota/<dir>/<key>.md, NoteDocs for issue notes), the Notes seam to the
// issue backend, ListDocs, SplitCSV and Repos. Errors are
// exitcode.Errors; internal/cli maps them to the exit table.
package artifact

import (
	"github.com/l4ci/rota/internal/repos"
	"path/filepath"
	"sort"
	"strings"

	"github.com/l4ci/rota/internal/frontmatter"
	"github.com/l4ci/rota/internal/fsio"
)

// Doc is one markdown file with parseable frontmatter.
type Doc struct {
	Stem string // file name without .md
	FM   map[string]any
}

// ListDocs globs dir/*.md in name order and returns the files that carry
// frontmatter, like the retired fm-list helper. A missing dir is an empty list.
func ListDocs(dir string) ([]Doc, error) {
	files := fsio.GlobDir(dir, "*.md")
	sort.Strings(files)
	docs := []Doc{}
	for _, f := range files {
		text, err := fsio.ReadText(f)
		if err != nil {
			return nil, err
		}
		if fm, _, _ := frontmatter.Parse(text); fm != nil {
			docs = append(docs, Doc{Stem: strings.TrimSuffix(filepath.Base(f), ".md"), FM: fm})
		}
	}
	return docs, nil
}

// Repos is the sub-repo registry, name to absolute path, from
// .rota/repos.json (internal/repos).
func Repos(root string) map[string]string { return repos.Paths(root) }

// TrustedNotes is the optional read behind every proof and acceptance count: the
// note text from the parts whose author is the current user or has push access,
// with the authors of the parts it left out. A Notes without it is read whole.
type TrustedNotes interface {
	NoteGetTrusted(ref, kind string) (text string, ok bool, ignored []string, err error)
}

// Notes is the durable-note store of an issue-mode backlog: a note is kept
// as comments on an item's issue (kind proof, design, plan, or plan:S<NN> on
// a milestone's tracking issue). backlog.Issues implements it; the issue-mode
// halves of design, plan and proof take this narrow view of it.
type Notes interface {
	NoteGet(ref, kind string) (text string, ok bool, err error)
	NotePut(ref, kind, text string) (changed bool, err error)
	NoteRm(ref, kind string) (removed bool, err error)
}
