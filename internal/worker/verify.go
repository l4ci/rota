package worker

import (
	"context"
	"errors"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/l4ci/rota/internal/exitcode"
	"github.com/l4ci/rota/internal/flakeledger"
	"github.com/l4ci/rota/internal/fsio"
	"github.com/l4ci/rota/internal/gotestout"
	"github.com/l4ci/rota/internal/ledger"
	"github.com/l4ci/rota/internal/testledger"
)

// VerifyResult is one verification run. Callers phrase the verdict; the runner
// owns execution, measurements and logs.
type VerifyResult struct {
	// WallSeconds and Suites exist only for measured local gate/train runs.
	// A nil duration means unknown (CI, cache or no command), never zero.
	WallSeconds *float64
	Suites      []ledger.VerificationSuite
	Flaky       []flakeledger.Entry // assertion failures recovered on one sequential retry
	NoCommands  bool                // test.full is empty: nothing was run
	Verified    []string            // commands that passed
	Failed      []string            // commands that failed
	Log         string              // every command's output, as it ran: display only, never parsed for diagnosis
	// FailedRuns is each failed command's own run. Diagnosis reads these, not
	// Log. Passing runs are not kept, so memory stays bounded by the failures.
	FailedRuns []VerifyRun
	// LogPath is the same log on disk, set only when a command failed. The
	// caller owns it: report it, or remove it.
	LogPath string
	// CI marks a run on the project's CI (see ci.go): Verified and Failed are
	// check names, Log lists the checks, and Ref and SHA are what was pushed.
	// NotRun is a listed check never starting (Missing names them), TimedOut
	// checks still pending at the deadline; neither is OK.
	CI               bool
	Ref, SHA         string
	NotRun, TimedOut bool
	Missing          []string
	// Cached marks a passing verdict reused from the train cache: nothing ran.
	Cached bool
	// Excluded lists the ledger entries that excused a failing command: its
	// failing tests all had an unexpired entry (see internal/testledger), so
	// the command counts as verified.
	Excluded []testledger.Entry
}

// VerifyRun is one failed command's run: its output, retry output included.
type VerifyRun struct {
	Command string
	Output  string
}

// FailedOutput is the output of the first failed run of cmd; "" when cmd did
// not fail or ran on a CI check, which has no per-command output.
func (r VerifyResult) FailedOutput(cmd string) string {
	for _, run := range r.FailedRuns {
		if run.Command == cmd {
			return run.Output
		}
	}
	return ""
}

// FailingTests names the tests the failed commands' own outputs name, each
// output parsed alone so a later passing command cannot hide them. A result
// with no recorded runs (CI) falls back to its log, which is one check list.
func (r VerifyResult) FailingTests() []string {
	if len(r.FailedRuns) == 0 {
		names, _ := gotestout.FailingTests(r.Log)
		return names
	}
	var all []string
	for _, run := range r.FailedRuns {
		names, _ := gotestout.FailingTests(run.Output)
		for _, n := range names {
			if !slices.Contains(all, n) {
				all = append(all, n)
			}
		}
	}
	return all
}

// OK is true when every configured command passed (or none was configured;
// check NoCommands to tell the two apart).
func (r VerifyResult) OK() bool { return len(r.Failed) == 0 && !r.NotRun && !r.TimedOut }

// Verify runs test.full from cfg, in dir. Each
// command goes through Env.Shell, whose default runs it in its own process
// group and kills the group on cancel. err is the log file failing to open.
func (e Env) Verify(ctx context.Context, cfg GateConfig, root, dir string) (VerifyResult, error) {
	e = e.WithDefaults()
	led, err := LoadLedger(root)
	if err != nil {
		return VerifyResult{}, err
	}
	cfg.WarnLegacy(e.Stderr)
	return e.RunVerifyWith(ctx, cfg.Full, dir, led)
}

// LoadLedger reads root's exclusion ledger; a malformed one is exit 2.
func LoadLedger(root string) (testledger.Ledger, error) {
	led, err := testledger.Load(root)
	var bad *testledger.MalformedError
	if errors.As(err, &bad) {
		return led, fail(exitcode.ExitUsage, bad.Error())
	}
	return led, err
}

// LedgerExpiry is the failure message for expired entries in led at now: each
// names its test, owner and receipt. "" when none has expired.
func LedgerExpiry(led testledger.Ledger, now time.Time) string {
	exp := led.Expired(now)
	if len(exp) == 0 {
		return ""
	}
	lines := make([]string, len(exp))
	for i, x := range exp {
		lines[i] = "  " + x.String()
	}
	return "expired test-ledger entries:\n" + strings.Join(lines, "\n")
}

// RunVerify is Verify with the commands already read. The gate reads them
// before it merges a branch into root, so the branch's own config cannot
// change what verifies it.
func (e Env) RunVerify(ctx context.Context, cmds []string, dir string) (VerifyResult, error) {
	return e.RunVerifyWith(ctx, cmds, dir, testledger.Ledger{})
}

// RunVerifyWith is RunVerify under an exclusion ledger: a failing command whose
// failing tests all have an unexpired entry counts as verified and is listed
// in Excluded.
func (e Env) RunVerifyWith(ctx context.Context, cmds []string, dir string, led testledger.Ledger) (VerifyResult, error) {
	e = e.WithDefaults()
	return runVerifyCmds(ctx, e.Shell, cmds, dir, e.Getenv("TMPDIR"), led, e.Now())
}

// runVerifyCmds runs cmds through shell, one after another, in dir.
func runVerifyCmds(ctx context.Context, shell func(ctx context.Context, dir, command string) (string, int), cmds []string, dir, tempDir string, led testledger.Ledger, now time.Time) (VerifyResult, error) {
	var res VerifyResult
	if len(cmds) == 0 {
		res.NoCommands = true
		return res, nil
	}
	logPath, cleanup, err := fsio.WriteTemp(tempDir, "rota-gate-verify-", nil)
	if err != nil {
		return res, err
	}
	var log strings.Builder
	for _, c := range cmds {
		out, code := shell(ctx, dir, c)
		section := "== " + c + "\n" + out
		log.WriteString(section)
		// The log is a best-effort aid for a failed run: a write error
		// must not fail the verify.
		_ = fsio.AppendText(logPath, section, 0o600)
		excused, covered := led.Excuses(out, now)
		switch {
		case code == 0:
			res.Verified = append(res.Verified, c)
		case covered:
			res.Verified = append(res.Verified, c)
			res.Excluded = append(res.Excluded, excused...)
		default:
			res.Failed = append(res.Failed, c)
			res.FailedRuns = append(res.FailedRuns, VerifyRun{Command: c, Output: out})
		}
	}
	res.Log = log.String()
	os.Remove(fsio.LockPath(logPath))
	if res.OK() {
		cleanup()
	} else {
		res.LogPath = logPath
	}
	return res, nil
}

// RunShell runs one command through the Env's shell (sh -c by default) in dir
// and returns its combined output and exit code.
func (e Env) RunShell(ctx context.Context, dir, command string) (string, int) {
	return e.WithDefaults().Shell(ctx, dir, command)
}
