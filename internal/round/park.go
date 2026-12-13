package round

import (
	"context"
	"fmt"
	"github.com/l4ci/rota/internal/blockedby"
	"github.com/l4ci/rota/internal/config"
	"github.com/l4ci/rota/internal/exitcode"
	"github.com/l4ci/rota/internal/git"
	"github.com/l4ci/rota/internal/stamp"
	"github.com/l4ci/rota/internal/strutil"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/l4ci/rota/internal/worker"
)

// remote is the configured git remote (git.remote, origin when unset), refused
// when it is not a valid remote name.
func (e Env) remote(root string) (string, error) { return config.GitRemote(e.Worker.Config(root)) }

// remoteName is remote for the read-only ref lookups, which never refuse: an
// invalid git.remote reads as origin there, and the verbs that fetch or push
// (assign, park, retarget) surface the refusal.
func (e Env) remoteName(root string) string {
	if e.Worker == nil {
		return "origin"
	}
	if r, err := e.remote(root); err == nil {
		return r
	}
	return "origin"
}

// Parked is what Park did to a slot's worktree.
type Parked struct {
	Branch   string // the work branch the slot was on (or recorded)
	Head     string // sha7 and subject of its tip, "" when it has none
	Salvaged bool   // a salvage commit was made
	Moved    bool   // the worktree was switched to park/<agent>
}

// isAncestor asks git.IsAncestorWith through e.Git: an unreadable ref is an
// error, never "not an ancestor".
func (e Env) isAncestor(ctx context.Context, dir, ancestor, descendant string) (bool, error) {
	return git.IsAncestorWith(func(args ...string) (int, error) {
		res, err := e.Git(ctx, dir, args...)
		return res.ExitCode, err
	}, ancestor, descendant)
}

func (e Env) gitOut(ctx context.Context, dir string, args ...string) (string, string, int) {
	res, err := e.Git(ctx, dir, args...)
	out, errOut, code := res.Stdout, res.Stderr, res.ExitCode
	if err != nil {
		msg, code := worker.StartFailure(err)
		return "", msg, code
	}
	return strings.TrimRight(out, "\n"), strings.TrimSpace(errOut), code
}

func unavailable(format string, a ...any) error {
	return &exitcode.Error{Exit: exitcode.ExitUnavailable, Message: fmt.Sprintf(format, a...)}
}

// dirtyPaths lists the worktree's changed paths as git.StatusPaths reads them.
// No -uall: an untracked directory is listed, and staged, by its own name.
func (e Env) dirtyPaths(ctx context.Context, wt string) ([]string, error) {
	res, err := e.Git(ctx, wt, e.statusArgs("--porcelain", "-z")...)
	if err != nil || res.ExitCode != 0 {
		return nil, unavailable("git status failed in %s: %s", wt, strings.TrimSpace(res.Stderr))
	}
	return git.StatusPaths(res.Stdout), nil
}

// refuseUnsafePark refuses (blockedBy merge-in-progress or gate-running) a park
// of slot name's worktree while it is mid-merge or a gate or train holds the
// slot, the checks transfer and switch run. It changes nothing, so a caller
// runs it before any step with a side effect, such as killing the session.
func (e Env) refuseUnsafePark(ctx context.Context, root, verb string, s *worker.Slot) error {
	// assign decides the gate itself (refuseGate, #4248: it may take a done slot
	// whose own PR the gate holds), so only the merge check applies to it here.
	if verb != "assign" {
		if err := e.refuseWhileGateRuns(ctx, root, verb, s.Name()); err != nil {
			return err
		}
	}
	if e.mergeInProgress(ctx, s.Worktree()) {
		return blocked(blockedby.MergeInProgress, "slot %s is mid-merge (MERGE_HEAD) in its worktree: wait for the worker to commit or abort it before %s", s.Name(), verb)
	}
	return nil
}

// Park frees a slot's worktree without losing its work, the sequence return,
// transfer and reclaim share. It salvages the worktree when dirty (stages the
// dirty paths by name, never -A, and commits `wip: parked from <slot> (rota
// round <verb>)`), pushes the work branch to origin (`git push -u origin
// <branch>`, no force) and only after the push succeeded switches the worktree
// to park/<agent> at the base. A failed push or a rejected commit leaves the
// slot as found (exit 5): a salvage commit already made is taken back.
//
// A slot already off its work branch (a repeated call) only pushes again; a
// slot with no work branch is a no-op.
func (e Env) Park(ctx context.Context, root, name, verb string) (Parked, error) {
	var p Parked
	reg, err := worker.LoadRegistry(root)
	if err != nil {
		return p, err
	}
	s := reg.Slot(name)
	if s == nil {
		return p, &exitcode.Error{Exit: exitcode.ExitResolution, Message: fmt.Sprintf("slot %s is not in the pool", name)}
	}
	if err := fenceExternal(s, verb, "move a worktree"); err != nil {
		return p, err
	}
	wt := s.Worktree()
	if fi, err := os.Stat(wt); wt == "" || err != nil || !fi.IsDir() {
		return p, &exitcode.Error{Exit: exitcode.ExitResolution, Message: fmt.Sprintf("slot %s worktree missing: %s", name, wt)}
	}
	if err := e.refuseUnsafePark(ctx, root, verb, s); err != nil {
		return p, err
	}
	base := strutil.FirstNonEmpty(s.Base(), e.Base)
	parkBr := worker.ParkBranch(name)
	cur, curErr, curCode := e.gitOut(ctx, wt, "symbolic-ref", "--short", "-q", "HEAD")
	if curCode > 1 { // 1 is a detached HEAD; anything else is a read that failed, so the slot is not freed on a guess
		return p, unavailable("could not read HEAD of slot %s (git exit %d): %s", name, curCode, curErr)
	}
	branch := strutil.FirstNonEmpty(s.Branch(), cur)
	p.Branch = branch
	headOf := func(ref string) string {
		out, _, code := e.gitOut(ctx, wt, "log", "-1", "--abbrev=7", "--format=%h %s", ref, "--")
		if code != 0 {
			return ""
		}
		return out
	}
	if branch == "" || branch == parkBr || branch == base {
		p.Head = headOf("HEAD")
		return p, nil
	}
	remote, err := e.remote(root)
	if err != nil {
		return p, unavailable("%v", err)
	}
	if _, _, code := e.gitOut(ctx, wt, "rev-parse", "--verify", "-q", "refs/heads/"+branch); code != 0 {
		return p, unavailable("branch %s of slot %s does not exist", branch, name)
	}

	if cur == branch {
		dirty, err := e.dirtyPaths(ctx, wt)
		if err != nil {
			return p, err
		}
		if len(dirty) > 0 {
			args := append([]string{"add", "--"}, dirty...)
			if _, errOut, code := e.gitOut(ctx, wt, args...); code != 0 {
				e.gitOut(ctx, wt, "reset", "-q")
				return p, unavailable("could not stage %s's changes: %s", name, errOut)
			}
			msg := fmt.Sprintf("wip: parked from %s (rota round %s)", name, verb)
			if _, errOut, code := e.gitOut(ctx, wt, "commit", "-q", "-m", msg); code != 0 {
				e.gitOut(ctx, wt, "reset", "-q")
				return p, unavailable("salvage commit in %s was rejected: %s", name, errOut)
			}
			p.Salvaged = true
		}
	}
	if _, errOut, code := e.gitOut(ctx, wt, "push", "-u", remote, branch); code != 0 {
		if p.Salvaged {
			e.gitOut(ctx, wt, "reset", "-q", "--mixed", "HEAD~1")
			p.Salvaged = false
		}
		return p, unavailable("git push %s %s failed, slot %s left as found: %s", remote, branch, name, errOut)
	}
	p.Head = headOf(branch)
	if cur == branch {
		// The push above ran over the network. A caller that took the worktree
		// meanwhile owns it: switching now would park its work (#5447).
		if now, _, code := e.gitOut(ctx, wt, "symbolic-ref", "--short", "-q", "HEAD"); code != 0 || now != branch {
			return p, unavailable("slot %s worktree moved off %s while it was parked: left as found", name, branch)
		}
		if _, errOut, code := e.gitOut(ctx, wt, "switch", "-q", "-C", parkBr, base); code != 0 {
			return p, unavailable("could not switch %s to %s at %s: %s", name, parkBr, base, errOut)
		}
		p.Moved = true
		e.Worker.ClearLabel(ctx, root, name)
	}
	return p, nil
}

// StallInput is one slot as Stalled judges it.
type StallInput struct {
	Worktree, Base string
	Remote         string // the git remote whose <remote>/<Base> work is measured against; "" reads origin
	Holds          bool   // the slot holds an issue
	Alive          bool   // its host agent is alive
	Escalated      bool   // an open escalation waits on it
	ActiveAt       string // the registry's activeAt, RFC 3339 UTC, "" when absent
	Minutes        int    // round.stallMinutes; 0 turns the check off
}

// Stall is Stalled's verdict.
type Stall struct {
	Stalled bool
	Idle    time.Duration
	// Signal names what moved last: "commit", "uncommitted edit" or "state change".
	Signal string
}

// Stalled says whether a slot has made no progress for in.Minutes. Moved is the
// newest of: the committer time of the branch tip when it has commits past the
// base, the newest mtime among the worktree's dirty paths, and activeAt. A slot
// that holds no issue, whose agent is not alive (that is `dead`, not stalled),
// or that waits on an escalation is never stalled; neither is one with no
// signal at all. now is injectable so the threshold needs no sleeping.
func (e Env) Stalled(ctx context.Context, in StallInput, now time.Time) Stall {
	var st Stall
	if in.Minutes <= 0 || !in.Holds || !in.Alive || in.Escalated {
		return st
	}
	var last time.Time
	note := func(t time.Time, signal string) {
		if t.After(last) {
			last, st.Signal = t, signal
		}
	}
	if in.Worktree != "" {
		ref := git.RemoteBase(ctx, e.Git, in.Worktree, strutil.FirstNonEmpty(in.Remote, "origin"), in.Base)
		if ref != "" {
			if n, _, code := e.gitOut(ctx, in.Worktree, "rev-list", "--count", ref+"..HEAD"); code == 0 && n != "0" && n != "" {
				if ts, _, code := e.gitOut(ctx, in.Worktree, "log", "-1", "--format=%ct", "HEAD"); code == 0 {
					if sec, err := strconv.ParseInt(ts, 10, 64); err == nil {
						note(time.Unix(sec, 0), "commit")
					}
				}
			}
		}
		if dirty, err := e.dirtyPaths(ctx, in.Worktree); err == nil {
			for _, p := range dirty {
				if fi, err := os.Stat(filepath.Join(in.Worktree, p)); err == nil {
					note(fi.ModTime(), "uncommitted edit")
				}
			}
		}
	}
	if t, err := stamp.Parse(in.ActiveAt); err == nil {
		note(t, "state change")
	}
	if last.IsZero() {
		return st
	}
	st.Idle = now.Sub(last)
	st.Stalled = st.Idle >= time.Duration(in.Minutes)*time.Minute
	return st
}

// statusArgs is `git status <flags>`, read-only under ReadOnly: git status may
// otherwise refresh the index, an optional write in a live worker worktree.
func (e Env) statusArgs(flags ...string) []string {
	args := append([]string{"status"}, flags...)
	if e.inspectReads {
		args = append([]string{"--no-optional-locks"}, args...)
	}
	return args
}
