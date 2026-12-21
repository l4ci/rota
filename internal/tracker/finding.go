package tracker

import (
	"context"
	"slices"

	"github.com/l4ci/rota/internal/marker"
)

// FindingSinceClaim reads hydrated comments and requires a finding in the
// current holder's uninterrupted claim. Releases also invalidate a claim
// whose deletion failed, so a partially rolled-back assignment cannot count.
func FindingSinceClaim(ctx context.Context, tr interface {
	ClaimReader
	Comments(context.Context, IssueKey) ([]Comment, error)
}, key IssueKey, claimID string) (bool, error) {
	cs, err := tr.Comments(ctx, key)
	if err != nil {
		return false, err
	}
	cs = slices.Clone(cs)
	sortClaimComments(cs)
	// Fold ownership and findings from exactly the same history. A second
	// read could cross a release and reassignment with the same claim ID.
	_, plain := tr.(ClaimStore)
	var st ClaimState
	if plain {
		st = plainClaimState(cs)
	} else {
		st = markerClaimState(cs)
	}
	if claimID == "" || len(st.Held) != 1 || st.Held[0] != claimID {
		return false, nil
	}
	active, found := false, false
	for _, c := range cs {
		verb, id, ok := marker.ParseClaim(c.Body)
		if plain {
			if got, present := claimOf(c.Body); present {
				verb, id, ok = marker.KindClaim, got, true
			} else if verb == marker.KindClaim {
				ok = false
			}
		}
		if ok && id == claimID {
			if verb == marker.KindRelease {
				active, found = false, false
			} else if !active {
				active, found = true, false
			}
		}
		if kind, _, ok := marker.ParseComment(c.Body); ok && kind == "finding" && active {
			found = true
		}
	}
	return active && found, nil
}
