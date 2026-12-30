// Package ship holds the rules behind `rota ship undo`: which merge it may
// roll back and what must refuse first. The CLI owns flags, envelopes and
// exit codes; this package decides, and resets only in ApplyUndo.
package ship

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/l4ci/rota/internal/backlog"
	"github.com/l4ci/rota/internal/blockedby"
	"github.com/l4ci/rota/internal/fsio"
	"github.com/l4ci/rota/internal/land"
	"github.com/l4ci/rota/internal/pystr"
)

// PartialError means the reset already happened and the restore failed after.
type PartialError struct {
	Head string // short HEAD after the reset
	Err  error
}

func (e *PartialError) Error() string {
	return fmt.Sprintf("the reset already happened (HEAD is now %s), but restoring the backlog failed: %v", e.Head, e.Err)
}

func (e *PartialError) Unwrap() error { return e.Err }

// UndoOpts are the caller's choices for PlanUndo.
type UndoOpts struct {
	Cycle     string // merge commit to undo; "" means the newest cycle merge on base
	AllowPost bool   // permit commits made after the merge
	// Owns reports whether a path, relative to the work tree root, is a file the
	// backlog's own writes leave dirty. Nil means none.
	Owns func(path string) bool
	// BacklogUntouched means the reset does not touch the backlog: it is outside
	// the work tree, as in an umbrella, or git does not track it.
	BacklogUntouched bool
	// IDs lists the item IDs whose done lines undone accepts, given the line's ID
	// and short hash. Nil means none; the backlog stays with the caller. An error
	// (an unreadable source) refuses the plan: no ids is not the same as unknown ids.
	IDs func(undone func(id, hash string) (bool, error)) ([]string, error)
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
	// Keep lists the backlog files, relative to the work tree root, that
	// ApplyUndo carries over the reset. Empty unless one of them is dirty.
	Keep []string
}

// PlanUndo resolves the cycle merge on base and applies every guard, running
// only read-only git. cur is the checked-out branch ("" when detached) and
// dirty lists the uncommitted paths, relative to the work tree root; the caller
// reads both.
func PlanUndo(g Git, base, cur string, dirty []string, o UndoOpts) (UndoPlan, error) {
	if cur != base {
		if cur == "" {
			cur = "(detached HEAD)"
		}
		return UndoPlan{}, &Refusal{By: blockedby.NotOnBaseBranch, Msg: fmt.Sprintf("must run on the base branch (%s), currently on %s", base, cur)}
	}
	owns := o.Owns
	if owns == nil {
		owns = func(string) bool { return false }
	}
	if foreign := slices.DeleteFunc(slices.Clone(dirty), owns); len(foreign) > 0 {
		// By name: a stash of the whole tree also hides the uncommitted done lines.
		return UndoPlan{}, &Refusal{By: blockedby.DirtyTreeShip, Msg: "uncommitted changes in " + listSome(foreign),
			Hint: "stash them by name (`git stash push -u -- <path>`) before running ship undo"}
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
		return UndoPlan{}, &Refusal{By: blockedby.PostMergeCommits, Msg: fmt.Sprintf("%d commit(s) on %s after the cycle merge %s: %s", p.PostCount, base, p.Short, listSome(strings.Split(post, "\n"))),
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

	// The cycle's own commits and the merge, which `ship finish --commit <merge>`
	// records. A backlog that survives the reset also holds later cycles' done
	// lines, whose commits go too; a reset one has lost those lines, so there is
	// nothing to reopen.
	last := merge
	if len(dirty) > 0 || o.BacklogUntouched {
		last = base
	}
	undone, err := undoneLines(g, base, merge+"^1.."+last)
	if err != nil {
		return UndoPlan{}, err
	}
	if o.IDs != nil {
		if p.IDs, err = o.IDs(undone); err != nil {
			return UndoPlan{}, err
		}
	}
	if len(dirty) > 0 {
		// All of the backlog or none: a done line and its count can sit on both
		// sides of a commit, and a reopen needs the two together.
		changed, err := out(g, "diff", "--name-only", "--no-renames", "-z", merge+"^1", base)
		if err != nil {
			return UndoPlan{}, err
		}
		p.Keep = slices.Clone(dirty)
		for _, f := range strings.Split(changed, "\x00") {
			if owns(f) && !slices.Contains(p.Keep, f) {
				p.Keep = append(p.Keep, f)
			}
		}
		slices.Sort(p.Keep)
	}
	return p, nil
}

// undoneLines returns the rule for a done line whose work goes with the commits
// in span, a range on base: it carries the hash of one of them, or one of them
// names its item, as ship finish reads them, and a rebase replaced its commit.
func undoneLines(g Git, base, span string) (func(id, hash string) (bool, error), error) {
	hs, err := out(g, "log", "--pretty=%h", span)
	if err != nil {
		return nil, err
	}
	hashes := map[string]bool{}
	for _, h := range strings.Split(hs, "\n") {
		if h = pystr.Strip(h); h != "" {
			hashes[h] = true
		}
	}
	bodies, err := out(g, "log", "--no-merges", "--format=%B", span)
	if err != nil {
		return nil, err
	}
	named := backlog.FindItemIDs(bodies, "")
	// A rebase keeps the author, the author date and the subject. A commit that
	// matches one on the rest of base landed with another cycle, rebased or not.
	const identity = "%at %ae %s"
	landed := map[string]bool{}
	if len(named) > 0 {
		log, err := out(g, "log", "--format=%h "+identity, base)
		if err != nil {
			return nil, err
		}
		for _, l := range strings.Split(log, "\n") {
			if h, who, _ := strings.Cut(l, " "); !hashes[h] {
				landed[who] = true
			}
		}
	}
	return func(id, hash string) (bool, error) {
		if hashes[hash] || !slices.Contains(named, id) {
			return hashes[hash], nil
		}
		res, err := g.Run("log", "-1", "--format="+identity, "--end-of-options", hash+"^{commit}", "--")
		// A commit this clone does not have proves nothing: its item stays closed.
		if err != nil || res.ExitCode != 0 {
			return false, err
		}
		return !landed[line(res.Stdout)], nil
	}, nil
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

// listSome joins entries into one line, naming at most ten.
func listSome(entries []string) string {
	const most = 10
	if more := len(entries) - most; more > 0 {
		entries = append(slices.Clone(entries[:most]), fmt.Sprintf("and %d more", more))
	}
	return strings.Join(entries, ", ")
}

// ApplyUndo resets the base branch to the commit before the merge, puts the
// plan's Keep files back as they were, then calls restore with the plan's item
// IDs. The caller has already checked out base; top is its work tree root. A
// failure after the reset is a *PartialError.
func ApplyUndo(g Git, top string, p UndoPlan, restore func(ids []string) error) error {
	putBack, err := holdFiles(top, p.Keep)
	if err != nil {
		return err
	}
	if _, err := out(g, "reset", "--hard", p.Merge+"^1"); err != nil {
		// A reset can fail half way, with some of the files already replaced.
		return errors.Join(err, putBack())
	}
	err = putBack()
	if err == nil && len(p.IDs) > 0 && restore != nil {
		err = restore(p.IDs)
	}
	if err != nil {
		head, _ := out(g, "rev-parse", "--short", "HEAD")
		return &PartialError{Head: head, Err: err}
	}
	return nil
}

// holdFiles reads paths under top; putBack writes each back as it was read and
// removes the ones that did not exist. One failed file does not stop the rest.
func holdFiles(top string, paths []string) (putBack func() error, err error) {
	held := map[string][]byte{}
	for _, p := range paths {
		b, err := os.ReadFile(filepath.Join(top, p))
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, fsio.Unreadable(err)
		}
		held[p] = b
	}
	return func() error {
		var errs []error
		for _, p := range paths {
			file := filepath.Join(top, p)
			b, existed := held[p]
			if !existed {
				if err := os.Remove(file); err != nil && !errors.Is(err, os.ErrNotExist) {
					errs = append(errs, err)
				}
				continue
			}
			// The reset removes a directory it emptied.
			if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
				errs = append(errs, err)
			} else if err := fsio.WriteFileAtomic(file, b); err != nil {
				errs = append(errs, err)
			}
		}
		return errors.Join(errs...)
	}, nil
}
