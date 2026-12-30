package roundtick

import (
	"context"
	"errors"
	"fmt"
	"github.com/l4ci/rota/internal/landing"
	"github.com/l4ci/rota/internal/round"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/l4ci/rota/internal/blockedby"
	"github.com/l4ci/rota/internal/exitcode"
	"github.com/l4ci/rota/internal/tracker"
	"github.com/l4ci/rota/internal/verdict"
	"github.com/l4ci/rota/internal/worker"
)

func TestTickReviewRelaysAndSkipsTheMerge(t *testing.T) {
	f := &fake{slots: []Slot{
		{Name: "ben", State: "done", Issue: "#1", PR: "u/1"},
		{Name: "dana", State: "done", Issue: "#2", PR: "u/2"},
	}}
	e := f.env()
	e.ReviewLoop = func(_ context.Context, s Slot) ReviewOutcome {
		if s.Name == "ben" {
			return ReviewOutcome{Relayed: true, Detail: "2 item(s), bounce 1"}
		}
		return ReviewOutcome{}
	}
	r, err := Run(context.Background(), e)
	if err != nil {
		t.Fatal(err)
	}
	if len(f.gated) != 1 || f.gated[0] != "main:dana" {
		t.Fatalf("only the slot without review input merges, gated %v", f.gated)
	}
	if !slices.Contains(f.audit, "review-relay ben") {
		t.Fatalf("audit %v", f.audit)
	}
	if len(r.NeedsYou) != 0 {
		t.Fatalf("a relayed slot needs nobody: %+v", r.NeedsYou)
	}
}

func TestTickHeldReviewNeedsYouAndIsNotMerged(t *testing.T) {
	f := &fake{slots: []Slot{{Name: "ben", State: "done", Issue: "#1", PR: "u/1"}}}
	e := f.env()
	e.ReviewLoop = func(context.Context, Slot) ReviewOutcome {
		return ReviewOutcome{Pending: true, Hold: true, Detail: "1 from rev"}
	}
	r, err := Run(context.Background(), e)
	if err != nil {
		t.Fatal(err)
	}
	if len(f.gated) != 0 || len(f.trained) != 0 {
		t.Fatalf("merged a held PR: %v %v", f.gated, f.trained)
	}
	if len(r.NeedsYou) != 1 || r.NeedsYou[0].Kind != "review" || r.NeedsYou[0].Target != "ben" || len(r.New) != 1 {
		t.Fatalf("needs-you %+v new %+v", r.NeedsYou, r.New)
	}
}

func TestTickWithoutReviewLoopMergesAsBefore(t *testing.T) {
	f := &fake{slots: []Slot{{Name: "ben", State: "done", Issue: "#1", PR: "u/1"}}}
	if _, err := Run(context.Background(), f.env()); err != nil || len(f.gated) != 1 {
		t.Fatalf("gated %v %v", f.gated, err)
	}
}

// Under manual the review is a report: the tick lists it and the gate runs as
// before, so an unmarked PR comment never stalls the autopilot.
func TestTickManualPendingReviewStillGates(t *testing.T) {
	f := &fake{slots: []Slot{{Name: "ben", State: "done", Issue: "#1", PR: "u/1"}}}
	e := f.env()
	e.ReviewLoop = func(context.Context, Slot) ReviewOutcome {
		return ReviewOutcome{Pending: true, Detail: "1 from rev"}
	}
	r, err := Run(context.Background(), e)
	if err != nil {
		t.Fatal(err)
	}
	if len(f.gated) != 1 || f.gated[0] != "main:ben" {
		t.Fatalf("manual review input blocked the merge: gated %v", f.gated)
	}
	if len(r.NeedsYou) != 1 || r.NeedsYou[0].Kind != "review" || r.NeedsYou[0].Target != "ben" {
		t.Fatalf("needs-you %+v", r.NeedsYou)
	}
}

// A held slot with no Pending outcome (a failed poll) is not merged and adds
// no item: the caller already warned.
func TestTickHeldWithoutPendingIsSilent(t *testing.T) {
	f := &fake{slots: []Slot{{Name: "ben", State: "done", Issue: "#1", PR: "u/1"}}}
	e := f.env()
	e.ReviewLoop = func(context.Context, Slot) ReviewOutcome { return ReviewOutcome{Hold: true} }
	r, err := Run(context.Background(), e)
	if err != nil {
		t.Fatal(err)
	}
	if len(f.gated) != 0 || len(f.trained) != 0 || len(r.NeedsYou) != 0 {
		t.Fatalf("merged %v %v or reported %+v", f.gated, f.trained, r.NeedsYou)
	}
}

// #3324: a tick whose review read fails holds the slot without an item. The
// item it reported before is still there, so it must not read as new on the
// tick after, nor in the next watch run.
func TestTickHeldReviewKeepsTheReportedItemQuiet(t *testing.T) {
	f := &fake{slots: []Slot{{Name: "ben", State: "done", Issue: "#1", PR: "u/1"}}}
	failRead := false
	e := f.env()
	e.ReviewLoop = func(context.Context, Slot) ReviewOutcome { return ReviewOutcome{Hold: failRead} }
	e.AwaitingReview = func(context.Context, Slot, string) (string, string) {
		return "waiting for a verdict", "awaiting-review"
	}
	r1, err := Run(context.Background(), e)
	if err != nil || len(r1.New) != 1 {
		t.Fatalf("first tick: %v %+v", err, r1.New)
	}
	failRead = true
	e.Reported = r1.Reported
	r2, err := Run(context.Background(), e)
	if err != nil || len(r2.New) != 0 {
		t.Fatalf("held tick: %v %+v", err, r2.New)
	}
	failRead = false
	e.Reported = r2.Reported
	r3, err := Run(context.Background(), e)
	if err != nil || len(r3.New) != 0 {
		t.Fatalf("tick after the hold: %v new %+v, want the same item quiet", err, r3.New)
	}
}

// A second batch on a slot whose first is still pending is news once. A tick
// that repeats a batch, or could not read the input, does not make it new again.
func TestTickReportsEachReviewBatchOnce(t *testing.T) {
	first := ReviewOutcome{Pending: true, Detail: "1 from rev", Batch: "b1"}
	second := ReviewOutcome{Pending: true, Detail: "2 from rev", Batch: "b2"}
	for _, tc := range []struct {
		name   string
		failed ReviewOutcome
	}{
		{"manual", ReviewOutcome{Unread: true}},
		{"auto", ReviewOutcome{Unread: true, Hold: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var reported map[string]bool
			for i, step := range []struct {
				out  ReviewOutcome
				news bool
			}{
				{first, true}, {first, false}, {tc.failed, false}, {first, false},
				{second, true}, {second, false}, {tc.failed, false}, {second, false},
			} {
				f := &fake{slots: []Slot{{Name: "ben", State: "done", Issue: "#1", PR: "u/1"}}}
				e := f.env()
				e.Reported = reported
				e.ReviewLoop = func(context.Context, Slot) ReviewOutcome { return step.out }
				r, err := Run(context.Background(), e)
				if err != nil {
					t.Fatal(err)
				}
				reported = r.Reported
				if got := len(r.New) == 1 && r.New[0].Kind == "review"; got != step.news || !step.news && len(r.New) != 0 {
					t.Fatalf("tick %d (%+v): new %+v, want news %v", i+1, step.out, r.New, step.news)
				}
			}
		})
	}
}

func reviewSrc(auto bool) (ReviewSources, *[]string) {
	var warned []string
	return ReviewSources{
		Slot: "nia", PR: "u/9", Auto: auto, MaxBounces: "3",
		Warn: func(f string, a ...any) { warned = append(warned, fmt.Sprintf(f, a...)) },
	}, &warned
}

func TestReviewStepManual(t *testing.T) {
	boom := errors.New("boom")
	for _, tc := range []struct {
		name    string
		summary string
		err     error
		want    ReviewOutcome
		warned  bool
	}{
		{name: "nothing waiting", want: ReviewOutcome{}},
		{name: "reports without holding", summary: "1 from rev u/9", want: ReviewOutcome{Pending: true, Detail: "1 from rev u/9", Batch: "b1"}},
		{name: "poll failure holds nothing", err: boom, want: ReviewOutcome{Unread: true}, warned: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, warned := reviewSrc(false)
			s.Poll = func(context.Context) (string, string, error) { return tc.summary, tc.want.Batch, tc.err }
			if got := ReviewStep(context.Background(), s); got != tc.want {
				t.Fatalf("got %+v want %+v", got, tc.want)
			}
			if (len(*warned) > 0) != tc.warned {
				t.Fatalf("warned %v", *warned)
			}
		})
	}
}

// reviewFake is the forge side of PendingSummary: a PR in one state with the
// given notes waiting on it.
type reviewFake struct {
	state   string
	head    string
	viewErr error
	notes   []tracker.Comment
}

func (f reviewFake) MRNotes(context.Context, int) ([]tracker.Comment, error) { return f.notes, nil }
func (f reviewFake) Reviews(context.Context, int) ([]tracker.Review, error)  { return nil, nil }
func (f reviewFake) PRView(context.Context, int) (tracker.PRInfo, error) {
	return tracker.PRInfo{State: f.state, HeadSHA: f.head}, f.viewErr
}

func TestPendingSummary(t *testing.T) {
	boom := errors.New("boom")
	at := time.Date(2026, 10, 8, 10, 0, 0, 0, time.UTC)
	note := []tracker.Comment{{ID: "1", Author: "rev", Body: "please rename x", CreatedAt: at}}
	slot := worker.NewSlot("nia", "nia/9-x", "", "main", "")
	slot.SetPR("https://github.com/o/r/pull/9")
	noPR := worker.NewSlot("nia", "nia/9-x", "", "main", "")
	for _, tc := range []struct {
		name string
		f    reviewFake
		s    *worker.Slot
		want string
		err  error
	}{
		{name: "open with input", f: reviewFake{state: "OPEN", notes: note}, s: slot, want: "1 from rev https://github.com/o/r/pull/9"},
		{name: "state case is ignored", f: reviewFake{state: "open", notes: note}, s: slot, want: "1 from rev https://github.com/o/r/pull/9"},
		{name: "open and quiet", f: reviewFake{state: "OPEN"}, s: slot},
		{name: "merged pr", f: reviewFake{state: "MERGED", notes: note}, s: slot},
		{name: "closed pr", f: reviewFake{state: "CLOSED", notes: note}, s: slot},
		{name: "slot gone", f: reviewFake{state: "OPEN", notes: note}},
		{name: "view failure", f: reviewFake{viewErr: boom, notes: note}, s: slot, err: boom},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, _, err := PendingSummary(context.Background(), tc.f, tc.s, nil, at)
			if got != tc.want || !errors.Is(err, tc.err) {
				t.Fatalf("got %q, %v want %q, %v", got, err, tc.want, tc.err)
			}
		})
	}
	// A slot without a PR is not polled for review input.
	if got, _, _ := PendingSummary(context.Background(), reviewFake{state: "OPEN", notes: note}, noPR, nil, at); got != "" {
		t.Fatalf("slot without a PR reported %q", got)
	}
}

func TestReviewStepAuto(t *testing.T) {
	boom := errors.New("boom")
	for _, tc := range []struct {
		name   string
		setup  error
		res    RelayResult
		err    error
		want   ReviewOutcome
		warned bool
	}{
		{name: "nothing", res: RelayResult{Nothing: true}, want: ReviewOutcome{}},
		{name: "relayed", res: RelayResult{Items: 2, Bounces: 1}, want: ReviewOutcome{Relayed: true, Detail: "2 item(s), bounce 1 of 3 u/9"}},
		{name: "at the cap", res: RelayResult{Items: 2, AtCap: true, Batch: "b1"}, err: boom, want: ReviewOutcome{Pending: true, Hold: true, Batch: "b1", Detail: "2 item(s) waiting on u/9; the item is at the bounce cap"}},
		{name: "poll failed", err: boom, want: ReviewOutcome{Hold: true, Unread: true}, warned: true},
		{name: "setup failed", setup: boom, want: ReviewOutcome{Hold: true, Unread: true}, warned: true},
		{name: "relay refused", res: RelayResult{Items: 1, Batch: "b1"}, err: boom, want: ReviewOutcome{Pending: true, Hold: true, Batch: "b1", Detail: "1 item(s) not relayed u/9: run `rota round review-relay nia` for the error"}, warned: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, warned := reviewSrc(true)
			s.SetupErr = tc.setup
			s.Relay = func(context.Context) (RelayResult, error) { return tc.res, tc.err }
			got := ReviewStep(context.Background(), s)
			if got != tc.want {
				t.Fatalf("got %+v want %+v", got, tc.want)
			}
			if (len(*warned) > 0) != tc.warned {
				t.Fatalf("warned %v", *warned)
			}
		})
	}
}

// A done slot whose head has no review verdicts is not gated: the gate would
// call a fresh done "stale" before it asked for the verdicts (#2072). The
// slot is reported as waiting for review and the next tick looks again.
func TestTickDoneSlotWithoutReviewVerdictsIsNotGated(t *testing.T) {
	f := &fake{slots: []Slot{{Name: "ben", State: "done", Issue: "#7", PR: "#70"}, {Name: "dana", State: "done", Issue: "#8", PR: "#80"}}}
	e := f.env()
	e.AwaitingReview = func(_ context.Context, s Slot, _ string) (string, string) {
		if s.Name == "ben" {
			return "waiting for review verdicts at head", "awaiting-review"
		}
		return "", ""
	}
	r, err := Run(context.Background(), e)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"main:dana"}; !slices.Equal(f.gated, want) {
		t.Fatalf("gated %v, want %v: ben waits for review", f.gated, want)
	}
	if want := []Item{{Kind: "awaiting-review", Target: "ben", Why: "waiting for review verdicts at head"}}; !slices.Equal(r.NeedsYou, want) {
		t.Fatalf("needs-you %+v, want %+v", r.NeedsYou, want)
	}
	if len(r.Held) != 0 {
		t.Errorf("waiting for review must not hold the slot: %v", r.Held)
	}
}

func TestWaitingForReviewIsAPlainLine(t *testing.T) {
	got := WaitingForReview("GATE ben refused — review depth full (default depth) needs a recorded review-spec and review-quality verdict; nothing landed", "ben/7-x")
	want := "waiting for review verdicts at head (review depth full (default depth) needs a recorded review-spec and review-quality verdict); run /rota-review on ben/7-x"
	if got != want {
		t.Fatalf("got %q\nwant %q", got, want)
	}
}

func TestReviewReadinessOfMapsEveryVerdict(t *testing.T) {
	for _, tc := range []struct {
		name     string
		r        landing.GateResult
		err      error
		wantWhy  string // substring; "" means exactly empty
		wantGate bool
		wantUnc  bool
	}{
		{"stale", landing.GateResult{Verdict: landing.GateStale}, nil, "", true, false},
		{"pr mismatch", landing.GateResult{Verdict: landing.GatePRMismatch}, nil, "", true, false},
		{"already merged", landing.GateResult{Verdict: landing.GateAlreadyMerged}, nil, "", true, false},
		{"merged remotely", landing.GateResult{Verdict: landing.GateMergedRemotely}, nil, "", true, false},
		{"review missing", landing.GateResult{Verdict: landing.GateReviewMissing, Err: "x — no review at head; nothing landed", Branch: "ben/1-x"}, nil, "waiting for review verdicts at head (no review at head); run /rota-review on ben/1-x", false, false},
		{"review missing falls back to the slot", landing.GateResult{Verdict: landing.GateReviewMissing, Err: "gone"}, nil, "run /rota-review on ben", false, false},
		{"fresh", landing.GateResult{Verdict: landing.GateFresh}, nil, "", false, false},
		{"other verdict", landing.GateResult{Verdict: landing.GateRunning, Err: "busy\nmore"}, nil, "cannot confirm review verdicts at head: busy", false, true},
		{"other verdict without a message", landing.GateResult{Verdict: landing.GateRunning}, nil, "cannot confirm review verdicts at head: " + landing.GateRunning, false, true},
		{"read error", landing.GateResult{Verdict: landing.GateFresh}, errors.New("boom\nx"), "cannot confirm review verdicts at head: boom", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			why, now, unc := ReviewReadinessOf(tc.r, tc.err, "ben")
			if (unc == KindReviewUnconfirmed) != tc.wantUnc || now != tc.wantGate || (tc.wantWhy == "" && why != "") || !strings.Contains(why, tc.wantWhy) {
				t.Fatalf("ReviewReadinessOf = %q, %v; want %q, %v", why, now, tc.wantWhy, tc.wantGate)
			}
		})
	}
}

func TestRelayResultOfMarksTheBounceCap(t *testing.T) {
	capped := &exitcode.Error{Exit: 4, Message: "cap", Data: worker.BlockData{BlockedBy: blockedby.MaxBounces}}
	if got := RelayResultOf(round.Relayed{Items: 2, Bounces: 3, Batch: "b1"}, capped); !got.AtCap || got.Items != 2 || got.Bounces != 3 || got.Batch != "b1" {
		t.Fatalf("capped = %+v", got)
	}
	if got := RelayResultOf(round.Relayed{Nothing: true}, errors.New("other")); got.AtCap || !got.Nothing {
		t.Fatalf("plain error = %+v", got)
	}
}

// TestPendingSummaryStaleFailVerdict pins #3162: a FAIL recorded at a head the
// PR has moved past is not review input; one at the current head still is.
func TestPendingSummaryStaleFailVerdict(t *testing.T) {
	at := time.Date(2026, 10, 8, 10, 0, 0, 0, time.UTC)
	slot := worker.NewSlot("nia", "nia/9-x", "", "main", "")
	slot.SetPR("https://github.com/o/r/pull/9")
	v := &worker.ReviewVerdict{At: at, Text: "review FAIL at abc1234", Shas: []string{"abc1234def"}}
	for name, tc := range map[string]struct{ head, want string }{
		"stale head":   {"fff9999000", ""},
		"current head": {"abc1234def", "review verdict FAIL https://github.com/o/r/pull/9"},
		"unknown head": {"", "review verdict FAIL https://github.com/o/r/pull/9"},
	} {
		got, _, err := PendingSummary(context.Background(), reviewFake{state: "OPEN", head: tc.head}, slot, v, at.Add(-time.Hour))
		if err != nil || got != tc.want {
			t.Errorf("%s: got %q, %v want %q", name, got, err, tc.want)
		}
	}
}

func TestTickKnownHoldIsReportedAsHeld(t *testing.T) {
	f := &fake{slots: []Slot{{Name: "ben", State: "done", Issue: "#7", PR: "#70"}}}
	e := f.env()
	e.AwaitingReview = func(context.Context, Slot, string) (string, string) {
		why, _, kind := ReviewReadinessOf(landing.GateResult{}, &verdict.BlockedError{Hold: true, Branch: "ben/7-x", Record: verdict.Record{Sha: "aaaaaaa"}}, "ben")
		return why, kind
	}
	r, err := Run(context.Background(), e)
	if err != nil || len(r.NeedsYou) != 1 || r.NeedsYou[0].Kind != KindReviewHeld || len(f.gated) != 0 {
		t.Fatalf("known hold: %+v %v gated=%v", r, err, f.gated)
	}
}
