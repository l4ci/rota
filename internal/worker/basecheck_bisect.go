package worker

import (
	"context"
	"fmt"
	"os"
	"regexp"
	"strings"

	"github.com/l4ci/rota/internal/flakeledger"
	"github.com/l4ci/rota/internal/landfreeze"
	"github.com/l4ci/rota/internal/ledger"
	"github.com/l4ci/rota/internal/strutil"
	"github.com/l4ci/rota/internal/tracker"
)

var mergePRSubject = regexp.MustCompile(`^Merge pull request #([1-9][0-9]*)\b|\(#([1-9][0-9]*)\)$`)

func prFromSubject(subject string) string {
	m := mergePRSubject.FindStringSubmatch(strings.TrimSpace(subject))
	if len(m) == 0 {
		return ""
	}
	if m[1] != "" {
		return "#" + m[1]
	}
	return "#" + m[2]
}

// bisectBase reruns the tip, then finds the first red first-parent commit.
// It checks out at top and tests in dir, the project folder.
// Empty culprit with a passing retry means the original failure was a flake.
// The retry result preserves the actual evidence for flake-ledger recording.
func (e Env) bisectBase(ctx context.Context, top, dir string, commits, cmds []string) (culprit string, retry VerifyResult, err error) {
	if len(commits) == 0 || len(cmds) == 0 {
		return "", retry, fmt.Errorf("base diagnosis requires commits and failed commands")
	}
	testAt := func(sha string) (VerifyResult, error) {
		if err := ctx.Err(); err != nil {
			return VerifyResult{}, err
		}
		if _, code := e.runGit(ctx, top, "checkout", "--detach", "--force", sha); code != 0 {
			if err := ctx.Err(); err != nil {
				return VerifyResult{}, err
			}
			return VerifyResult{}, fmt.Errorf("cannot check out base diagnosis commit %s", sha)
		}
		r, err := e.RunVerify(ctx, cmds, dir)
		if r.LogPath != "" {
			os.Remove(r.LogPath)
		}
		if ctx.Err() != nil {
			return r, ctx.Err()
		}
		return r, err
	}
	retry, err = testAt(commits[len(commits)-1])
	if err != nil || retry.OK() {
		return "", retry, err
	}
	lo, hi := 0, len(commits)-1
	for lo < hi {
		mid := lo + (hi-lo)/2
		r, err := testAt(commits[mid])
		if err != nil {
			return "", retry, err
		}
		if r.OK() {
			lo = mid + 1
		} else {
			hi = mid
		}
	}
	return commits[lo], retry, nil
}

func (e Env) diagnoseBase(ctx context.Context, root, top, dir string, o BaseCheckOpts, res BaseCheck, anchor baseAnchor, cfg GateConfig, first VerifyResult) (BaseCheck, error) {
	var cmds []string
	scopes := map[string]string{}
	for _, command := range first.Failed {
		narrowed, ok := narrowCommands(first.FailedOutput(command), cfg.rerunTests)
		if ok {
			cmds = append(cmds, narrowed...)
			scopes[command] = "narrow"
		} else {
			cmds = append(cmds, command)
			scopes[command] = "full"
		}
	}
	if len(cmds) == 0 {
		return res, fmt.Errorf("base diagnosis has no failed commands")
	}
	args := []string{"rev-list", "--first-parent", "--reverse", "--end-of-options", o.BaseSHA}
	if anchor.SHA != "" {
		args = append(args, "^"+anchor.SHA)
	}
	history, code := e.runGit(ctx, top, args...)
	if code != 0 {
		return res, fmt.Errorf("cannot resolve base diagnosis range")
	}
	commits := strings.Fields(history)
	// An empty range still permits the tip retry to detect a flake, but
	// cannot identify an introducing commit if the tip remains red.
	emptyRange := len(commits) == 0
	if emptyRange {
		commits = []string{o.BaseSHA}
	}
	culprit, retry, err := e.bisectBase(ctx, top, dir, commits, cmds)
	if err != nil {
		return res, err
	}
	if err := ctx.Err(); err != nil {
		return res, err
	}
	if emptyRange && culprit != "" {
		return res, fmt.Errorf("base is red but no first-parent commits follow the verified anchor; culprit undetermined")
	}
	// Freeze and recovery helpers derive their SHA from HEAD, so restore the
	// pinned tip after bisecting without creating another scratch worktree.
	if _, code := e.runGit(ctx, top, "checkout", "--detach", "--force", o.BaseSHA); code != 0 {
		return res, fmt.Errorf("cannot restore checked base tip")
	}
	if err := ctx.Err(); err != nil {
		return res, err
	}
	if culprit == "" {
		tree, code := e.runGit(ctx, top, "rev-parse", "HEAD^{tree}")
		if code != 0 {
			return res, fmt.Errorf("cannot resolve flaky base tree")
		}
		if err := ctx.Err(); err != nil {
			return res, err
		}
		round := e.LedgerRound(root)
		for _, command := range first.Failed {
			failures, ok := flakeledger.AssertionFailures(first.FailedOutput(command))
			if !ok || len(failures.Tests) == 0 {
				continue
			}
			row := flakeledger.NewEntry(command, failures.Tests, tree, e.Now(), flakeledger.Run{Output: first.FailedOutput(command), ExitCode: 1}, flakeledger.Run{Output: retry.Log, ExitCode: 0})
			row.Round, row.RetryScope = round, scopes[command]
			if err := flakeledger.Append(root, row); err != nil {
				return res, err
			}
		}
		if err := e.endBaseOverride(ctx, top, o.Base); err != nil {
			return res, err
		}
		verdict := "flake"
		if res.Excluded {
			verdict = "flake-excluded"
		}
		e.Ledger().Note(root, ledger.Entry{Kind: ledger.KindBaseCheck, Detail: ledger.BaseCheckDetail(o.Base, verdict, o.BaseSHA, first.Failed)})

		res.Verdict, res.Changed = "flake", true
		return res, nil
	}
	subject, code := e.runGit(ctx, top, "show", "-s", "--format=%s", culprit)
	if code != 0 {
		return res, fmt.Errorf("cannot read culprit commit subject")
	}
	pr := prFromSubject(subject)
	if pr == "" {
		pr = strutil.ShortSHA(culprit)
	}
	if err := ctx.Err(); err != nil {
		return res, err
	}
	previous, err := landfreeze.Load(ctx, e.Git, top)
	if err != nil {
		return res, err
	}
	duplicate := false
	if previous != nil && previous.Base == o.Base {
		for _, old := range previous.PRs {
			a, aok := tracker.PRNumber(old)
			b, bok := tracker.PRNumber(pr)
			if strings.EqualFold(old, pr) || aok && bok && a == b {
				duplicate = true
				break
			}
		}
	}
	if previous != nil && previous.Base == o.Base && !previous.Active && previous.BaseCheckOverride {
		if err := e.updateFreeze(ctx, top, func(r *landfreeze.Record, readErr error) (*landfreeze.Record, error) {
			if readErr != nil {
				return nil, readErr
			}
			r.PRs = appendNew(r.PRs, pr)
			r.Checks = appendNew(r.Checks, first.Failed...)
			return r, nil
		}); err != nil {
			return res, err
		}
	} else if err := e.freezeLandedFailure(ctx, top, o.Base, []string{pr}, first.Failed); err != nil {
		return res, err
	}
	if !duplicate {
		e.Ledger().Note(root, ledger.Entry{Kind: ledger.KindEscape, PR: pr, Detail: ledger.EscapeDetail(culprit, first.Failed)})
	}
	e.Ledger().Note(root, ledger.Entry{Kind: ledger.KindBaseCheck, Detail: ledger.BaseCheckDetail(o.Base, "red", o.BaseSHA, first.Failed)})
	res.Verdict, res.Culprit, res.CulpritCommit, res.Changed = "red", pr, culprit, true
	return res, nil
}

// Line is the shared diagnosis note emitted by the CLI, gate and train.
func (r BaseCheck) Line() string {
	switch {
	case r.Verdict == "skipped":
		return "BASE-CHECK skipped — " + r.SkipReason
	case r.Excluded && r.Verdict == "green":
		return "BASE-CHECK green — known-red exclusions; cadence anchored"
	case r.Verdict == "flake":
		note := fmt.Sprintf("BASE-CHECK flake — %s passed on rerun at %s", strings.Join(r.Failed, ", "), strutil.ShortSHA(r.Commit))
		if r.Excluded {
			note += "; known-red exclusions; cadence anchored"
		}
		return note
	case r.Culprit != "":
		return fmt.Sprintf("BASE-CHECK red — culprit %s (%s): %s", r.Culprit, strutil.ShortSHA(r.CulpritCommit), strings.Join(r.Failed, ", "))
	default:
		return "BASE-CHECK " + r.Verdict
	}
}
