// Package itembody owns the headings an item body may carry that rota reads or
// writes, including per-kind templates, Depends on, Files, Touches and Capabilities. The writer (rota item create) and the reader
// (the round readiness check) both go through here, so the grammar is spelled
// once and pinned by a round-trip test.
package itembody

import (
	"regexp"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/l4ci/rota/internal/bulletfmt"
	"github.com/l4ci/rota/internal/mdfence"
)

var (
	// DependsHeadRe matches a "Depends on" heading of any level, any case.
	DependsHeadRe = sectionHeading("Depends on")
	// FilesHeadRe matches a "Files" or "Files touched" heading.
	FilesHeadRe = sectionHeading("Files")

	// TouchesHeadRe matches a "Touches" heading: the symbols, endpoints,
	// schemas, migrations and config keys an item changes.
	TouchesHeadRe = sectionHeading("Touches")

	// CapabilitiesHeadRe matches a "Capabilities" heading: the contracts a
	// milestone changes, one per bullet, optionally tagged.
	CapabilitiesHeadRe = sectionHeading("Capabilities")

	// PointersHeadRe matches a "Pointers" heading: the files an issue points at.
	PointersHeadRe = sectionHeading("Pointers")

	anyHeadRe = regexp.MustCompile(`(?m)^#{1,6}[ \t]`)
)

// headingAliases maps alternate section names to the name used by callers.
var headingAliases = map[string]string{"files touched": "files"}

// sectionHeading is the heading grammar shared by item readers and writers.
// Acceptance keeps its broader readiness grammar; other names are literal,
// with spaces or tabs between words and the aliases declared above.
func sectionHeading(name string) *regexp.Regexp {
	name = strings.ToLower(strings.Join(strings.Fields(name), " "))
	if AcceptanceHeadRe.MatchString("# " + name) {
		return AcceptanceHeadRe
	}
	if canonical, ok := headingAliases[name]; ok {
		name = canonical
	}
	var aliases []string
	for alias, canonical := range headingAliases {
		if canonical == name {
			aliases = append(aliases, alias)
		}
	}
	return headingRe(name, aliases...)
}

func headingRe(name string, aliases ...string) *regexp.Regexp {
	names := append([]string{name}, aliases...)
	for i, n := range names {
		names[i] = strings.ReplaceAll(regexp.QuoteMeta(n), " ", `[ \t]+`)
	}
	return regexp.MustCompile(`(?mi)^#{1,6}[ \t]+(?:` + strings.Join(names, "|") + `)[ \t]*$`)
}

// bodyView keeps literal-line classification and offsets in the original body
// together. Readers keep raw section bytes; interpreters can skip literal lines.
type bodyView struct {
	text   string
	fenced map[int]bool
}

func viewBody(text string) bodyView {
	return bodyView{text: text, fenced: mdfence.LineStarts(text)}
}

func (v bodyView) heading(head *regexp.Regexp, from int) []int {
	if head == AcceptanceHeadRe {
		// Another accepted heading above the canonical one must not hide the
		// criteria the gates enforce.
		if loc := v.heading(canonicalAcceptanceRe, from); loc != nil {
			return loc
		}
	}
	for _, loc := range head.FindAllStringIndex(v.text[from:], -1) {
		loc[0] += from
		loc[1] += from
		if !v.fenced[loc[0]] {
			return loc
		}
	}
	return nil
}

// sectionEnd is the one end-of-section rule: a section whose heading starts at
// headStart and whose text starts at from runs to the next heading of the same
// or a higher level, so deeper subsections belong to it. It returns the index
// in text where the section ends, len(text) when nothing ends it. Section (the
// reader) and SetSection (the writer) both use it, so what one writes the
// other reads back whole.
func (v bodyView) sectionEnd(headStart, from int) int {
	level := headingLevel(v.text[headStart:])
	for _, loc := range anyHeadRe.FindAllStringIndex(v.text[from:], -1) {
		start := from + loc[0]
		if !v.fenced[start] && headingLevel(v.text[start:]) <= level {
			return start
		}
	}
	return len(v.text)
}

// Section is the text under the first heading matching head, up to the next
// heading of the same or a higher level (see sectionEnd). ok is false when
// there is none.
func Section(text string, head *regexp.Regexp) (string, bool) {
	v := viewBody(text)
	loc := v.heading(head, 0)
	if loc == nil {
		return "", false
	}
	return text[loc[1]:v.sectionEnd(loc[0], loc[1])], true
}

// Acceptance locates the acceptance section: heading is the offset of its
// heading line and text[start:end] is the text under it. Section reads the same
// range; callers that number, append or cut need the offsets.
func Acceptance(text string) (heading, start, end int, ok bool) {
	v := viewBody(text)
	loc := v.heading(AcceptanceHeadRe, 0)
	if loc == nil {
		return 0, 0, 0, false
	}
	return loc[0], loc[1], v.sectionEnd(loc[0], loc[1]), true
}

// IsAcceptance reports whether SetSection(text, name, ...) writes the acceptance
// section.
func IsAcceptance(text, name string) bool {
	_, acceptance := viewBody(text).named(name)
	return acceptance
}

// named finds the heading SetSection edits for name, nil when there is none,
// and whether that is the acceptance section. A variant name that is the text
// of another heading means that heading, so it cannot overwrite the criteria.
func (v bodyView) named(name string) (loc []int, acceptance bool) {
	head := sectionHeading(name)
	loc = v.heading(head, 0)
	if head != AcceptanceHeadRe {
		return loc, false
	}
	words := strings.Fields(strings.TrimRight(name, ": \t"))
	if len(words) == 1 {
		return loc, true // plain "acceptance" always means the section itself
	}
	own := regexp.MustCompile(`(?mi)^#{1,6}[ \t]+` + strings.Join(words, `[ \t]+`) + `[ \t]*:?[ \t]*\r?$`)
	if o := v.heading(own, 0); o != nil && o[0] != loc[0] {
		return o, false
	}
	return loc, true
}

// Sections is every section under head, in order. A bundle's issue bodies are
// joined, so the joined text can hold one Files section per issue.
func Sections(text string, head *regexp.Regexp) []string {
	var out []string
	v := viewBody(text)
	for from := 0; ; {
		loc := v.heading(head, from)
		if loc == nil {
			return out
		}
		end := v.sectionEnd(loc[0], loc[1])
		out = append(out, text[loc[1]:end])
		from = end
	}
}

// Entry normalises the text of one bullet: spaces and surrounding backticks
// trimmed, lower-cased. It returns "" for an empty entry.
func Entry(line string) string {
	return strings.ToLower(strings.TrimSpace(strings.Trim(strings.TrimSpace(line), "`")))
}

// Line is one section line outside a code fence. Raw is the line as written;
// Text is trimmed and without its dash/star marker, whose presence Bullet
// reports. Index is the zero-based line in the section, fenced lines counted.
type Line struct {
	Index     int
	Raw, Text string
	Bullet    bool
}

// Lines is the one line walk of a section: a fenced line is an example, never a
// declaration. Bare lines stay, since Change, Try it and Depends on read them.
func Lines(section string) []Line {
	fenced := viewBody(section).fenced
	var out []Line
	pos := 0
	for i, raw := range strings.Split(section, "\n") {
		if !fenced[pos] {
			l := Line{Index: i, Raw: raw, Text: strings.TrimSpace(raw)}
			if item, ok := bulletfmt.CutMarker(l.Text, bulletfmt.DashStar); ok {
				l.Text, l.Bullet = strings.TrimSpace(item), true
			}
			out = append(out, l)
		}
		pos += len(raw) + 1
	}
	return out
}

// Entries lists the bullet entries of a section, normalised by Entry,
// deduplicated and sorted. It returns nil when there are none.
func Entries(section string) []string {
	var entries []string
	for _, l := range Lines(section) {
		if !l.Bullet {
			continue
		}
		e := Entry(l.Text)
		if e == "" {
			continue
		}
		entries = append(entries, e)
	}
	return SortedEntries(entries)
}

// SortedEntries deduplicates and sorts entries already normalised by Entry.
// It returns nil when there are none and does not modify entries.
func SortedEntries(entries []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, e := range entries {
		if !seen[e] {
			seen[e] = true
			out = append(out, e)
		}
	}
	sort.Strings(out)
	return out
}

// HasDependsOn reports whether body already carries a Depends on heading.
func HasDependsOn(body []byte) bool { return viewBody(string(body)).heading(DependsHeadRe, 0) != nil }

// AppendDependsOn adds a "## Depends on" section, one bullet per reference,
// after body.
func AppendDependsOn(body []byte, refs []string) []byte {
	return appendBullets(body, "Depends on", refs)
}

func appendBullets(body []byte, heading string, items []string) []byte {
	var b strings.Builder
	if t := strings.TrimRight(string(body), "\n"); t != "" {
		b.WriteString(t + "\n\n")
	}
	b.WriteString("## " + heading + "\n\n")
	for _, it := range items {
		b.WriteString("- " + it + "\n")
	}
	return []byte(b.String())
}

// SetSection replaces the content of the "## name" section of text, or appends
// the section when text has none. The heading may be of any level and any
// case; a replaced heading keeps its spelling, a new one is written as
// "## Name". The acceptance section is the exception: any name
// AcceptanceHeadRe accepts means it unless another heading has that name, and
// its heading is written as AcceptanceHeading. The section ends where sectionEnd says, the rule Section reads by. Everything
// outside it is untouched. content is trimmed of surrounding newlines.
func SetSection(text, name, content string) string {
	content = strings.Trim(content, "\n")
	v := viewBody(text)
	loc, acceptance := v.named(name)
	if loc != nil && acceptance {
		if i := strings.IndexByte(text[loc[1]:], '\n'); i >= 0 {
			loc[1] += i
		} else {
			loc[1] = len(text)
		}
	}
	if loc == nil {
		r, n := utf8.DecodeRuneInString(name)
		title := string(unicode.ToUpper(r)) + name[n:]
		heading := "## " + title
		if acceptance {
			heading = AcceptanceHeading
		}
		sec := heading + "\n\n" + content + "\n"
		if t := strings.TrimRight(text, "\n"); t != "" {
			return t + "\n\n" + sec
		}
		return sec
	}
	end := v.sectionEnd(loc[0], loc[1])
	heading := text[:loc[1]]
	if acceptance {
		heading = text[:loc[0]] + AcceptanceHeading
	}
	rest := text[end:]
	if acceptance {
		rest = promoteSiblings(rest, headingLevel(text[loc[0]:]))
	}
	sec := heading + "\n\n" + content + "\n"
	if end < len(text) {
		sec += "\n"
	}
	return sec + rest
}

// headingLevel is the number of leading '#' of text.
func headingLevel(text string) int {
	return strings.IndexFunc(text, func(r rune) bool { return r != '#' })
}

// promoteSiblings keeps ownership stable when a level-from Acceptance heading
// is written as the canonical level-2 one. rest is the text after the section;
// its headings up to the first one above level from were siblings (or their
// subsections) of the old heading, so each moves up by from-2 levels and stays
// a sibling of the new one. A heading at level 2 or 1 needs no shift.
func promoteSiblings(rest string, from int) string {
	shift := from - 2
	if shift <= 0 {
		return rest
	}
	lines := strings.SplitAfter(rest, "\n")
	fenced := viewBody(rest).fenced
	pos := 0
	for i, l := range lines {
		literal := fenced[pos]
		pos += len(l)
		if literal || !anyHeadRe.MatchString(l) {
			continue
		}
		lvl := headingLevel(l)
		if lvl < from {
			break
		}
		lines[i] = l[shift:]
	}
	return strings.Join(lines, "")
}

// lineSuffixRe matches a trailing line position on a path token: :N, :N-M or
// :N,M (and runs of them), which names a place in the file, not another path.
var lineSuffixRe = regexp.MustCompile(`(?::\d+(?:-\d+)?(?:,\d+(?:-\d+)?)*)+$`)

// BulletPaths reads the paths of each bullet in a section: every backticked
// token and every bare word. pathLike keeps only entries with a slash or glob;
// otherwise (a Files section) a bullet with no backticks gives its first word.
func BulletPaths(section string, pathLike bool) []string {
	var out []string
	for _, l := range Lines(section) {
		if !l.Bullet {
			continue
		}
		line := l.Text
		line = strings.TrimPrefix(strings.TrimPrefix(line, "[ ] "), "[x] ")
		// backticked tokens, plus the bare words outside the backticks
		var toks []string
		bare := line
		for rest := line; ; {
			a := strings.Index(rest, "`")
			if a < 0 {
				break
			}
			b := strings.Index(rest[a+1:], "`")
			if b < 0 {
				break
			}
			tok := rest[a+1 : a+1+b]
			toks = append(toks, tok)
			bare = strings.Replace(bare, "`"+tok+"`", " ", 1)
			rest = rest[a+b+2:]
		}
		words := strings.Fields(bare)
		if !pathLike && len(toks) == 0 && len(words) > 0 {
			words = words[:1] // a Files bullet with no backticks names its path first
		} else if !pathLike {
			words = nil
		}
		for _, w := range words {
			toks = append(toks, strings.Trim(w, ",;()"))
		}
		for _, tok := range toks {
			tok = lineSuffixRe.ReplaceAllString(strings.TrimSpace(tok), "")
			if tok == "" || (pathLike && !strings.ContainsAny(tok, "/*")) {
				continue
			}
			out = append(out, tok)
		}
	}
	return out
}
