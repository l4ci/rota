// Package git is the git layer of the A8 verbs (#52): base-branch
// resolution, clean-tree and feature-branch checks, branch creation and the
// umbrella worktree layout, ported from bin/hv-base-branch,
// hv-guard-clean, hv-guard-feature-branch, hv-multi-branch-create,
// hv-worktree-path and hv-require-git-context.
package git

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/l4ci/rota/internal/proc"
)

// Timeout bounds one git call.
const Timeout = 2 * time.Minute

// ErrNoGit is returned when the git binary cannot be run.
var ErrNoGit = errors.New("git is not installed")

// IsMergeConflict reports whether the output of a failed `git merge` says the
// merge conflicted, as opposed to failing for another reason (no committer
// identity, a hook, a locked index). It matches git's C-locale words, which
// Run asks for.
func IsMergeConflict(out string) bool {
	return strings.Contains(out, "CONFLICT") || strings.Contains(out, "Automatic merge failed")
}

// Repo runs git in Dir ("" is the process cwd), through Runner when set and
// Exec otherwise.
type Repo struct {
	Dir    string
	Runner Runner
}

// Result is one git call: what proc reports for any command.
type Result = proc.Result

// Runner runs git with args in dir. A non-zero exit is a Result, not an error;
// err is ErrNoGit when git is missing, or the context's error. It is the
// injection point for every layer that runs git: tests fake it, production
// passes Exec. A Runner owns the git policy (the C locale, the git timeout and
// ErrNoGit), so it keeps this signature rather than taking a proc.Cmd.
type Runner func(ctx context.Context, dir string, args ...string) (Result, error)

// Bound is a Runner with its context and directory fixed: git run in one tree.
// It is the shape the landing code (internal/land) and the worker closures
// share, so a test fakes one signature.
type Bound func(args ...string) (Result, error)

// In binds r to ctx and dir.
func (r Runner) In(ctx context.Context, dir string) Bound {
	return func(args ...string) (Result, error) { return r(ctx, dir, args...) }
}

// Exec is the production Runner.
func Exec(ctx context.Context, dir string, args ...string) (Result, error) {
	return via(proc.Run, ctx, dir, args...)
}

// Via is a Runner that runs git through run, with the policy every git call
// shares: for a layer whose injected process runner also fakes git.
func Via(run proc.Runner) Runner {
	return func(ctx context.Context, dir string, args ...string) (Result, error) {
		return via(run, ctx, dir, args...)
	}
}

// via runs git through a process runner with the policy every git call shares:
// the git timeout and the C locale. git translates its messages ("CONFLICT
// (content)" among them) in some locales; callers match on them, so ask for
// the C locale.
func via(run proc.Runner, ctx context.Context, dir string, args ...string) (Result, error) {
	res, err := run(ctx, proc.Cmd{
		Name: "git", Args: args, Dir: dir, Timeout: Timeout,
		Env: []string{"LC_ALL=C", "LANGUAGE=C"},
	})
	if errors.Is(err, exec.ErrNotFound) {
		return Result{}, ErrNoGit
	}
	return res, err
}

// Run runs git with args. A non-zero exit is a Result, not an error; err is
// ErrNoGit when git is missing, or the context's error.
func (r Repo) Run(ctx context.Context, args ...string) (Result, error) {
	return r.runner()(ctx, r.Dir, args...)
}

// runner is Runner, or Exec when none is set.
func (r Repo) runner() Runner {
	if r.Runner == nil {
		return Exec
	}
	return r.Runner
}

// Ok reports whether a call exited 0; a failure to run is an error.
func (r Repo) Ok(ctx context.Context, args ...string) (bool, error) {
	res, err := r.Run(ctx, args...)
	if err != nil {
		return false, err
	}
	return res.ExitCode == 0, nil
}

// Verify reports whether ref resolves (`git rev-parse --verify`).
func (r Repo) Verify(ctx context.Context, ref string) (bool, error) {
	return r.Ok(ctx, "rev-parse", "--verify", "-q", ref)
}

// Base resolves the base branch: the configured one when set, else main,
// master, trunk, then origin/HEAD. A configured branch that does not exist is
// not replaced by a conventional name: it comes back as (configured, false),
// so a typo in git.baseBranch surfaces. ok is false when none resolves.
func (r Repo) Base(ctx context.Context, configured string) (base string, ok bool, err error) {
	if configured != "" {
		found, err := r.Verify(ctx, configured)
		return configured, found, err
	}
	for _, b := range []string{"main", "master", "trunk"} {
		if found, err := r.Verify(ctx, b); err != nil || found {
			return b, found, err
		}
	}
	res, err := r.Run(ctx, "symbolic-ref", "refs/remotes/origin/HEAD")
	if err != nil || res.ExitCode != 0 {
		return "", false, err
	}
	head := strings.TrimRight(res.Stdout, "\n")
	if head == "" {
		return "", false, nil
	}
	return strings.TrimPrefix(head, "refs/remotes/origin/"), true, nil
}

// CurrentBranch is the checked-out branch, "" when HEAD is detached or
// unreadable.
func (r Repo) CurrentBranch(ctx context.Context) (string, error) {
	res, err := r.Run(ctx, "rev-parse", "--abbrev-ref", "HEAD")
	if err != nil {
		return "", err
	}
	b := strings.TrimRight(res.Stdout, "\n")
	if res.ExitCode != 0 || b == "HEAD" {
		return "", nil
	}
	return b, nil
}

// IsRepo reports whether Dir is inside a git work tree or git dir.
func (r Repo) IsRepo(ctx context.Context) (bool, error) {
	return r.Ok(ctx, "rev-parse", "--git-dir")
}

// Dirty reports uncommitted changes (`git status --porcelain` not empty).
// ok is false when status itself fails (not a repo).
func (r Repo) Dirty(ctx context.Context) (dirty, ok bool, err error) {
	res, err := r.Run(ctx, "status", "--porcelain")
	if err != nil || res.ExitCode != 0 {
		return false, false, err
	}
	return strings.TrimSpace(res.Stdout) != "", true, nil
}

// DirtyPaths lists the paths `git status` reports as changed, as git names
// them: relative to the repository root, unquoted, and for a rename or copy the
// destination only. ok is false when status itself fails (not a repo).
func (r Repo) DirtyPaths(ctx context.Context) (paths []string, ok bool, err error) {
	res, err := r.Run(ctx, "status", "--porcelain", "-z")
	if err != nil || res.ExitCode != 0 {
		return nil, false, err
	}
	return StatusPaths(res.Stdout), true, nil
}

// StatusPaths parses `git status --porcelain -z` output into the changed
// paths: each entry is "XY <path>", and a rename or copy in either column is
// followed by its source as a bare entry, which is not a dirty path of its own.
func StatusPaths(out string) []string {
	var paths []string
	ents := strings.Split(out, "\x00")
	for i := 0; i < len(ents); i++ {
		ent := ents[i]
		if len(ent) < 4 {
			continue
		}
		paths = append(paths, ent[3:])
		if ent[0] == 'R' || ent[0] == 'C' || ent[1] == 'R' || ent[1] == 'C' {
			i++
		}
	}
	return paths
}

// HasHead reports whether the repo has a first commit.
func (r Repo) HasHead(ctx context.Context) (bool, error) {
	return r.Verify(ctx, "HEAD")
}

// BranchExists reports whether refs/heads/<name> exists.
func (r Repo) BranchExists(ctx context.Context, name string) (bool, error) {
	return r.Ok(ctx, "show-ref", "--verify", "--quiet", "refs/heads/"+name)
}

// IsBranchName says whether name is a branch name as written: not an option, a
// glob or a shorthand such as @{-1}, which git expands to another branch.
func (r Repo) IsBranchName(ctx context.Context, name string) (bool, error) {
	if name == "" || strings.HasPrefix(name, "-") {
		return false, nil
	}
	out, ok, err := r.Output(ctx, "check-ref-format", "--branch", name)
	return ok && out == name, err
}

// CreateBranch creates name at HEAD without switching to it. msg is git's
// stderr when it refuses.
func (r Repo) CreateBranch(ctx context.Context, name string) (msg string, ok bool, err error) {
	res, err := r.Run(ctx, "branch", name)
	if err != nil {
		return "", false, err
	}
	return strings.TrimSpace(res.Stderr), res.ExitCode == 0, nil
}

// Output runs git and returns stdout with trailing newlines trimmed. ok is
// false when git exited non-zero; a failure to run is an error.
func (r Repo) Output(ctx context.Context, args ...string) (s string, ok bool, err error) {
	res, err := r.Run(ctx, args...)
	if err != nil || res.ExitCode != 0 {
		return "", false, err
	}
	return strings.TrimRight(res.Stdout, "\n"), true, nil
}

// Check runs git and returns nil on exit 0. A non-zero exit is an error
// carrying git's stderr, or its exit status when stderr is empty.
func (r Repo) Check(ctx context.Context, args ...string) error {
	res, err := r.Run(ctx, args...)
	if err != nil {
		return err
	}
	if res.ExitCode != 0 {
		if msg := strings.TrimSpace(res.Stderr); msg != "" {
			return errors.New(msg)
		}
		return fmt.Errorf("git %s: exit status %d", strings.Join(args, " "), res.ExitCode)
	}
	return nil
}

// CommonDirVia is the absolute, symlink-resolved git common dir of dir, so a
// linked worktree resolves to its main repository's .git and every spelling of
// the path agrees. ok is false when dir is not in a repository; dir "" is the
// process cwd.
func CommonDirVia(ctx context.Context, run Runner, dir string) (string, bool, error) {
	res, err := run(ctx, dir, "rev-parse", "--git-common-dir")
	if err != nil || res.ExitCode != 0 {
		return "", false, err
	}
	p := strings.TrimSpace(res.Stdout)
	if !filepath.IsAbs(p) {
		base := dir
		if base == "" {
			if base, err = os.Getwd(); err != nil {
				return "", false, err
			}
		}
		p = filepath.Join(base, p)
	}
	if real, err := filepath.EvalSymlinks(p); err == nil {
		p = real
	}
	return filepath.Clean(p), true, nil
}

// Toplevel is the root of Dir's work tree; ok is false outside one.
func (r Repo) Toplevel(ctx context.Context) (string, bool, error) {
	return r.Output(ctx, "rev-parse", "--show-toplevel")
}

// ShortHead is HEAD's abbreviated hash; ok is false without a first commit.
func (r Repo) ShortHead(ctx context.Context) (string, bool, error) {
	return r.Output(ctx, "rev-parse", "--short", "HEAD")
}

// LastCommitDate is the committer date (YYYY-MM-DD) of the newest commit that
// touched path; ok is false when git fails or the path has no history.
func (r Repo) LastCommitDate(ctx context.Context, path string) (string, bool, error) {
	d, ok, err := r.Output(ctx, "log", "-1", "--format=%cs", "--", path)
	return d, ok && d != "", err
}

// CommitsSince counts the commits reachable from HEAD but not from rev; ok is
// false when rev does not resolve to a commit or git fails.
func (r Repo) CommitsSince(ctx context.Context, rev string) (int, bool, error) {
	out, ok, err := r.Output(ctx, "rev-list", "--count", rev+"^{commit}..HEAD")
	if !ok || err != nil {
		return 0, false, err
	}
	n, convErr := strconv.Atoi(out)
	return n, convErr == nil, nil
}

// ForEachRef lists the short names of the refs under prefix
// ("refs/heads/spike/"); ok is false when git fails.
func (r Repo) ForEachRef(ctx context.Context, prefix string) ([]string, bool, error) {
	o, ok, err := r.Output(ctx, "for-each-ref", "--format=%(refname:short)", prefix)
	if err != nil || !ok {
		return nil, false, err
	}
	var refs []string
	for _, l := range strings.Split(o, "\n") {
		if l = strings.TrimSpace(l); l != "" {
			refs = append(refs, l)
		}
	}
	return refs, true, nil
}

// WorktreePath is the umbrella's Layout B worktree for a sub-repo branch.
func WorktreePath(umbrella, repo, branch string) string {
	return umbrella + "/.claude/worktrees/" + repo + "/" + branch
}
