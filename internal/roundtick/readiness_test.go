package roundtick

import (
	"errors"
	"github.com/l4ci/rota/internal/ledger"
	"testing"
	"time"

	"github.com/l4ci/rota/internal/landing"
	"github.com/l4ci/rota/internal/verdict"
	"github.com/l4ci/rota/internal/worker"
)

func TestReadinessOf(t *testing.T) {
	const head = "bbbbbbb1234"
	at := time.Date(2026, 10, 30, 9, 0, 0, 0, time.UTC)
	done := at.Add(-time.Hour)
	rec := func(kind, v, sha string) verdict.Record {
		return verdict.Record{Kind: kind, Verdict: v, Sha: sha, RecordedAt: at.Format(time.RFC3339)}
	}
	blocking := verdict.Finding{Severity: "major", Title: "x"}
	for name, tc := range map[string]struct {
		in   ReadinessInput
		want Readiness
	}{
		"head-matched review": {
			ReadinessInput{Head: head, PR: "#7", Records: []verdict.Record{rec(verdict.ReviewSpec, verdict.Pass, head)}},
			Readiness{Ready: true, Since: at}},
		"review of a previous head": {
			ReadinessInput{Head: head, PR: "#7", Records: []verdict.Record{rec(verdict.ReviewSpec, verdict.Pass, "aaaaaaa")}},
			Readiness{}},
		"no review": {ReadinessInput{Head: head, PR: "#7"}, Readiness{}},
		"unresolved head": {
			ReadinessInput{PR: "#7", Records: []verdict.Record{rec(verdict.ReviewSpec, verdict.Pass, head)}},
			Readiness{}},
		"blocking finding": {
			ReadinessInput{Head: head, PR: "#7", Records: []verdict.Record{
				{Kind: verdict.ReviewQuality, Verdict: verdict.Concerns, Sha: head, Findings: []verdict.Finding{blocking}}}},
			Readiness{}},
		"held on its head": {
			ReadinessInput{Head: head, PR: "#7", Names: []string{"w1"},
				State:   State{Held: map[string]string{"w1": "verify-failed"}},
				Records: []verdict.Record{rec(verdict.ReviewSpec, verdict.Pass, head)}},
			Readiness{}},
		"sent back, not pushed to": {
			ReadinessInput{Head: head, PR: "#7", BounceHead: "bbbbbbb",
				Records: []verdict.Record{rec(verdict.ReviewSpec, verdict.Pass, head)}},
			Readiness{}},
		"review off dates from done": {
			ReadinessInput{Head: head, PR: "#7", ReviewOff: true, DoneAt: done}, Readiness{Ready: true, Since: done}},
		"review off, no date is immediate": {
			ReadinessInput{Head: head, PR: "#7", ReviewOff: true}, Readiness{Ready: true, Immediate: true}},
		"review off still blocked": {
			ReadinessInput{Head: head, PR: "#7", ReviewOff: true, Records: []verdict.Record{rec(verdict.ReviewSpec, verdict.Fail, head)}},
			Readiness{}},
	} {
		t.Run(name, func(t *testing.T) {
			if got := ReadinessOf(tc.in); got != tc.want {
				t.Errorf("got %+v want %+v", got, tc.want)
			}
		})
	}
}

// The tick asks verdict.BlockingGate, which the verdict seam tests cover;
// this pins only the wiring: review:none lets a stale cross FAIL through (#3479).
func TestReadinessStaleCrossFail(t *testing.T) {
	const head = "bbbbbbb1234"
	stale := verdict.Record{Kind: verdict.ReviewCross, Verdict: verdict.Fail, Sha: "aaaaaaa", RecordedAt: "2026-10-30T09:00:00Z"}
	for _, none := range []bool{true, false} {
		in := ReadinessInput{Head: head, PR: "#7", ReviewOff: true, Records: []verdict.Record{stale}, CrossNone: func() bool { return none }}
		if got := ReadinessOf(in).Ready; got != none {
			t.Errorf("review:none %v: ready = %v, want %v", none, got, none)
		}
	}
}

type fakeBounces struct {
	head     string
	countErr error
}

func (f fakeBounces) Count(string) (int, string, error) { return 0, f.head, f.countErr }
func (fakeBounces) Record(*landing.RoundMemo, string, string, ledger.BounceFacts, int) (worker.BounceRecord, error) {
	return worker.BounceRecord{}, nil
}
func (fakeBounces) Clear(string) error { return nil }

// A failed policy, fill, store or bounce-count read holds the PR and reports
// the error, since the zero fallback could otherwise let a PR merge that the
// real value would have held (#5444).
func TestReadinessReadsHoldOnFailedRead(t *testing.T) {
	const head = "bbbbbbb1234"
	at := time.Date(2026, 10, 30, 9, 0, 0, 0, time.UTC)
	pr := ReadinessPR{Head: head, PR: "#7", Target: "w1", Issue: "7",
		Records: []verdict.Record{{Kind: verdict.ReviewSpec, Verdict: verdict.Pass, Sha: head, RecordedAt: at.Format(time.RFC3339)}}}
	boom := errors.New("boom")
	ok := ReadinessReads{Store: fakeBounces{}}
	if got, err := ok.Of(pr); err != nil || !got.Ready {
		t.Fatalf("clean reads: got %+v, %v; want ready", got, err)
	}
	for name, reads := range map[string]ReadinessReads{
		"policy": {Store: fakeBounces{}, PolicyErr: boom},
		"fill":   {Store: fakeBounces{}, FillErr: boom},
		"store":  {StoreErr: boom},
		"count":  {Store: fakeBounces{countErr: boom}},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := reads.Of(pr)
			if got.Ready {
				t.Errorf("PR ready despite a failed %s read", name)
			}
			if !errors.Is(err, boom) {
				t.Errorf("err = %v, want it to wrap the read error", err)
			}
		})
	}
}

func TestReadinessConcernsHold(t *testing.T) {
	for _, off := range []bool{false, true} {
		r := verdict.Record{Kind: verdict.ReviewSpec, Verdict: verdict.Concerns, Sha: "aaaaaaa", Hold: true}
		in := ReadinessInput{Head: "aaaaaaa", PR: "#7", ReviewOff: off, Records: []verdict.Record{r}}
		if ReadinessOf(in).Ready {
			t.Fatalf("reviewOff=%v: held PR ready", off)
		}
		in.Records[0].Hold = false
		if !ReadinessOf(in).Ready {
			t.Fatalf("reviewOff=%v: plain CONCERNS stopped landing", off)
		}
	}
}
