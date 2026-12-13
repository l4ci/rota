package plan

import (
	"fmt"
	"regexp"
	"strings"

	"github.com/l4ci/rota/internal/acceptance"
	"github.com/l4ci/rota/internal/backlog"
	"github.com/l4ci/rota/internal/bulletfmt"
	"github.com/l4ci/rota/internal/exitcode"
	"github.com/l4ci/rota/internal/itembody"
	"github.com/l4ci/rota/internal/itemid"
	"github.com/l4ci/rota/internal/section"
)

var splitTaskID = regexp.MustCompile(`^T[1-9][0-9]*$`)
var splitChild = regexp.MustCompile(`^\s*[-*] Split child: (\S+)\s*$`)

// ValidTaskID checks the task selector before a caller reaches the tracker.
func ValidTaskID(id string) bool { return splitTaskID.MatchString(id) }

// SplitChildID normalizes the unqualified or umbrella reference stored in a
// split record. Umbrella repo names retain their case, as backlog.ParseRef does.
func SplitChildID(raw string) (string, error) {
	if ref, err := itemid.ParseIssueRef(raw); err == nil {
		return ref.ID, nil
	}
	if strings.TrimSpace(raw) == raw {
		if ref, err := backlog.ParseRef(raw); err == nil && ref.Repo != "" {
			return fmt.Sprintf("%s:%d", ref.Repo, ref.Number), nil
		}
	}
	return "", exitcode.Errf(exitcode.ExitUsage, "not an issue reference: %q", raw)
}

// SplitTask is one task's raw span and the criteria it serves. Child is set
// when a previous split already replaced its instructions with a delegation.
type SplitTask struct {
	ID, Title, Text, Child string
	Criteria               string
	start, end             int
	serves, honors         []string
}

// TaskForSplit reads the same unfenced task bullets as Check, retaining raw
// offsets so delegation cannot rewrite surrounding tasks or fenced examples.
func TaskForSplit(body, criteriaBody, id string) (SplitTask, error) {
	if !ValidTaskID(id) {
		return SplitTask{}, exitcode.Errf(exitcode.ExitUsage, "--task must look like T1, got %q", id)
	}
	s, e, _ := section.Find(body, "Tasks")
	raw := body[s:e]
	lines := strings.SplitAfter(raw, "\n")
	fenced := map[int]bool{}
	var fence bulletfmt.CodeFence
	var offsets []int
	pos := 0
	for _, line := range lines {
		offsets = append(offsets, pos)
		fenced[pos] = fence.Literal(strings.TrimLeft(strings.TrimRight(line, "\r\n"), " \t"))
		pos += len(line)
	}
	var matches []SplitTask
	for i := 0; i < len(lines); {
		m := taskBullet.FindStringSubmatch(strings.TrimRight(lines[i], "\r\n"))
		if fenced[offsets[i]] || m == nil {
			i++
			continue
		}
		j := i + 1
		for j < len(lines) {
			next := taskBullet.FindStringSubmatch(strings.TrimRight(lines[j], "\r\n"))
			if !fenced[offsets[j]] && next != nil && len(next[1]) <= len(m[1]) {
				break
			}
			j++
		}
		if m[2] == id {
			end := e
			if j < len(lines) {
				end = s + offsets[j]
			}
			t := SplitTask{ID: id, start: s + offsets[i], end: end}
			t.Title = strings.TrimSpace(strings.TrimLeft(strings.TrimSpace(lines[i][len(m[0]):]), "*—:- \t"))
			t.Text = strings.TrimSpace(body[t.start:t.end])
			for k := i + 1; k < j; k++ {
				if fenced[offsets[k]] {
					continue
				}
				line := strings.TrimRight(lines[k], "\r\n")
				if sm := itembody.ServesRe.FindStringSubmatch(line); sm != nil {
					t.serves = append(t.serves, itembody.ACIDRe.FindAllString(sm[1], -1)...)
				}
				if hm := itembody.HonorsRe.FindStringSubmatch(line); hm != nil {
					t.honors = append(t.honors, hm[1])
				}
				if cm := splitChild.FindStringSubmatch(line); cm != nil {
					child, err := SplitChildID(cm[1])
					if err != nil || t.Child != "" {
						return SplitTask{}, exitcode.Errf(exitcode.ExitRefused, "%s has an invalid or repeated Split child record", id)
					}
					t.Child = child
				}
			}
			matches = append(matches, t)
		}
		i = j
	}
	if len(matches) == 0 {
		return SplitTask{}, exitcode.Errf(exitcode.ExitResolution, "task %s not found under ## Tasks", id)
	}
	if len(matches) != 1 {
		return SplitTask{}, exitcode.Errf(exitcode.ExitRefused, "task %s occurs more than once", id)
	}
	t := matches[0]
	if t.Child != "" {
		return t, nil
	}
	if err := backlog.CheckTitle(t.Title); err != nil {
		return SplitTask{}, exitcode.Errf(exitcode.ExitRefused, "%s needs a real title: %v", id, err)
	}
	if len(t.serves) == 0 || !hasVerify(tasksLines("## Tasks\n"+t.Text)) {
		return SplitTask{}, exitcode.Errf(exitcode.ExitRefused, "%s needs Serves: AC-n and Verify: before splitting", id)
	}
	numbered, _ := acceptance.Number(criteriaBody)
	crits, dups := acceptance.Parse(numbered)
	if len(dups) > 0 {
		return SplitTask{}, exitcode.Errf(exitcode.ExitRefused, "parent repeats acceptance ids: %s", strings.Join(dups, ", "))
	}
	known := map[string]string{}
	criterionLines := strings.Split(numbered, "\n")
	_, acEnd, _ := section.Find(numbered, "Acceptance")
	for i, cr := range crits {
		end := len(criterionLines)
		if acEnd < len(numbered) {
			end = strings.Count(numbered[:acEnd], "\n")
		}
		if i+1 < len(crits) {
			end = crits[i+1].Line - 1
		}
		// Keep nested criterion details, but reset completion for the child.
		block := append([]string(nil), criterionLines[cr.Line-1:end]...)
		if len(block) > 0 {
			block[0] = strings.ReplaceAll(strings.ReplaceAll(block[0], "[x]", "[ ]"), "[X]", "[ ]")
		}
		known[cr.ID] = strings.TrimSpace(strings.Join(block, "\n"))
	}
	seen := map[string]bool{}
	for _, ac := range t.serves {
		text, ok := known[ac]
		if !ok {
			return SplitTask{}, exitcode.Errf(exitcode.ExitRefused, "%s serves unknown criterion %s", id, ac)
		}
		if !seen[ac] {
			t.Criteria += text + "\n"
			seen[ac] = true
		}
	}
	return t, nil
}

// Delegate keeps the parent's coverage while removing instructions that would
// invite its worker to build the child's task again.
func (t SplitTask) Delegate(body, child, link string) string {
	text := fmt.Sprintf("- **%s** — Delegated to %s; do not build in this issue.\n  - Split child: %s\n  - Serves: %s\n", t.ID, link, child, strings.Join(t.serves, ", "))
	for _, honors := range t.honors {
		text += "  - Honors: " + honors + "\n"
	}
	text += "  - Verify: the child issue is merged and its acceptance criteria are verified.\n\n"
	return body[:t.start] + text + body[t.end:]
}
