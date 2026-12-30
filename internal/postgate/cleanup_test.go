package postgate

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/l4ci/rota/internal/landing"
)

func TestLandedCleanupGate(t *testing.T) {
	for _, tc := range []struct {
		name, verdict           string
		check, observe, changed bool
		merge, issue            string
		want                    int
	}{
		{name: "landed", verdict: landing.GatePass, merge: "merge", issue: "12", want: 1},
		{name: "remote landed", verdict: landing.GateMergedRemotely, changed: true, merge: "merge", issue: "12", want: 1},
		{name: "red landed base", verdict: landing.GateVerifyFailed, changed: true, merge: "merge", issue: "12", want: 1},
		{name: "red scratch merge", verdict: landing.GateVerifyFailed, issue: "12"},
		{name: "check", verdict: landing.GateFresh, check: true},
		{name: "observe", verdict: landing.GateFresh, observe: true},
		{name: "open", verdict: landing.GateStale},
		{name: "closed", verdict: "closed"},
		{name: "already", verdict: landing.GateAlreadyMerged},
		{name: "no merge evidence", verdict: landing.GatePass, issue: "12"},
		{name: "reused", verdict: landing.GatePass, merge: "merge", issue: "99"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			captured, cleaned := 0, 0
			b := &fakeBook{}
			e := Env{Book: b, Runner: fakeRunner{gate: func(context.Context, GateOpts) (GateResult, error) {
				if !tc.check && !tc.observe && captured != 1 {
					t.Fatal("capture must precede runner")
				}
				return GateResult{Verdict: tc.verdict, Issue: tc.issue, PR: "20", Branch: "topic", Base: "main", MergeCommit: tc.merge, CheckedHead: "head", Changed: tc.changed}, nil
			}}, CaptureCleanup: func(context.Context, string, []string) ([]CleanupRequest, error) {
				captured++
				return []CleanupRequest{{Round: 1, Issue: "12", PR: "20", Branch: "topic", LocalHead: "local-head"}}, nil
			}, CleanupLanded: func(ctx context.Context, _ string, r CleanupRequest) CleanupResult {
				cleaned++
				if r.MergeCommit != "merge" || r.Base != "main" {
					t.Fatalf("request %+v", r)
				}
				return CleanupResult{Request: r, Warnings: []string{"removal failed"}}
			}}
			run := e.Run(context.Background(), "root", Request{Gate: &GateOpts{CheckOnly: tc.check, Observe: tc.observe}}).Gate
			if cleaned != tc.want || run.Err != nil {
				t.Fatalf("cleaned=%d run=%+v", cleaned, run)
			}
			if (tc.check || tc.observe) && captured != 0 {
				t.Fatal("peek captured ownership")
			}
			if tc.want > 0 && !slices.Equal(b.calls, landedCalls(tc.issue)) {
				t.Fatalf("landed bookkeeping %v", b.calls)
			}
			if tc.want > 0 && len(run.Warnings) != 1 {
				t.Fatalf("warnings %+v", run)
			}
		})
	}
}

func TestLandedCleanupCancelledTrainPrefix(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cleaned := 0
	e := Env{Book: &fakeBook{}, Runner: fakeRunner{train: func(context.Context, TrainOpts) (TrainResult, error) {
		cancel()
		return TrainResult{Verdict: landing.GateCancelled, Base: "main", Members: []landing.TrainMember{
			{Target: "a", Branch: "topic", PR: "20", ResolvedIssue: "12", Landed: true, MergeCommit: "merge", CheckedHead: "head"},
			{Target: "b", Branch: "other", PR: "21", ResolvedIssue: "13"},
		}}, errors.New("cancelled")
	}}, CaptureCleanup: func(context.Context, string, []string) ([]CleanupRequest, error) {
		return []CleanupRequest{
			{Round: 1, Issue: "12", PR: "20", Branch: "topic", LocalHead: "local-head"},
			{Round: 1, Issue: "13", PR: "21", Branch: "other", LocalHead: "other-local-head"},
		}, nil
	}, CleanupLanded: func(ctx context.Context, _ string, r CleanupRequest) CleanupResult {
		if ctx.Err() != nil {
			t.Fatal("cleanup inherited cancellation")
		}
		cleaned++
		return CleanupResult{Request: r}
	}}
	run := e.Run(ctx, "root", Request{Train: &TrainOpts{Targets: []string{"a", "b"}}}).Train
	if cleaned != 1 || len(run.Cleanup) != 1 || run.Err == nil {
		t.Fatalf("cleaned %d run %+v", cleaned, run)
	}
}

func TestLandedCleanupTrainPlanDoesNotCapture(t *testing.T) {
	e := Env{Book: &fakeBook{}, Runner: fakeRunner{train: func(context.Context, TrainOpts) (TrainResult, error) {
		return TrainResult{Verdict: landing.GatePass}, nil
	}}, CaptureCleanup: func(context.Context, string, []string) ([]CleanupRequest, error) {
		t.Fatal("plan captured cleanup")
		return nil, nil
	}, CleanupLanded: func(context.Context, string, CleanupRequest) CleanupResult {
		t.Fatal("plan cleaned")
		return CleanupResult{}
	}}
	e.Run(context.Background(), "root", Request{Train: &TrainOpts{Plan: true}})
}

func TestLandedCleanupScratchConfirmedOwners(t *testing.T) {
	for _, partial := range []bool{false, true} {
		t.Run(map[bool]string{false: "whole train", true: "confirmed prefix"}[partial], func(t *testing.T) {
			captured := []CleanupRequest{
				{Round: 1, Slot: "ben", Attempt: "a", Issue: "12", PR: "20", Branch: "topic", LocalHead: "local-head"},
				{Round: 1, Slot: "dana", Attempt: "b", Issue: "13", PR: "21", Branch: "other", LocalHead: "other-local-head"},
			}
			landed := []landing.GateResult{
				{Issue: "12", PR: "20", Branch: "topic", CheckedHead: "head", Base: "main", MergeCommit: "merge"},
				{Issue: "13", PR: "21", Branch: "other", CheckedHead: "other-head", Base: "main", MergeCommit: "other-merge"},
			}
			if partial {
				landed = landed[:1]
			}
			calls := 0
			e := Env{CleanupLanded: func(_ context.Context, _ string, req CleanupRequest) CleanupResult {
				calls++
				if len(req.LandedOwners) != len(landed) {
					t.Fatalf("owners %+v landed %+v", req.LandedOwners, landed)
				}
				for i, o := range req.LandedOwners {
					if o.Round != captured[i].Round || o.Slot != captured[i].Slot || o.Attempt != captured[i].Attempt || o.PR != captured[i].PR || o.Head != landed[i].CheckedHead {
						t.Fatalf("owner %+v capture %+v", o, captured[i])
					}
				}
				// Each callback owns its slice; it cannot change the next request.
				req.LandedOwners[0].Head = "mutated"
				return CleanupResult{Request: req}
			}}
			e.cleanup(context.Background(), "fixture", captured, nil, landed, nil)
			if calls != len(landed) {
				t.Fatalf("calls %d", calls)
			}
		})
	}
}

func TestLandedCleanupSeparatesLocalAndConfirmedHeads(t *testing.T) {
	for _, head := range []string{"verified-head", ""} {
		t.Run(head, func(t *testing.T) {
			calls := 0
			e := Env{CleanupLanded: func(_ context.Context, _ string, req CleanupRequest) CleanupResult {
				calls++
				if req.Head != head || req.LocalHead != "unmerged-local-head" {
					t.Fatalf("head evidence changed: %+v", req)
				}
				if head == "" && len(req.LandedOwners) != 0 {
					t.Fatalf("unconfirmed scratch owners: %+v", req)
				}
				return CleanupResult{Request: req, Holds: []string{"unmerged branch retained"}}
			}}
			got, warnings := e.cleanup(context.Background(), "fixture", []CleanupRequest{{Round: 1, Slot: "ben", Attempt: "first", Issue: "12", PR: "20", Branch: "topic", LocalHead: "unmerged-local-head"}}, nil,
				[]landing.GateResult{{Issue: "12", PR: "20", Branch: "topic", CheckedHead: head, Base: "main", MergeCommit: "merge"}}, nil)
			if calls != 1 || len(got) != 1 || len(warnings) != 1 {
				t.Fatalf("silent branch hold: calls=%d results=%+v warnings=%v", calls, got, warnings)
			}
		})
	}
}
