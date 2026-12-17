package worker

import (
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/l4ci/rota/internal/landing"
	"github.com/l4ci/rota/internal/ledger"
)

func TestTrainUnreadableTimingHistoryStopsBeforeVerification(t *testing.T) {
	w := newWorld(t, "")
	if err := os.Mkdir(ledger.Path(w.dir), 0o755); err != nil {
		t.Fatal(err)
	}
	tr := &trainRun{e: w.env(false), ctx: bg, root: w.dir, cache: loadTrainCache(w.dir)}
	ran := false
	p := trainPlan{heads: []string{"head"}, tips: []string{"base", "tip"}, in: gateInput{cfg: GateConfig{Full: []string{"unit"}}},
		verify: func(string) (VerifyResult, error) { ran = true; return VerifyResult{}, nil }}
	_, res, stopped, err := tr.verifyStage(p, landing.TrainResult{Members: []landing.TrainMember{{Target: "a"}}})
	if err != nil || !stopped || ran || res.Verdict != landing.GateCheckBroke || !strings.Contains(res.Err, ledger.Path(w.dir)) || res.Culprit != "" {
		t.Fatalf("unreadable history must stop without verification or blame: ran=%v stopped=%v err=%v result=%+v", ran, stopped, err, res)
	}
}

func TestTrainSlowTimeoutUnattributed(t *testing.T) {
	w := newWorld(t, "")
	seconds, exit := 90.0, 0
	if err := ledger.Append(w.dir, ledger.Entry{TS: time.Now(), Kind: ledger.KindVerification,
		Detail: ledger.VerificationDetail("test.small", seconds, []ledger.VerificationSuite{{Command: "unit", WallSeconds: &seconds, ExitCode: &exit}}, nil)}); err != nil {
		t.Fatal(err)
	}
	elapsed := 556.0
	out := " FAIL  a.test.ts > saves\nError: Test timed out in 5000ms.\n Tests  1 failed | 2 passed (3)\n"
	e := w.env(false)
	tr := &trainRun{e: e, ctx: bg, root: w.dir, o: TrainOpts{OnFail: OnFailStop}, cache: loadTrainCache(w.dir)}
	cfg := GateConfig{Full: []string{"unit"}}
	p := trainPlan{tierCfg: &cfg, tierRan: "test.small", heads: []string{"ha", "hb"}, tips: []string{"base", "a", "b"},
		verify: func(string) (VerifyResult, error) {
			return VerifyResult{WallSeconds: &elapsed, Failed: []string{"unit"}, FailedRuns: []VerifyRun{{Command: "unit", Output: out}}}, nil
		}}
	_, res, stopped, err := tr.verifyStage(p, landing.TrainResult{Members: []landing.TrainMember{{Target: "a"}, {Target: "b"}}})
	if err != nil || !stopped || !res.Unreproduced || res.Culprit != "" || len(res.Landed) != 0 || !strings.Contains(res.Err, "TRAIN-FAIL transient") || !strings.Contains(res.Err, "test.small") {
		t.Fatalf("slow timeout should stop unattributed: stopped=%v err=%v result=%+v", stopped, err, res)
	}
}

func TestVerifyRunSlowTimeoutSkipsBisectOnlyWithEvidence(t *testing.T) {
	const timeout = " FAIL  a.test.ts > saves\nError: Test timed out in 5000ms.\n Tests  1 failed | 2 passed (3)\n"
	const mixed = " FAIL  a.test.ts > saves\nError: Test timed out in 5000ms.\n FAIL  b.test.ts > loads\nAssertionError: expected 1 to be 2\n Tests  2 failed | 2 passed (4)\n"
	for _, tc := range []struct {
		name            string
		seconds, median float64
		output          string
		transient       bool
	}{
		{"slow timeout", 556, 90, timeout, true},
		{"at threshold", 270, 90, timeout, false},
		{"above threshold", 270.01, 90, timeout, true},
		{"no median", 556, 0, timeout, false},
		{"unmeasured run", 0, 90, timeout, false},
		{"mixed failure", 556, 90, mixed, false},
		{"unknown failure", 556, 90, "compiler died", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			v, _ := fakeVerifyRun(t, "a", "b")
			v.medians = map[string]float64{"test.small": tc.median}
			var f bisectFakes
			f.wire(v, 1, 1)
			r := VerifyResult{WallSeconds: &tc.seconds, Failed: []string{"unit"}, FailedRuns: []VerifyRun{{Command: "unit", Output: tc.output}}}
			stop, err := v.bisect("test.small", nil, r, "test.small")
			if err != nil || stop != tc.transient || v.res.Unreproduced != tc.transient {
				t.Fatalf("stop=%v err=%v result=%+v", stop, err, v.res)
			}
			if tc.transient {
				if f.reran != 0 || f.bisected != 0 || v.res.Culprit != "" || len(v.cache.f.Culprits) != 0 || v.res.Members[0].Culprit || v.res.Members[1].Culprit {
					t.Fatalf("transient attributed or diagnosed: %+v %+v", f, v.res)
				}
				if _, ok := v.cache.get(v.key("test.small", 2)); ok {
					t.Fatal("an unattributed failure is not a cached pass")
				}
			} else if f.bisected != 1 || v.res.Culprit != "b" || len(v.cache.f.Culprits) != 1 {
				t.Fatalf("real/unknown red must still bisect and blame: %+v %+v", f, v.res)
			}
		})
	}
}

func TestTrainReducedTierFailureNamesActualTier(t *testing.T) {
	cmd := `if test -f b2.md; then printf '%s\n' '--- FAIL: TestReal (0.01s)' '    expected 1 to be 2' 'FAIL'; exit 1; fi`
	w := tierTrainWorld(t, fmt.Sprintf(`{"test":{"full":["false"],"docs":[%q]}}`, cmd), map[string]string{"b1": "b1.md", "b2": "b2.md"})
	res, err := w.train(TrainOpts{Targets: []string{"b1", "b2"}})
	if err != nil || res.Culprit != "b2" || !strings.Contains(res.Err, "fails test.docs") || res.Original == nil || res.Original.Tier != "test.docs" || !strings.Contains(strings.Join(res.Notes, "\n"), "ran test.docs") {
		t.Fatalf("failure must match GATE-TIER: err=%v result=%+v", err, res)
	}
}

func TestTrainTierMediansMatchSuccessfulTierCommands(t *testing.T) {
	w := newWorld(t, "")
	appendRow := func(tier, cmd string, seconds float64, exit int) {
		t.Helper()
		if err := ledger.Append(w.dir, ledger.Entry{TS: time.Now(), Kind: ledger.KindVerification,
			Detail: ledger.VerificationDetail(tier, seconds, []ledger.VerificationSuite{{Command: cmd, WallSeconds: &seconds, ExitCode: &exit}}, nil)}); err != nil {
			t.Fatal(err)
		}
	}
	appendRow("test.small", "unit", 80, 0)
	appendRow("test.small", "unit", 100, 0)
	appendRow("test.small", "unit", 556, 1) // a slow red must not inflate the baseline
	appendRow("test.full", "unit", 900, 0)
	appendRow("test.small", "old command", 900, 0)
	appendRow("test.small", "unit", 0, 0)
	got, err := trainTierMedians(w.dir, map[string][]string{"test.small": {"unit"}, "test.e2e": {"browser"}})
	if err != nil || got["test.small"] != 90 || len(got) != 1 {
		t.Fatalf("medians = %v, err=%v, want only test.small:90", got, err)
	}
}

func TestTrainCIFailureTierIsFull(t *testing.T) {
	w := newWorld(t, "")
	tr := &trainRun{e: w.env(false), ctx: bg, root: w.dir, o: TrainOpts{OnFail: OnFailStop}, cache: loadTrainCache(w.dir)}
	p := trainPlan{onCI: true, in: gateInput{cfg: GateConfig{Full: []string{"unit"}}}, heads: []string{"ha"}, tips: []string{"base", "a"},
		verify: func(string) (VerifyResult, error) {
			return VerifyResult{CI: true, Failed: []string{"unit"}}, nil
		}}
	_, res, stopped, err := tr.verifyStage(p, landing.TrainResult{Members: []landing.TrainMember{{Target: "a"}}})
	if err != nil || !stopped || res.Original == nil || res.Original.Tier != "test.full" || res.Stop == nil || res.Stop.Tier != "test.full" || strings.Contains(res.Err, "@ci") {
		t.Fatalf("CI cache identity must not change the public tier: stopped=%v err=%v result=%+v", stopped, err, res)
	}
}
