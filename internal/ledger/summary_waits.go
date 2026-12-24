package ledger

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/l4ci/rota/internal/jsonx"
	"github.com/l4ci/rota/internal/strutil"
	"github.com/l4ci/rota/internal/tracker"
)

const splitRule = "distinct merged PRs that record both ends, %s; a PR missing either end is left out"

// splitDoneToMerged measures done → review start → ready → landing start →
// merged. It starts at the same done as doneToMerged (the latest), and reads
// no anchor before it or out of order, so the four parts never add up to more.
// A review row must be of the landed head, and a bounce between done and
// review leaves the first part out (that wait was rework). Each part counts
// only the PRs that record both its ends, so one unreviewed PR or one old row
// does not blank the round.
func (m *RoundMetrics) splitDoneToMerged(merged map[int]IssueRow, entries []Entry, round int) {
	var toReview, review, toLand, verify []int
	for n, r := range merged {
		var land *Entry
		var reviews []Entry
		for _, e := range entries {
			if p, ok := tracker.PRNumber(e.PR); e.Round != round || !ok || p != n {
				continue
			}
			switch e.Kind {
			case KindGate:
				// A gate run after the merge landed nothing.
				if _, ok := e.StartedAt(); ok && r.MergedAt != nil && !e.TS.After(*r.MergedAt) {
					land = &e
				}
			case KindReview:
				reviews = append(reviews, e)
			}
		}
		done := r.DoneAt
		notBefore := func(t, floor *time.Time) bool { return t != nil && floor != nil && !t.Before(*floor) }
		var reviewStart, ready, start *time.Time
		for _, e := range reviews {
			if land != nil && land.GateSHA() != "" && !strutil.SameSHA(e.GateSHA(), land.GateSHA()) {
				continue
			}
			if notBefore(&e.TS, done) && (reviewStart == nil || e.TS.Before(*reviewStart)) {
				reviewStart = &e.TS
			}
		}
		if land != nil {
			if t, ok := land.ReadyAt(); ok && notBefore(&t, done) && (reviewStart == nil || !t.Before(*reviewStart)) {
				ready = &t
			}
			if t, _ := land.StartedAt(); notBefore(&t, done) && (reviewStart == nil || !t.Before(*reviewStart)) {
				start = &t
			}
		}
		firstDone := done
		if reviewStart != nil && slices.ContainsFunc(entries, func(e Entry) bool {
			return e.Round == round && e.Kind == KindBounce && e.Issue == r.Issue && done != nil && e.TS.After(*done) && !e.TS.After(*reviewStart)
		}) {
			firstDone = nil
		}
		for _, part := range []struct {
			from, to *time.Time
			into     *[]int
		}{{firstDone, reviewStart, &toReview}, {reviewStart, ready, &review}, {ready, start, &toLand}, {start, r.MergedAt, &verify}} {
			if sec, ok := elapsed(part.from, part.to); ok {
				*part.into = append(*part.into, sec)
			}
		}
	}
	part := func(span string, secs []int) LeadTimeMetric {
		out := LeadTimeMetric{Rule: fmt.Sprintf(splitRule, span)}
		if len(secs) == 0 {
			out.Unavailable = "no merged PR records both ends"
		}
		return leadTimes(out, secs)
	}
	m.WaitingForReview = part("done to review start", toReview)
	m.Review = part("review start to ready", review)
	m.WaitingToLand = part("ready to landing start", toLand)
	m.Verify = part("landing start to merge", verify)
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}

// CauseMetric counts the round's bounce rows by cause.
type CauseMetric struct {
	Rule, Unavailable string
	Causes            map[string]int
	// Unrecorded counts the bounce rows with no cause (written before it).
	Unrecorded int
}

func bouncesByCause(entries []Entry, round int) CauseMetric {
	m := CauseMetric{Rule: "round bounce events by recorded cause", Causes: map[string]int{}}
	for _, e := range entries {
		if e.Round != round || e.Kind != KindBounce {
			continue
		}
		if c := e.BounceCause(); c != "" {
			m.Causes[c]++
		} else {
			m.Unrecorded++
		}
	}
	if len(m.Causes) == 0 && m.Unrecorded > 0 {
		m.unavailable("no bounce row records a cause")
	}
	return m
}

func (m *CauseMetric) unavailable(reason string) {
	m.Unavailable, m.Causes, m.Unrecorded = reason, nil, 0
}

func (m CauseMetric) object() *jsonx.Object {
	o := metricFields(m.Rule, m.Unavailable)
	if m.Unavailable != "" {
		o.Set("causes", nil)
		o.Set("unrecorded", nil)
		return o
	}
	causes := jsonx.NewObject()
	for _, c := range sortedKeys(m.Causes) {
		causes.Set(c, m.Causes[c])
	}
	o.Set("causes", causes)
	o.Set("unrecorded", m.Unrecorded)
	return o
}

func (m CauseMetric) text() string {
	v := fmt.Sprintf("unavailable (%s)", m.Unavailable)
	if m.Unavailable == "" {
		var parts []string
		for _, c := range sortedKeys(m.Causes) {
			parts = append(parts, fmt.Sprintf("%s %d", c, m.Causes[c]))
		}
		if m.Unrecorded > 0 {
			parts = append(parts, fmt.Sprintf("unrecorded %d", m.Unrecorded))
		}
		v = strutil.FirstNonEmpty(strings.Join(parts, ", "), "none")
	}
	return fmt.Sprintf("Bounces by cause: %s; rule: %s\n", v, m.Rule)
}
