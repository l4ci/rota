package worker

import (
	"regexp"
	"strings"

	"github.com/l4ci/rota/internal/itemid"
	"github.com/l4ci/rota/internal/tracker"
)

// The one owner of the `<agent>/<issue>[-<slug>]` branch grammar a round (and
// `rota work start`, as agent `rota`) cuts for an issue: BranchName writes it, branchIssue (and so BranchIssue,
// RoundBranch, HeldID, IssueFromBranch) parse it. Nothing else reads a branch's
// leading issue. Change one half and branch_test.go's
// round-trip fails.

var (
	slugNonWord = regexp.MustCompile(`[^a-z0-9]+`)
	// reIssueBranch: a number, upper-case tracker key or file-mode ID;
	// the slug is optional. Only file IDs are case-insensitive.
	reIssueBranch = regexp.MustCompile(`^[^/]+/(\d+|[A-Z][A-Z0-9_]*-\d+|(?i:` + itemid.IDPattern(itemid.FileIDDigits) + `))(?:-|$)`)
)

// BranchName is `<agent>/<issue>-<slug>`: the issue number or tracker key
// (PROJ-123, kept upper case; file mode: the lowercased ID), then the title
// lowercased with non-alphanumerics collapsed to `-`, cut to five words and 40
// characters.
func BranchName(agent, id, title string) string {
	slug := strings.Trim(slugNonWord.ReplaceAllString(strings.ToLower(title), "-"), "-")
	if words := strings.Split(slug, "-"); len(words) > 5 {
		slug = strings.Join(words[:5], "-")
	}
	if len(slug) > 40 {
		slug = strings.TrimRight(slug[:40], "-")
	}
	name := agent + "/" + branchID(id)
	if slug != "" {
		name += "-" + slug
	}
	return name
}

// branchID is the issue part of a branch name: a tracker key keeps its case so
// the key reads in the branch as the tracker spells it, anything else is
// lowercased, with a leading # removed.
func branchID(id string) string {
	if k, ok := tracker.ParseKey(id); ok {
		if _, numbered := k.Number(); !numbered {
			return string(k)
		}
	}
	return strings.ToLower(strings.TrimPrefix(id, "#"))
}

// branchIssue is the issue text leading a `<agent>/<issue>[-<slug>]` branch.
func branchIssue(branch string) (string, bool) {
	m := reIssueBranch.FindStringSubmatch(branch)
	if m == nil {
		return "", false
	}
	return NormID(m[1]), true
}

// BranchIssue is the issue key leading a `<agent>/<issue>[-<slug>]` branch.
func BranchIssue(branch string) (tracker.IssueKey, bool) {
	id, ok := branchIssue(branch)
	if !ok {
		return "", false
	}
	return tracker.ParseKey(id)
}

// RoundBranch reports whether name has the `<agent>/<issue>[-<slug>]` shape a
// round cuts for a worker.
func RoundBranch(name string) bool {
	_, ok := branchIssue(name)
	return ok
}

const workerBranchPrefix = "rota-worker/"

// BranchFor is a separate concept from BranchName: the branch `worker reset`
// and task dispatch cut for a slot's task, not the `<agent>/<issue>-<slug>`
// branch a round cuts for an issue's PR. Nothing parses it back, so it shares no
// grammar with BranchName. It is rota-worker/<slot>-<task> with the task
// lowercased and every byte outside [a-z0-9._-] turned into '-' (tr, so a
// multi-byte character becomes several), or rota-worker/<slot> without a task.
// (Not rota-worker/<slot>/<task>: git cannot hold both refs.)
func BranchFor(slot, task string) string {
	if task == "" {
		return workerBranchPrefix + slot
	}
	b := []byte(task)
	for i, c := range b {
		switch {
		case c >= 'A' && c <= 'Z':
			b[i] = c + 32
		case c >= 'a' && c <= 'z', c >= '0' && c <= '9', c == '.', c == '_', c == '-':
		default:
			b[i] = '-'
		}
	}
	return workerBranchPrefix + slot + "-" + string(b)
}
