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
func (e Env) runGateVerify(ctx context.Context, cmds []string, dir string, led testledger.Ledger, templates rerunTemplates) (VerifyResult, error) {
	ctx = e.scratchContext(ctx)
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
		retryCmds, narrow := narrowCommands(out, templates)
		if !narrow {
			retryCmds = []string{cmd}
		}
		combined := out
		runRetry := func(command string) (string, int) {
			part, exit := e.Shell(ctx, dir, command)
			combined += "\n== RETRY " + command + "\n" + part
			return part, exit
		}
		var again string
		retryCode := 0
		for _, retryCmd := range retryCmds {
			if ctx.Err() != nil || e.cleanVerifyTree(ctx, dir) != tree {
				retryCode = 1
				break
			}
			part, exit := runRetry(retryCmd)
			again += part
			if exit != 0 {
				retryCode = exit
				_, assertion := flakeledger.RetryEligible(exit, part, false)
				if narrow && !assertion && ctx.Err() == nil && e.cleanVerifyTree(ctx, dir) == tree {
					// The selector could not reproduce a runnable assertion test.
					// Let the project's full command supply its normal setup.
					narrow = false
					again, retryCode = runRetry(cmd)
				}
				break
			}
		}
		elapsed := max(0, e.Now().Sub(retryStarted).Seconds())
		if retryCode == 0 && ctx.Err() == nil && e.cleanVerifyTree(ctx, dir) == tree {
			entry := flakeledger.NewEntry(cmd, tests, tree, e.Now(), flakeledger.Run{Output: out, ExitCode: code}, flakeledger.Run{Output: again, ExitCode: retryCode, WallSeconds: elapsed})
			if narrow {
				entry.RetryScope = "narrow"
			}
			flakes = append(flakes, entry)
			return combined, 0
		}
		// A changed tree or cancellation cannot turn the original red green.
		if retryCode == 0 {
			retryCode = 1
		}
		return combined, retryCode
	}
	tempDir, dispose := e.verificationLogDir(ctx)
	r, err := runVerifyCmds(ctx, shell, cmds, dir, tempDir, led, now)
	dispose(r.LogPath != "")
	r.Flaky = flakes
	if len(suites) > 0 {
		elapsed := max(0, e.Now().Sub(now).Seconds())
		r.WallSeconds, r.Suites = &elapsed, suites
	}
	return r, err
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
	if f.RetryScope == "" {
		f.RetryScope = "full"
	}
	return fmt.Sprintf("FLAKY %s — tests: %s; rerun: %.3fs (%s retry)", f.Check, strings.Join(f.Tests, ", "), f.Retry.WallSeconds, f.RetryScope)
}

// appendFlakes keeps diagnostic flakes and their notes together outside the tier walk.
func appendFlakes(res *landing.TrainResult, flakes []flakeledger.Entry) {
	res.Flaky = append(res.Flaky, flakes...)
	for _, f := range flakes {
		res.Notes = append(res.Notes, flakeNote(f))
	}
}
