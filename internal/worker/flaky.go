package worker

import (
	"context"
	"fmt"
	"github.com/l4ci/rota/internal/landing"
	"strings"

	"github.com/l4ci/rota/internal/flakeledger"
	"github.com/l4ci/rota/internal/ledger"
	"github.com/l4ci/rota/internal/testledger"
)

// cleanVerifyTree identifies the committed tree and refuses tracked edits.
// Untracked test artifacts are allowed, as in every scratch verification.
func (e Env) cleanVerifyTree(ctx context.Context, dir string) string {
	tree, code := e.runGit(ctx, dir, "rev-parse", "HEAD^{tree}")
	if code != 0 || tree == "" {
		return ""
	}
	status, code := e.runGit(ctx, dir, "status", "--porcelain", "--untracked-files=no")
	if code != 0 || status != "" {
		return ""
	}
	return tree
}

// runGateVerify opts gate/train local tiers into retry. General test runs,
// proof recording, CI and behaviour checks retain their existing semantics.
// Gate wrappers report their own isolated sub-check recoveries as markers;
// those use the same ledger entries and never trigger a second wrapper retry.
func (e Env) runGateVerify(ctx context.Context, cmds []string, dir string, led testledger.Ledger) (VerifyResult, error) {
	e = e.WithDefaults()
	now := e.Now()
	var flakes []flakeledger.Entry
	var suites []ledger.VerificationSuite
	shell := func(ctx context.Context, dir, cmd string) (out string, code int) {
		started := e.Now()
		defer func() {
			wall, exit := max(0, e.Now().Sub(started).Seconds()), code
			suites = append(suites, ledger.VerificationSuite{Command: cmd, WallSeconds: &wall, ExitCode: &exit})
		}()
		tree := e.cleanVerifyTree(ctx, dir)
		out, code = e.Shell(ctx, dir, cmd)
		subchecks, parseErr := gateSubchecks(out, tree, e.Now())
		if parseErr != nil {
			return out + "\n" + parseErr.Error() + "\n", 1
		}
		if len(subchecks) > 0 {
			if ctx.Err() != nil || tree == "" || e.cleanVerifyTree(ctx, dir) != tree {
				return out, 1
			}
			flakes = append(flakes, subchecks...)
			return out, code // the wrapper already retried; never rerun it here
		}
		_, excluded := led.Excuses(out, now)
		tests, eligible := flakeledger.RetryEligible(code, out, excluded)
		if !eligible || ctx.Err() != nil || tree == "" || e.cleanVerifyTree(ctx, dir) != tree {
			return out, code
		}
		retryStarted := e.Now()
		again, retryCode := e.Shell(ctx, dir, cmd)
		elapsed := max(0, e.Now().Sub(retryStarted).Seconds())
		combined := out + "\n== RETRY " + cmd + "\n" + again
		if retryCode == 0 && ctx.Err() == nil && e.cleanVerifyTree(ctx, dir) == tree {
			flakes = append(flakes, flakeledger.NewEntry(cmd, tests, tree, e.Now(), flakeledger.Run{Output: out, ExitCode: code}, flakeledger.Run{Output: again, ExitCode: retryCode, WallSeconds: elapsed}))
			return combined, 0
		}
		// A changed tree or cancellation cannot turn the original red green.
		if retryCode == 0 {
			retryCode = 1
		}
		return combined, retryCode
	}
	r, err := runVerifyCmds(ctx, shell, cmds, dir, e.Getenv("TMPDIR"), led, now)
	r.Flaky = flakes
	if len(suites) > 0 {
		elapsed := max(0, e.Now().Sub(now).Seconds())
		r.WallSeconds, r.Suites = &elapsed, suites
	}
	return r, err
}

// runE2E is the one entry point for the test.e2e tier: gate, train, the
// post-landing check and freeze recovery all verify e2e through it, so the
// retry policy has a single owner. Callers record the result separately.
func (e Env) runE2E(ctx context.Context, cmds []string, dir string, led testledger.Ledger) (VerifyResult, error) {
	return e.runGateVerify(ctx, cmds, dir, led)
}

// recordVerifyResult owns verification bookkeeping and the warning-only policy
// for flake ledger failures. An empty tier records flakes only. A nil notes
// sink reports on stderr, for operations such as freeze recovery with no notes.
func (e Env) recordVerifyResult(root string, round *landing.RoundMemo, tier string, target GateTarget, prs []string, vr VerifyResult, notes *[]string) {
	if tier != "" {
		e.recordVerification(root, round, tier, target, prs, vr)
	}
	if err := e.recordFlakes(root, round, prs, vr); err != nil {
		warning := "WARNING " + err.Error()
		if notes != nil {
			*notes = append(*notes, warning)
		} else {
			fmt.Fprintln(e.Stderr, warning)
		}
	}
}

func (e Env) recordFlakes(root string, round *landing.RoundMemo, prs []string, vr VerifyResult) error {
	if err := flakeledger.Ensure(root); err != nil {
		return fmt.Errorf("flake ledger not written: %w", err)
	}
	for _, f := range vr.Flaky {
		f.PRs = append([]string{}, prs...)
		f.Round = round.Round(e, root)
		if err := flakeledger.Append(root, f); err != nil {
			return fmt.Errorf("flake ledger not written: %w", err)
		}
	}
	return nil
}

func flakeNote(f flakeledger.Entry) string {
	return fmt.Sprintf("FLAKY %s — tests: %s; rerun: %.3fs", f.Check, strings.Join(f.Tests, ", "), f.Retry.WallSeconds)
}
