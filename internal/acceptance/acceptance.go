// Package acceptance owns the grammar of an item's acceptance criteria: the
// checkbox lines of its acceptance section (itembody.Acceptance), their stable AC-n ids, the marks that
// say a criterion is met (the `acceptance` item note) and the coverage a
// reader computes from body, marks and proof rows. Pure: no I/O.
package acceptance

import (
	"crypto/sha256"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/l4ci/rota/internal/itembody"
	"github.com/l4ci/rota/internal/mdfence"
	"github.com/l4ci/rota/internal/rowcodec"
)

// Criterion is one checkbox line of the acceptance section. ID is "" until the
// line is numbered; Text excludes the id prefix; Line is the 1-based line.
type Criterion struct {
	ID, Text string
	Line     int
}

// Mark records one criterion as met: the proof row it rests on (sha and
// check) and either legacy criterion text or its versioned fingerprint.
type Mark struct{ ID, Date, Sha, Check, Text, Fingerprint string }

// Status is one criterion's coverage. Flag is "", "changed" (text edited
// since the mark), "unproven" (the proof row is gone or not PASS) or
// "missing" (a mark whose id left the body).
type Status struct {
	ID, Text, Proof, Flag string
	Met                   bool
}

var (
	checkboxRe = regexp.MustCompile(`^(\s*[-*]\s+\[[ xX]\]\s+)(.*)$`)
	idRe       = regexp.MustCompile(`^AC-(\d+):\s*`)
)

func one(s string) string { return strings.Join(strings.Fields(s), " ") }

// scan walks the criteria lines of body: fn gets the 0-based line index, the
// checkbox prefix, the text after it and the parsed id number (-1 if none).
// Fenced examples use the shared literal-line rule without changing raw text.
func scan(body string, fn func(i int, prefix, rest string, n int)) {
	_, s, e, ok := itembody.Acceptance(body)
	if !ok {
		return
	}
	// Line index of the section start.
	first := strings.Count(body[:s], "\n")
	lines := strings.Split(body[s:e], "\n")
	fenced := mdfence.LineStarts(body[s:e])
	pos := 0
	for j, l := range lines {
		literal := fenced[pos]
		pos += len(l) + 1
		if literal {
			continue
		}
		m := checkboxRe.FindStringSubmatch(strings.TrimRight(l, "\r"))
		if m == nil || one(m[2]) == "" {
			continue
		}
		n := -1
		if im := idRe.FindStringSubmatch(m[2]); im != nil {
			n, _ = strconv.Atoi(im[1])
		}
		// lines[0] continues the heading line, so j is an offset from first.
		fn(first+j, m[1], m[2], n)
	}
}

func maxID(body string) int {
	max := 0
	scan(body, func(_ int, _, _ string, n int) {
		if n > max {
			max = n
		}
	})
	return max
}

func text(rest string) string {
	if loc := idRe.FindStringIndex(rest); loc != nil {
		rest = rest[loc[1]:]
	}
	return one(rest)
}

func label(n int) string { return "AC-" + strconv.Itoa(n) }

// Parse lists the criteria of the acceptance section in document order, and the
// ids that occur more than once.
func Parse(body string) (crits []Criterion, dups []string) {
	seen := map[string]int{}
	scan(body, func(i int, _, rest string, n int) {
		c := Criterion{Text: text(rest), Line: i + 1}
		if n >= 0 {
			c.ID = label(n)
			if seen[c.ID]++; seen[c.ID] == 2 {
				dups = append(dups, c.ID)
			}
		}
		crits = append(crits, c)
	})
	return crits, dups
}

// Number gives unlabeled criteria the next free AC-n ids in document order.
// Existing ids, checkbox state and everything outside the section stay as
// they are; changed is false when nothing needed a number.
func Number(body string) (string, bool) {
	next := maxID(body) + 1
	lines := strings.Split(body, "\n")
	changed := false
	scan(body, func(i int, prefix, rest string, n int) {
		if n >= 0 {
			return
		}
		l := lines[i]
		lines[i] = l[:len(prefix)] + label(next) + ": " + l[len(prefix):]
		next++
		changed = true
	})
	if !changed {
		return body, false
	}
	return strings.Join(lines, "\n"), true
}

// IDs is the criteria as Number would label them.
func IDs(body string) []Criterion {
	labelled, _ := Number(body)
	crits, _ := Parse(labelled)
	return crits
}

// TextFingerprint fingerprints the exact parsed criterion text. Callers must
// use Criterion.Text so the established criterion normalization stays intact.
func TextFingerprint(text string) string {
	return fmt.Sprintf("sha256:%x", sha256.Sum256([]byte(text)))
}

var markIDRe = regexp.MustCompile(`^AC-\d+$`)
var fingerprintRe = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)

// ParseMarks reads both legacy plaintext rows and compact v1 rows. The schema
// is in the first field, never inferred from text that might resemble a digest.
// A malformed row with a recognizable id invalidates any earlier mark for it.
func ParseMarks(note string) []Mark {
	var out []Mark
	for _, l := range strings.Split(note, "\n") {
		l = strings.TrimRight(l, "\r")
		if !strings.HasPrefix(l, "- AC-") {
			continue
		}
		f := rowcodec.Split(l)
		id, version, _ := strings.Cut(f[0], " ")
		if !markIDRe.MatchString(id) {
			continue
		}
		m := Mark{ID: id, Fingerprint: "invalid"}
		if len(f) == rowcodec.Fields {
			m.Date, m.Sha, m.Check = f[1], f[2], f[3]
			switch version {
			case "":
				m.Text, m.Fingerprint = f[4], ""
			case "[v1]":
				valid := fingerprintRe.MatchString(f[4])
				for _, field := range f[1:4] {
					valid = valid && strings.TrimSpace(field) != ""
				}
				if valid {
					m.Fingerprint = f[4]
				}
			}
		}
		out = append(out, m)
	}
	return out
}

func idNum(id string) int {
	n, _ := strconv.Atoi(strings.TrimPrefix(id, "AC-"))
	return n
}

// RenderMarks writes marks as the acceptance note, sorted by AC number.
func RenderMarks(marks []Mark) string {
	sorted := append([]Mark(nil), marks...)
	sort.SliceStable(sorted, func(i, j int) bool { return idNum(sorted[i].ID) < idNum(sorted[j].ID) })
	var b strings.Builder
	for _, m := range sorted {
		id, value := m.ID, m.Text
		if m.Fingerprint != "" {
			id, value = id+" [v1]", m.Fingerprint
		}
		b.WriteString(rowcodec.Format([rowcodec.Fields]string{id, m.Date, m.Sha, m.Check, value}) + "\n")
	}
	return b.String()
}

// Upsert returns marks with m replacing any mark for the same id.
func Upsert(marks []Mark, m Mark) []Mark {
	out := make([]Mark, 0, len(marks)+1)
	for _, x := range marks {
		if x.ID != m.ID {
			out = append(out, x)
		}
	}
	return append(out, m)
}

// Lookup finds the result of the proof row that speaks for a mark's sha and
// check. The proof package owns which row that is, so acceptance only asks.
type Lookup func(sha, check string) (result string, found bool)

// DecisionSha is the sha field of a mark that rests on a maintainer decision
// comment instead of a proof row; its check field is the comment id.
const DecisionSha = "decision"

// WithDecisions extends proofOf so a mark with DecisionSha is PASS while its
// comment id is among decisionIDs (the item's decision-marker comments).
func WithDecisions(proofOf Lookup, decisionIDs []string) Lookup {
	return func(sha, check string) (string, bool) {
		if sha != DecisionSha {
			return proofOf(sha, check)
		}
		for _, id := range decisionIDs {
			if id == check {
				return "PASS", true
			}
		}
		return "", false
	}
}

func (m Mark) matchesText(text string) bool {
	if m.Fingerprint != "" {
		return m.Fingerprint == TextFingerprint(text)
	}
	return m.Text == text
}

// Coverage reports every criterion of body (unlabeled ones under the id
// Number would give them), then marks whose criterion is gone.
func Coverage(body string, marks []Mark, proofOf Lookup) []Status {
	byID := map[string]Mark{}
	for _, m := range marks {
		byID[m.ID] = m
	}
	var out []Status
	seen := map[string]bool{}
	for _, c := range IDs(body) {
		st := Status{ID: c.ID, Text: c.Text}
		seen[c.ID] = true
		if m, ok := byID[c.ID]; ok {
			st.Proof = m.Sha + ":" + m.Check
			switch result, found := proofOf(m.Sha, m.Check); {
			case !m.matchesText(c.Text):
				st.Flag = "changed"
			case !found || result != "PASS":
				st.Flag = "unproven"
			default:
				st.Met = true
			}
		}
		out = append(out, st)
	}
	for _, m := range marks {
		if !seen[m.ID] {
			out = append(out, Status{ID: m.ID, Text: m.Text, Proof: m.Sha + ":" + m.Check, Flag: "missing"})
		}
	}
	return out
}

// Append adds texts as numbered unchecked criteria at the end of the
// acceptance section, after the highest id already in the body. ok is
// false when the body has no such section; Append never creates one.
func Append(body string, texts ...string) (out string, ok bool) {
	_, s, e, found := itembody.Acceptance(body)
	if !found {
		return body, false
	}
	if len(texts) == 0 {
		return body, true
	}
	next := maxID(body) + 1
	var add strings.Builder
	for _, t := range texts {
		add.WriteString("- [ ] " + label(next) + ": " + t + "\n")
		next++
	}
	sep := "\n"
	if strings.TrimSpace(body[s:e]) == "" {
		sep = "\n\n" // an empty section: keep the blank line before the first criterion
	}
	rest := body[e:]
	if rest != "" {
		rest = "\n" + rest // keep a blank line before the next heading
	}
	return strings.TrimRight(body[:e], "\n") + sep + add.String() + rest, true
}
