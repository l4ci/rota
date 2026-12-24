package ledger

import (
	"fmt"
	"strconv"
	"strings"
	"testing"

	"github.com/l4ci/rota/internal/jsonx"
	"github.com/l4ci/rota/internal/stamp"
)

// landed is one merged PR with a done, review start and landing row.
func landed(issue, pr string, detail *jsonx.Object, review bool) []Entry {
	es := []Entry{
		{TS: at(0), Round: 2, Kind: KindAssign, Issue: issue, Slot: issue},
		{TS: at(10), Round: 2, Kind: KindDone, Issue: issue, Slot: issue, PR: pr},
	}
	if review {
		es = append(es, Entry{TS: at(13), Round: 2, Kind: "review", Issue: issue, Slot: issue, PR: pr, Detail: jsonx.Obj("sha", "abcdef0123456789")})
	}
	return append(es,
		Entry{TS: at(30), Round: 2, Kind: KindGate, Issue: issue, Slot: issue, PR: pr, Detail: detail},
		Entry{TS: at(30), Round: 2, Kind: KindMerge, Issue: issue, Slot: issue, PR: pr})
}

func TestSummarySplitsDoneToMerged(t *testing.T) {
	d := jsonx.Obj("verdict", "pass", "sha", "abcdef0", "startedAt", stamp.Format(at(25)), "readyAt", stamp.Format(at(20)))
	s := Fold(landed("12", "#7", d, true), nil, 2)
	for name, want := range map[string]int{"waitingForReview": 180, "review": 420, "waitingToLand": 300, "verify": 300} {
		metricValue(t, metricObject(t, s, name), "medianSeconds", want)
	}
	for _, want := range []string{"waiting for review", "waiting to land"} {
		if !strings.Contains(strings.ToLower(s.Text()), want) {
			t.Errorf("text misses %q:\n%s", want, s.Text())
		}
	}
}

// Rows written before the new fields load, and their metrics read unavailable.
func TestSummaryOldRowsReadUnavailable(t *testing.T) {
	es := landed("12", "#7", jsonx.Obj("verdict", "pass"), false)
	es = append(es, Entry{TS: at(11), Round: 2, Kind: KindBounce, Issue: "12", Detail: jsonx.Obj("count", 1)})
	s := Fold(es, nil, 2)
	for _, name := range []string{"waitingForReview", "review", "waitingToLand", "verify", "bouncesByCause"} {
		m := metricObject(t, s, name)
		if jsonx.Str(m, "unavailable") == "" {
			t.Errorf("%s is not unavailable: %v", name, m)
		}
		if v, _ := m.Get("medianSeconds"); v != nil {
			t.Errorf("%s medianSeconds = %v, want null", name, v)
		}
	}
}

func TestSummaryBouncesByCause(t *testing.T) {
	es := []Entry{
		{TS: at(1), Round: 2, Kind: KindBounce, Issue: "12", Detail: jsonx.Obj("cause", "review-verdict")},
		{TS: at(2), Round: 2, Kind: KindBounce, Issue: "13", Detail: jsonx.Obj("cause", "review-verdict")},
		{TS: at(3), Round: 2, Kind: KindBounce, Issue: "14", Detail: jsonx.Obj("cause", "review-comments")},
		{TS: at(4), Round: 2, Kind: KindBounce, Issue: "15", Detail: jsonx.Obj("count", 1)},
	}
	s := Fold(es, nil, 2)
	m := metricObject(t, s, "bouncesByCause")
	v, _ := m.Get("causes")
	causes, ok := v.(*jsonx.Object)
	if !ok {
		t.Fatalf("no causes: %v", m)
	}
	metricValue(t, causes, "review-verdict", 2)
	metricValue(t, causes, "review-comments", 1)
	metricValue(t, m, "unrecorded", 1)
	if !strings.Contains(s.Text(), "review-verdict 2") {
		t.Errorf("text misses the causes:\n%s", s.Text())
	}
}

// Review and hold rows are events of a PR, not assignments.
func TestSummaryReviewAndHoldRowsOpenNoIssueRow(t *testing.T) {
	s := Fold([]Entry{
		{TS: at(1), Round: 2, Kind: "review", PR: "#9"},
		{TS: at(2), Round: 2, Kind: "hold", PR: "#9"},
	}, nil, 2)
	if len(s.Issues) != 0 {
		t.Errorf("rows %+v", s.Issues)
	}
}

// A gate run on an already merged PR landed nothing.
func TestSummaryIgnoresALandingAfterTheMerge(t *testing.T) {
	d := jsonx.Obj("sha", "abcdef0", "startedAt", stamp.Format(at(25)), "readyAt", stamp.Format(at(20)))
	late := jsonx.Obj("sha", "abcdef0", "startedAt", stamp.Format(at(90)))
	es := append(landed("12", "#7", d, true), Entry{TS: at(95), Round: 2, Kind: KindGate, Issue: "12", PR: "#7", Detail: late})
	s := Fold(es, nil, 2)
	metricValue(t, metricObject(t, s, "waitingToLand"), "medianSeconds", 300)
	metricValue(t, metricObject(t, s, "verify"), "medianSeconds", 300)
}

// A bounce between the done and the review makes that wait rework.
func TestSummaryDoesNotPairADoneFromBeforeABounce(t *testing.T) {
	es := []Entry{
		{TS: at(0), Round: 2, Kind: KindAssign, Issue: "12", Slot: "ben"},
		{TS: at(10), Round: 2, Kind: KindDone, Issue: "12", Slot: "ben", PR: "#7"},
		{TS: at(20), Round: 2, Kind: KindBounce, Issue: "12"},
		{TS: at(38), Round: 2, Kind: KindReview, PR: "#7", Detail: jsonx.Obj("sha", "abcdef0")},
		{TS: at(55), Round: 2, Kind: KindGate, Issue: "12", PR: "#7", Detail: jsonx.Obj("sha", "abcdef0", "startedAt", stamp.Format(at(55)), "readyAt", stamp.Format(at(50)))},
		{TS: at(60), Round: 2, Kind: KindMerge, Issue: "12", PR: "#7"},
	}
	s := Fold(es, nil, 2)
	total := 0.0
	for _, name := range []string{"waitingForReview", "review", "waitingToLand", "verify"} {
		if v, ok := metricObject(t, s, name).Get("medianSeconds"); ok && v != nil {
			n, _ := strconv.ParseFloat(fmt.Sprint(v), 64)
			total += n
		}
	}
	whole, _ := metricObject(t, s, "doneToMerged").Get("medianSeconds")
	if n, _ := strconv.ParseFloat(fmt.Sprint(whole), 64); total > n {
		t.Errorf("parts add up to %v, done to merged is %v", total, n)
	}
}

func TestSummaryLeavesReworkOutOfWaitingForReview(t *testing.T) {
	es := []Entry{
		{TS: at(10), Round: 2, Kind: KindDone, Issue: "12", Slot: "ben", PR: "#7"},
		{TS: at(20), Round: 2, Kind: KindBounce, Issue: "12"},
		{TS: at(38), Round: 2, Kind: KindReview, PR: "#7", Detail: jsonx.Obj("sha", "abcdef0")},
		{TS: at(60), Round: 2, Kind: KindMerge, Issue: "12", PR: "#7"},
	}
	m := metricObject(t, Fold(es, nil, 2), "waitingForReview")
	if jsonx.Str(m, "unavailable") == "" {
		t.Errorf("rework counted as waiting for review: %v", m)
	}
}
