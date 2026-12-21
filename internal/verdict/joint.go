package verdict

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
)

// ReviewCombined is an explicit producer/report kind, stored as two core axes.
const ReviewCombined = "review-combined"

// jointIdentity is stable across retries of the same explicitly combined input.
func jointIdentity(r Record) string {
	r.Kind, r.RecordedAt, r.Combined, r.Joint = "", "", "", ""
	raw, _ := json.Marshal(r)
	return fmt.Sprintf("%x", sha256.Sum256(raw))
}

// AddCombinedBranch saves the pair under one lock and one atomic file write.
// A process interruption therefore leaves either the old store or both axes.
func AddCombinedBranch(root, key string, r Record) (Record, error) {
	r.Joint = jointIdentity(r)
	err := update(root, func(s *Store) {
		list := s.Branches[key]
		for _, kind := range coreReviewKinds {
			r.Kind = kind
			// Both axes are being replaced with this verdict together.
			// An older partner must not taint either stored Combined value.
			r = combine(nil, r)
			list = appendCapped(list, r)
		}
		s.Branches[key] = list
	})
	return r, err
}
