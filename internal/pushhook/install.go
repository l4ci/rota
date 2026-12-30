// Package pushhook installs the worker's git effect-level push guard.
package pushhook

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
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
// Other hooks are forwarded there; pre-push checks policy before chaining.
func Install(ctx context.Context, run git.Runner, poolRoot, wt string) error {
	if repos.Realpath(poolRoot) == repos.Realpath(wt) {
		return fmt.Errorf("cannot install a worker hook in the pool main checkout")
	}
	dir, err := Directory(ctx, run, wt)
	if err != nil {
		return err
	}
	r := git.Repo{Dir: wt, Runner: run}
	saved, err := os.ReadFile(filepath.Join(dir, "project-path"))
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	project, err := projectHooks(ctx, r, dir, string(saved))
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(dir, "pool-root"), []byte(repos.Realpath(poolRoot)), 0o600); err != nil {
		return err
	}
	if err := forwardProjectHooks(dir, project, string(saved)); err != nil {
		return err
	}
	// Saved after forwarding, which needs the old path to know its own links.
	if err := os.WriteFile(filepath.Join(dir, "project-path"), []byte(project), 0o600); err != nil {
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

// HooksPath is the hooks directory git uses in wt when core.hooksPath is set.
func HooksPath(ctx context.Context, run git.Runner, wt string) (path string, set bool, err error) {
	paths, err := hooksPaths(ctx, run, wt)
	if err != nil || len(paths) == 0 {
		return "", false, err
	}
	return paths[len(paths)-1], true, nil
}

// hooksPaths reads every core.hooksPath value, the effective one last, as git
// does: ~ expanded and a relative path taken from the worktree root.
func hooksPaths(ctx context.Context, run git.Runner, wt string) ([]string, error) {
	r, err := run(ctx, wt, "config", "--path", "-z", "--get-all", "core.hooksPath")
	if err != nil || r.ExitCode == 1 {
		return nil, err
	}
	if r.ExitCode != 0 {
		return nil, fmt.Errorf("read core.hooksPath: git exit %d: %s", r.ExitCode, strings.TrimSpace(r.Stderr))
	}
	paths := strings.Split(strings.TrimSuffix(r.Stdout, "\x00"), "\x00")
	for i, p := range paths {
		if !filepath.IsAbs(p) {
			paths[i] = filepath.Join(wt, p)
		}
	}
	return paths, nil
}

// projectHooks is the hooks directory the project would use without rota. Once
// installed, the saved path answers, except one an older install saved with an
// unexpanded ~: that is read again from the config below the worktree's own.
func projectHooks(ctx context.Context, r git.Repo, dir, saved string) (string, error) {
	paths, err := hooksPaths(ctx, r.Runner, r.Dir)
	if err != nil {
		return "", err
	}
	if slices.Contains(paths, dir) {
		if saved == "" {
			return "", fmt.Errorf("worker hook directory %s has no saved project-path", dir)
		}
		if !strings.HasPrefix(saved, filepath.Join(r.Dir, "~")) {
			return saved, nil
		}
		paths = slices.DeleteFunc(paths, func(p string) bool { return p == dir })
	}
	if len(paths) > 0 {
		return paths[len(paths)-1], nil
	}
	cd, _, err := git.CommonDirVia(ctx, r.Runner, r.Dir)
	return filepath.Join(cd, "hooks"), err
}

// launcherHead marks a launcher as rota's, so a reinstall may replace it.
const launcherHead = "#!/bin/sh\n# rota: run the project's hook at its own path\n"

// launcher runs hook at its original path, because a hook may find its files
// through $0 (husky does). Like git, it skips one that is not executable.
func launcher(hook string) string {
	return launcherHead + "hook=" + shlex.QuoteAlways(hook) + `
[ -x "$hook" ] || exit 0
exec "$hook" "$@"
`
}

// Hooks git starts in a worker checkout. They get a launcher even when the
// project has none yet, so one added later runs without a reinstall.
var launched = strings.Fields(`applypatch-msg pre-applypatch post-applypatch pre-commit pre-merge-commit prepare-commit-msg commit-msg post-commit pre-rebase post-checkout post-merge pre-auto-gc post-rewrite sendemail-validate p4-changelist p4-prepare-changelist p4-post-changelist p4-pre-submit`)

// Hooks whose mere presence changes what git does, or for fsmonitor-watchman
// what an empty answer means. A dangling link counts as absent.
var linked = strings.Fields(`pre-receive update proc-receive post-receive post-update push-to-checkout fsmonitor-watchman`)

// Hooks git calls so often that a launcher is worth its shell only when the
// project has one; until then they are dangling links.
var frequent = strings.Fields(`reference-transaction post-index-change`)

// Files rota writes itself. A link in their place would send the write to the
// project's file; case is ignored because some file systems ignore it.
var owned = []string{"pre-push", "project-path", "pool-root"}

// forwardProjectHooks makes every hook but pre-push reach the project's. It
// replaces what an install for project path saved wrote, and nothing else.
func forwardProjectHooks(dir, project, saved string) error {
	entries, err := os.ReadDir(project)
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	launch := map[string]bool{}
	for _, name := range slices.Concat(linked, frequent) {
		launch[name] = false
	}
	for _, name := range launched {
		launch[name] = true
	}
	for _, ent := range entries {
		// Anything else is linked: a hook may reach its helpers through
		// git rev-parse --git-path hooks, and a launcher would hide them.
		if name := ent.Name(); !slices.ContainsFunc(owned, func(o string) bool { return strings.EqualFold(o, name) }) {
			launch[name] = slices.Contains(launched, name) || slices.Contains(frequent, name)
		}
	}
	for name, run := range launch {
		target, hook := filepath.Join(dir, name), filepath.Join(project, name)
		if _, err := os.Lstat(target); err == nil {
			link, _ := os.Readlink(target)
			body, _ := os.ReadFile(target)
			if link != filepath.Join(saved, name) && !(link == "" && strings.HasPrefix(string(body), launcherHead)) {
				continue
			}
			// Left alone when right: a worker may be committing during a reinstall.
			if run && link == "" && string(body) == launcher(hook) || !run && link == hook {
				continue
			}
			// Removed first: writing through a link would change the project's hook.
			if err := os.Remove(target); err != nil {
				return err
			}
		}
		if run {
			err = os.WriteFile(target, []byte(launcher(hook)), 0o755)
		} else {
			err = os.Symlink(hook, target)
		}
		if err != nil {
			return err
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
