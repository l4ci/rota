package verdict

import "slices"

// Each wider set extends the narrower one. A review kind is declared once;
// the differences between coverage, bounce judging and readiness stay explicit.
var (
	coreReviewKinds      = []string{ReviewSpec, ReviewQuality}
	bounceReviewKinds    = append(append(slices.Clone(coreReviewKinds), ReviewCross), LensKinds...)
	readinessReviewKinds = append(slices.Clone(bounceReviewKinds), SecondOpinion)

	// The cross-and-lens remainders the relay rule reads across heads, where the
	// effective review stands in for the core kinds. Named by IsCoreReview, so
	// no caller slices a set by length.
	relayNonCoreKinds          = nonCore(bounceReviewKinds)
	relayNonCoreReadinessKinds = nonCore(readinessReviewKinds)
)

func nonCore(kinds []string) []string {
	return slices.DeleteFunc(slices.Clone(kinds), IsCoreReview)
}

// IsCoreReview reports whether kind is one of the core reviews (spec, quality).
func IsCoreReview(kind string) bool { return slices.Contains(coreReviewKinds, kind) }

// CoreReviewsAtHead returns spec and quality coverage at head, applying the
// local-over-recovered-report precedence shared by review and readiness.
func CoreReviewsAtHead(records []Record, head string) []Record {
	return latestAtHead(ForHead(records, head), coreReviewKinds, head)
}

// ReadinessReviewsAtHead returns the current-head prerequisites that date merge
// readiness: core reviews, cross-harness review, lenses and second opinion.
// QA and behaviour do not date readiness. Recovered reports obey ForHead.
func ReadinessReviewsAtHead(records []Record, head string) []Record {
	return latestAtHead(ForHead(records, head), readinessReviewKinds, head)
}

// BounceReviewsAtHead returns the reviews that judge whether a bounce has
// findings to relay: core reviews, cross-harness review and lenses. Second
// opinion is excluded. Recovered reports obey ForHead, as they do at the gate.
func BounceReviewsAtHead(records []Record, head string) []Record {
	return latestAtHead(ForHead(records, head), bounceReviewKinds, head)
}

// LatestBranchRecords returns one latest record per branch kind in display
// order, for show: it includes stale records and labels them. Report delivery
// uses DeliveryBranchRecords, which also keeps each cross harness.
func LatestBranchRecords(records []Record) []Record {
	return latestRecords(records, BranchKinds)
}

// Select the latest record first, then test its head: a newer stale local
// record supersedes an older current-head record of the same kind.
func latestAtHead(records []Record, kinds []string, head string) []Record {
	return slices.DeleteFunc(latestPerHarness(records, kinds, head), func(r Record) bool { return !AtHead(r, head) })
}

func latestRecords(records []Record, kinds []string) []Record {
	var out []Record
	for _, kind := range kinds {
		if r, ok := Latest(records, kind); ok {
			out = append(out, r)
		}
	}
	return out
}

// latestPerHarness is latestRecords for the records at head, except a
// review-cross kind yields the newest record AT head of each harness: a newer
// record from one harness, or from the same harness at another commit, must not
// hide a FAIL at head (#3328). Records without a harness count as one. Across
// heads (the relay rule, failingRecords without AtHead) a newer cross record clears an older
// one, so that path keeps latestRecords.
func latestPerHarness(records []Record, kinds []string, head string) []Record {
	var out []Record
	for _, kind := range kinds {
		if kind != ReviewCross {
			if r, ok := Latest(records, kind); ok {
				out = append(out, r)
			}
			continue
		}
		out = append(out, latestCross(records, func(r Record) bool { return AtHead(r, head) })...)
	}
	return out
}

// DeliveryBranchRecords returns the records report delivery posts: the latest
// of each branch kind, except review-cross keeps the newest record of every
// harness, since each harness has its own durable report (#3328, #5256).
func DeliveryBranchRecords(records []Record) []Record {
	var out []Record
	for _, kind := range BranchKinds {
		if kind != ReviewCross {
			if r, ok := Latest(records, kind); ok {
				out = append(out, r)
			}
			continue
		}
		cross := latestCross(records, nil)
		// Oldest first: a first post creates comments in this order, and
		// recovery reads comment order as recency (CrossAtBy takes the newest).
		slices.Reverse(cross)
		out = append(out, cross...)
	}
	// A recovered report is a read-only cache, never a pending local write.
	// Filter after selecting the latest records so older local versions stay
	// superseded even when a different machine published the newest verdict.
	out = slices.DeleteFunc(out, func(r Record) bool { return r.FromReport })
	// Only an explicit pair selected for both axes is delivered together.
	// A later independent review breaks the pair and remains independent.
	var spec, quality *Record
	for i := range out {
		if out[i].Kind == ReviewSpec {
			spec = &out[i]
		}
		if out[i].Kind == ReviewQuality {
			quality = &out[i]
		}
	}
	paired := spec != nil && quality != nil && spec.Joint != "" && spec.Joint == quality.Joint && spec.Sha == quality.Sha
	out = slices.DeleteFunc(out, func(r Record) bool { return paired && r.Kind == ReviewQuality })
	if !paired {
		for i := range out {
			out[i].Joint = ""
		}
	}

	return out
}

// latestCross keeps each harness's newest accepted cross record, newest first.
// A nil accept includes every head; rejected records do not supersede matches.
func latestCross(records []Record, accept func(Record) bool) []Record {
	var out []Record
	seen := map[string]bool{}
	for i := len(records) - 1; i >= 0; i-- {
		if r := records[i]; r.Kind == ReviewCross && !seen[r.Harness] && (accept == nil || accept(r)) {
			seen[r.Harness] = true
			out = append(out, r)
		}
	}
	return out
}
