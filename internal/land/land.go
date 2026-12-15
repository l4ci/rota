// Package land owns "land this commit on base": the two adapters that put a
// verified commit on a branch, local git and the forge, and the rules they
// share. A merge is always pinned to a commit the caller verified, so a push
// after the check cannot land unreviewed, and a failed local merge gets one abort
// attempt here. Gates (verdict, approval, proof, provenance, freshness) stay with
// the callers, either before landing or through LandLocal's policy hooks.
package land

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/l4ci/rota/internal/git"
	"github.com/l4ci/rota/internal/tracker"
)

// ErrUnpinned is a merge asked for without the commit it was verified at.
var ErrUnpinned = errors.New("land: no commit to pin the merge to")

// Git runs git in the tree being merged into.
type Git = git.Bound

// ConflictError is a local merge that conflicted. Aborted reports whether
// git confirmed the abort succeeded. Paths are the files git held unmerged
// before the abort, byte-exact; empty when they could not be listed.
type ConflictError struct {
	Out     string
	Paths   []string
	Aborted bool
}

func (e *ConflictError) Error() string {
	if e.Aborted {
		return "merge conflict; merge aborted"
	}
	return "merge conflict: " + e.Out
}

// MergeError is a local merge that failed for a reason other than a conflict.
// Out is git's own words.
type MergeError struct {
	Code int
	Out  string
}

func (e *MergeError) Error() string { return "git merge failed: " + e.Out }

// CleanupError retains both failures when recovery could not be confirmed.
// Callers must handle it before classifying the underlying merge failure.
type CleanupError struct {
	Merge   error
	Cleanup error
}

func (e *CleanupError) Error() string {
	return fmt.Sprintf("%v; %v; recovery unconfirmed: inspect 'git status' and retry 'git merge --abort' in the merge worktree", e.Merge, e.Cleanup)
}

func (e *CleanupError) Unwrap() []error { return []error{e.Merge, e.Cleanup} }

// RecoveryGit runs recovery in the same tree with a fresh, bounded context,
// even when the merge's caller was cancelled. It never resets or discards files.
func RecoveryGit(ctx context.Context, run git.Runner, dir string) Git {
	return func(args ...string) (git.Result, error) {
		cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), git.Timeout)
		defer cancel()
		return run(cleanupCtx, dir, args...)
	}
}

// MergeLocal merges commit into the current branch of run's tree with --no-ff.
// The commit is the pin: it is what the caller verified, not a branch name
// that can move. A failed or interrupted merge gets one abort attempt through
// recover, which must remain usable after run is cancelled (see RecoveryGit).
// A failed abort is a *CleanupError wrapping both failures, unless a
// non-conflict failure is confirmed to have left no merge state.
func MergeLocal(run Git, commit, msg string, recover Git) error {
	if commit == "" {
		return ErrUnpinned
	}
	res, err := run("merge", "--no-ff", "-m", msg, commit)
	if err == nil && res.ExitCode == 0 {
		return nil
	}
	out := res.Stdout + res.Stderr
	var conflict *ConflictError
	if err == nil {
		if git.IsMergeConflict(out) {
			conflict = &ConflictError{Out: out}
			// Read before the abort clears the index. The list only words the
			// report, so a failed read does not change the outcome.
			conflict.Paths, _ = git.UnmergedPaths(run)
			err = conflict
		} else {
			err = &MergeError{Code: res.ExitCode, Out: out}
		}
	} else if out != "" {
		err = errors.Join(err, &MergeError{Code: res.ExitCode, Out: out})
	}
	abort, abortErr := recover("merge", "--abort")
	if abortErr != nil || abort.ExitCode != 0 {
		if conflict == nil {
			// Git can refuse before starting a merge, leaving nothing to abort.
			// Only exit 1 confirms absence; probe errors leave recovery unconfirmed.
			state, stateErr := recover("rev-parse", "-q", "--verify", "MERGE_HEAD")
			if stateErr == nil && state.ExitCode == 1 {
				return err
			}
		}
		detail := fmt.Sprintf("git merge --abort failed (exit %d): %s", abort.ExitCode, strings.TrimSpace(abort.Stdout+abort.Stderr))
		if abortErr != nil {
			abortErr = fmt.Errorf("%s: %w", detail, abortErr)
		} else {
			abortErr = errors.New(detail)
		}
		return &CleanupError{Merge: err, Cleanup: abortErr}
	}
	if conflict != nil {
		conflict.Aborted = true
	}
	return err
}

// Requester is the tracker's merge request; Merger its confirmed merge.
type (
	Requester interface {
		PRRequestMerge(ctx context.Context, pr int, o tracker.MergeOpts) error
	}
	Merger interface {
		PRMerge(ctx context.Context, pr int, o tracker.MergeOpts) (string, error)
	}
)

// RequestForge asks the forge to merge PR pr pinned to head, the commit the
// caller verified; the forge refuses it when the PR head has moved. It does
// not confirm the merge landed.
func RequestForge(ctx context.Context, f Requester, pr int, head string, deleteBranch bool) error {
	if head == "" {
		return ErrUnpinned
	}
	return f.PRRequestMerge(ctx, pr, tracker.MergeOpts{HeadSHA: head, DeleteBranch: deleteBranch})
}

// MergeRefusedError is the forge refusing to merge a PR: the merge call failed,
// or left the PR unmerged. Nothing was merged.
type MergeRefusedError struct {
	PR  int
	Err error
}

func (e *MergeRefusedError) Error() string { return e.Err.Error() }
func (e *MergeRefusedError) Unwrap() error { return e.Err }

// MergeForge is RequestForge plus the confirmation: it returns the merge
// commit sha. A merge the forge refused is a *MergeRefusedError. A request the
// forge accepted whose confirmation failed is a *tracker.UnconfirmedError,
// returned with the sha it names, if any. An unreachable forge passes through
// unchanged.
func MergeForge(ctx context.Context, f Merger, pr int, head string, deleteBranch bool) (string, error) {
	if head == "" {
		return "", ErrUnpinned
	}
	sha, err := f.PRMerge(ctx, pr, tracker.MergeOpts{HeadSHA: head, DeleteBranch: deleteBranch})
	var unconfirmed *tracker.UnconfirmedError
	if errors.As(err, &unconfirmed) {
		return unconfirmed.SHA, err
	}
	if tracker.IsKind(err, tracker.KindFailed) {
		return "", &MergeRefusedError{PR: pr, Err: err}
	}
	return sha, err
}
