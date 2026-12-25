package round

import (
	"github.com/l4ci/rota/internal/backlog"
	"github.com/l4ci/rota/internal/worker"
)

// commentWarmer is a board that can read several items' comments together.
// The others (file mode, umbrella) read them one by one as each check asks.
type commentWarmer interface{ WarmComments(refs []string) }

// warmComments only fills the invocation's read cache: every check still
// reads and judges its item itself. Pass only items whose comments this verb
// goes on to read, or it costs calls instead of saving time.
func warmComments(be any, ids []string) {
	if w, ok := be.(commentWarmer); ok && len(ids) > 1 {
		w.WarmComments(ids)
	}
}

// inFlightIDs are the items InFlightItems reads.
func inFlightIDs(reg worker.Registry) []string {
	var ids []string
	for _, s := range reg.Slots() {
		if id := worker.HeldID(s.Task(), s.Branch(), s.Name()); id != "" {
			ids = append(append(ids, id), s.Bundle()...)
		}
	}
	for _, q := range reg.PRs() {
		if id := queuedIssue(q); id != "" {
			ids = append(append(ids, id), q.Bundle...)
		}
	}
	return ids
}

// claimIDs are the items claimFindings reads: those a slot or a queued PR
// records a claim on.
func claimIDs(reg worker.Registry, rows []*Row, slots map[string]*worker.Slot) []string {
	var ids []string
	for _, r := range rows {
		if s := slots[r.Name]; s != nil && r.Issue != "" && s.ClaimID() != "" {
			ids = append(ids, r.Issue)
		}
	}
	for _, q := range reg.PRs() {
		if id := queuedIssue(q); id != "" && q.ClaimID != "" {
			ids = append(ids, id)
		}
	}
	return ids
}

// staleClaimIDs are the items staleClaims reads the status of.
func (e Env) staleClaimIDs(root string, be backlog.Backend, items []backlog.Item) []string {
	if !e.forgeOn(be) || e.Round.ClaimStaleMinutes <= 0 && e.Round.ClaimStaleMinutesMajor <= 0 {
		return nil
	}
	held := heldIDs(root)
	var ids []string
	for _, it := range items {
		if !held[worker.NormID(it.IssueKey().String())] && staleThreshold(it, e.Round) > 0 {
			ids = append(ids, it.ID)
		}
	}
	return ids
}
