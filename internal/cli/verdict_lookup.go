package cli

import (
	"fmt"

	"github.com/l4ci/rota/internal/tracker"
	"github.com/l4ci/rota/internal/verdict"
)

// lookupVerdicts preserves file mode and recovers only from a same-repository
// PR. Read failures leave the local verdict rules in force and are visible.
func lookupVerdicts(c *Ctx, t verdictBranch) []verdict.Record {
	cfg := c.projectConfig(t.root)
	if issue, err := c.issueBackend(t.root); err != nil || !issue {
		return verdict.Load(t.root).Branches[t.key]
	}
	f, err := c.deps().forge(c.Context(), cfg, "", t.dir)
	if err == nil {
		prs, e := f.OpenPRs(c.Context())
		err = e
		if err == nil {
			if pr, found := tracker.BranchPR(prs, t.branch); found {
				err = recoverPRVerdicts(c, t, f, pr.Number)
			}
		}
	}
	if err != nil {
		c.Warn("could not recover PR verdicts for %s: %v", t.branch, err)
	}
	return verdict.ForHead(verdict.Load(t.root).Branches[t.key], t.head)
}

// lookupPRVerdicts recovers from the already selected PR, retaining the
// same-repository restriction without resolving a branch to another PR.
func lookupPRVerdicts(c *Ctx, t verdictBranch, pr tracker.PR) {
	if !pr.SameRepository {
		return
	}
	f, err := c.deps().forge(c.Context(), c.projectConfig(t.root), "", t.dir)
	if err == nil {
		err = recoverPRVerdicts(c, t, f, pr.Number)
	}
	if err != nil {
		c.Warn("could not recover PR verdicts for %s: %v", t.branch, err)
	}
}

func recoverPRVerdicts(c *Ctx, t verdictBranch, f tracker.Forge, pr int) error {
	if source, ok := f.(verdict.ReportSource); ok {
		return verdict.RecoverPR(c.Context(), t.root, t.key, t.head, pr, source)
	}
	return fmt.Errorf("%s cannot resolve the authenticated report author", f.Provider())
}
