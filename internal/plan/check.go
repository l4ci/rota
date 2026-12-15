package plan

import (
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/l4ci/rota/internal/itembody"
	"github.com/l4ci/rota/internal/mdfence"
	"github.com/l4ci/rota/internal/section"
)

// Unknown is a task whose Serves line names criteria the item does not have.
type Unknown struct {
	Task string
	IDs  []string
}

// Report is what Check finds wrong with a plan against its item's criteria.
// Every list is empty when the plan is sound.
type Report struct {
	Uncovered []string  // criteria no task serves
	Orphans   []string  // tasks whose Serves line names no criterion (or is missing)
	Unknown   []Unknown // tasks serving an id the item lacks
	NoVerify  []string  // tasks without a Verify step
	NoTasks   bool      // the Tasks section has no task bullet; not part of Ok

	UncoveredDecisions []string  // decisions no task honors
	UnknownDecisions   []Unknown // tasks honoring a decision the item lacks
}

// Ok is true when nothing is wrong.
func (r Report) Ok() bool {
	return len(r.Uncovered)+len(r.Orphans)+len(r.Unknown)+len(r.NoVerify)+len(r.UncoveredDecisions)+len(r.UnknownDecisions) == 0
}

var (
	taskBullet = regexp.MustCompile(`^(\s*)[-*]\s+\*{0,2}(T\d+)\b`)
	verifyBul  = regexp.MustCompile(`(?i)^(\s*)[-*]\s+\*{0,2}Verify\*{0,2}:\*{0,2}\s*(.*)$`)
	acNumberRe = regexp.MustCompile(`\d+`)
	bulletRe   = regexp.MustCompile(`^(\s*)[-*]\s+(.+)$`)
)

// taskLine is one raw line of the Tasks section: its CR-stripped text, its byte
// offset in the document and whether it sits inside a fenced example.
type taskLine struct {
	text   string
	off    int
	fenced bool
}

// scanTaskLines is the one reader of the Tasks section's line structure: it
// splits the section keeping byte offsets and marks fenced examples (they may
// nest inside a task or one of its sub-bullets). It returns the section's end
// offset too.
func scanTaskLines(body string) ([]taskLine, int) {
	s, e, _ := section.Find(body, "Tasks")
	var fence mdfence.Scanner
	var out []taskLine
	for pos := s; pos < e; {
		raw := body[pos:e]
		n := len(raw)
		if i := strings.IndexByte(raw, '\n'); i >= 0 {
			n = i + 1
		}
		text := strings.ReplaceAll(strings.TrimRight(raw[:n], "\n"), "\r", "")
		out = append(out, taskLine{text, pos, fence.Literal(strings.TrimLeft(text, " \t"))})
		pos += n
	}
	return out, e
}

// tasksLines is the structural view shared by all plan readers: CRs and fenced
// examples removed, with indentation and unfenced text otherwise untouched.
// Section extraction and the stored document retain their raw Markdown.
func tasksLines(body string) []string {
	lines, _ := scanTaskLines(body)
	var out []string
	for _, l := range lines {
		if !l.fenced {
			out = append(out, l.text)
		}
	}
	return out
}

// subBullets returns the text of every bullet nested under lines[i], a bullet
// at indent base, and the index of the first line after the block. Blank lines
// are skipped; a non-bullet or a bullet at indent base or shallower ends it.
// Either marker, `-` or `*`, counts.
func subBullets(lines []string, i, base int) (texts []string, end int) {
	end = i + 1
	for end < len(lines) {
		if strings.TrimSpace(lines[end]) == "" {
			end++
			continue
		}
		bm := bulletRe.FindStringSubmatch(lines[end])
		if bm == nil || len(bm[1]) <= base {
			break
		}
		texts = append(texts, bm[2])
		end++
	}
	return texts, end
}

// taskBlock is one top-level task bullet of the Tasks section: its id, its
// head line, the unfenced lines under it up to the next task at the same or a
// shallower indent, and the raw byte span [start, end) of the whole block,
// fenced examples included.
type taskBlock struct {
	name       string
	head       string
	lines      []string
	start, end int
}

func taskBlocks(body string) []taskBlock {
	var out []taskBlock
	all, secEnd := scanTaskLines(body)
	for i := 0; i < len(all); {
		m := taskBullet.FindStringSubmatch(all[i].text)
		if all[i].fenced || m == nil {
			i++
			continue
		}
		base := len(m[1])
		tb := taskBlock{name: m[2], head: all[i].text, start: all[i].off, end: secEnd}
		j := i + 1
		for ; j < len(all); j++ {
			if all[j].fenced {
				continue
			}
			if tm := taskBullet.FindStringSubmatch(all[j].text); tm != nil && len(tm[1]) <= base {
				tb.end = all[j].off
				break
			}
			tb.lines = append(tb.lines, all[j].text)
		}
		out = append(out, tb)
		i = j
	}
	return out
}

// Check reads the Tasks section of a plan body against the item's criterion
// ids (as acceptance.IDs numbers them). A task is a top-level `- **T<n>**`
// bullet; its `Serves:` sub-bullet names the criteria it delivers and its
// `Verify:` sub-bullet (inline or nested) the check that proves it. A
// `Honors:` sub-bullet cites the item's decisions (D1, D2, ... as the caller
// numbers them). Pure.
func Check(body string, ids, decisions []string) Report {
	known := map[string]bool{}
	for _, id := range ids {
		known[id] = true
	}
	served := map[string]bool{}
	knownDec := map[string]bool{}
	for _, id := range decisions {
		knownDec[id] = true
	}
	honored := map[string]bool{}
	var r Report

	blocks := taskBlocks(body)
	r.NoTasks = len(blocks) == 0
	for _, tb := range blocks {
		task, block := tb.name, tb.lines
		var serves []string
		for _, l := range block {
			if sm := itembody.ServesRe.FindStringSubmatch(l); sm != nil && !placeholder.MatchString(strings.TrimSpace(sm[1])) {
				serves = append(serves, itembody.ACIDRe.FindAllString(sm[1], -1)...)
			}
		}
		var unknownDec []string
		for _, l := range block {
			if hm := itembody.HonorsRe.FindStringSubmatch(l); hm != nil && !placeholder.MatchString(strings.TrimSpace(hm[1])) {
				for _, id := range itembody.DecisionIDRe.FindAllString(hm[1], -1) {
					if knownDec[id] {
						honored[id] = true
					} else {
						unknownDec = append(unknownDec, id)
					}
				}
			}
		}
		if len(unknownDec) > 0 {
			r.UnknownDecisions = append(r.UnknownDecisions, Unknown{Task: task, IDs: unknownDec})
		}
		var unknown []string
		for _, id := range serves {
			if known[id] {
				served[id] = true
			} else {
				unknown = append(unknown, id)
			}
		}
		switch {
		case len(serves) == 0:
			r.Orphans = append(r.Orphans, task)
		case len(unknown) > 0:
			r.Unknown = append(r.Unknown, Unknown{Task: task, IDs: unknown})
		}
		if !hasVerify(block) {
			r.NoVerify = append(r.NoVerify, task)
		}
	}
	for _, id := range ids {
		if !served[id] {
			r.Uncovered = append(r.Uncovered, id)
		}
	}
	for _, id := range decisions {
		if !honored[id] {
			r.UncoveredDecisions = append(r.UncoveredDecisions, id)
		}
	}
	sort.SliceStable(r.Uncovered, func(a, b int) bool { return acNum(r.Uncovered[a]) < acNum(r.Uncovered[b]) })
	sort.SliceStable(r.UncoveredDecisions, func(a, b int) bool { return acNum(r.UncoveredDecisions[a]) < acNum(r.UncoveredDecisions[b]) })
	return r
}

func acNum(id string) int {
	n, _ := strconv.Atoi(acNumberRe.FindString(id))
	return n
}

// hasVerify: a Verify bullet with text after the colon, or with real sub-bullets
// under it. A `_(placeholder)_` is no check.
func hasVerify(block []string) bool {
	for i, l := range block {
		m := verifyBul.FindStringSubmatch(l)
		if m == nil {
			continue
		}
		if tail := strings.TrimSpace(m[2]); tail != "" && !placeholder.MatchString(tail) {
			return true
		}
		subs, _ := subBullets(block, i, len(m[1]))
		for _, sub := range subs {
			if !placeholder.MatchString(strings.TrimSpace(sub)) {
				return true
			}
		}
	}
	return false
}
