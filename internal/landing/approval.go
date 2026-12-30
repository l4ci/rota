package landing

import (
	"github.com/l4ci/rota/internal/tracker"
	"strconv"
	"strings"
)

// ApprovalThread is the forge thread a merge's approval request lives on (C5).
type ApprovalThread struct {
	Kind   string           // pr | issue
	Number int              // the PR, or a numbered issue
	Key    tracker.IssueKey // a key-based tracker's issue; empty for a numbered one
	Slot   string
	Title  string
}

const approvalTitle = "Merge approval: "

// ApprovalTitle is the title of the request to approve merging what.
func ApprovalTitle(what string) string { return approvalTitle + what }

// AsksForMerge reports whether an escalation with this title asked for a merge
// approval. The thread alone does not say so: any question can sit on a PR.
func AsksForMerge(title string) bool { return strings.HasPrefix(title, approvalTitle) }

// Ref is the thread's number as users read it: `#12`, or the key PROJ-123.
func (t ApprovalThread) Ref() string {
	if t.Key != "" {
		return t.Key.Ref()
	}
	return "#" + strconv.Itoa(t.Number)
}
