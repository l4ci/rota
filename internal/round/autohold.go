package round

import (
	"regexp"
	"strings"

	"github.com/l4ci/rota/internal/backlog"
)

// taskSubjectRe captures the first word of a task-list line: "#19" of
// "- [ ] #19", "PROJ-20" of "* [x] PROJ-20: x". itemRefs says whether it is an
// item. A plain "- #12" is no child: Depends on and Related lists use that shape.
var taskSubjectRe = regexp.MustCompile(`(?m)^[ \t]*[-*][ \t]+\[[ xX]\][ \t]+(#\d+|\w+(?:-\d+)?)\b`)

// autoHold says why the autopilot must not assign an item that a person may
// still assign by hand (#2570), or "" when it may. An epic or umbrella issue
// is a container for child issues, not one worker's task. A Major item is
// held until a design or plan note settles its shape.
func autoHold(be backlog.Backend, it backlog.Item) string {
	if why := epicOf(be, it); why != "" {
		return why
	}
	// An issue's tag is its size label, read with the configured prefix.
	if it.Tag != "Major" {
		return ""
	}
	has, err := backlog.HasNote(be, it.ID)
	if err != nil {
		return "a Major item whose design or plan note cannot be read (" + err.Error() + "): assign it by hand"
	}
	if has {
		return ""
	}
	return "a Major item with no design or plan note: brainstorm or plan it, or assign it by hand"
}

// epicOf names why an item reads as an epic or umbrella issue: an Epic title
// prefix, or a body listing two or more child issues.
func epicOf(be backlog.Backend, it backlog.Item) string {
	title := strings.ToLower(strings.TrimSpace(it.Title))
	for _, p := range []string{"epic:", "epic -", "[epic]"} {
		if strings.HasPrefix(title, p) {
			return "an epic (its title says so): assign its child issues instead"
		}
	}
	body, _, err := be.Detail(it.ID)
	if err != nil {
		return ""
	}
	children := 0
	for _, m := range taskSubjectRe.FindAllStringSubmatch(body, -1) {
		if len(itemRefs(m[1], it.IssueKey().Project())) > 0 {
			children++
		}
	}
	if children >= 2 {
		return "an umbrella issue listing child issues: assign the children instead"
	}
	return ""
}
