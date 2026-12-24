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
// merged. The landed head picks the review row, and the last done before it
// starts the wait. Each part counts only the PRs that record both its ends, so
// one unreviewed PR or one old row does not blank the round.
func (m *RoundMetrics) splitDoneToMerged(merged map[int]IssueRow, entries []Entry, round int) {
	var toReview, review, toLand, verify []int
	for n, r := range merged {
		var land *Entry
		var reviews, dones []Entry
		for _, e := range entries {
			if p, ok := tracker.PRNumber(e.PR); e.Round != round || !ok || p != n {
				continue
			}
			switch e.Kind {
			case KindGate:
				if _, ok := e.StartedAt(); ok {
					land = &e // the last landing that records its start is the one that merged
				}
			case KindReview:
				reviews = append(reviews, e)
			case KindDone:
				dones = append(dones, e)
			}
		}
		var reviewStart, done, ready, start *time.Time
		for _, e := range reviews {
			if land != nil && land.GateSHA() != "" && !strutil.SameSHA(e.GateSHA(), land.GateSHA()) {
				continue
			}
			if reviewStart == nil || e.TS.Before(*reviewStart) {
				reviewStart = &e.TS
			}
		}
		for _, e := range dones {
			if reviewStart != nil && !e.TS.After(*reviewStart) && (done == nil || e.TS.After(*done)) {
				done = &e.TS
			}
		}
		if land != nil {
			if t, ok := land.ReadyAt(); ok {
				ready = &t
			}
			t, _ := land.StartedAt()
			start = &t
		}
		for _, part := range []struct {
			from, to *time.Time
			into     *[]int
		}{{done, reviewStart, &toReview}, {reviewStart, ready, &review}, {ready, start, &toLand}, {start, r.MergedAt, &verify}} {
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
