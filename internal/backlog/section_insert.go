package backlog

import (
	"strings"

	"github.com/l4ci/rota/internal/pystr"
	"github.com/l4ci/rota/internal/section"
)

// The file writers retain their historical layouts: Append separates the next
// heading, Complete appends tightly, and Reopen replaces bodies without bullets
// and creates its destination before Completed.
type sectionInsertLayout int

const (
	appendLayout sectionInsertLayout = iota
	completeLayout
	reopenLayout
)

// insertIntoSection edits text only; callers retain their locks, persistence
// order, stamps and milestone sync. With create=false, a missing section returns
// the unchanged content and false.
func insertIntoSection(content, name, line string, create bool, layout sectionInsertLayout) (string, bool) {
	s, e, ok := section.Find(content, name)
	if !ok {
		if !create {
			return content, false
		}
		block := "## " + name + "\n"
		if layout == completeLayout {
			block += "\n"
		}
		block += line + "\n"
		if layout == reopenLayout {
			block += "\n"
			if cs, _, found := section.Find(content, "Completed"); found {
				h := strings.LastIndex(content[:cs], "## Completed")
				return content[:h] + block + content[h:], true
			}
		}
		return strings.TrimRight(content, "\n") + "\n\n" + block, true
	}
	head := strings.TrimRight(content[:e], "\n") + "\n"
	tail := content[e:]
	if layout == reopenLayout {
		hasBullet := false
		for _, ln := range pystr.Splitlines(content[s:e]) {
			hasBullet = hasBullet || strings.HasPrefix(ln, "- ")
		}
		if !hasBullet {
			head = content[:s] + "\n"
		} else {
			head = content[:s] + strings.TrimRight(content[s:e], "\n") + "\n"
		}
		tail = "\n" + tail
	} else if layout == appendLayout && tail != "" {
		tail = "\n" + tail
	}
	return head + line + "\n" + tail, true
}
