// Package pushhook installs the worker's git effect-level push guard.
package pushhook

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/l4ci/rota/internal/git"
	"github.com/l4ci/rota/internal/repos"
	"github.com/l4ci/rota/internal/shlex"
)

// Executable names the installing binary; test fixtures point it at a built rota.
var Executable = os.Executable

// hookScript runs the rota that installed the hook, so a different rota first
// on PATH at push time (an older install, a build run through a variable)
// cannot answer. PATH is only the fallback when the installer has moved, and
// a fallback that predates pre-push fails with the fix, not "unknown command".
func hookScript(exe string) string {
	q := shlex.QuoteAlways(exe)
	return `#!/bin/sh
rota_bin=` + q + `
installed=$rota_bin
if [ ! -x "$rota_bin" ]; then
  rota_bin=$(command -v rota) || {
    echo "rota pre-push: no rota binary found ($installed is missing, none on PATH); install rota and run 'rota update'" >&2
    exit 1
  }
  if "$rota_bin" hook pre-push 2>&1 </dev/null | grep -q 'unknown command'; then
    echo "rota pre-push: $rota_bin predates the pre-push hook; run 'rota update' to install a current rota" >&2
    exit 1
  fi
fi
exec "$rota_bin" hook pre-push "$@"
`
}

// Directory is private to one worker checkout's git directory.
func Directory(ctx context.Context, run git.Runner, wt string) (string, error) {
	r := git.Repo{Dir: wt, Runner: run}
	gd, ok, err := r.Output(ctx, "rev-parse", "--absolute-git-dir")
	if err != nil {
		return "", err
	}
	if !ok || !filepath.IsAbs(gd) {
		return "", fmt.Errorf("cannot resolve absolute worker git directory")
	}
	top, ok, err := r.Toplevel(ctx)
	if err != nil {
		return "", err
	}
	if !ok || repos.Realpath(top) != repos.Realpath(wt) {
		return "", fmt.Errorf("push hook requires a worker worktree root, not a directory inside another checkout")
	}
	return filepath.Join(gd, "rota-hooks"), nil
}

// Install sets worktree-local hooksPath, retaining the project's hook directory.
// Other hooks are linked through; pre-push checks policy before chaining.
func Install(ctx context.Context, run git.Runner, poolRoot, wt string) error {
	if repos.Realpath(poolRoot) == repos.Realpath(wt) {
		return fmt.Errorf("cannot install a worker hook in the pool main checkout")
	}
	dir, err := Directory(ctx, run, wt)
	if err != nil {
		return err
	}
	r := git.Repo{Dir: wt, Runner: run}
	project, err := captureProjectHooks(ctx, r, dir)
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(dir, "pool-root"), []byte(repos.Realpath(poolRoot)), 0o600); err != nil {
		return err
	}
	if err := linkProjectHooks(dir, project); err != nil {
		return err
	}
	if err := writePushGuard(dir); err != nil {
		return err
	}
	if err := enableWorktreeConfig(ctx, r); err != nil {
		return err
	}
	return r.Check(ctx, "config", "--worktree", "core.hooksPath", dir)
}

// captureProjectHooks saves the effective project path before hooksPath is
// replaced; on reinstall, the saved path remains the source of project hooks.
func captureProjectHooks(ctx context.Context, r git.Repo, dir string) (string, error) {
	current, ok, err := r.Output(ctx, "config", "--get", "core.hooksPath")
	if err != nil {
		return "", err
	}
	if current == dir {
		original, err := os.ReadFile(filepath.Join(dir, "project-path"))
		return string(original), err
	}
	if !ok {
		cd, _, err := git.CommonDirVia(ctx, r.Runner, r.Dir)
		if err != nil {
			return "", err
		}
		current = filepath.Join(cd, "hooks")
	} else if !filepath.IsAbs(current) {
		current = filepath.Join(r.Dir, current)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	return current, os.WriteFile(filepath.Join(dir, "project-path"), []byte(current), 0o600)
}

func linkProjectHooks(dir, project string) error {
	entries, err := os.ReadDir(project)
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	var names []string
	for _, ent := range entries {
		if ent.Name() != "pre-push" {
			names = append(names, ent.Name())
		}
	}
	// Link standard hook names even when the project has not installed them
	// yet. Git ignores dangling links; they become active as soon as the
	// project creates their targets.
	names = append(names, strings.Fields(`applypatch-msg pre-applypatch post-applypatch pre-commit pre-merge-commit prepare-commit-msg commit-msg post-commit pre-rebase post-checkout post-merge pre-receive update proc-receive post-receive post-update reference-transaction push-to-checkout pre-auto-gc post-rewrite sendemail-validate fsmonitor-watchman p4-changelist p4-prepare-changelist p4-post-changelist p4-pre-submit post-index-change`)...)
	for _, name := range names {
		target := filepath.Join(dir, name)
		if _, err := os.Lstat(target); os.IsNotExist(err) {
			if err := os.Symlink(filepath.Join(project, name), target); err != nil {
				return err
			}
		}
	}
	return nil
}

func writePushGuard(dir string) error {
	exe, err := Executable()
	if err != nil {
		return fmt.Errorf("resolve installing rota binary: %w", err)
	}
	if resolved, err := filepath.EvalSymlinks(exe); err == nil {
		exe = resolved
	}
	return os.WriteFile(filepath.Join(dir, "pre-push"), []byte(hookScript(exe)), 0o755)
}

func enableWorktreeConfig(ctx context.Context, r git.Repo) error {
	// Enabling worktree config must not make shared core.worktree/core.bare
	// settings apply to linked worktrees. Refuse that unusual layout rather
	// than silently change how the main checkout is interpreted.
	enabled, _, err := r.Output(ctx, "config", "--bool", "extensions.worktreeConfig")
	if err != nil || enabled == "true" {
		return err
	}
	for _, key := range []string{"core.worktree", "core.bare"} {
		value, present, err := r.Output(ctx, "config", "--local", "--get", key)
		if err != nil {
			return err
		}
		if present && (key == "core.worktree" || strings.EqualFold(value, "true")) {
			return fmt.Errorf("move shared %s to main worktree config before installing worker hooks", key)
		}
	}
	return r.Check(ctx, "config", "--local", "extensions.worktreeConfig", "true")
}

// ProjectHook returns the saved hook path, interpreted from the worker root.
func ProjectHook(ctx context.Context, run git.Runner, wt string) (string, error) {
	dir, err := Directory(ctx, run, wt)
	if err != nil {
		return "", err
	}
	b, err := os.ReadFile(filepath.Join(dir, "project-path"))
	if err != nil {
		return "", err
	}
	return filepath.Join(string(b), "pre-push"), nil
}

// PoolRoot finds the registry owner captured by the installer, including for
// legacy standalone worker clones that do not share the pool's git directory.
func PoolRoot(ctx context.Context, run git.Runner, wt string) (string, error) {
	dir, err := Directory(ctx, run, wt)
	if err != nil {
		return "", err
	}
	path := filepath.Join(dir, "pool-root")
	b, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	if !filepath.IsAbs(string(b)) {
		return "", fmt.Errorf("worker hook file %s has no absolute pool root", path)
	}
	return string(b), nil
}
