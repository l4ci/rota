package round

import (
	"context"
	"github.com/l4ci/rota/internal/tracker"
	"github.com/l4ci/rota/internal/verdict"
	"github.com/l4ci/rota/internal/worker"
	"strings"
	"unicode"

	"github.com/l4ci/rota/internal/backlog"
)

// openPRIssues maps an issue to the lowest-numbered open PR, keeping its head
// branch. The PR resolves it by a head `<agent>/<issue>-<slug>` or closes it by
// the issue source's convention (ClosedKeys). One OpenPRs call serves every issue. File
// mode and a missing forge have no open PRs to read, so the map is nil.
func (e Env) openPRIssues(ctx context.Context, be backlog.Backend) (map[tracker.IssueKey]tracker.PR, error) {
	return e.openPRIssuesExcept(ctx, be, "")
}

// openPRIssuesExcept is openPRIssues without the PR whose head is skip ("" for
// none): an attempt of a best-of:2 issue does not count its sibling's PR.
func (e Env) openPRIssuesExcept(ctx context.Context, be backlog.Backend, skip string) (map[tracker.IssueKey]tracker.PR, error) {
	prs, err := e.listOpenPRs(ctx, be)
	if err != nil || prs == nil {
		return nil, err
	}
	return e.issuesOfPRs(prs, skip), nil
}

// listOpenPRs is the forge's open PRs; nil in file mode or without a forge.
func (e Env) listOpenPRs(ctx context.Context, be backlog.Backend) ([]tracker.PR, error) {
	if !e.forgeOn(be) {
		return nil, nil
	}
	prs, err := e.Forge.OpenPRs(ctx)
	if err != nil {
		return nil, err
	}
	if prs == nil {
		prs = []tracker.PR{}
	}
	return prs, nil
}

// issuesOfPRs is openPRIssuesExcept over an already listed set of open PRs.
func (e Env) issuesOfPRs(prs []tracker.PR, skip string) map[tracker.IssueKey]tracker.PR {
	out := map[tracker.IssueKey]tracker.PR{}
	note := func(issue tracker.IssueKey, pr tracker.PR) {
		if cur, ok := out[issue]; !ok || pr.Number < cur.Number {
			out[issue] = pr
		}
	}
	for _, pr := range prs {
		if skip != "" && pr.Branch == skip {
			continue
		}
		if n, ok := worker.BranchIssue(pr.Branch); ok {
			note(n, pr)
		}
		for _, key := range e.Forge.ClosedKeys(tracker.ClosingSource{Body: pr.Body, Title: pr.Title, Branch: pr.Branch}) {
			note(key, pr)
		}
	}
	return out
}

// deferredDependency is the open PR a --file-deferred item was filed from, 0
// when it is not such an item or that PR is no longer open. Another item that
// merely relates to an open PR is not held back.
//
// The hold is keyed on the open set, so a source PR closed without merging
// releases the item like a merged one (#1545). That is deliberate: no code will
// arrive for it, and holding forever would strand the item with no signal. It
// turns ready for a worker, who can dispute it if the finding is moot.
//
// An item whose body cannot be read is not known to be free of the hold, so the
// error comes back for the caller to hold it on.
func deferredDependency(be backlog.Backend, it backlog.Item, open map[int]bool) (int, error) {
	if len(open) == 0 {
		return 0, nil
	}
	sources, err := deferredSources(be, it)
	for _, n := range sources {
		if open[n] {
			return n, nil
		}
	}
	return 0, err
}

// deferredSources is the PRs a deferred finding's Related names, none for any
// other item.
func deferredSources(be backlog.Backend, it backlog.Item) ([]int, error) {
	if it.Fields.Related == "" {
		return nil, nil
	}
	body, _, err := be.Detail(it.ID)
	if err != nil {
		return nil, err
	}
	if !verdict.IsDeferredFinding(body) {
		return nil, nil
	}
	var out []int
	for _, ref := range strings.FieldsFunc(it.Fields.Related, func(r rune) bool { return r == ',' || unicode.IsSpace(r) }) {
		if n, ok := worker.PRRefNumber(ref); ok {
			out = append(out, n)
		}
	}
	return out, nil
}
