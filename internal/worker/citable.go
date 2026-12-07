package worker

import (
	"context"
	"fmt"
	"slices"

	"github.com/l4ci/rota/internal/tracker"
)

// citation is the set a PR body's Approvals may cite: the relays logged for
// it, and for a support issue the offer the other machine left. The gate and
// worker done both build it through citableRelays, so a PR gets one verdict
// whether it is named by slot or by number, and done warns when the gate
// would refuse.
type citation struct {
	relays  []any
	offered bool  // the issue carries a trusted support offer
	support bool  // the PR's issue belongs to the support machine: offer cites are enforced
	readErr error // the issue could not be read; relays then hold the local log only
}

// citableRelays assembles the relays pr may cite: base (the relays of the
// target being judged), the archive kept for the exact issue and branch, the
// archive kept for pr itself, and for a support issue the writer-trusted
// relay comments and the offer (#1827). Another PR, or another branch of the
// same issue, never contributes its archive. issues may be nil: the support
// read is then skipped, like any PR whose issue is not on a tracker.
func citableRelays(ctx context.Context, reg Registry, cfg GateConfig, issues Issues, base []any, pr, issue, branch string) citation {
	relays := dedupeRelays(slices.Concat(base, reg.taskRelays(issue, branch), reg.LoggedRelays(pr)))
	c := citation{relays: relays}
	key, ok := tracker.ParseKey(issue)
	if cfg.Support == "" || cfg.SupportLabel == "" || issues == nil || !ok {
		return c
	}
	is, err := issues.Get(ctx, key, true)
	if err != nil {
		c.readErr = err
		return c
	}
	if !tracker.HasLabel(issues, is.Labels, cfg.SupportLabel) {
		return c
	}
	trust := NewMarkerTrust(ctx, issues)
	c.relays = slices.Concat(relays, RelaysFromComments(ctx, trust, is.Comments))
	c.offered, c.support = HasSupportOffer(trust, is.Comments), true
	return c
}

// refusal is the provenance message for body, "" when it passes. A relay
// citation falls back to the local log when the issue could not be read; an
// offer citation cannot, because the local log never holds one (#1883).
func (c citation) refusal(body string) string {
	if c.readErr != nil {
		if msg := CheckApprovals(body, c.relays); msg != "" {
			return msg
		}
		if msg := CheckApprovalsOffer(body, c.relays, false); msg != "" {
			return fmt.Sprintf("%s (issue read failed: %v)", msg, c.readErr)
		}
		return ""
	}
	if c.support {
		return CheckApprovalsOffer(body, c.relays, c.offered)
	}
	return CheckApprovals(body, c.relays)
}
