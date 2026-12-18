// Package ship holds the rules behind `rota ship undo`: which merge it may
// roll back and what must refuse first. The CLI owns flags, envelopes and
// exit codes; this package decides, and resets only in ApplyUndo.
package ship

import (
	"fmt"
	"slices"
	"strings"

	"github.com/l4ci/rota/internal/blockedby"
	"github.com/l4ci/rota/internal/land"
	"github.com/l4ci/rota/internal/pystr"
)

// PartialError means the reset already happened and the restore failed after.
type PartialError struct {
	Head string // short HEAD after the reset
	Err  error
}

func (e *PartialError) Error() string {
	return fmt.Sprintf("the reset already happened (HEAD is now %s), but restoring an item failed: %v", e.Head, e.Err)
}

func (e *PartialError) Unwrap() error { return e.Err }

// UndoOpts are the caller's choices for PlanUndo.
type UndoOpts struct {
	Cycle     string // merge commit to undo; "" means the newest cycle merge on base
	AllowPost bool   // permit commits made after the merge
	// IDs lists the item IDs whose done lines carry one of the cycle's short
	// hashes. Nil means none; the backlog stays with the caller. An error
	// (an unreadable source) refuses the plan: no ids is not the same as unknown ids.
	IDs func(hashes map[string]bool) ([]string, error)
}

// UndoPlan is what an undo would do, resolved and checked.
type UndoPlan struct {
	Base      string
	Merge     string // full hash of the cycle merge
	Short     string
	Subject   string
	PreMerge  string // first parent: where the base resets to
	PreShort  string
	PostCount int // first-parent commits after the merge
	IDs       []string
}

// PlanUndo resolves the cycle merge on base and applies every guard, running
// only read-only git. cur is the checked-out branch ("" when detached) and
// dirty reports uncommitted changes; the caller reads both.
func PlanUndo(g Git, base, cur string, dirty bool, o UndoOpts) (UndoPlan, error) {
	if cur != base {
		if cur == "" {
			cur = "(detached HEAD)"
		}
		return UndoPlan{}, &Refusal{By: blockedby.NotOnBaseBranch, Msg: fmt.Sprintf("must run on the base branch (%s), currently on %s", base, cur)}
	}
	if dirty {
		return UndoPlan{}, &Refusal{By: blockedby.DirtyTreeShip, Msg: "uncommitted changes: stash (`git stash`) or commit before running ship undo"}
	}

	var merge, subject string
	if o.Cycle != "" {
		res, err := g.Run("rev-parse", "--verify", o.Cycle+"^{commit}")
		if err != nil {
			return UndoPlan{}, err
		}
		if res.ExitCode != 0 {
			return UndoPlan{}, &NotFoundError{Msg: fmt.Sprintf("--cycle hash '%s' is not a valid commit", o.Cycle)}
		}
		merge = line(res.Stdout)
		parents, err := out(g, "rev-list", "--parents", "-n", "1", merge)
		if err != nil {
			return UndoPlan{}, err
		}
		if len(strings.Fields(parents)) < 3 {
			return UndoPlan{}, &Refusal{By: blockedby.NotAMerge, Msg: fmt.Sprintf("--cycle commit %s is not a merge commit", o.Cycle)}
		}
		if subject, err = out(g, "log", "-1", "--pretty=%s", merge); err != nil {
			return UndoPlan{}, err
		}
		if !land.IsCycleMerge(subject) {
			return UndoPlan{}, &Refusal{By: blockedby.MergeSubject, Msg: fmt.Sprintf("--cycle commit %s has subject not matching '^merge: ' (subject: %s)", o.Cycle, subject)}
		}
		// Anywhere else, resetting to its first parent moves the base onto
		// history it never had.
		history, err := out(g, "rev-list", "--first-parent", base)
		if err != nil {
			return UndoPlan{}, err
		}
		if !slices.Contains(strings.Split(history, "\n"), merge) {
			return UndoPlan{}, &Refusal{By: blockedby.NotOnBaseHistory, Msg: fmt.Sprintf("--cycle commit %s is not on the first-parent history of %s", o.Cycle, base)}
		}
	} else {
		var err error
		if merge, subject, err = latestCycleMerge(g, base); err != nil {
			return UndoPlan{}, err
		}
	}

	p := UndoPlan{Base: base, Merge: merge, Subject: subject}
	var err error
	if p.Short, err = out(g, "rev-parse", "--short", merge); err != nil {
		return UndoPlan{}, err
	}
	if p.PreMerge, err = out(g, "rev-parse", merge+"^1"); err != nil {
		return UndoPlan{}, err
	}
	if p.PreShort, err = out(g, "rev-parse", "--short", p.PreMerge); err != nil {
		return UndoPlan{}, err
	}
	tip, err := out(g, "rev-parse", merge+"^2")
	if err != nil {
		return UndoPlan{}, err
	}

	post, err := out(g, "log", "--first-parent", "--oneline", merge+".."+base)
	if err != nil {
		return UndoPlan{}, err
	}
	if post != "" {
		p.PostCount = len(strings.Split(post, "\n"))
	}
	if p.PostCount > 0 && !o.AllowPost {
		return UndoPlan{}, &Refusal{By: blockedby.PostMergeCommits, Msg: fmt.Sprintf("%d commit(s) on %s after the cycle merge %s: %s", p.PostCount, base, p.Short, listCommits(post)),
			Hint: "pass --allow-post-merge to discard them, or reset manually first"}
	}

	// A remote ref at the cycle tip means the cycle went through a PR.
	refs, err := out(g, "for-each-ref", "--format=%(refname:short)", "--points-at", tip, "refs/remotes/")
	if err != nil {
		return UndoPlan{}, err
	}
	if refs != "" {
		return UndoPlan{}, &Refusal{By: blockedby.PRMode, Msg: fmt.Sprintf("PR-mode cycle: rolling back upstream PRs is manual (gh pr close / git revert); remote ref(s) at the cycle tip: %s",
			strings.Join(strings.Split(refs, "\n"), ", "))}
	}

	// The merge's own hash is what `ship finish --commit <merge>` records.
	hashes := map[string]bool{p.Short: true}
	hs, err := out(g, "log", "--pretty=%h", merge+"^1.."+merge+"^2")
	if err != nil {
		return UndoPlan{}, err
	}
	for _, h := range strings.Split(hs, "\n") {
		if h = pystr.Strip(h); h != "" {
			hashes[h] = true
		}
	}
	if o.IDs != nil {
		if p.IDs, err = o.IDs(hashes); err != nil {
			return UndoPlan{}, err
		}
	}
	return p, nil
}

// latestCycleMerge is the newest cycle merge on the first-parent history of
// base. Commits above it are for the post-merge guard to judge. With no cycle
// merge at all, the shape of HEAD names the refusal.
func latestCycleMerge(g Git, base string) (merge, subject string, err error) {
	merges, err := out(g, "log", "--first-parent", "--merges", "--pretty=%H %s", base)
	if err != nil {
		return "", "", err
	}
	for _, l := range strings.Split(merges, "\n") {
		if h, s, _ := strings.Cut(l, " "); land.IsCycleMerge(s) {
			return h, s, nil
		}
	}
	parents, err := out(g, "rev-list", "--parents", "-1", "HEAD")
	if err != nil {
		return "", "", err
	}
	switch n := len(strings.Fields(parents)); n {
	case 3:
		newest, _, _ := strings.Cut(merges, "\n")
		_, s, _ := strings.Cut(newest, " ")
		return "", "", &Refusal{By: blockedby.MergeSubject, Msg: fmt.Sprintf("most recent merge on %s is not a rota cycle merge (subject: %s)", base, s)}
	case 2:
		return "", "", &Refusal{By: blockedby.NotAMerge, Msg: "HEAD is not a merge commit; undo is not supported for this shape",
			Hint: "revert it instead: git revert HEAD (squash- and rebase-merges leave one parent)"}
	default:
		return "", "", &Refusal{By: blockedby.NotAMerge, Msg: fmt.Sprintf("unexpected HEAD shape (%d parents); manual investigation required", n-1)}
	}
}

// listCommits joins `log --oneline` output into one line, naming at most ten.
func listCommits(log string) string {
	const most = 10
	lines := strings.Split(log, "\n")
	if more := len(lines) - most; more > 0 {
		lines = append(lines[:most], fmt.Sprintf("and %d more", more))
	}
	return strings.Join(lines, ", ")
}

// ApplyUndo resets the base branch to the commit before the merge, then
// calls restore with the plan's item IDs. The caller has already checked out
// base. A restore failure after the reset is a *PartialError.
func ApplyUndo(g Git, p UndoPlan, restore func(ids []string) error) error {
	if _, err := out(g, "reset", "--hard", p.Merge+"^1"); err != nil {
		return err
	}
	if len(p.IDs) > 0 && restore != nil {
		if err := restore(p.IDs); err != nil {
			head, _ := out(g, "rev-parse", "--short", "HEAD")
			return &PartialError{Head: head, Err: err}
		}
	}
	return nil
}
