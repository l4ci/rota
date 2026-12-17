package marker

import (
	"slices"
	"strings"
	"time"

	"github.com/l4ci/rota/internal/stamp"
)

// ClaimComment is one comment as the claim fold reads it.
type ClaimComment struct {
	Body        string
	At          time.Time // zero when the forge did not say
	HistoryOnly bool      // archived claim, rather than a comment still present
}

// ClaimFoldOptions names the storage differences without changing the markers.
type ClaimFoldOptions struct {
	// PresenceHolds keeps present claim comments authoritative even after a
	// release whose deletion failed. Archived claims contribute only history.
	PresenceHolds bool
	OmitZeroTimes bool // tracker reads omit unknown server times
}

// ClaimEvent is a claim or release marker found in a comment.
type ClaimEvent struct {
	Verb string // KindClaim or KindRelease
	ID   string
	Hand bool // a release a person chose to make
	At   time.Time
}

// ClaimState is what one pass over an issue's claim markers says.
type ClaimState struct {
	Events       []ClaimEvent         // every marker, in comment order
	Held         []string             // claim ids with no later release, in claim order
	ClaimedAt    map[string]time.Time // first claim time of each held id; nil when none
	HandReleased []string             // ids whose last marker is a hand release
}

// FoldClaims owns claim state for marker and plain-comment storage. The default
// policy follows the latest marker; options preserve storage-specific authority.
func FoldClaims(comments []ClaimComment, options ClaimFoldOptions) ClaimState {
	var st ClaimState
	if options.PresenceHolds {
		st.ClaimedAt = map[string]time.Time{}
	}
	for _, c := range comments {
		verb, id, ok := ParseClaim(c.Body)
		if !ok {
			continue
		}
		hand := verb == KindRelease && IsHandRelease(c.Body, id)
		st.Events = append(st.Events, ClaimEvent{Verb: verb, ID: id, Hand: hand, At: c.At})
		// Any later marker for an id supersedes an earlier hand release.
		st.HandReleased = slices.DeleteFunc(st.HandReleased, func(h string) bool { return h == id })
		if hand {
			st.HandReleased = append(st.HandReleased, id)
		}
		if verb == KindClaim {
			if options.PresenceHolds && c.HistoryOnly {
				continue
			}
			if !slices.Contains(st.Held, id) {
				st.Held = append(st.Held, id)
				if st.ClaimedAt == nil {
					st.ClaimedAt = map[string]time.Time{}
				}
				if !options.OmitZeroTimes || !c.At.IsZero() {
					st.ClaimedAt[id] = c.At
				}
			}
		} else if i := slices.Index(st.Held, id); !options.PresenceHolds && i >= 0 {
			st.Held = slices.Delete(st.Held, i, i+1)
			delete(st.ClaimedAt, id)
		}
	}
	if options.PresenceHolds {
		st.HandReleased = slices.DeleteFunc(st.HandReleased, func(id string) bool { return slices.Contains(st.Held, id) })
	}
	return st
}

// ClaimHistory retains the server identity and time of a plain claim comment
// before its release deletes it. It rides on the release, never on visible
// claim text. The original comment id preserves ordering when times tie.
func ClaimHistory(id string, at time.Time, commentID string) string {
	return Line("claim-history", id, stamp.FormatNano(at), commentID)
}

// ParseClaimHistory reads a release's archived claim, when it names that same
// holder. A bare release is not evidence that a claim ever existed.
func ParseClaimHistory(body string) (id string, at time.Time, commentID string, ok bool) {
	verb, holder, release := ParseClaim(body)
	if !release || verb != KindRelease {
		return
	}
	for _, line := range strings.Split(body, "\n") {
		words := strings.Fields(line)
		if len(words) != 6 || words[0] != "<!--" || words[1] != "rota:claim-history" || words[2] != holder || words[5] != "-->" {
			continue
		}
		parsed := stamp.ParseNano(words[3])
		if parsed.IsZero() {
			continue
		}
		return holder, parsed, words[4], true
	}
	return
}
