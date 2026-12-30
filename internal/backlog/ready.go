package backlog

import (
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/l4ci/rota/internal/artifact"
	"github.com/l4ci/rota/internal/fsio"
	"github.com/l4ci/rota/internal/itembody"
	"github.com/l4ci/rota/internal/pystr"
	"github.com/l4ci/rota/internal/section"
	"github.com/l4ci/rota/internal/stamp"
)

var (
	acceptHeadingRe = itembody.AcceptanceHeadRe
	checkboxRe      = regexp.MustCompile(`(?m)^[ \t]*[-*][ \t]+\[[ xX]\]`)
)

// HasCriteria reports whether text has a heading that mentions acceptance, or a
// markdown checkbox line.
func HasCriteria(text string) bool {
	return acceptHeadingRe.MatchString(text) || checkboxRe.MatchString(text)
}

// readyReasons is _ready_reasons: ready when there are criteria or a note.
// The wording says "issue body" in file mode too, where the criteria live in
// the detail file: the old helper printed exactly this in both backends, and
// item ready's data.reasons carries it verbatim (the shim parses those lines),
// so changing it is a contract change, not a port detail.
func readyReasons(criteria, note bool) []string {
	if criteria || note {
		return []string{}
	}
	return []string{"no acceptance criteria in the issue body", "no design or plan note"}
}

// TemplateReasons lists missing required headings, using the same diagnostics
// for item ready and round readiness. Callers apply decision-item exemptions.
// Backend.Ready remains the criteria/note check so assign briefs can supply
// criteria and template headings independently.
func TemplateReasons(it Item, body string) []string {
	reasons := []string{}
	if typ, ok := TypeByLetter(it.Type); ok {
		for _, missing := range itembody.CheckTemplate(typ.Kind, it.Tag, body) {
			if missing.Level == itembody.Required {
				reasons = append(reasons, "missing required section: ## "+missing.Name)
			}
		}
	}
	return reasons
}

// noteText is the one definition of a present note: text with something in it.
// A whitespace-only note reads as absent.
func noteText(text string) bool { return strings.TrimSpace(text) != "" }

// trackerHasNote is whether a tracker holds a design or plan note for ref. A
// note that cannot be read is an error, never a silent "no note": Ready and
// HasNote both go through here, so they share one answer and one error policy.
func trackerHasNote(t ItemTracker, ref string) (bool, error) {
	for _, kind := range []string{"design", "plan"} {
		text, _, err := t.NoteGet(ref, kind)
		if err != nil {
			return false, err
		}
		if noteText(text) {
			return true, nil
		}
	}
	return false, nil
}

// HasNote reports whether the item has a design or plan note, in either
// backend: a tracker note through ItemTracker, else the file backend's
// .rota/designs and .rota/plans files. A backend that can show neither has
// none. A tracker note that cannot be read returns its error.
func HasNote(be Backend, ref string) (bool, error) {
	if t, ok := ItemTrackerFor(be); ok {
		return trackerHasNote(t, ref)
	}
	if nf, ok := be.(noteFiler); ok {
		return nf.hasNote(ref), nil
	}
	return false, nil
}

// noteFiler is a backend that keeps design and plan notes in files.
type noteFiler interface{ hasNote(ref string) bool }

var _ noteFiler = (*File)(nil)

func (f *File) hasNote(ref string) bool {
	for _, rel := range artifact.ItemFiles(f.Root, ref) {
		text, err := os.ReadFile(filepath.Join(f.Root, filepath.FromSlash(rel)))
		if err == nil && noteText(string(text)) {
			return true
		}
	}
	return false
}

// Ready lists what the item lacks to be startable (FileBackend.ready_reasons):
// acceptance criteria in the detail file, or a design (.rota/designs/<ID>.md) or
// plan (.rota/plans/<milestone>-<ID>.md) note with nonblank text. An empty
// list means ready.
func (f *File) Ready(ref string) ([]string, error) {
	if _, _, ok := FindOrigin(f.Corpus(), ref); !ok {
		return nil, errf(ErrNotFound, "[%s] not found in BACKLOG.md or ARCHIVE.md", ref)
	}
	text, _, err := f.Detail(ref)
	if err != nil {
		return nil, err
	}
	return readyReasons(HasCriteria(text), f.hasNote(ref)), nil
}

func validCommentKind(kind string) bool {
	return slices.Contains(CommentKinds, kind)
}

func commentKindErr() error {
	return errf(ErrInvalid, "comment kind must be one of %s", strings.Join(CommentKinds, "/"))
}

// parseLogRow is `- (\S+) · (\w+) · (.*)` over one line of the Log section.
func parseLogRow(line string) (who, kind, text string, ok bool) {
	rest, found := strings.CutPrefix(line, "- ")
	if !found {
		return
	}
	i := 0
	for i < len(rest) {
		r, n := utf8.DecodeRuneInString(rest[i:])
		if pystr.IsSpace(r) {
			break
		}
		i += n
	}
	if i == 0 {
		return
	}
	who = rest[:i]
	rest, found = strings.CutPrefix(rest[i:], " · ")
	if !found {
		return "", "", "", false
	}
	j := 0
	for j < len(rest) {
		r, n := utf8.DecodeRuneInString(rest[j:])
		if !pystr.IsWord(r) {
			break
		}
		j += n
	}
	if j == 0 {
		return "", "", "", false
	}
	kind = rest[:j]
	text, found = strings.CutPrefix(rest[j:], " · ")
	if !found {
		return "", "", "", false
	}
	return who, kind, text, true
}

// Comments lists the rows of the detail file's ## Log section, oldest first,
// with the date as Who (FileBackend.comments_list); empty when there is no
// log. kind "" lists all kinds.
func (f *File) Comments(ref, kind string) ([]Comment, error) {
	if kind != "" && !validCommentKind(kind) {
		return nil, commentKindErr()
	}
	if _, _, ok := FindOrigin(f.Corpus(), ref); !ok {
		return nil, errf(ErrNotFound, "[%s] not found in BACKLOG.md or ARCHIVE.md", ref)
	}
	content, _, err := f.Detail(ref)
	if err != nil {
		return nil, err
	}
	out := []Comment{}
	s, e, ok := section.Find(content, "Log")
	if content == "" || !ok {
		return out, nil
	}
	var rows []Comment
	for _, line := range strings.Split(content[s:e], "\n") {
		if who, k, text, ok := parseLogRow(line); ok {
			rows = append(rows, Comment{Who: who, Kind: k, Text: text})
		} else if len(rows) > 0 && strings.HasPrefix(line, "  ") {
			rows[len(rows)-1].Text += "\n" + line[2:]
		} else if len(rows) > 0 && pystr.Strip(line) == "" {
			rows[len(rows)-1].Text += "\n"
		}
	}
	for _, r := range rows {
		r.Text = strings.TrimRight(r.Text, "\n")
		if kind == "" || kind == r.Kind {
			out = append(out, r)
		}
	}
	return out, nil
}

// TrustedComments is Comments: the log is the project's own file.
func (f *File) TrustedComments(ref, kind string) ([]Comment, error) { return f.Comments(ref, kind) }

// today is the injected day clock, time.Now when none is set.
func (f *File) today() time.Time {
	if f.Today != nil {
		return f.Today()
	}
	return time.Now()
}

// AddComment appends `- <date> · <kind> · <first line>` (continuation lines
// indented two spaces) under ## Log in the item's detail file, creating the
// file when missing (FileBackend.comment_add). The returned id is always "".
func (f *File) AddComment(ref, kind, text string) (string, error) {
	if !validCommentKind(kind) {
		return "", commentKindErr()
	}
	err := f.editDetailFile(ref, func(content string) string {
		lines := strings.Split(strings.Trim(strings.ReplaceAll(text, "\r\n", "\n"), "\n"), "\n")
		row := "- " + stamp.Date(f.today()) + " · " + kind + " · " + pystr.Strip(lines[0]) + "\n"
		for _, l := range lines[1:] {
			if pystr.Strip(l) != "" {
				row += "  " + l + "\n"
			} else {
				row += "\n"
			}
		}
		var out string
		if _, _, has := section.Find(content, "Log"); has {
			out = section.Append(strings.TrimRight(content, "\n")+"\n", "Log", row)
		} else {
			out = strings.TrimRight(content, "\n") + "\n\n## Log\n\n" + row
		}
		return out
	})
	return "", err
}

// editDetailFile bootstraps and edits an item's detail file under its lock.
func (f *File) editDetailFile(ref string, mutate func(string) string) error {
	path := DetailPath(f.Root, ref)
	if path == "" {
		return errf(ErrNotFound, "[%s] has no detail directory (expected B/F/T prefix)", ref)
	}
	_, title, ok := FindOrigin(f.Corpus(), ref)
	if !ok {
		return errf(ErrNotFound, "[%s] not found in BACKLOG.md or ARCHIVE.md", ref)
	}
	if title == "" {
		title = ref
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o777); err != nil {
		return err
	}
	return fsio.Locked(path, fsio.LockTimeout, func() error {
		content, err := fsio.ReadText(path)
		if errors.Is(err, os.ErrNotExist) {
			content = "# " + ref + ": " + title + "\n\n> Related TODO entry: `[" + ref + "]` in `.rota/BACKLOG.md`\n"
		} else if err != nil {
			return err
		}
		out := mutate(content)
		if out == content {
			return nil
		}
		return fsio.WriteFileAtomic(path, []byte(out))
	})
}
