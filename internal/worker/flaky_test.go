package worker

import (
	"context"
	"fmt"
	"github.com/l4ci/rota/internal/gittest"
	"github.com/l4ci/rota/internal/landing"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/l4ci/rota/internal/flakeledger"
	"github.com/l4ci/rota/internal/ledger"
	"github.com/l4ci/rota/internal/testledger"
)

func TestGateRetriesAssertionOnce(t *testing.T) {
	w := gateLedgerWorld(t, "check")
	e := w.env(false)
	calls := 0
	e.Shell = func(_ context.Context, dir, cmd string) (string, int) {
		calls++
		if dir == w.dir || cmd != "check" {
			t.Fatalf("check must run on the scratch merge: %s %s", dir, cmd)
		}
		if calls == 1 {
			return "--- FAIL: TestUnderLoad (0.01s)\nFAIL\n", 1
		}
		return "ok example/pkg\n", 0
	}
	res, err := e.Gate(bg, w.dir, GateOpts{Slot: "w1", Base: "main"})
	t.Logf("checks=%d verdict=%s", calls, res.Verdict)
	if err != nil || res.Verdict != landing.GatePass || !res.Changed || calls != 2 || !strings.Contains(strings.Join(res.Notes, "\n"), "FLAKY check") {
		t.Fatalf("one assertion failure followed by a pass must land green with a marker: %+v calls=%d err=%v", res, calls, err)
	}
}

func TestGateRetryEligibility(t *testing.T) {
	assertion := "--- FAIL: TestUnderLoad (0.01s)\nFAIL\n"
	for _, tc := range []struct {
		name, output string
		code, calls  int
	}{
		{"twice", assertion, 1, 2},
		{"unknown", "something broke\n", 1, 1},
		{"wrapper", "FAIL gotest (exit 1)\ngate: FAILED\n", 1, 1},
		{"build", "--- FAIL: TestA (0s)\nFAIL example/pkg [build failed]\n", 1, 1},
		{"setup", "--- FAIL: TestA (0s)\nFAIL example/pkg [setup failed]\n", 1, 1},
		{"panic", "panic: broken\n" + assertion, 1, 1},
		{"timeout", "panic: test timed out after 1s\n" + assertion, 1, 1},
		{"infra", "fork/exec compiler: resource temporarily unavailable\n" + assertion, 1, 1},
		{"killed", assertion, 137, 1},
		{"harness", assertion, 127, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := gateLedgerWorld(t, "check")
			e := w.env(false)
			calls := 0
			e.Shell = func(context.Context, string, string) (string, int) { calls++; return tc.output, tc.code }
			res, err := e.Gate(bg, w.dir, GateOpts{Slot: "w1", Base: "main"})
			t.Logf("checks=%d verdict=%s", calls, res.Verdict)
			if err != nil || res.Verdict != landing.GateVerifyFailed || res.Changed || calls != tc.calls || strings.Contains(strings.Join(res.Notes, "\n"), "FLAKY") {
				t.Fatalf("%+v calls=%d err=%v", res, calls, err)
			}
			if rows, err := flakeledger.Load(w.dir); err != nil || len(rows) != 0 {
				t.Fatalf("a failure wrote a flake: rows=%v err=%v", rows, err)
			}
		})
	}
}

func TestGateRetryRequiresSameCleanTree(t *testing.T) {
	for _, mutateAt := range []int{1, 2} {
		w := gateLedgerWorld(t, "check")
		e := w.env(false)
		calls := 0
		e.Shell = func(_ context.Context, dir, cmd string) (string, int) {
			calls++
			if calls == mutateAt {
				if err := os.WriteFile(filepath.Join(dir, "work.txt"), []byte("changed"), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			if calls == 1 {
				return "--- FAIL: TestUnderLoad (0s)\nFAIL\n", 1
			}
			return "ok\n", 0
		}
		res, err := e.Gate(bg, w.dir, GateOpts{Slot: "w1", Base: "main"})
		if err != nil || res.Verdict != landing.GateVerifyFailed || res.Changed || calls != mutateAt {
			t.Fatalf("mutation on run %d: %+v calls=%d err=%v", mutateAt, res, calls, err)
		}
	}
}

func TestGateFlakeLedgerRecordsBothRuns(t *testing.T) {
	w := newWorld(t, ghURL)
	w.setPRBody("Closes #7")
	w.setConfig(`{"test":{"full":["check"]}}`)
	e := w.env(false)
	now := time.Date(2026, 10, 27, 12, 0, 0, 0, time.UTC)
	e.Now = func() time.Time { return now }
	calls := 0
	var tree string
	first := "--- FAIL: TestUnderLoad (0s)\nFAIL\n"
	e.Shell = func(_ context.Context, dir, cmd string) (string, int) {
		calls++
		tree = gittest.Run(t, dir, "rev-parse", "HEAD^{tree}")
		if calls == 1 {
			return first, 1
		}
		return "ok example/pkg\n", 0
	}
	res, err := e.Gate(bg, w.dir, GateOpts{Slot: "w1", Base: "main"})
	if err != nil || res.Verdict != landing.GatePass {
		t.Fatalf("%+v %v", res, err)
	}
	rows, err := flakeledger.Load(w.dir)
	if err != nil || len(rows) != 1 {
		t.Fatalf("rows=%+v err=%v", rows, err)
	}
	f := rows[0]
	if f.Check != "check" || f.Tree != tree || len(f.PRs) != 1 || f.PRs[0] != ghURL || !f.TS.Equal(now) || f.First.Output != first || f.First.ExitCode != 1 || f.Retry.Output != "ok example/pkg\n" || f.Retry.ExitCode != 0 || strings.Join(f.Tests, ",") != "TestUnderLoad" {
		t.Fatalf("incomplete recovery: %+v", f)
	}
	es, err := ledger.Load(w.dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range es {
		if entry.Kind == ledger.KindBounce {
			t.Fatal("a recovered assertion cost a bounce")
		}
	}
}

func TestTrainRetriesAssertionOnce(t *testing.T) {
	w := trainWorld(t, "check", "b1", "b2")
	e := w.env(false)
	calls := 0
	e.Shell = func(context.Context, string, string) (string, int) {
		calls++
		if calls == 1 {
			return "--- FAIL: TestUnderLoad (0s)\nFAIL\n", 1
		}
		return "ok\n", 0
	}
	res, err := e.Train(bg, w.dir, TrainOpts{Targets: []string{"b1", "b2"}, Base: "main"})
	if err != nil || res.Verdict != landing.GatePass || len(res.Landed) != 2 || calls != 2 || !strings.Contains(strings.Join(res.Notes, "\n"), "FLAKY check") {
		t.Fatalf("%+v calls=%d err=%v", res, calls, err)
	}
}

func TestFlakyResultsDoNotEnterTrainCache(t *testing.T) {
	c := loadTrainCache(t.TempDir())
	c.put("tree", VerifyResult{Verified: []string{"check"}, Flaky: []flakeledger.Entry{{Check: "check"}}})
	if _, ok := c.get("tree"); ok {
		t.Fatal("a cached recovery would replay a flaky success without a fresh observation")
	}
}

func TestRetryFailureKeepsBothRunLogs(t *testing.T) {
	w := gateLedgerWorld(t, "check")
	e := w.env(false)
	calls := 0
	e.Shell = func(context.Context, string, string) (string, int) {
		calls++
		return "--- FAIL: TestUnderLoad (0s)\nFAIL\n", 1
	}
	vr, err := e.runGateVerify(bg, []string{"check"}, w.dir, testledger.Ledger{}, e.GateConfig(w.dir).rerunTests)
	if vr.LogPath != "" {
		defer os.Remove(vr.LogPath)
	}
	if err != nil || vr.OK() || calls != 2 || strings.Count(vr.Log, "--- FAIL: TestUnderLoad") != 2 || !strings.Contains(vr.Log, "== RETRY check") {
		t.Fatalf("both attempts must remain visible: %+v calls=%d err=%v", vr, calls, err)
	}
	b, err := os.ReadFile(vr.LogPath)
	if err != nil || string(b) != vr.Log {
		t.Fatalf("disk log differs: %s %v", b, err)
	}
}

func TestGateAndTrainRetryE2E(t *testing.T) {
	for _, train := range []bool{false, true} {
		w := gateLedgerWorld(t, "full")
		if train {
			w = trainWorld(t, "full", "b1")
		}
		w.setConfig(`{"test":{"full":["full"],"e2e":["e2e"]}}`)
		e := w.env(false)
		calls := 0
		e.Shell = func(_ context.Context, dir, cmd string) (string, int) {
			if cmd == "full" {
				return "ok\n", 0
			}
			calls++
			if calls == 1 {
				return "--- FAIL: TestE2E (0s)\nFAIL\n", 1
			}
			return "ok\n", 0
		}
		var verdict string
		if train {
			r, err := e.Train(bg, w.dir, TrainOpts{Targets: []string{"b1"}, Base: "main"})
			if err != nil {
				t.Fatal(err)
			}
			verdict = r.Verdict
		} else {
			r, err := e.Gate(bg, w.dir, GateOpts{Slot: "w1", Base: "main"})
			if err != nil {
				t.Fatal(err)
			}
			verdict = r.Verdict
		}
		rows, err := flakeledger.Load(w.dir)
		if verdict != landing.GatePass || calls != 2 || err != nil || len(rows) != 1 || rows[0].Check != "e2e" {
			t.Fatalf("train=%v verdict=%s calls=%d rows=%+v err=%v", train, verdict, calls, rows, err)
		}
	}
}

func TestGateFlakeLedgerWriteFailureWarns(t *testing.T) {
	for _, phase := range []string{"before", "after"} {
		for _, recover := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/retry=%v", phase, recover), func(t *testing.T) {
				w := newWorld(t, ghURL)
				w.setConfig(`{"test":{"full":["check"]}}`)
				if phase == "after" {
					w.forge("pushBeforeMerge", "other.txt")
				} else if err := os.Mkdir(flakeledger.Path(w.dir), 0o755); err != nil {
					t.Fatal(err)
				}
				e := w.env(false)
				calls := map[string]int{}
				e.Shell = func(_ context.Context, dir, _ string) (string, int) {
					calls[dir]++
					if phase == "after" && dir == w.dir && calls[dir] == 1 {
						if err := os.Remove(flakeledger.Path(w.dir)); err != nil {
							t.Fatal(err)
						}
						if err := os.Mkdir(flakeledger.Path(w.dir), 0o755); err != nil {
							t.Fatal(err)
						}
					}
					if recover && calls[dir] == 1 {
						return "--- FAIL: TestLoad (0s)\nFAIL\n", 1
					}
					return "ok\n", 0
				}
				r, err := e.Gate(bg, w.dir, GateOpts{Slot: "w1", Base: "main"})
				if err != nil || r.Verdict != landing.GatePass || !r.Changed || !w.onOriginMain("work.txt") {
					t.Fatalf("ledger failure must preserve green landing: %+v %v", r, err)
				}
				if !strings.Contains(strings.Join(r.Notes, "\n"), "WARNING flake ledger not written:") {
					t.Fatalf("missing flake write warning: %+v", r.Notes)
				}
				if phase == "after" && calls[w.dir] == 0 {
					t.Fatal("landed base was not verified")
				}
			})
		}
	}
}

func TestCancelledAssertionDoesNotRetry(t *testing.T) {
	w := gateLedgerWorld(t, "check")
	e := w.env(false)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	calls := 0
	e.Shell = func(context.Context, string, string) (string, int) {
		calls++
		cancel()
		return "--- FAIL: TestLoad (0s)\nFAIL\n", 1
	}
	r, err := e.runGateVerify(ctx, []string{"check"}, w.dir, testledger.Ledger{}, e.GateConfig(w.dir).rerunTests)
	if r.LogPath != "" {
		defer os.Remove(r.LogPath)
	}
	if err != nil || r.OK() || calls != 1 || len(r.Flaky) != 0 {
		t.Fatalf("%+v calls=%d err=%v", r, calls, err)
	}
}

func TestGateRetryReportsDurationAndTests(t *testing.T) {
	w := gateLedgerWorld(t, "check")
	e := w.env(false)
	now := time.Date(2026, 10, 27, 12, 0, 0, 0, time.UTC)
	e.Now = func() time.Time { return now }
	calls := 0
	e.Shell = func(context.Context, string, string) (string, int) {
		calls++
		if calls == 1 {
			return "--- FAIL: TestUnderLoad (0s)\n--- FAIL: TestOther (0s)\nFAIL\n", 1
		}
		now = now.Add(1250 * time.Millisecond)
		return "ok\n", 0
	}
	res, err := e.Gate(bg, w.dir, GateOpts{Slot: "w1", Base: "main"})
	want := "FLAKY check — tests: TestUnderLoad, TestOther; rerun: 1.250s"
	if err != nil || res.Verdict != landing.GatePass || !strings.Contains(strings.Join(res.Notes, "\n"), want) {
		t.Fatalf("missing rerun diagnostics: %+v %v", res, err)
	}
}

func TestTrainRetryReportsDurationAndTests(t *testing.T) {
	w := trainWorld(t, "check", "b1")
	e := w.env(false)
	now := time.Date(2026, 10, 27, 12, 0, 0, 0, time.UTC)
	e.Now = func() time.Time { return now }
	calls := 0
	e.Shell = func(context.Context, string, string) (string, int) {
		calls++
		if calls == 1 {
			return "--- FAIL: TestLoad (0s)\nFAIL\n", 1
		}
		now = now.Add(2500 * time.Millisecond)
		return "ok\n", 0
	}
	r, err := e.Train(bg, w.dir, TrainOpts{Targets: []string{"b1"}, Base: "main"})
	if err != nil || r.Verdict != landing.GatePass || len(r.Flaky) != 1 || r.Flaky[0].Retry.WallSeconds != 2.5 || !strings.Contains(strings.Join(r.Notes, "\n"), "tests: TestLoad; rerun: 2.500s") {
		t.Fatalf("%+v %v", r, err)
	}
	rows, err := flakeledger.Load(w.dir)
	if err != nil || len(rows) != 1 || rows[0].Retry.WallSeconds != 2.5 {
		t.Fatalf("duration not persisted: %+v %v", rows, err)
	}
}

// A gate.sh sub-check recovery (ROTA-FLAKY line, wrapper exit 0) must land in
// the main checkout's flakes.jsonl, not in the scratch tree the gate verified in (#3994).
func TestGateSubcheckRecoveryLandsInMainCheckoutLedger(t *testing.T) {
	w := newWorld(t, ghURL)
	w.setPRBody("Closes #7")
	w.setConfig(`{"test":{"full":["check"]}}`)
	e := w.env(false)
	var verifiedIn string
	line := `ROTA-FLAKY {"check":"smoke-shard2","firstExit":1,"retryExit":0,"firstOutput":"--- FAIL: TestUnderLoad (0s)\nFAIL\n","retryOutput":"ok\n","retrySeconds":1.5}`
	e.Shell = func(_ context.Context, dir, _ string) (string, int) {
		verifiedIn = dir
		return line + "\nFLAKY smoke-shard2 (failed once, passed isolated retry)\n", 0
	}
	res, err := e.Gate(bg, w.dir, GateOpts{Slot: "w1", Base: "main"})
	if err != nil || res.Verdict != landing.GatePass {
		t.Fatalf("%+v %v", res, err)
	}
	if verifiedIn == "" || verifiedIn == w.dir {
		t.Fatalf("expected a scratch verify dir, got %q", verifiedIn)
	}
	if _, err := os.Stat(flakeledger.Path(verifiedIn)); err == nil {
		t.Fatal("flake row written under the scratch tree")
	}
	rows, err := flakeledger.Load(w.dir)
	if err != nil || len(rows) != 1 || rows[0].Check != "smoke-shard2" {
		t.Fatalf("main checkout rows=%+v err=%v", rows, err)
	}
}

// A verified gate with no recoveries still proves the recorder ran: the ledger
// exists and is empty, so test-audit reads "none observed", not "unavailable" (#3994).
func TestCleanGateLeavesEmptyFlakeLedger(t *testing.T) {
	w := newWorld(t, ghURL)
	w.setPRBody("Closes #7")
	w.setConfig(`{"test":{"full":["check"]}}`)
	e := w.env(false)
	e.Shell = func(context.Context, string, string) (string, int) { return "ok\n", 0 }
	res, err := e.Gate(bg, w.dir, GateOpts{Slot: "w1", Base: "main"})
	if err != nil || res.Verdict != landing.GatePass {
		t.Fatalf("%+v %v", res, err)
	}
	rows, err := flakeledger.Load(w.dir)
	if err != nil || len(rows) != 0 {
		t.Fatalf("want an existing empty ledger, rows=%+v err=%v", rows, err)
	}
}

func TestGateVerifyNarrowRetry(t *testing.T) {
	w := gateLedgerWorld(t, "check")
	e := w.env(false)
	e.Config = memConfig(t, `{"test":{"rerunTests":{"playwright":"pnpm exec playwright test {tests}"}}}`)
	var cmds []string
	e.Shell = func(_ context.Context, _, cmd string) (string, int) {
		cmds = append(cmds, cmd)
		if len(cmds) == 1 {
			return "  1) [chromium] › tests/a.spec.ts:12:3 › pays ───\n  1 failed\n", 1
		}
		return "1 passed\n", 0
	}
	vr, err := e.runGateVerify(bg, []string{"check"}, w.dir, testledger.Ledger{}, e.GateConfig(w.dir).rerunTests)
	if vr.LogPath != "" {
		defer os.Remove(vr.LogPath)
	}
	if err != nil || !vr.OK() || strings.Join(cmds, "\n") != "check\npnpm exec playwright test 'tests/a.spec.ts:12'" {
		t.Fatalf("expected only the named Playwright test to retry: commands=%q result=%+v err=%v", cmds, vr, err)
	}
	if len(vr.Flaky) != 1 || vr.Flaky[0].RetryScope != "narrow" || !strings.Contains(flakeNote(vr.Flaky[0]), "(narrow retry)") {
		t.Fatalf("missing narrow recovery note: %+v", vr.Flaky)
	}
	if err := flakeledger.Append(w.dir, vr.Flaky[0]); err != nil {
		t.Fatal(err)
	}
	rows, err := flakeledger.Load(w.dir)
	if err != nil || len(rows) != 1 || rows[0].RetryScope != "narrow" {
		t.Fatalf("narrow scope lost on disk: %+v %v", rows, err)
	}
}

func TestGateVerifyNarrowRetryInfraFallsBack(t *testing.T) {
	for _, output := range []string{"Error: server not ready\n", "panic: test timed out after 1m\n"} {
		t.Run(strings.TrimSpace(output), func(t *testing.T) {
			w := gateLedgerWorld(t, "check")
			e := w.env(false)
			var cmds []string
			e.Shell = func(_ context.Context, _, cmd string) (string, int) {
				cmds = append(cmds, cmd)
				switch len(cmds) {
				case 1:
					return "  1) [chromium] › tests/a.spec.ts:12:3 › pays\n  1 failed\n", 1
				case 2:
					return output, 1
				default:
					return "passed\n", 0
				}
			}
			vr, err := e.runGateVerify(bg, []string{"check"}, w.dir, testledger.Ledger{}, rerunTemplates{Playwright: "pw {tests}"})
			if vr.LogPath != "" {
				defer os.Remove(vr.LogPath)
			}
			if err != nil || !vr.OK() || strings.Join(cmds, "\n") != "check\npw 'tests/a.spec.ts:12'\ncheck" || len(vr.Flaky) != 1 || vr.Flaky[0].RetryScope != "full" {
				t.Fatalf("unusable narrow run must fall back to full: cmds=%q vr=%+v err=%v", cmds, vr, err)
			}
		})
	}
}

func TestGateVerifyNarrowRetryStaysRed(t *testing.T) {
	for _, state := range []string{"assertion", "changed", "cancelled"} {
		t.Run(state, func(t *testing.T) {
			w := gateLedgerWorld(t, "check")
			if err := os.WriteFile(filepath.Join(w.dir, "tracked.txt"), []byte("original"), 0o644); err != nil {
				t.Fatal(err)
			}
			gittest.Run(t, w.dir, "add", "tracked.txt")
			gittest.Run(t, w.dir, "commit", "-qm", "Add tracked mutation fixture")
			e := w.env(false)
			ctx, cancel := context.WithCancel(bg)
			defer cancel()
			var cmds []string
			failure := "  1) a.ts:12:3 › pays\n  1 failed\n"
			e.Shell = func(_ context.Context, dir, cmd string) (string, int) {
				cmds = append(cmds, cmd)
				if len(cmds) == 1 || state == "assertion" {
					return failure, 1
				}
				if state == "cancelled" {
					cancel()
				}
				if state == "changed" {
					if err := os.WriteFile(filepath.Join(dir, "tracked.txt"), []byte("changed"), 0o644); err != nil {
						t.Fatal(err)
					}
				}
				return "passed", 0
			}
			vr, err := e.runGateVerify(ctx, []string{"check"}, w.dir, testledger.Ledger{}, rerunTemplates{Playwright: "pw {tests}"})
			if vr.LogPath != "" {
				defer os.Remove(vr.LogPath)
			}
			if err != nil || vr.OK() || len(vr.Flaky) != 0 || strings.Join(cmds, "\n") != "check\npw 'a.ts:12'" {
				t.Fatalf("a narrow failure, mutation or cancellation must stay red without a full run: cmds=%q vr=%+v err=%v", cmds, vr, err)
			}
		})
	}
}

func TestGateNarrowMixedRunners(t *testing.T) {
	for _, retryFails := range []bool{false, true} {
		t.Run(fmt.Sprintf("retryFails=%v", retryFails), func(t *testing.T) {
			w := gateLedgerWorld(t, "check")
			w.setConfig(`{"test":{"full":["check"],"rerunTests":{"playwright":"pw {tests}","vitest":"vt {tests}"}}}`)
			e := w.env(false)
			var cmds []string
			vitest := " FAIL  b.test.ts > adds\n Tests  1 failed\n"
			e.Shell = func(_ context.Context, _, cmd string) (string, int) {
				cmds = append(cmds, cmd)
				if len(cmds) == 1 {
					return "  1) a.ts:12:3 › pays\n  1 failed\n" + vitest, 1
				}
				if cmd == "vt 'b.test.ts'" && retryFails {
					return vitest, 1
				}
				return "passed", 0
			}
			res, err := e.Gate(bg, w.dir, GateOpts{Slot: "w1", Base: "main"})
			wantVerdict := landing.GatePass
			if retryFails {
				wantVerdict = landing.GateVerifyFailed
			}
			if err != nil || res.Verdict != wantVerdict || strings.Join(cmds, "\n") != "check\npw 'a.ts:12'\nvt 'b.test.ts'" {
				t.Fatalf("every runner must pass its own narrow command, without a full rerun: cmds=%q res=%+v err=%v", cmds, res, err)
			}
			rows, err := flakeledger.Load(w.dir)
			if err != nil {
				t.Fatal(err)
			}
			if retryFails && len(rows) != 0 {
				t.Fatalf("failed retry recorded a flake: %+v", rows)
			}
			if !retryFails && (len(rows) != 1 || rows[0].RetryScope != "narrow" || len(rows[0].Tests) != 2) {
				t.Fatalf("mixed recovery lost names or scope: %+v", rows)
			}
		})
	}
}

func TestGateNarrowRejectsNonTestFailures(t *testing.T) {
	const vitest = " FAIL  a.test.ts > fails\n Tests  1 failed | 1 passed\n"
	const playwright = "  1) a.ts:12:3 › fails\n  1 failed\n"
	const goFailure = "--- FAIL: TestA (0s)\nFAIL\texample/pkg\t0.1s\nFAIL\n"
	for _, tc := range []struct {
		name, output string
		wantCalls    int
	}{
		{"vitest_errors", " FAIL  a.test.ts > fails\n Errors  1 error\n Tests  1 failed | 1 passed\n", 2},
		{"vitest_unhandled", " FAIL  a.test.ts > fails\n Unhandled Rejection\nError: from passing.test.ts\n Tests  1 failed | 1 passed\n", 2},
		{"playwright_global", "  1) a.ts:12:3 › fails\n  1 error was not a part of any test, see above for details\n  1 failed\n", 2},
		{"later_lint", vitest + "src/a.ts: unexpected any (lint)\n", 2},
		{"go_vet_mixed", playwright + goFailure + "a.go: fmt.Printf format mismatch\n", 2},
		{"go_vet_before_js_summary", goFailure + "a.go: fmt.Printf format mismatch\n" + playwright, 2},
		{"go_vet_only", goFailure + "a.go: fmt.Printf format mismatch\n", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := gateLedgerWorld(t, "check")
			e := w.env(false)
			var cmds []string
			e.Shell = func(_ context.Context, _, cmd string) (string, int) {
				cmds = append(cmds, cmd)
				if cmd == "check" {
					return tc.output, 1
				}
				return "passed\n", 0 // Named tests recover, but the other failure remains.
			}
			vr, err := e.runGateVerify(bg, []string{"check"}, w.dir, testledger.Ledger{}, rerunTemplates{Go: "go-test {tests}", Playwright: "pw {tests}", Vitest: "vt {tests}"})
			if vr.LogPath != "" {
				defer os.Remove(vr.LogPath)
			}
			if err != nil || vr.OK() || len(vr.Flaky) != 0 || len(cmds) != tc.wantCalls {
				t.Fatalf("non-test failure must stay red: commands=%q result=%+v err=%v", cmds, vr, err)
			}
			for _, cmd := range cmds {
				if cmd != "check" {
					t.Fatalf("non-test failure must use the original command, got %q", cmds)
				}
			}
		})
	}
}
