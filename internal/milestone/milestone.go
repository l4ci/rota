// Package milestone ports the retired vision helpers for file mode: milestone
// detail files under .rota/milestones/<MNN>.md, the overview in
// .rota/MILESTONES.md and the managed vision block in the instructions file.
package milestone

import (
	"errors"
	"fmt"
	"github.com/l4ci/rota/internal/exitcode"
	"github.com/l4ci/rota/internal/rotatree"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/l4ci/rota/internal/artifact"
	"github.com/l4ci/rota/internal/counter"
	"github.com/l4ci/rota/internal/frontmatter"
	"github.com/l4ci/rota/internal/fsio"
	"github.com/l4ci/rota/internal/section"
	"github.com/l4ci/rota/internal/stamp"
)

// Statuses are the legal milestone states, in ROTA_MILESTONE_STATUSES order.
var Statuses = []string{"planned", "active", "shipped", "archived"}

// fmID is private on purpose: TextID is its one reader, for the file and the
// issue store. It mirrors the retired Python
// milestone_put: the first `id:` line inside the front matter block, taken as
// typed. The block is located by frontmatter.Fence, the one fence rule; the
// shared parser keeps the last of a repeated key and trims values, so it could
// accept a text the old helper refused and is not used for the id.
var (
	idRe        = regexp.MustCompile(`\A` + Pattern + `\z`)
	milestoneID = regexp.MustCompile(TokenPattern)
	leadingID   = regexp.MustCompile(`\A` + TokenPattern)
	fmID        = regexp.MustCompile(`(?m)^id:[ \t]*(\S+)`)
)

// fmBlock locates the front matter of text through frontmatter.Fence. It returns
// the lines between the fences without the last line break, and the offset where
// that break starts (where a new line is appended). ok is false when there is no
// closed block or it holds no lines.
func fmBlock(text string) (block string, end int, ok bool) {
	bs, be, _, found := frontmatter.Fence(text)
	if !found || be == bs {
		return "", 0, false
	}
	end = be - 1
	if end > bs && text[end-1] == '\r' {
		end--
	}
	return text[bs:end], end, true
}

// The milestone ID grammar lives here; every other package consumes it.
// Digits are Unicode decimal digits (\p{Nd}), like the item-ID grammar.
const (
	// Pattern is a well-formed ID (M01): M plus at least two digits. Unanchored.
	Pattern = `M\p{Nd}{2,}`
	// TokenPattern is the looser form that scanning free text accepts (M1, M01).
	TokenPattern = `M\p{Nd}+`
)

// ValidID reports whether id is exactly one well-formed ID (M\p{Nd}{2,}).
func ValidID(id string) bool { return idRe.MatchString(id) }

// IDs lists every ID token in text, in order, duplicates kept.
func IDs(text string) []string { return milestoneID.FindAllString(text, -1) }

// LeadingID is the ID token text starts with, or "".
func LeadingID(text string) string { return leadingID.FindString(text) }

// DependsOf reads a parsed frontmatter `depends` value: an inline list is
// taken as written, a bare string is scanned for ID tokens.
func DependsOf(fm map[string]any) []string {
	switch v := fm["depends"].(type) {
	case []string:
		return v
	case string:
		return IDs(v)
	}
	return nil
}

// CheckID refuses malformed milestone IDs with exit 2.
func CheckID(id string) error {
	if !ValidID(id) {
		return exitcode.Errf(exitcode.ExitUsage, "milestone ID must match M\\d{2,} (e.g. M01, M03), got %q", id)
	}
	return nil
}

// ValidStatus reports whether s is one of the four statuses.
func ValidStatus(s string) bool {
	for _, v := range Statuses {
		if v == s {
			return true
		}
	}
	return false
}

func detailPath(root, id string) string { return rotatree.Doc(root, rotatree.MilestonesDir, id) }
func overviewPath(root string) string   { return rotatree.Milestones(root) }

func milestoneDocs(root string) artifact.FileDocs {
	return artifact.FileDocs{Root: root, Dir: rotatree.MilestonesDir, Kind: "milestone"}
}

func notFound(id string) *exitcode.Error {
	return exitcode.Errf(exitcode.ExitResolution, "milestone %s not found (.rota/milestones/%s.md)", id, id)
}

// Day is the created date a milestone is stamped with: now's day, the wall
// clock's when now is nil.
func Day(now func() time.Time) string {
	if now == nil {
		now = time.Now
	}
	return stamp.Date(now())
}

// StubOn is the starter text of a milestone detail file (milestone_stub); the
// issue-mode tracking issue body shares it. today is the created date.
func StubOn(id, title, summary string, depends []string, today string) (string, error) {
	head, err := frontmatter.Render([]frontmatter.Field{{Key: "id", Value: id}, {Key: "title", Value: title}, {Key: "status", Value: "planned"}, {Key: "depends", Value: nonNil(depends)}, {Key: "created", Value: today}})
	if err != nil {
		return "", exitcode.Errf(exitcode.ExitUsage, "%v", err)
	}
	return head + "\n" +
		"# " + Title(id, title) + "\n\n## Goal\n\n" + summary + "\n\n## Capabilities\n\n- _(one contract per bullet: a verb, endpoint, schema or config key, tagged (new), (modified) or (removed))_\n\n" +
		"## Acceptance\n\n- [ ] _(define what shipped looks like)_\n\n" +
		"## Rationale\n\n_(why this milestone, why now)_\n\n## Open risks\n\n_(unknowns, technical risks, dependencies that could shift)_\n\n" +
		"## Research findings\n\n_(prior art, references, lessons from /rota-vision web search)_\n\n## Notes\n\n_(free-form brainstorm)_\n", nil
}

func nonNil(l []string) []string {
	if l == nil {
		return []string{}
	}
	return l
}

func addFile(root, title, summary string, deps []string, kind, today string) (string, error) {
	if err := CheckKind(kind); err != nil {
		return "", err
	}
	// Render once before the counter moves, so a refused title burns no ID.
	if _, err := StubOn("M00", title, summary, deps, today); err != nil {
		return "", err
	}
	id, err := counter.Next(root, "milestones")
	if err != nil {
		return "", err
	}
	stub, err := StubOn(id, title, summary, deps, today)
	if err != nil {
		return "", err
	}
	if _, err := milestoneDocs(root).Create(id, func() (string, string) {
		return id, WithKind(stub, kind)
	}); err != nil {
		return "", err
	}
	overview := "—"
	if len(deps) > 0 {
		overview = strings.Join(deps, ", ")
	}
	entry := fmt.Sprintf("\n### %s\n\n**Status:** planned · **Depends:** %s\n\n%s\n\n[Full plan: `.rota/milestones/%s.md`]\n", Title(id, title), overview, summary, id)
	ms := overviewPath(root)
	err = fsio.Locked(ms, fsio.LockTimeout, func() error {
		content, rerr := fsio.ReadText(ms)
		if rerr != nil && !errors.Is(rerr, fs.ErrNotExist) {
			return exitcode.Errf(exitcode.ExitInternal, "cannot read %s: %v", ms, rerr)
		}
		content = section.Append(content, "Milestones", entry)
		if !strings.HasSuffix(content, "\n") {
			content += "\n"
		}
		return fsio.WriteFileAtomic(ms, []byte(content))
	})
	return id, err
}

// Entry is one milestone as List reports it.
type Entry struct {
	ID, Title, Status string
	Depends           []string
	Ready             bool
}

// List reads .rota/milestones/*.md in name order. ready is true when every
// dependency is shipped.
func List(root string) ([]Entry, error) {
	docs, err := artifact.ListDocs(rotatree.File(root, rotatree.MilestonesDir))
	if err != nil {
		return nil, err
	}
	out := []Entry{}
	for _, d := range docs {
		e := Entry{ID: frontmatter.Str(d.FM, "id"), Title: frontmatter.Str(d.FM, "title"),
			Status: frontmatter.Str(d.FM, "status"), Depends: []string{}}
		if e.ID == "" {
			e.ID = d.Stem
		}
		if e.Status == "" {
			e.Status = "planned"
		}
		e.Depends = append(e.Depends, DependsOf(d.FM)...)
		out = append(out, e)
	}
	MarkReady(out)
	return out, nil
}

// Active lists the IDs of active milestones in List order.
func Active(root string) ([]string, error) {
	list, err := List(root)
	if err != nil {
		return nil, err
	}
	return ActiveIDs(list), nil
}

// Show is the stored milestone text with normalised newlines.
func Show(root, id string) (string, error) {
	if err := CheckID(id); err != nil {
		return "", err
	}
	text, err := milestoneDocs(root).Read(id)
	if err != nil {
		return "", err
	}
	return NormalizeText(text), nil
}

// Put replaces a milestone's text. The text must carry frontmatter with
// `id: <id>`, else the write is refused (exit 4). changed is false when the
// normalised text is identical. The existing status stays authoritative.
func Put(root, id, text string) (changed bool, err error) {
	return updateFile(root, id, func(string) (string, error) { return text, nil }, false)
}

// Update rewrites a milestone's text under the file's lock: fn gets the stored
// text (newlines normalised) and returns the new one, which is refused like
// Put's. changed is false when fn returns the text it was given.
func Update(root, id string, fn func(old string) (string, error)) (changed bool, err error) {
	return updateFile(root, id, fn, true)
}

func updateFile(root, id string, fn func(string) (string, error), identityNoop bool) (changed bool, err error) {
	if err = CheckID(id); err != nil {
		return
	}
	if err = checkExists(root, id); err != nil {
		return
	}
	return milestoneDocs(root).Update(id, func(old string) (string, error) {
		canonical := NormalizeText(old)
		text, err := fn(canonical)
		if err != nil || (identityNoop && text == canonical) {
			return old, err
		}
		fm, _, _ := frontmatter.Parse(old)
		status := frontmatter.Str(fm, "status")
		if status == "" {
			status = "planned"
		}
		text, err = PrepareText(id, text, status)
		if err == nil && text == canonical {
			return old, nil
		}
		return text, err
	})
}

func checkExists(root, id string) error {
	if _, err := os.Stat(detailPath(root, id)); err != nil {
		return notFound(id).WithHint("rota milestone add --title <text> --summary <text>")
	}
	return nil
}

// TextID is the id in text's frontmatter, "" when it has none.
func TextID(text string) string {
	if block, _, ok := fmBlock(text); ok {
		if im := fmID.FindStringSubmatch(block); im != nil {
			return im[1]
		}
	}
	return ""
}

// checkTextID refuses (exit 4) text whose frontmatter does not carry `id: <id>`.
func checkTextID(id, text string) error {
	if TextID(text) != id {
		return exitcode.Errf(exitcode.ExitRefused, "milestone text needs frontmatter with 'id: %s'", id)
	}
	return nil
}

// h2Re matches a level-2 heading line.
var h2Re = regexp.MustCompile(`(?m)^## `)

// SetOverview replaces the overview text of MILESTONES.md: everything between
// the optional "# " title line and the first "## " heading. The rest of the file is
// untouched. A body that carries a heading of its own is refused (exit 4). A missing MILESTONES.md is
// exit 3. changed is false when the text is already in place.
func SetOverview(root, text string) (changed bool, err error) {
	p := overviewPath(root)
	if _, serr := os.Stat(p); serr != nil {
		return false, exitcode.Errf(exitcode.ExitResolution, "%s not found", p).WithHint("rota milestone add --title <text> --summary <text>")
	}
	text = strings.Trim(text, "\n")
	if strings.TrimSpace(text) == "" {
		return false, exitcode.Errf(exitcode.ExitUsage, "overview text is empty")
	}
	if h2Re.MatchString(text) || strings.HasPrefix(text, "# ") || strings.Contains(text, "\n# ") {
		return false, exitcode.Errf(exitcode.ExitRefused, "overview text must not contain headings")
	}
	err = fsio.Locked(p, fsio.LockTimeout, func() error {
		old, rerr := fsio.ReadText(p)
		if rerr != nil {
			return exitcode.Errf(exitcode.ExitInternal, "cannot read %s: %v", p, rerr)
		}
		head, rest := "", old
		if nl := strings.Index(old, "\n"); strings.HasPrefix(old, "# ") && nl >= 0 {
			head, rest = old[:nl+1]+"\n", old[nl+1:]
		}
		if m := h2Re.FindStringIndex(rest); m != nil {
			rest = rest[m[0]:]
		} else {
			rest = ""
		}
		next := head + text + "\n"
		if rest != "" {
			next += "\n" + rest
		}
		if next == old {
			return nil
		}
		changed = true
		return fsio.WriteFileAtomic(p, []byte(next))
	})
	return
}

// setStatus changes a milestone's frontmatter status. closedItems supplies the
// closed child bullets of a shipped summary; nil records none.
func setStatus(root, id, status string, closedItems func(string) ([]string, error)) (changed bool, err error) {
	if err = CheckID(id); err != nil {
		return
	}
	if !ValidStatus(status) {
		return false, exitcode.Errf(exitcode.ExitUsage, "--to must be one of: %s", strings.Join(Statuses, ", "))
	}
	return milestoneDocs(root).Update(id, func(content string) (string, error) {
		updated, found := frontmatter.UpdateField(content, "status", status)
		if !found {
			return "", exitcode.Errf(exitcode.ExitInternal, "status field not found in .rota/milestones/%s.md", id)
		}
		if updated == content || status != "shipped" {
			return updated, nil
		}
		var closed []string
		if closedItems != nil {
			var err error
			if closed, err = closedItems(id); err != nil {
				return "", err
			}
		}
		summary := strings.TrimPrefix(ShippedSummary(content, closed), "## Shipped\n")
		return section.Replace(updated, "Shipped", summary), nil
	})
}

var (
	activeHeadRe = regexp.MustCompile(`(?m)^## Milestones[ \t\r\f\v]*$`)
)

// noActiveIntro is the vision block's opening line when no milestone is active.
func noActiveIntro(issue bool) string {
	if issue {
		return "Project milestones are tracker milestones, each with a tracking issue (`rota milestone show MNN`). `.rota/MILESTONES.md` is the index."
	}
	return "Project milestones live in `.rota/MILESTONES.md`."
}

var historyStatusRe = regexp.MustCompile(`(?m)^\*\*Status:\*\* (?:shipped|archived)\b`)

// fileHistory reports whether MILESTONES.md keeps shipped or archived entries
// from file mode, which the tracker list does not carry.
func fileHistory(ms string) bool {
	text, err := fsio.ReadText(ms)
	return err == nil && historyStatusRe.MatchString(text)
}

// updateStatusLine is the retired Python update_milestone_status_line: the first
// "### <id> — <title>\n\n**Status:** <status>" gets the new status.
func updateStatusLine(content, id, status string) string {
	re := regexp.MustCompile(`(### ` + regexp.QuoteMeta(id+titleSep) + `[^\n]+\n\n\*\*Status:\*\* )(?:planned|active|shipped|archived)`)
	loc := re.FindStringSubmatchIndex(content)
	if loc == nil {
		return content
	}
	return content[:loc[3]] + status + content[loc[1]:]
}

// Index regenerates the "## Active milestones" section and each **Status:**
// line in MILESTONES.md, then the vision block in the instructions file,
// from the milestone frontmatter. changed is true when either file changed.
func Index(root string) (changed bool, err error) {
	items, err := List(root)
	if err != nil {
		return false, err
	}
	return IndexFrom(root, items, false)
}

// seed is the MILESTONES.md an issue-mode index starts from when there is none
// (the retired bootstrap helper's text).
const seed = "# Milestones\n\n_(no vision yet \u2014 run `/rota-vision` to brainstorm milestones)_\n\n" +
	"## Active milestones\n\n_(none active \u2014 set with `/rota-vision`)_\n\n## Milestones\n"

// IndexFrom is Index over milestones the caller already listed. In issue mode
// (issue true) the list comes from the tracking issues, a missing
// MILESTONES.md is seeded, the per-milestone **Status:** lines are left
// alone, and the vision block points at the tracking issues.
func IndexFrom(root string, items []Entry, issue bool) (changed bool, err error) {
	MarkReady(items)
	var active []Entry
	for _, i := range items {
		if i.Status == "active" {
			active = append(active, i)
		}
	}

	ms := overviewPath(root)
	if issue {
		if _, serr := os.Stat(ms); serr != nil {
			if err := os.MkdirAll(filepath.Dir(ms), 0o777); err != nil {
				return false, err
			}
			if err := fsio.WriteFileAtomic(ms, []byte(seed)); err != nil {
				return false, err
			}
			changed = true
		}
	}
	if _, serr := os.Stat(ms); serr == nil {
		err = fsio.Locked(ms, fsio.LockTimeout, func() error {
			original, rerr := fsio.ReadText(ms)
			if rerr != nil {
				return exitcode.Errf(exitcode.ExitInternal, "cannot read %s: %v", ms, rerr)
			}
			text := original
			if !issue {
				for _, i := range items {
					text = updateStatusLine(text, i.ID, i.Status)
				}
			}
			body := "_(none active — set with `/rota-vision`)_"
			if len(active) > 0 {
				lines := make([]string, len(active))
				for k, i := range active {
					lines[k] = fmt.Sprintf("- %s — %s", i.ID, i.Title)
				}
				body = strings.Join(lines, "\n")
			}
			if _, _, ok := section.Find(text, "Active milestones"); ok {
				text = section.Replace(text, "Active milestones", "\n"+body+"\n\n")
			} else {
				block := "## Active milestones\n\n" + body + "\n"
				if m := activeHeadRe.FindStringIndex(text); m != nil {
					text = strings.TrimRight(text[:m[0]], "\n") + "\n\n" + block + "\n" + text[m[0]:]
				} else {
					text = strings.TrimRight(text, "\n") + "\n\n" + block
				}
			}
			if !strings.HasSuffix(text, "\n") {
				text += "\n"
			}
			if text == original {
				return nil
			}
			changed = true
			return fsio.WriteFileAtomic(ms, []byte(text))
		})
		if err != nil {
			return false, err
		}
	}

	var intro, body string
	switch {
	case len(active) > 0:
		lines := make([]string, len(active))
		for k, i := range active {
			deps := "—"
			if len(i.Depends) > 0 {
				deps = strings.Join(i.Depends, ", ")
			}
			flag := ""
			if !i.Ready {
				flag = " ⚠ blocked"
			}
			lines[k] = fmt.Sprintf("- **%s** — %s (depends: %s)%s", i.ID, i.Title, deps, flag)
		}
		body = strings.Join(lines, "\n")
		where := "`.rota/milestones/MNN.md`"
		if issue {
			where = "the tracking issues (`rota milestone show MNN`)"
		}
		intro = "Active milestones live in `.rota/MILESTONES.md` (detail in " + where + "). Tag captured items with their milestone via the `Milestone:` field where applicable."
	case len(items) > 0 || (issue && fileHistory(ms)):
		planned := 0
		for _, i := range items {
			if i.Status == "planned" {
				planned++
			}
		}
		if planned > 0 {
			body = fmt.Sprintf("_(no active milestones — %d planned; set one active with `/rota-vision`)_", planned)
		} else {
			body = "_(no active milestones — all shipped or archived; run `/rota-vision` to plan more)_"
		}
		intro = noActiveIntro(issue)
	default:
		body = "_(no milestones yet — run `/rota-vision` to brainstorm)_"
		intro = noActiveIntro(issue)
	}
	status, err := section.UpsertManaged(root, "vision", "## Project Vision\n\n"+intro+"\n\n"+body)
	if err != nil {
		return changed, err
	}
	if status != section.Unchanged {
		changed = true
	}
	return changed, nil
}

// MarkReady sets Ready on every entry: true when each dependency is an entry
// with status shipped. It is the one readiness rule; each backend only decides
// the statuses.
func MarkReady(entries []Entry) {
	shipped := make(map[string]bool, len(entries))
	for _, e := range entries {
		if e.Status == "shipped" {
			shipped[e.ID] = true
		}
	}
	for i := range entries {
		entries[i].Ready = true
		for _, d := range entries[i].Depends {
			if !shipped[d] {
				entries[i].Ready = false
				break
			}
		}
	}
}
