// Package bulletfmt owns the knowledge bullet line shared by the local store
// (internal/knowledge) and the external one (internal/extknowledge):
//
//   - **Title** — body <!-- stamp -->
//     indented continuation lines
//
// It parses the title, renders the line, scans for a duplicate title and finds
// where a bullet ends. What goes inside the stamp (a commit sha, a source, the
// tools seen) and where the bullets live stay with each store.
package bulletfmt

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/l4ci/rota/internal/mdfence"
	"github.com/l4ci/rota/internal/stamp"
)

// ErrInvalid is the class of every refusal of text a bullet cannot carry.
var ErrInvalid = errors.New("invalid bullet text")

// titleRe reads the title of any titled bullet, dated or not.
var titleRe = regexp.MustCompile(`^- \*\*([^*]+)\*\*`)

// CheckTitle refuses a title no reader could find again: a blank one, a line
// break, a stamp closer or a "*", which titleRe cannot parse. Both stores' Add
// call it and then trim the title, as every reader does.
func CheckTitle(title string) error {
	if strings.TrimSpace(title) == "" {
		return fmt.Errorf("%w: title must not be blank", ErrInvalid)
	}
	if strings.ContainsAny(title, "\r\n") {
		return fmt.Errorf("%w: title must be a single line", ErrInvalid)
	}
	if strings.Contains(title, "-->") {
		return fmt.Errorf("%w: title must not contain %q", ErrInvalid, "-->")
	}
	if strings.Contains(title, "*") {
		return fmt.Errorf("%w: title must not contain %q", ErrInvalid, "*")
	}
	return nil
}

// CheckLine refuses text that would break the one-line bullet format: a line
// break splits the bullet, "-->" closes its stamp early. what names the field
// in the error. Both stores' write paths call it on body, amend and
// replacement text.
func CheckLine(what, s string) error {
	if strings.ContainsAny(s, "\r\n") {
		return fmt.Errorf("%w: %s must be a single line", ErrInvalid, what)
	}
	if strings.Contains(s, "-->") {
		return fmt.Errorf("%w: %s must not contain %q", ErrInvalid, what, "-->")
	}
	return nil
}

// CheckMarker refuses an edited bullet whose first line no longer starts with
// the "- " marker: a replacement that ate it would turn the bullet into prose.
func CheckMarker(first string) error {
	if !strings.HasPrefix(first, "- ") {
		return fmt.Errorf("%w: the replacement would remove the bullet marker", ErrInvalid)
	}
	return nil
}

// CheckDate refuses a stamp date that is not a real YYYY-MM-DD; "" is allowed
// and means "today" to the caller.
func CheckDate(date string) error {
	if date == "" {
		return nil
	}
	if _, err := stamp.ParseDate(date); err != nil {
		return fmt.Errorf("%w: date must be a real YYYY-MM-DD, got %q", ErrInvalid, date)
	}
	return nil
}

// Title returns the bold title of a bullet line (surrounding whitespace, the
// title's own included, is ignored). ok is false when the line is not a titled bullet.
func Title(line string) (title string, ok bool) {
	m := titleRe.FindStringSubmatch(strings.TrimSpace(line))
	if m == nil {
		return "", false
	}
	return strings.TrimSpace(m[1]), true
}

// Bullet is a titled bullet found in a text: the byte offset of its first line
// and its title as Title reads it.
type Bullet struct {
	Start int
	Title string
}

// Bullets lists, in order, every titled bullet of text that starts a line
// (indented lines continue a bullet, they do not open one). It is the one
// title grammar: a line titleRe cannot parse is not listed, so every verb that
// selects by title sees the same set.
func Bullets(text string) []Bullet {
	var out []Bullet
	lines := strings.Split(text, "\n")
	off, line := 0, 0
	for _, sp := range Spans(lines) {
		for line < sp.Start {
			off += len(lines[line]) + 1
			line++
		}
		if title, ok := Title(lines[sp.Start]); ok {
			out = append(out, Bullet{Start: off, Title: title})
		}
	}
	return out
}

// Render is the line a store writes for a new entry; stamp is the text between
// "<!-- " and " -->".
func Render(title, body, stamp string) string {
	return fmt.Sprintf("- **%s** — %s <!-- %s -->", title, body, stamp)
}

// FindTitle returns the stored title of a bullet of text (as Bullets lists
// them) titled title, ignoring case; an exact match wins over a case variant.
func FindTitle(text, title string) (stored string, ok bool) {
	for _, b := range Bullets(text) {
		if b.Title == title {
			return b.Title, true
		}
		if !ok && strings.ToLower(b.Title) == strings.ToLower(title) {
			stored, ok = b.Title, true
		}
	}
	return stored, ok
}

// HasSpanTitle reports whether a span of Spans is titled title, ignoring case.
func HasSpanTitle(spans []Span, title string) bool {
	lower := strings.ToLower(title)
	for _, sp := range spans {
		if sp.Title != "" && strings.ToLower(sp.Title) == lower {
			return true
		}
	}
	return false
}

// ErrNotFound and ErrMultiMatch are the classes ResolveTitle refuses with. Both
// knowledge stores alias them as their own sentinels, so one errors.Is covers
// either store.
var (
	ErrNotFound   = errors.New("not found")
	ErrMultiMatch = errors.New("matches several bullets")
	ErrExists     = errors.New("already exists")
)

// ResolveTitle is the one title lookup both knowledge stores apply: it returns
// the index of the one entry of titles equal to want, ignoring case and
// surrounding whitespace. An empty entry (a bullet with no bold title) never
// matches. No match is ErrNotFound; several (titles that differ only in case)
// are ErrMultiMatch and the message names every hit. Callers add where the
// bullets sit by wrapping the error with %w.
func ResolveTitle(titles []string, want string) (int, error) {
	typed := strings.TrimSpace(want)
	key := strings.ToLower(typed)
	var hits []int
	for i, t := range titles {
		if t != "" && strings.ToLower(t) == key {
			hits = append(hits, i)
		}
	}
	switch len(hits) {
	case 0:
		return -1, fmt.Errorf("%w: no bullet titled '%s'", ErrNotFound, typed)
	case 1:
		return hits[0], nil
	}
	named := make([]string, len(hits))
	for i, h := range hits {
		named[i] = "'" + titles[h] + "'"
	}
	return -1, fmt.Errorf("%w: %d bullets titled '%s': %s", ErrMultiMatch, len(hits), typed, strings.Join(named, ", "))
}

// CheckFree is the one rule that keeps a title unique in a topic for the
// writes that retitle or move a bullet: it refuses with ErrExists when a bullet
// of lines other than lines[self] is titled title, ignoring case. A self of -1
// skips none. An empty title is always free.
func CheckFree(lines []string, self int, title string) error {
	if title == "" {
		return nil
	}
	for _, sp := range Spans(lines) {
		if sp.Start == self {
			continue
		}
		if sp.Title != "" && strings.ToLower(sp.Title) == strings.ToLower(title) {
			return fmt.Errorf("%w: a bullet titled '%s' is already there", ErrExists, sp.Title)
		}
	}
	return nil
}

// continues reports whether a line continues the bullet above it: it is
// indented. A blank line or unindented prose does not.
func continues(line string) bool {
	return line != "" && (line[0] == ' ' || line[0] == '\t')
}

// End is the index just past the bullet starting at lines[i]: its own line,
// indented continuations and any fenced block opened by a continuation.
func End(lines []string, i int) int {
	end := i + 1
	var fence mdfence.Scanner
	for end < len(lines) {
		if !fence.Inside() && !continues(lines[end]) {
			break
		}
		fence.Literal(strings.TrimLeft(lines[end], " \t"))
		end++
	}
	return end
}

// Span is one bullet of a topic file in line indexes: lines[Start:End] is its
// "- " line plus its continuations, including any fences they open. Title is
// the bold title, empty when the line has none.
type Span struct {
	Start, End int
	Title      string
}

// Spans lists, in order, every bullet of lines: each "- " line with its
// continuation. It is the one walker over bullet extent, so a reader that
// parses, counts, splits or inserts agrees with every other on where a bullet
// starts and ends. Lines inside backtick or tilde fences are literal text.
func Spans(lines []string) []Span {
	var out []Span
	var fence mdfence.Scanner
	for i := 0; i < len(lines); {
		if fence.Literal(lines[i]) || !strings.HasPrefix(lines[i], "- ") {
			i++
			continue
		}
		end := End(lines, i)
		title, _ := Title(lines[i])
		out = append(out, Span{Start: i, End: end, Title: title})
		i = end
	}
	return out
}

// EndOffset is End in byte offsets: the offset just past the bullet starting at
// text[a], its newline included when it has one. It reads through End, so the
// line and offset forms cannot drift apart.
func EndOffset(text string, a int) int {
	lines := strings.Split(text[a:], "\n")
	return a + lineStart(lines, End(lines, 0))
}

// stampTail is the final "<!-- … -->" comment of a line.
var stampTail = regexp.MustCompile(`\s*<!--[^>]*-->\s*$`)

// SplitStamp splits a bullet line into its text and its final "<!-- … -->"
// stamp (leading whitespace included); stamp is "" when the line has none.
// Only the last comment on the line is the stamp.
func SplitStamp(line string) (text, stamp string) {
	stamp = stampTail.FindString(line)
	return strings.TrimSuffix(line, stamp), stamp
}

// StampLines is the indexes of the two lines of a nonempty bullet span that can
// end in its stamp: the first and the last non-blank one, equal when the span
// has one such line. Which of the two holds the stamp stays with each store.
func StampLines(span []string) [2]int {
	last := len(span) - 1
	for last > 0 && strings.TrimSpace(span[last]) == "" {
		last--
	}
	return [2]int{0, last}
}

// DatePattern is a stamp date, YYYY-MM-DD, as a regexp fragment for a store
// that matches its own stamp shape; dateRe tests one token.
const DatePattern = `\d{4}-\d{2}-\d{2}`

var dateRe = regexp.MustCompile(`^` + DatePattern + `$`)

// IsDate reports whether a stamp token is a YYYY-MM-DD date.
func IsDate(tok string) bool { return dateRe.MatchString(tok) }

// StampFields is the space-separated tokens inside a stamp's "<!-- … -->"; ""
// gives none. Every reader and rewriter of stamp tokens starts here.
func StampFields(stamp string) []string {
	inner := strings.TrimSpace(strings.TrimSuffix(strings.TrimPrefix(strings.TrimSpace(stamp), "<!--"), "-->"))
	return strings.Fields(inner)
}

// hasDate reports whether a stamp holds a date token.
func hasDate(stamp string) bool { return slices.ContainsFunc(StampFields(stamp), IsDate) }

// Parts is a bullet line split into its title, body and stamp.
type Parts struct {
	Title  string // the trimmed **title**; "" when the line has none
	Body   string // text between the title and the stamp, trimmed, without the dash
	Stamp  string // the final "<!-- … -->", leading whitespace included; "" when none
	Titled bool   // the line starts "- **title**"
	Dashed bool   // the title is followed by " — " exactly
}

// Parse is the one splitter of a bullet line: both stores read title, body and
// stamp through it, so a padded title or a loose dash parses alike. A line that
// is not a "- " bullet has no title and its trimmed text as the body. What the
// stamp may hold stays with each store.
func Parse(line string) Parts {
	text, stamp := SplitStamp(line)
	p := Parts{Stamp: stamp}
	if m := titleRe.FindStringSubmatch(text); m != nil {
		p.Titled, p.Title = true, strings.TrimSpace(m[1])
		text = text[len(m[0]):]
		// SplitStamp took the space before the stamp, so an empty body leaves a bare " —".
		p.Dashed = strings.HasPrefix(text, " — ") || (stamp != "" && text == " —")
		text = strings.TrimPrefix(strings.TrimSpace(text), "—")
	} else {
		text = strings.TrimPrefix(text, "- ")
	}
	p.Body = strings.TrimSpace(text)
	return p
}

// SelectFragment is the one fragment-selection rule both knowledge stores
// apply to Replace and Amend: it returns the indexes of the bullets whose text
// contains fragment, case-sensitively.
//
//   - A bullet starts at a column-0 "- " line. An indented "- " line is a
//     continuation of the bullet above it (see continues), never a bullet.
//   - A bullet's text is its line plus its continuation lines, so wrapped
//     bullets match as a whole. The final comment of the first line and a stamp
//     that ends the last line are never searched (see fragmentText).
//
// More than one index means the fragment is ambiguous, and the caller refuses.
func SelectFragment(lines []string, fragment string) []int {
	var hits []int
	for _, sp := range Spans(lines) {
		text, _, _ := fragmentText(lines[sp.Start:sp.End])
		if strings.Contains(text, fragment) {
			hits = append(hits, sp.Start)
		}
	}
	return hits
}

// ReplaceIn swaps every old for new in the newline-joined text SelectFragment
// matched, leaving the stamps it left out untouched. It returns a new slice.
func ReplaceIn(block []string, old, new string) []string {
	if len(block) == 0 {
		return []string{}
	}
	text, first, tail := fragmentText(block)
	out := strings.Split(strings.ReplaceAll(text, old, new), "\n")
	out[0] += first
	return strings.Split(strings.Join(out, "\n")+tail, "\n")
}

// fragmentText is the searchable and editable text of a nonempty bullet span.
// first is the comment cut from the end of its first line; tail is the one cut
// from its last non-blank line, with the blank lines below it. Below a
// first-line comment only a dated last one is the stamp, and only when the first
// has no date: any other is body, so a collapsed wrap keeps the stamp last.
func fragmentText(block []string) (text, first, tail string) {
	lines := append([]string(nil), block...)
	lines[0], first = SplitStamp(lines[0])
	if last := StampLines(block)[1]; last > 0 {
		body, stamp := SplitStamp(lines[last])
		if stamp != "" && (first == "" || hasDate(stamp) && !hasDate(first)) {
			tail = strings.Join(append([]string{stamp}, lines[last+1:]...), "\n")
			lines = append(lines[:last], body)
		}
	}
	return strings.Join(lines, "\n"), first, tail
}

// lineStart is the offset of lines[i] in strings.Join(lines, "\n"); an i past
// the last line gives the length of that text.
func lineStart(lines []string, i int) int {
	off := 0
	for k := 0; k < i && k < len(lines); k++ {
		off += len(lines[k]) + 1
	}
	if n := len(strings.Join(lines, "\n")); off > n {
		return n
	}
	return off
}

// DeleteSpan removes text[a:b], a bullet (a at its first byte, b just past its
// last newline). It is the one blank-line collapse on delete: when a blank
// line sits on both sides, the two would join into a double blank, so one of
// them goes too.
func DeleteSpan(text string, a, b int) string {
	if strings.HasSuffix(text[:a], "\n\n") && strings.HasPrefix(text[b:], "\n") {
		b++
	}
	return text[:a] + text[b:]
}

// DeleteBullet removes the bullet at lines[i] with its continuation lines,
// collapsing blanks as DeleteSpan does, and returns the remaining lines.
func DeleteBullet(lines []string, i int) []string {
	text := strings.Join(lines, "\n")
	return strings.Split(DeleteSpan(text, lineStart(lines, i), lineStart(lines, End(lines, i))), "\n")
}
