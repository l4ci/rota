package worker

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/l4ci/rota/internal/landing"
	"github.com/l4ci/rota/internal/strutil"
	"github.com/l4ci/rota/internal/tracker"
)

// laggingMergeForge exposes the merge commit only after the fake clock advances.
type laggingMergeForge struct {
	*fakeForge
	elapsed, visibleAfter time.Duration
	reads                 []time.Duration
}

func (f *laggingMergeForge) PRView(ctx context.Context, pr int) (tracker.PRInfo, error) {
	info, err := f.fakeForge.PRView(ctx, pr)
	if info.State == "MERGED" {
		f.reads = append(f.reads, f.elapsed)
		if f.elapsed < f.visibleAfter {
			info.MergeSHA = ""
		}
	}
	return info, err
}

func TestGateWaitsForLaggingMergeSHA(t *testing.T) {
	w := newWorld(t, ghURL)
	advanceMainOn(w, "base.txt") // The landed merge tree differs from the PR head.
	f := &laggingMergeForge{fakeForge: &fakeForge{w: w, provider: "gh"}, visibleAfter: 1250 * time.Millisecond}
	e := w.env(false)
	getenv := e.Getenv
	e.Getenv = func(key string) string {
		if key == "ROTA_GATE_SHA_WAIT" {
			return "1.25"
		}
		return getenv(key)
	}
	e.Sleep = func(d time.Duration) { f.elapsed += d }
	e.Forge = func(string, string, tracker.Settings) (Forge, error) { return f, nil }

	res, err := e.Gate(bg, w.dir, GateOpts{Slot: "w1", Base: "main"})
	if err != nil || res.Verdict != landing.GatePass || !res.Changed {
		t.Fatalf("result=%+v err=%v", res, err)
	}
	if want := strutil.ShortSHA(w.forgeWord("merge")); res.MergeCommit != want {
		t.Errorf("merge commit=%q, want forge merge %q", res.MergeCommit, want)
	}
	t.Logf("gate: post-merge reads=%d, elapsed=%v", len(f.reads), f.elapsed)
	if want := []time.Duration{0, 1250 * time.Millisecond}; !slices.Equal(f.reads, want) {
		t.Errorf("merged PR read times=%v, want %v", f.reads, want)
	}
	if f.elapsed != 1250*time.Millisecond {
		t.Errorf("elapsed=%v, want 1.25s with no wait after the merge SHA appears", f.elapsed)
	}
}

func TestAwaitMergedWaitLimits(t *testing.T) {
	for _, tc := range []struct {
		name        string
		info        tracker.PRInfo
		wantSHA     string
		wantReads   int
		wantElapsed time.Duration
		wantDone    bool
	}{
		{"merge SHA ready", tracker.PRInfo{State: "MERGED", MergeSHA: "merge-commit"}, "merge-commit", 1, 0, false},
		{"fast-forward fallback", tracker.PRInfo{State: "MERGED"}, "verified-head", 5, 5 * time.Second, false},
		{"not merged", tracker.PRInfo{State: "OPEN"}, "", 5, 6250 * time.Millisecond, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var elapsed time.Duration
			reads := 0
			g := gateRun{
				e: Env{
					Getenv: func(string) string { return "1.25" },
					Sleep:  func(d time.Duration) { elapsed += d },
				},
				ctx: bg, o: GateOpts{Slot: "w1", Base: "main"},
				prNum: "7", verified: "verified-head", res: &landing.GateResult{},
				forge: seqPRForge{infos: []tracker.PRInfo{tc.info}, calls: &reads},
			}
			sha, done := g.awaitMerged()
			if sha != tc.wantSHA || done != tc.wantDone {
				t.Errorf("sha=%q done=%v, want %q/%v", sha, done, tc.wantSHA, tc.wantDone)
			}
			if reads != tc.wantReads || elapsed != tc.wantElapsed {
				t.Errorf("reads=%d elapsed=%v, want %d/%v", reads, elapsed, tc.wantReads, tc.wantElapsed)
			}
			if tc.wantDone && g.res.Verdict != landing.GateNotMerged {
				t.Errorf("verdict=%q, want %q", g.res.Verdict, landing.GateNotMerged)
			}
		})
	}
}
