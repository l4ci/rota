package backlog

import (
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/l4ci/rota/internal/itemid"
	"github.com/l4ci/rota/internal/pystr"
)

// The Related field links items by ID. An ID counts with or without brackets
// ("[F01]", "F01"): new values are stored bracketed, but older lines and issue
// bodies hold bare ones.
var relatedRefRe = regexp.MustCompile(`\[?(` + itemid.IDPattern(1) + `)\]?`)

// relatedRef is one ID in a Related value; start and end include its brackets.
type relatedRef struct {
	start, end int
	id         string
}

func relatedRefs(v string) []relatedRef {
	var out []relatedRef
	for _, m := range relatedRefRe.FindAllStringSubmatchIndex(v, -1) {
		prev, _ := utf8.DecodeLastRuneInString(v[:m[2]])
		next, _ := utf8.DecodeRuneInString(v[m[3]:])
		if (m[2] > 0 && pystr.IsWord(prev)) || (m[3] < len(v) && pystr.IsWord(next)) {
			continue // part of a longer word
		}
		out = append(out, relatedRef{m[0], m[1], v[m[2]:m[3]]})
	}
	return out
}

// RelatedIDs is the item IDs a Related value links to, never nil.
func RelatedIDs(v string) []string {
	ids := []string{}
	for _, r := range relatedRefs(v) {
		ids = append(ids, r.id)
	}
	return ids
}

// replaceRelated rewrites every ID of a Related value and keeps the text
// between them.
func replaceRelated(v string, repl func(relatedRef) string) string {
	var b strings.Builder
	from := 0
	for _, r := range relatedRefs(v) {
		b.WriteString(v[from:r.start] + repl(r))
		from = r.end
	}
	return b.String() + v[from:]
}

// bracketIDs turns "F12, B03" into "[F12], [B03]", the stored spelling.
func bracketIDs(v string) string {
	return replaceRelated(v, func(r relatedRef) string { return "[" + r.id + "]" })
}

// dropRelated removes id from a comma-separated Related value and keeps its
// other references, PR numbers included. An entry that linked only id goes
// whole, with any words around the ID. It is "" when nothing is left.
func dropRelated(v, id string) string {
	var keep []string
	for _, entry := range strings.Split(v, ",") {
		if ids := RelatedIDs(entry); slices.Contains(ids, id) {
			if !slices.ContainsFunc(ids, func(x string) bool { return x != id }) {
				continue
			}
			entry = replaceRelated(entry, func(r relatedRef) string {
				if r.id == id {
					return ""
				}
				return entry[r.start:r.end]
			})
		}
		if entry = strings.Trim(oneLine(entry), ". "); entry != "" {
			keep = append(keep, entry)
		}
	}
	return strings.Join(keep, ", ")
}
