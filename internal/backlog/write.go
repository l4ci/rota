package backlog

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/l4ci/rota/internal/blockedby"
	"github.com/l4ci/rota/internal/fsio"
	gitx "github.com/l4ci/rota/internal/git"
	"github.com/l4ci/rota/internal/jsonx"
	ms "github.com/l4ci/rota/internal/milestone"
	"github.com/l4ci/rota/internal/pystr"
	"github.com/l4ci/rota/internal/rotatree"
	"github.com/l4ci/rota/internal/section"
)

// The write side of the file backend: FileBackend.append, create,
// set_field, complete and uncomplete in the retired Python backend.

// Field is one Name=Value pair for CreateInput, in the order it is written.
type Field struct{ Name, Value string }

// CreateInput is one capture (Backend.Create).
type CreateInput struct {
	Kind  string // bugs | features | tasks
	Title string
	Tag   string // bugs P0..P3, features Major|Minor|Cosmetic, tasks none
	Desc  string
	// Fields are written after the description, in this order; a name given
	// twice keeps its first position and its last value.
	Fields  []Field
	Body    []byte // detail file content; used only when HasBody
	HasBody bool
	// Since is a file-backend Since: anchor the issue backend keeps in its
	// fields block (IssueBackend.create(since=), migration only). The file
	// backend stamps its own and ignores this.
	Since string
}

// CreateResult is what Create made.
type CreateResult struct {
	ID     string // "B07"
	Type   string // "B"
	Detail string // ".rota/<kind>/<ID>.md" when a body was written, else ""
}

// CompleteInput is one close (Backend.Complete).
type CompleteInput struct {
	Commit      string // short hash recorded on the Done line
	Date        string // YYYY-MM-DD
	Reason      string // done | handed-off | blocked | dropped
	Note        string // one line; ignored for done
	NoProof     bool   // skip the proof gate
	UnmetReason string // explicit reason for closing with unmet AC ids
}

// Comment is one comment of an item.
type Comment struct {
	ID   string `json:"-"` // the tracker's comment ID; "" on the file backend
	Who  string // author (issues) or date (file)
	Kind string
	Text string
}

// CommentKinds are the kinds a comment can have (COMMENT_KINDS).
var CommentKinds = []string{"question", "answer", "decision", "feedback", "scope", "finding", "learning", "harvested", "relay"}

// CreateFields are the fields a capture may set: everything but the ones it
// derives itself (Detail from the body, Since from HEAD).
var CreateFields = []string{"Related", "Milestone", "Repos", "Subsystem", "Captured"}

var (
	// A refactor commit does not count toward refactor pressure.
	refactorSubject = regexp.MustCompile(`\Arefactor(\(.+?\))?!?:`)
)

// ProofText is the text an item's file-mode proof rows live in: its proof
// sidecar, else the detail file, where rows recorded before the sidecar
// existed still sit. ok is false when neither exists.
func ProofText(root, id string) (content string, ok bool, err error) {
	for _, path := range []string{ProofPath(root, id), DetailPath(root, id)} {
		if path == "" {
			continue
		}
		content, err = fsio.ReadText(path)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		return content, err == nil, err
	}
	return "", false, nil
}

// proofRows is the number of proof rows recorded for an item: the rows of the
// "## Proof" section of its proof text (see ProofText), counted by the injected CountProof.
func (f *File) proofRows(id string) (int, error) {
	if f.CountProof == nil {
		return 0, errors.New("backlog: no proof counter injected")
	}
	content, _, err := ProofText(f.Root, id)
	if err != nil || content == "" {
		return 0, nil
	}
	return f.CountProof(content), nil
}

// detailDir is detail_dir_for_id: the detail directory of an ID's prefix
// (upper-cased), "" for a prefix without one.
func detailDir(id string) string {
	if id == "" {
		return ""
	}
	t, ok := TypeByLetter(strings.ToUpper(id[:1]))
	if !ok {
		return ""
	}
	return t.Kind
}

// sectionForDir is the open-section heading of a detail directory, "Unknown"
// for a directory the registry does not list.
func sectionForDir(dir string) string {
	if t, ok := TypeByKind(dir); ok {
		return t.Section
	}
	return "Unknown"
}

func (f *File) backlogPath() string { return f.rota("BACKLOG.md") }

func (f *File) requireBacklog() error {
	if _, err := os.Stat(f.backlogPath()); err != nil {
		return errf(ErrNotFound, ".rota/BACKLOG.md not found")
	}
	return nil
}

// git is the project root's git repository.
func (f *File) git() gitx.Repo { return gitx.Repo{Dir: f.Root} }

// Append adds line at the end of a section ("## Bugs" or "Bugs") of
// BACKLOG.md. A bullet without a Since field gets `Since: <short HEAD>` when
// the project is a git repo with a commit. A missing BACKLOG.md or section
// wraps ErrNotFound.
func (f *File) Append(sec, line string) error {
	name := strings.TrimPrefix(sec, "## ")
	if strings.HasPrefix(line, "- ") && !strings.Contains(line, "Since:") {
		if head, ok, err := f.git().ShortHead(context.Background()); err == nil && ok && head != "" {
			line = line + " Since: " + head
		}
	}
	if err := f.requireBacklog(); err != nil {
		return err
	}
	path := f.backlogPath()
	err := fsio.Locked(path, fsio.LockTimeout, func() error {
		content, err := fsio.ReadText(path)
		if err != nil {
			return err
		}
		_, end, ok := section.Find(content, name)
		if !ok {
			return errf(ErrNotFound, "section '%s' not found", sec)
		}
		tail := ""
		if content[end:] != "" {
			tail = "\n" + content[end:]
		}
		content = strings.TrimRight(content[:end], "\n") + "\n" + line + "\n" + tail
		return fsio.WriteFileAtomic(path, []byte(content))
	})
	if err != nil {
		return err
	}
	f.syncMilestonesIf(bulletTagged(line))
	return nil
}

// checkCreate is _check_create: the cleaned title and fields, or ErrInvalid.
// ValidTag reports whether tag is allowed for kind, including an omitted tag.
func ValidTag(kind, tag string) bool {
	t, ok := TypeByKind(kind)
	if !ok {
		return false
	}
	if tag == "" {
		return true
	}
	for _, allowed := range strings.Fields(t.Tags) {
		if tag == allowed {
			return true
		}
	}
	return false
}

// CheckTag refuses a tag kind does not take; a batch calls it before it files
// any record.
func CheckTag(kind, tag string) error {
	typ, ok := TypeByKind(kind)
	if !ok || tag == "" || ValidTag(kind, tag) {
		return nil
	}
	if typ.Tags == "" {
		return errf(ErrInvalid, "invalid tag '%s' for %s (tasks take no tag)", tag, kind)
	}
	return errf(ErrInvalid, "invalid tag '%s' for %s (expected %s)", tag, kind, strings.ReplaceAll(typ.Tags, " ", "/"))
}

func checkCreate(in CreateInput) (title string, fields []Field, err error) {
	_, ok := TypeByKind(in.Kind)
	if !ok {
		return "", nil, errf(ErrInvalid, "unknown kind '%s' (expected bugs|features|tasks)", in.Kind)
	}
	title = oneLine(in.Title)
	if title == "" {
		return "", nil, errf(ErrInvalid, "--title is required")
	}
	if err := CheckTag(in.Kind, in.Tag); err != nil {
		return "", nil, err
	}
	idx := map[string]int{}
	for _, fv := range in.Fields {
		known := false
		for _, n := range CreateFields {
			known = known || n == fv.Name
		}
		if !known {
			return "", nil, errf(ErrInvalid, "'%s' is not a settable field (expected %s)", fv.Name, strings.Join(CreateFields, "|"))
		}
		if pystr.Strip(fv.Value) == "" {
			return "", nil, errf(ErrInvalid, "field %s needs a non-empty value", fv.Name)
		}
		v := oneLine(fv.Value)
		if i, seen := idx[fv.Name]; seen {
			fields[i].Value = v
			continue
		}
		idx[fv.Name] = len(fields)
		fields = append(fields, Field{fv.Name, v})
	}
	return title, fields, nil
}

// Create captures one item: it mints the ID, appends the bullet (Since
// stamped by Append) and, with a body, writes .rota/<kind>/<ID>.md with every
// "{ID}" replaced. As in the old helper the counter is bumped before the
// bullet is appended, so a missing section still burns an ID.
func (f *File) Create(in CreateInput) (CreateResult, error) {
	title, fields, err := checkCreate(in)
	if err != nil {
		return CreateResult{}, err
	}
	if err := f.requireBacklog(); err != nil {
		return CreateResult{}, err
	}
	for _, fv := range fields {
		if fv.Name == "Milestone" {
			if err := f.requireMilestone(fv.Value); err != nil {
				return CreateResult{}, err
			}
		}
	}
	id, err := f.NextID(in.Kind)
	if err != nil {
		return CreateResult{}, err
	}
	head := "- **[" + id + "] "
	if in.Tag != "" {
		head += "[" + in.Tag + "] "
	}
	head += title
	if !strings.ContainsRune(".!?", rune(title[len(title)-1])) {
		head += "."
	}
	parts := []string{head + "**"}
	if d := pystr.Strip(in.Desc); d != "" {
		parts = append(parts, d)
	}
	res := CreateResult{ID: id, Type: typeLetter(in.Kind)}
	rel := rotatree.Rel(in.Kind, id+".md")
	if in.HasBody {
		parts = append(parts, "Detail: `"+rel+"`")
	}
	for _, fv := range fields {
		parts = append(parts, fv.Name+": "+fv.Value)
	}
	if err := f.Append(sectionForDir(in.Kind), strings.Join(parts, " ")); err != nil {
		return CreateResult{}, err
	}
	if in.HasBody {
		path := filepath.Join(f.Root, filepath.FromSlash(rel))
		// The bullet exists from here on: a failure keeps the id so a retry adopts it.
		if err := os.MkdirAll(filepath.Dir(path), 0o777); err != nil {
			return res, err
		}
		body := strings.ReplaceAll(string(in.Body), "{ID}", id)
		if err := fsio.WriteFileAtomic(path, []byte(body)); err != nil {
			return res, err
		}
		res.Detail = rel
	}
	return res, nil
}

// requireMilestone is ErrNotFound unless .rota/milestones/ holds every milestone
// in value (a file-mode bullet may list several, comma-separated).
func (f *File) requireMilestone(value string) error {
	list, err := ms.List(f.Root)
	if err != nil {
		return err
	}
	known := map[string]bool{}
	for _, e := range list {
		known[e.ID] = true
	}
	for _, id := range strings.Split(value, ",") {
		if id = pystr.Strip(id); !known[id] {
			return errf(ErrNotFound, "unknown milestone %s; list milestones with: rota milestone list", id)
		}
	}
	return nil
}

// SetField sets, replaces or clears a trailing field on the open bullet of
// ref (FileBackend.set_field). An item that exists but is completed or
// archived is a RefusedError wrapping ErrClosed; an unknown one wraps
// ErrNotFound.
func (f *File) SetField(ref, field, value string) (bool, error) {
	if err := f.requireBacklog(); err != nil {
		return false, err
	}
	path := f.backlogPath()
	changed := false
	err := fsio.Locked(path, fsio.LockTimeout, func() error {
		content, err := fsio.ReadText(path)
		if err != nil {
			return err
		}
		re := activeLine(ref)
		m := re.FindStringIndex(content)
		if m == nil {
			if _, gerr := f.Get(ref); gerr == nil {
				return refused(blockedby.ClosedItem, ErrClosed,
					"[%s] has no open bullet in .rota/BACKLOG.md (completed or archived)", ref)
			}
			return errf(ErrNotFound, "[%s] has no open bullet in .rota/BACKLOG.md (unknown, completed, or archived)", ref)
		}
		raw := content[m[0]:m[1]]
		if field == "milestone" && pystr.Strip(value) != "" {
			if err := f.requireMilestone(pystr.Strip(value)); err != nil {
				return err
			}
		}
		if field == "detail" && pystr.Strip(value) != "" {
			rel := strings.Trim(value, "` \t")
			if rel == "" {
				return errf(ErrInvalid, `detail path is empty; pass "" to clear the pointer`)
			}
			if !f.isFile(rel) {
				return errf(ErrNotFound, "detail file %s does not exist", rel)
			}
		}
		line, err := SetField(raw, field, value)
		if err != nil {
			return errf(ErrInvalid, "%s", err.Error())
		}
		if line == raw {
			return nil
		}
		changed = true
		return fsio.WriteFileAtomic(path, []byte(content[:m[0]]+line+content[m[1]:]))
	})
	if err != nil {
		return changed, err
	}
	f.syncMilestonesIf(changed && field == "milestone")
	return changed, nil
}

// isFile is Path(rel).is_file(), tried against the project root first (the
// detail pointers are root-relative) and then the working directory.
func (f *File) isFile(rel string) bool {
	for _, p := range []string{filepath.Join(f.Root, rel), rel} {
		if fi, err := os.Stat(p); err == nil && fi.Mode().IsRegular() {
			return true
		}
	}
	return false
}

// Complete moves the open bullet of ref to ## Completed with a Done marker
// (FileBackend.complete). An already completed item is a no-op (false). Unless
// the commit subject is a refactor form, counters.json since_refactor counts
// the close for bugs and features.
func (f *File) Complete(ref string, in CompleteInput) (bool, error) {
	if err := f.requireBacklog(); err != nil {
		return false, err
	}
	path := f.backlogPath()
	moved, tagged := false, false
	err := fsio.Locked(path, fsio.LockTimeout, func() error {
		content, err := fsio.ReadText(path)
		if err != nil {
			return err
		}
		active, completed := activeLine(ref), completedMark(ref)
		m := active.FindStringIndex(content)
		if m == nil {
			if completed.MatchString(content) {
				return nil
			}
			return errf(ErrNotFound, "[%s] not found", ref)
		}
		acceptanceRecord, err := completionPreflight(ref, in,
			func() (string, error) { return f.completionAcceptance(ref, in) },
			func() (int, []string, error) {
				n, err := f.proofRows(ref)
				return n, nil, err
			})
		if err != nil {
			return err
		}
		if f.countsClose(ref, in.Commit) {
			if err := fsio.CheckJSONStrictBlank(f.countersPath()); err != nil {
				return err
			}
		}
		detailPath := DetailPath(f.Root, ref)
		line := content[m[0]:m[1]]
		tagged = bulletTagged(line)
		rest := ""
		if m[1]+1 <= len(content) {
			rest = content[m[1]+1:]
		}
		content = content[:m[0]] + rest
		done, err := FormatDone(line, in.Date, in.Commit, in.Reason, in.Note)
		if err != nil {
			return errf(ErrInvalid, "%s", err.Error())
		}
		if _, end, ok := section.Find(content, "Completed"); !ok {
			content = strings.TrimRight(content, "\n") + "\n\n## Completed\n\n" + done + "\n"
		} else {
			content = strings.TrimRight(content[:end], "\n") + "\n" + done + "\n" + content[end:]
		}
		if acceptanceRecord != "" {
			if err := fsio.Locked(detailPath, fsio.LockTimeout, func() error {
				body, err := fsio.ReadText(detailPath)
				if err != nil {
					return err
				}
				if strings.Contains(section.Body(body, "Completed"), acceptanceRecord) {
					return nil
				}
				updated := section.Append(body, "Completed", "\n"+acceptanceRecord+"\n")
				return fsio.WriteFileAtomic(detailPath, []byte(updated))
			}); err != nil {
				return err
			}
		}
		moved = true
		return fsio.WriteFileAtomic(path, []byte(content))
	})
	if err != nil || !moved {
		return false, err
	}
	f.syncMilestonesIf(tagged)
	if f.countsClose(ref, in.Commit) {
		if err := f.bumpSinceRefactor(detailDir(ref), 1); err != nil {
			return true, err
		}
	}
	return true, nil
}

// countsClose is whether closing ref at hash bumps since_refactor.
func (f *File) countsClose(ref, hash string) bool {
	return ref != "" && strings.Contains("BF", ref[:1]) && detailDir(ref) != "" && !f.isRefactor(hash)
}

// isRefactor is whether the commit's subject is a `refactor:` form; a hash git
// cannot resolve is not.
func (f *File) isRefactor(hash string) bool {
	subj, ok, err := f.git().Output(context.Background(), "log", "-1", "--format=%s", hash)
	return err == nil && ok && refactorSubject.MatchString(subj)
}

// bumpSinceRefactor adds delta to counters.json since_refactor[key], never
// below 0, creating the object with its two default keys when absent.
func (f *File) bumpSinceRefactor(key string, delta int) error {
	return fsio.UpdateJSONStrictBlank(f.countersPath(), jsonx.NewObject(), func(v any) (any, error) {
		d, ok := v.(*jsonx.Object)
		if !ok {
			return nil, errors.New("counters.json is not a JSON object")
		}
		var sr *jsonx.Object
		if raw, has := d.Get("since_refactor"); has {
			if sr, ok = raw.(*jsonx.Object); !ok {
				return nil, errors.New("counters.json: since_refactor is not an object")
			}
		} else {
			sr = jsonx.NewObject()
			sr.Set("features", json.Number("0"))
			sr.Set("bugs", json.Number("0"))
			d.Set("since_refactor", sr)
		}
		cur := 0
		if raw, has := sr.Get(key); has {
			num, _ := raw.(json.Number)
			n, err := strconv.Atoi(string(num))
			if err != nil {
				return nil, fmt.Errorf("counters.json: since_refactor.%s is not an integer", key)
			}
			cur = n
		}
		sr.Set(key, json.Number(strconv.Itoa(max(0, cur+delta))))
		return d, nil
	})
}

// Reopen restores the Done line of ref (BACKLOG.md ## Completed first, then
// ARCHIVE.md) to its type section (FileBackend.uncomplete). An item that is
// already active is a no-op (false).
func (f *File) Reopen(ref string) (bool, error) {
	if err := f.requireBacklog(); err != nil {
		return false, err
	}
	restored, tagged := false, false
	doneHash, dirName := "", ""
	err := f.withDocuments(func(docs *documents) error {
		content := docs.backlog
		cs, ce, hasC := section.Find(content, "Completed")
		for _, m := range activeBullets(content, ref) {
			// A prior reopen may have persisted the active destination but
			// failed to remove its archived source. Finish that cleanup.
			if start, end, d, ok := findDoneIn(docs.archive, ref); ok {
				lineEnd := strings.IndexByte(content[m[0]:], '\n')
				if lineEnd < 0 {
					lineEnd = len(content) - m[0]
				}
				if content[m[0]:m[0]+lineEnd] == "- "+d.Inner {
					if strings.HasPrefix(docs.archive[end:], "\n") {
						end++
					}
					if err := f.checkReopenCount(detailDir(ref), d.Hash); err != nil {
						return err
					}
					if err := docs.write(content, docs.archive[:start]+docs.archive[end:], false); err != nil {
						return err
					}
					restored, doneHash, dirName = true, d.Hash, detailDir(ref)
				}
			}
			return nil // already active
		}

		source := ""
		var done Done
		archive := docs.archive
		if hasC {
			if lstart, lend, d, ok := findDoneIn(content[cs:ce], ref); ok {
				done = d
				absStart, absEnd := cs+lstart, cs+lend
				if strings.HasPrefix(content[absEnd:], "\n") {
					absEnd++
				}
				content = content[:absStart] + content[absEnd:]
				source = "backlog"
			}
		}
		if source == "" {
			if raw := docs.archive; raw != "" {
				if lstart, lend, d, ok := findDoneIn(raw, ref); ok {
					done = d
					cut := lend
					if strings.HasPrefix(raw[lend:], "\n") {
						cut++
					}
					archive = raw[:lstart] + raw[cut:]
					source = "archive"
				}
			}
		}
		if source == "" {
			return errf(ErrNotFound, "[%s] not found in BACKLOG.md (## Completed) or .rota/ARCHIVE.md", ref)
		}
		activeLine := "- " + done.Inner
		tagged = bulletTagged(done.Inner)
		dirName = detailDir(ref)
		target := sectionForDir(dirName)
		if target == "Unknown" {
			return errf(ErrInvalid, "[%s] has unsupported prefix (expected B/F/T)", ref)
		}
		if s, e, ok := section.Find(content, target); !ok {
			block := "## " + target + "\n" + activeLine + "\n\n"
			if cs2, _, ok := section.Find(content, "Completed"); !ok {
				content = strings.TrimRight(content, "\n") + "\n\n" + block
			} else {
				h := strings.LastIndex(content[:cs2], "## Completed")
				content = content[:h] + block + content[h:]
			}
		} else {
			body := content[s:e]
			hasBullet := false
			for _, ln := range pystr.Splitlines(body) {
				hasBullet = hasBullet || strings.HasPrefix(ln, "- ")
			}
			nb := "\n" + activeLine + "\n\n"
			if hasBullet {
				nb = strings.TrimRight(body, "\n") + "\n" + activeLine + "\n\n"
			}
			content = content[:s] + nb + content[e:]
		}
		// If Archive was interrupted after its destination write, the same
		// completed source can still be present in both documents.
		if source == "backlog" {
			if start, end, archived, ok := findDoneIn(archive, ref); ok && archived == done {
				if strings.HasPrefix(archive[end:], "\n") {
					end++
				}
				archive = archive[:start] + archive[end:]
			}
		}
		if err := f.checkReopenCount(dirName, done.Hash); err != nil {
			return err
		}
		if err := docs.write(content, archive, false); err != nil {
			return err
		}
		restored, doneHash = true, done.Hash
		return nil
	})
	if err != nil || !restored {
		return false, err
	}
	f.syncMilestonesIf(tagged)
	if f.countsReopen(dirName, doneHash) {
		if err := f.bumpSinceRefactor(dirName, -1); err != nil {
			return true, err
		}
	}
	return true, nil
}

// countsReopen mirrors countsClose: tasks and refactor commits carry no count,
// and a hash git cannot resolve is skipped.
func (f *File) countsReopen(dirName, hash string) bool {
	if t, _ := TypeByKind(dirName); !t.Countable {
		return false
	}
	subj, ok, err := f.git().Output(context.Background(), "log", "-1", "--format=%s", hash)
	return err == nil && ok && !refactorSubject.MatchString(subj)
}

// checkReopenCount refuses, before anything moves, a reopen whose count could
// not be written.
func (f *File) checkReopenCount(dirName, hash string) error {
	if !f.countsReopen(dirName, hash) {
		return nil
	}
	return fsio.CheckJSONStrictBlank(f.countersPath())
}

// findDoneIn finds the Done line of id in text: its offsets (line end
// excludes the newline) and the parse.
func findDoneIn(text, id string) (start, end int, d Done, ok bool) {
	for _, l := range scanDone(text) {
		if l.ID == id {
			end := l.End
			if strings.HasPrefix(text[end:], "\r\n") {
				end++ // the span keeps the CR, so callers cut one "\n" after it
			}
			return l.Start, end, l.Done, true
		}
	}
	return 0, 0, Done{}, false
}

// ErrNoDetail is UpdateDetail on a file item that has no detail file. It is
// also an ErrNotFound.
var ErrNoDetail = fmt.Errorf("no detail file: %w", ErrNotFound)

// DetailWriter rewrites an open item's detail text: the detail file of the
// file backend, the issue body above the fields block of a tracker. fn gets the
// stored text and returns the new one; an fn error aborts without a write.
// Callers reach it with `dw, ok := be.(backlog.DetailWriter)`.
type DetailWriter interface {
	UpdateDetail(ref string, fn func(old string) (string, error)) error
}

// UpdateDetail rewrites the item's detail file, which it reads and writes under
// the file's lock; the item must already have one.
func (f *File) UpdateDetail(ref string, fn func(old string) (string, error)) error {
	_, ok, err := f.Detail(ref) // no lock file for a missing detail file
	if err != nil {
		return err
	}
	if !ok {
		return errf(ErrNoDetail, "[%s] has no detail file to rewrite", ref)
	}
	r, _ := utf8.DecodeRuneInString(ref)
	t, _ := TypeByLetter(strings.ToUpper(string(r)))
	path := f.rota(t.Kind, ref+".md")
	return fsio.Locked(path, fsio.LockTimeout, func() error {
		old, err := fsio.ReadText(path)
		if err != nil {
			return err
		}
		text, err := fn(old)
		if err != nil {
			return err
		}
		return fsio.WriteFileAtomic(path, []byte(text))
	})
}

// activeBullets returns the [start,end) offsets of every "- **[ref]" bullet
// in content outside ## Completed: the one rule for "ref is active".
func activeBullets(content, ref string) [][]int {
	cs, ce, hasC := section.Find(content, "Completed")
	var out [][]int
	for _, m := range activeHead(ref).FindAllStringIndex(content, -1) {
		if !hasC || m[0] < cs || m[0] >= ce {
			out = append(out, m)
		}
	}
	return out
}

// IsActive reports whether BACKLOG.md under root holds id as an active bullet
// outside ## Completed, the no-op case of uncomplete. It reads unlocked so
// the no-op leaves no .lock sidecar, which would dirty a tree that does not
// ignore it.
func IsActive(root, id string) bool {
	content, err := fsio.ReadText(rotatree.Backlog(root))
	if err != nil {
		return false
	}
	return len(activeBullets(content, id)) > 0
}

// CycleIDs lists the item IDs whose done line in BACKLOG.md or ARCHIVE.md
// under root carries one of the cycle's short hashes, first seen first.
func CycleIDs(root string, hashes map[string]bool) []string {
	var ids []string
	seen := map[string]bool{}
	for _, name := range rotatree.DoneSources() {
		text, err := fsio.ReadText(rotatree.File(root, name))
		if err != nil {
			continue
		}
		for _, l := range scanDone(text) {
			if l.ID != "" && hashes[l.Hash] && !seen[l.ID] {
				seen[l.ID] = true
				ids = append(ids, l.ID)
			}
		}
	}
	return ids
}
