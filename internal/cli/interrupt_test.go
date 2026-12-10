package cli

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"github.com/l4ci/rota/internal/landing"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/l4ci/rota/internal/bugreport"
	"github.com/l4ci/rota/internal/git"
	"github.com/l4ci/rota/internal/gittest"
	"github.com/l4ci/rota/internal/ledger"
	"github.com/l4ci/rota/internal/worker"
)

func runCancelled(t *testing.T, ctx context.Context, dir string, args ...string) (int, string, string) {
	t.Helper()
	chdirForTest(t, dir)
	var so, se bytes.Buffer
	code := runWithContext(ctx, testTree(), recordingDeps(), args, strings.NewReader(""), &so, &se)
	return code, so.String(), se.String()
}

// AC-1, AC-2: a verb stopped by the signal context exits 130 `interrupted`,
// carries no bug hint and leaves the bug-report log empty.
func TestInterruptedVerbExits130(t *testing.T) {
	dir := trProject(t, "{}")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	code, so, se := runCancelled(t, ctx, dir, "--json", "fail", "canceled")
	if code != 130 {
		t.Fatalf("exit %d, want 130; stdout %q stderr %q", code, so, se)
	}
	if !strings.Contains(so, `"code": "interrupted"`) {
		t.Errorf("envelope %q lacks the interrupted code", so)
	}
	if strings.Contains(se, "bug") || strings.Contains(so, "report") {
		t.Errorf("an interruption is no bug: %q %q", so, se)
	}
	if recs, _ := bugreport.Load(context.Background(), git.Exec, dir); len(recs) != 0 {
		t.Errorf("interrupted verb recorded %+v", recs)
	}
}

// AC-3: a cancellation the signal context did not cause stays an internal error.
func TestInternalCancelStaysInternal(t *testing.T) {
	dir := trProject(t, "{}")
	code, so, se := runCancelled(t, context.Background(), dir, "fail", "canceled")
	if code != 70 {
		t.Fatalf("exit %d, want 70; %q %q", code, so, se)
	}
}

// AC-4 (cli half): an interrupted verb still returns the data it knew.
func TestInterruptedVerbKeepsItsAnswer(t *testing.T) {
	dir := trProject(t, "{}")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	code, so, _ := runCancelled(t, ctx, dir, "--json", "fail", "canceled-answer")
	if code != 130 || !strings.Contains(so, `"changed": true`) {
		t.Fatalf("exit %d, stdout %q; want 130 with data", code, so)
	}
}

// The path behind the reported bug: a verb-local signal context (workerContext)
// sees the signal, the verb returns context.Canceled, and the invocation
// context itself is untouched.
func TestWorkerContextSignalMarksInterrupt(t *testing.T) {
	var ch chan<- os.Signal
	d := defaultDeps()
	d.Signals = &Signals{Notify: func(c chan<- os.Signal, _ ...os.Signal) { ch = c }}
	ctx, stop := (&Ctx{Deps: d}).workerContext()
	defer stop()
	if err := interrupted(d.Signals, context.Background(), context.Canceled); asError(err).Exit != ExitInternal {
		t.Fatalf("before any signal: %v", err)
	}
	ch <- os.Interrupt
	select {
	case <-ctx.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("workerContext did not cancel on the signal")
	}
	if e := asError(interrupted(d.Signals, context.Background(), context.Canceled)); e.Exit != ExitInterrupted {
		t.Fatalf("after signal: exit %d, want 130", e.Exit)
	}
}

// A cancelled gate keeps its data; any other failure drops it.
func TestGateErrResultKeepsDataOnCancel(t *testing.T) {
	r := landing.GateResult{Slot: "s", Changed: true}
	res, err := gateErrResult(r, fmt.Errorf("gate: %w", context.Canceled))
	if err == nil || res.Data == nil {
		t.Fatalf("cancelled: res %+v err %v; want data kept", res, err)
	}
	if res, _ := gateErrResult(r, errors.New("boom")); res.Data != nil {
		t.Errorf("other error kept data: %+v", res)
	}
}

// rota:tree-scan
func TestWorkerGateVerificationInterrupt(t *testing.T) {
	for _, interrupted := range []bool{true, false} {
		t.Run(fmt.Sprintf("interrupt=%v", interrupted), func(t *testing.T) {
			dir := workerProject(t, `{"ship":{"review":"none"},"test":{"full":["check"]}}`)
			write(t, filepath.Join(dir, ".rota", "BACKLOG.md"), "# TODO\n\n## Tasks\n\n- **[T01] [Minor] Gate interruption.** Evidence\n\n## Completed\n")
			if code, _, errs := rotaIn(t, dir, "worker", "pool", "init", "--slots", "1", "--base", "main"); code != 0 {
				t.Fatalf("pool: %d %s", code, errs)
			}
			write(t, filepath.Join(dir, ".rota", "tasks", "T01.md"), "## Problem\n\nExercise gate interruption.\n")
			if _, err := worker.UpdateSlot(dir, "w1", func(s *worker.Slot) { s.SetTask("T01") }); err != nil {
				t.Fatal(err)
			}
			wt := filepath.Join(dir, ".worktrees", "w1")
			write(t, filepath.Join(wt, "feature.txt"), "feature\n")
			gittest.Run(t, wt, "add", "feature.txt")
			gittest.Run(t, wt, "commit", "-q", "-m", "Implement [T01]")
			before := gittest.Run(t, dir, "rev-parse", "main")
			d := testDeps()
			var signals chan<- os.Signal
			d.Signals = &Signals{Notify: func(c chan<- os.Signal, _ ...os.Signal) { signals = c }}
			calls := 0
			d.WorkerEnv = func() worker.Env {
				return worker.Env{Shell: func(ctx context.Context, _, _ string) (string, int) {
					calls++
					if interrupted {
						signals <- os.Interrupt
						select {
						case <-ctx.Done():
						case <-time.After(5 * time.Second):
							t.Fatal("verification did not receive the interrupt")
						}
						return "context canceled\n", 127
					}
					return "check failed\n", 1
				}}
			}
			code, out, errs := rotaInWith(t, d, dir, "worker", "gate", "w1", "--base", "main", "--no-assign-check", "--json")
			wantCode := 1
			if interrupted {
				wantCode = 130
			}
			t.Logf("verification exit=%d, want=%d", code, wantCode)
			if code != wantCode || calls != 1 {
				t.Errorf("gate: exit=%d calls=%d stdout=%s stderr=%s", code, calls, out, errs)
			}
			report := readTask(t, dir, "T01")
			entries, err := ledger.Load(dir)
			if err != nil {
				t.Fatal(err)
			}
			gateRecords := 0
			for _, entry := range entries {
				if entry.Kind == ledger.KindGate {
					gateRecords++
				}
			}
			if interrupted {
				if gateRecords != 0 {
					t.Errorf("interrupt recorded %d gate verdicts", gateRecords)
				}
				if !strings.Contains(out, `"code": "interrupted"`) || data(t, out)["verdict"] != "" {
					t.Errorf("interrupt must have no gate verdict: %s", out)
				}
				for _, forbidden := range []string{"GATE-FAIL", "verify-failed", "send w1 back", "verify FAILED"} {
					if strings.Contains(out+errs+report, forbidden) {
						t.Errorf("interrupt blamed the slot with %q: %s %s %s", forbidden, out, errs, report)
					}
				}
			} else if gateRecords != 1 || data(t, out)["verdict"] != landing.GateVerifyFailed || !strings.Contains(errs, "GATE-FAIL w1") || !strings.Contains(report, "verify-failed") {
				t.Errorf("real failure lost its verdict/report: %s %s %s", out, errs, report)
			}
			if after := gittest.Run(t, dir, "rev-parse", "main"); after != before {
				t.Errorf("verification failure landed work: before=%s after=%s", before, after)
			}
		})
	}
}
