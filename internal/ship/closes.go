package ship

import (
	"regexp"
	"strconv"
	"strings"

	"github.com/l4ci/rota/internal/backlog"
	"github.com/l4ci/rota/internal/exitmap"
	"github.com/l4ci/rota/internal/tracker"
)

// UnknownItemError is an --items ID the issue tracker does not have.
type UnknownItemError struct{ Ref string }

func (e *UnknownItemError) Error() string {
	return "--items " + e.Ref + ": no such item in the issue tracker"
}

// ClosesLines is one `Closes #<n>` line per numbered item. A key-based
// tracker's item (Number 0) gets no line: its tracker links the PR by its own
// convention, and unlinked lists the items src does not close by it. sub, set
// in an umbrella, is the sub-repo the PR opens in: an item qualified with
// another one does not count. A tracker failure passes through unchanged.
func ClosesLines(b backlog.Backend, sub string, ids []string, src tracker.ClosingSource) (closes string, unlinked []string, err error) {
	var lines []string
	for _, ref := range ids {
		it, err := b.Get(ref)
		if err == nil && sub != "" && !strings.HasPrefix(it.ID, sub+":") {
			err = backlog.ErrNotFound // qualified with another sub-repo
		}
		if exitmap.IsNotFound(err) {
			return "", nil, &UnknownItemError{Ref: ref}
		}
		if err != nil {
			return "", nil, err
		}
		switch {
		case it.Number != 0:
			lines = append(lines, "Closes #"+strconv.Itoa(it.Number))
		case !it.ClosedBy(src):
			unlinked = append(unlinked, it.ID)
		}
	}
	return strings.Join(lines, "\n"), unlinked, nil
}

var (
	// refsLineRe is a body line that opens with `Refs #n` (a list marker, a
	// colon and a comma/"and" list of numbers allowed).
	refsLineRe = regexp.MustCompile(`(?im)^[ \t]*(?:[-*+][ \t]+)?refs\b:?[ \t]*#\d+(?:[ \t]*(?:,|,?[ \t]+and\b)[ \t]*#\d+)*`)
	refNumRe   = regexp.MustCompile(`#\d+`)
)

// dropReferenced removes from lines (ClosesLines output) each issue body
// names on a Refs line: the author says this PR must not close it.
func dropReferenced(lines, body string) string {
	refs := map[string]bool{}
	for _, l := range refsLineRe.FindAllString(body, -1) {
		for _, n := range refNumRe.FindAllString(l, -1) {
			refs[n] = true
		}
	}
	var kept []string
	for _, l := range strings.Split(lines, "\n") {
		if !refs[strings.TrimPrefix(l, "Closes ")] {
			kept = append(kept, l)
		}
	}
	return strings.Join(kept, "\n")
}
