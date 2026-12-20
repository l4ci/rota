package backlog

import (
	"slices"

	"github.com/l4ci/rota/internal/marker"
	"github.com/l4ci/rota/internal/tracker"
)

// ReclaimedBranchClaim requires a branch-agent claim, its release, then a
// different still-open claim, in that order. A bare release or an existing
// best-of peer is not evidence that the branch was reclaimed.
func ReclaimedBranchClaim(events []tracker.ClaimEvent, agent string, held []string) bool {
	claimed := map[string]bool{}
	released := false
	for _, ev := range events {
		if agent != "" && marker.ClaimHeldBy(ev.ID, agent) {
			if ev.Verb == marker.KindClaim {
				claimed[ev.ID] = true
			}
			if ev.Verb == marker.KindRelease && claimed[ev.ID] {
				delete(claimed, ev.ID)
				released = true
			}
		} else if ev.Verb == marker.KindClaim && released && slices.Contains(held, ev.ID) {
			return true
		}
	}
	return false
}

// ClaimFindingReader checks findings against the current assignment claim.
// Trackers hydrate hidden claim and release records before checking freshness.
type ClaimFindingReader interface {
	FindingSinceClaim(ref, claimID string) (bool, error)
}

func (b *Issues) FindingSinceClaim(ref, claimID string) (bool, error) {
	is, _, err := b.require(ref)
	if err != nil {
		return false, err
	}
	return tracker.FindingSinceClaim(b.ctx(), b.Tracker, is.Key, claimID)
}

func (u *Umbrella) FindingSinceClaim(ref, claimID string) (bool, error) {
	return viaOwner(u, ref, func(b *Issues, plain string) (bool, error) {
		return b.FindingSinceClaim(plain, claimID)
	})
}
