package pushhook

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/l4ci/rota/internal/git"
	"github.com/l4ci/rota/internal/gittest"
	_ "github.com/l4ci/rota/internal/testiso"
)

func fakeRota(t *testing.T, dir, name, body string) string {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return p
}

func installedHook(t *testing.T, exe string) string {
	t.Helper()
	root := t.TempDir()
	gittest.Run(t, root, "init", "-q", "-b", "main")
	gittest.Run(t, root, "commit", "-q", "--allow-empty", "-m", "init")
	wt := filepath.Join(t.TempDir(), "wt")
	gittest.Run(t, root, "worktree", "add", "-q", "-b", "w", wt)
	old := Executable
	Executable = func() (string, error) { return exe, nil }
	t.Cleanup(func() { Executable = old })
	if err := Install(context.Background(), git.Exec, root, wt); err != nil {
		t.Fatal(err)
	}
	dir, err := Directory(context.Background(), git.Exec, wt)
	if err != nil {
		t.Fatal(err)
	}
	return filepath.Join(dir, "pre-push")
}

func runHook(t *testing.T, hook, path string) (string, error) {
	t.Helper()
	cmd := exec.Command("sh", hook, "origin", "url")
	cmd.Env = []string{"PATH=" + path}
	out, err := cmd.CombinedOutput()
	return string(out), err
}

// The hook must run the rota that installed it, not whichever rota PATH finds first.
func TestHookRunsInstallingBinaryNotPathRota(t *testing.T) {
	bins := t.TempDir()
	installer := fakeRota(t, filepath.Join(bins, "new"), "rota", `echo "installer $*"`)
	fakeRota(t, filepath.Join(bins, "old"), "rota", `echo 'rota hook: unknown command "pre-push"' >&2; exit 2`)
	hook := installedHook(t, installer)
	out, err := runHook(t, hook, filepath.Join(bins, "old")+":/usr/bin:/bin")
	if err != nil || !strings.Contains(out, "installer hook pre-push origin url") {
		t.Fatalf("out=%q err=%v", out, err)
	}
}

// A moved installer falls back to PATH; a missing rota names the fix.
func TestHookFallbackAndMissingBinaryMessage(t *testing.T) {
	bins := t.TempDir()
	hook := installedHook(t, filepath.Join(bins, "gone", "rota"))
	pathBin := fakeRota(t, filepath.Join(bins, "p"), "rota", `echo "path $*"`)
	out, err := runHook(t, hook, filepath.Dir(pathBin)+":/usr/bin:/bin")
	if err != nil || !strings.Contains(out, "path hook pre-push") {
		t.Fatalf("fallback: out=%q err=%v", out, err)
	}
	out, err = runHook(t, hook, "/usr/bin:/bin")
	if err == nil || !strings.Contains(out, "rota update") {
		t.Fatalf("missing: out=%q err=%v", out, err)
	}
}

// A PATH rota that predates pre-push fails with the fix, not "unknown command".
func TestHookOldFallbackBinaryNamesFix(t *testing.T) {
	bins := t.TempDir()
	hook := installedHook(t, filepath.Join(bins, "gone", "rota"))
	old := fakeRota(t, filepath.Join(bins, "old"), "rota", `echo 'rota hook: unknown command "pre-push"' >&2; exit 2`)
	out, err := runHook(t, hook, filepath.Dir(old)+":/usr/bin:/bin")
	if err == nil || !strings.Contains(out, "rota update") || !strings.Contains(out, "pre-push") {
		t.Fatalf("out=%q err=%v", out, err)
	}
}

// Reinstalling keeps the saved project path, pass-through hooks and private
// hooksPath while leaving the pool checkout's configuration alone.
func TestInstallPreservesProjectHooksAndWorktreeConfig(t *testing.T) {
	for _, configured := range []bool{false, true} {
		t.Run(fmt.Sprint("configured=", configured), func(t *testing.T) {
			ctx := context.Background()
			root := t.TempDir()
			gittest.Run(t, root, "init", "-q", "-b", "main")
			gittest.Run(t, root, "commit", "-q", "--allow-empty", "-m", "init")
			wt := filepath.Join(t.TempDir(), "wt")
			gittest.Run(t, root, "worktree", "add", "-q", "-b", "w", wt)
			project := filepath.Join(root, ".git", "hooks")
			if configured {
				gittest.Run(t, root, "config", "core.hooksPath", "project-hooks")
				project = filepath.Join(wt, "project-hooks")
			}
			fakeRota(t, project, "pre-push", "echo project-push")
			fakeRota(t, project, "custom-hook", "echo custom")
			install := func() {
				t.Helper()
				if err := Install(ctx, git.Exec, root, wt); err != nil {
					t.Fatal(err)
				}
			}
			install()
			dir, err := Directory(ctx, git.Exec, wt)
			if err != nil {
				t.Fatal(err)
			}
			before, err := os.ReadFile(filepath.Join(dir, "pre-push"))
			if err != nil {
				t.Fatal(err)
			}
			if got, err := os.Readlink(filepath.Join(dir, "custom-hook")); err != nil || got != filepath.Join(project, "custom-hook") {
				t.Fatalf("custom-hook link = %q, %v", got, err)
			}
			if got, err := os.ReadFile(filepath.Join(dir, "pre-commit")); err != nil || string(got) != launcher(filepath.Join(project, "pre-commit")) {
				t.Fatalf("pre-commit launcher = %q, %v", got, err)
			}
			// A standard hook added later runs without reinstalling.
			fakeRota(t, project, "pre-commit", "echo late-commit")
			out, err := exec.Command(filepath.Join(dir, "pre-commit")).CombinedOutput()
			if err != nil || string(out) != "late-commit\n" {
				t.Fatalf("late hook = %q, %v", out, err)
			}
			// The private directory may contain a hook owned by someone else.
			fakeRota(t, dir, "custom-hook-2", "echo private")
			fakeRota(t, project, "custom-hook-2", "echo project")
			install()
			got, err := ProjectHook(ctx, git.Exec, wt)
			if err != nil || got != filepath.Join(project, "pre-push") {
				t.Fatalf("ProjectHook = %q, %v", got, err)
			}
			if got, err := PoolRoot(ctx, git.Exec, wt); err != nil || got != root {
				t.Fatalf("PoolRoot = %q, %v", got, err)
			}
			after, err := os.ReadFile(filepath.Join(dir, "pre-push"))
			if err != nil || string(after) != string(before) {
				t.Fatalf("reinstalled script changed: %v", err)
			}
			out, err = exec.Command(filepath.Join(dir, "custom-hook-2")).CombinedOutput()
			if err != nil || string(out) != "private\n" {
				t.Fatalf("existing hook = %q, %v", out, err)
			}
			if got := gittest.Run(t, wt, "config", "--worktree", "--get", "core.hooksPath"); got != dir {
				t.Fatalf("worker hooksPath = %q, want %q", got, dir)
			}
			if got := gittest.Run(t, root, "config", "--local", "--bool", "extensions.worktreeConfig"); got != "true" {
				t.Fatalf("worktreeConfig = %q", got)
			}
			if configured {
				if got := gittest.Run(t, root, "config", "--get", "core.hooksPath"); got != "project-hooks" {
					t.Fatalf("pool hooksPath = %q", got)
				}
			}
		})
	}
}

// hookRepo is a pool checkout and a worker worktree whose paths need shell quoting.
func hookRepo(t *testing.T) (root, wt string) {
	t.Helper()
	base := filepath.Join(gittest.TempDir(t), `it's a "pool"`)
	root, wt = filepath.Join(base, "main"), filepath.Join(base, "wt")
	gittest.Init(t, root, "main")
	gittest.Run(t, root, "commit", "-q", "--allow-empty", "-m", "init")
	gittest.Run(t, root, "worktree", "add", "-q", "-b", "w", wt)
	return root, wt
}

func install(t *testing.T, root, wt string) string {
	t.Helper()
	if err := Install(context.Background(), git.Exec, root, wt); err != nil {
		t.Fatal(err)
	}
	dir, err := Directory(context.Background(), git.Exec, wt)
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

// oldInstall leaves what installers before the launchers wrote: the saved
// project path and one symlink per hook.
func oldInstall(t *testing.T, wt, project string, names ...string) {
	t.Helper()
	dir, err := Directory(context.Background(), git.Exec, wt)
	if err != nil {
		t.Fatal(err)
	}
	gittest.Write(t, dir, "project-path", project)
	for _, name := range names {
		if err := os.Symlink(filepath.Join(project, name), filepath.Join(dir, name)); err != nil {
			t.Fatal(err)
		}
	}
	gittest.Run(t, wt, "config", "extensions.worktreeConfig", "true")
	gittest.Run(t, wt, "config", "--worktree", "core.hooksPath", dir)
}

func commit(t *testing.T, wt string) git.Result {
	t.Helper()
	r, err := git.Exec(context.Background(), wt, "-c", "user.name=t", "-c", "user.email=t@t", "commit", "--allow-empty", "-m", "subject")
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// husky 9 hooks source a sibling and find the user's hook through $0, so they
// work only when they start at the project's path.
func TestForwardedHooksFindTheirFilesThroughArgZero(t *testing.T) {
	husky := func(t *testing.T, wt string) {
		for _, name := range []string{"pre-commit", "commit-msg"} {
			fakeRota(t, filepath.Join(wt, ".husky", "_"), name, `. "$(dirname "$0")/h"`)
		}
		gittest.Write(t, wt, ".husky/_/h", `n=$(basename "$0")
s=$(dirname "$(dirname "$0")")/$n
[ ! -f "$s" ] && exit 0
sh -e "$s" "$@"
`)
		gittest.Write(t, wt, ".husky/pre-commit", "echo project-pre-commit >&2\n")
		gittest.Write(t, wt, ".husky/commit-msg", "echo \"project-commit-msg $(cat \"$1\")\" >&2\nexit 1\n")
	}
	for name, setup := range map[string]func(t *testing.T, root, wt string){
		"before install": func(t *testing.T, root, wt string) { husky(t, wt); install(t, root, wt) },
		"after install":  func(t *testing.T, root, wt string) { install(t, root, wt); husky(t, wt) },
		"reinstall over links": func(t *testing.T, root, wt string) {
			husky(t, wt)
			oldInstall(t, wt, filepath.Join(wt, ".husky", "_"), "h", "pre-commit", "commit-msg")
			install(t, root, wt)
		},
	} {
		t.Run(name, func(t *testing.T) {
			root, wt := hookRepo(t)
			gittest.Run(t, root, "config", "core.hooksPath", ".husky/_")
			setup(t, root, wt)
			r := commit(t, wt)
			if r.ExitCode == 0 || !strings.Contains(r.Stderr, "project-pre-commit") || !strings.Contains(r.Stderr, "project-commit-msg subject") {
				t.Fatalf("commit exit %d, stderr %q; want the project's hooks to run and refuse", r.ExitCode, r.Stderr)
			}
		})
	}
}

// A hook may also find its helpers through git, which answers with rota's
// directory: files there that git does not run must stay the project's own.
func TestHelpersStayReachableThroughGitPath(t *testing.T) {
	for _, tc := range []struct {
		name, helper, call string
		mode               os.FileMode
	}{
		{"sourced file", "common.sh", `. "$(git rev-parse --git-path hooks)/common.sh"; check`, 0o644},
		{"file in a directory", "lib/check", `"$(git rev-parse --git-path hooks)/lib/check"`, 0o755},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root, wt := hookRepo(t)
			gittest.Run(t, root, "config", "core.hooksPath", ".githooks")
			fakeRota(t, filepath.Join(wt, ".githooks"), "pre-commit", tc.call)
			body := "#!/bin/sh\necho check-ran >&2; exit 1\n"
			if tc.mode == 0o644 {
				body = "check() { echo check-ran >&2; exit 1; }\n"
			}
			gittest.Write(t, wt, ".githooks/"+tc.helper, body)
			if err := os.Chmod(filepath.Join(wt, ".githooks", tc.helper), tc.mode); err != nil {
				t.Fatal(err)
			}
			for _, step := range []string{"install", "reinstall"} {
				install(t, root, wt)
				if r := commit(t, wt); r.ExitCode == 0 || !strings.Contains(r.Stderr, "check-ran") {
					t.Errorf("%s: commit exit %d, stderr %q; want the helper to run and refuse", step, r.ExitCode, r.Stderr)
				}
			}
		})
	}
}

// A project entry named like a file rota writes must not be linked: the write
// would go through the link to wherever the project points it.
func TestInstallNeverWritesThroughProjectEntries(t *testing.T) {
	for _, name := range []string{"project-path", "pool-root", "pre-push", "Project-Path"} {
		t.Run(name, func(t *testing.T) {
			root, wt := hookRepo(t)
			outside := filepath.Join(gittest.TempDir(t), "outside")
			gittest.Write(t, filepath.Dir(outside), "outside", "keep")
			gittest.Write(t, wt, ".githooks/README", "hooks")
			if err := os.Symlink(outside, filepath.Join(wt, ".githooks", name)); err != nil {
				t.Fatal(err)
			}
			gittest.Run(t, wt, "add", ".githooks")
			gittest.Run(t, wt, "commit", "-q", "-m", "hooks")
			gittest.Run(t, root, "config", "core.hooksPath", ".githooks")
			install(t, root, wt)
			dir := install(t, root, wt)
			if got, err := os.ReadFile(outside); err != nil || string(got) != "keep" {
				t.Errorf("outside file = %q, %v; want it unchanged", got, err)
			}
			if link, err := os.Readlink(filepath.Join(dir, name)); err == nil {
				t.Errorf("%s is linked to %s", name, link)
			}
		})
	}
}

func TestLauncherPassesArgsStdinAndStatus(t *testing.T) {
	root, wt := hookRepo(t)
	project := filepath.Join(root, ".git", "hooks")
	dir := install(t, root, wt)
	fakeRota(t, project, "post-rewrite", `printf '%s|' "$0" "$@"; cat; exit 23`)
	cmd := exec.Command(filepath.Join(dir, "post-rewrite"), "a b", "c'd")
	cmd.Stdin = strings.NewReader("old new\n")
	out, err := cmd.CombinedOutput()
	want := filepath.Join(project, "post-rewrite") + "|a b|c'd|old new\n"
	if cmd.ProcessState.ExitCode() != 23 || string(out) != want {
		t.Fatalf("exit %d (%v), output %q; want 23, %q", cmd.ProcessState.ExitCode(), err, out, want)
	}
	// Git ignores a hook that is not executable; so does the launcher.
	if err := os.Chmod(filepath.Join(project, "post-rewrite"), 0o644); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command(filepath.Join(dir, "post-rewrite")).CombinedOutput(); err != nil || len(out) != 0 {
		t.Fatalf("non-executable project hook: %q, %v", out, err)
	}
}

// A launcher counts as a present hook, so names where presence itself has an
// effect or a cost get one only when that is what the project asked for.
func TestPresenceSensitiveHooksStayLinks(t *testing.T) {
	root, wt := hookRepo(t)
	project := filepath.Join(root, ".git", "hooks")
	fakeRota(t, project, "push-to-checkout", "exit 0")
	dir := install(t, root, wt)
	for _, name := range []string{"push-to-checkout", "proc-receive", "reference-transaction", "post-index-change"} {
		if got, err := os.Readlink(filepath.Join(dir, name)); err != nil || got != filepath.Join(project, name) {
			t.Errorf("%s link = %q, %v", name, got, err)
		}
	}
	fakeRota(t, project, "reference-transaction", "exit 0")
	install(t, root, wt)
	if info, err := os.Lstat(filepath.Join(dir, "reference-transaction")); err != nil || !info.Mode().IsRegular() {
		t.Errorf("project reference-transaction has no launcher: %v, %v", info, err)
	}
}

// Git expands ~ in core.hooksPath, so the saved project path must too, also
// when an older install already saved it below the worktree.
func TestInstallExpandsHomeInHooksPath(t *testing.T) {
	for _, reinstall := range []bool{false, true} {
		t.Run(fmt.Sprint("reinstall=", reinstall), func(t *testing.T) {
			home := gittest.TempDir(t)
			t.Setenv("HOME", home)
			root, wt := hookRepo(t)
			gittest.Run(t, root, "config", "core.hooksPath", "~/hooks")
			fakeRota(t, filepath.Join(home, "hooks"), "pre-commit", "echo home-pre-commit >&2; exit 1")
			if reinstall {
				oldInstall(t, wt, filepath.Join(wt, "~", "hooks"), "pre-commit")
			}
			install(t, root, wt)
			if r := commit(t, wt); r.ExitCode == 0 || !strings.Contains(r.Stderr, "home-pre-commit") {
				t.Errorf("commit exit %d, stderr %q; want the home hook to refuse", r.ExitCode, r.Stderr)
			}
			got, err := ProjectHook(context.Background(), git.Exec, wt)
			if want := filepath.Join(home, "hooks", "pre-push"); err != nil || got != want {
				t.Errorf("ProjectHook = %q, %v; want %q", got, err, want)
			}
		})
	}
}

func TestInstallRefusesUnsafeSharedWorktreeConfig(t *testing.T) {
	for _, key := range []string{"core.worktree", "core.bare"} {
		t.Run(key, func(t *testing.T) {
			root := t.TempDir()
			gittest.Run(t, root, "init", "-q", "-b", "main")
			gittest.Run(t, root, "commit", "-q", "--allow-empty", "-m", "init")
			wt := filepath.Join(t.TempDir(), "wt")
			gittest.Run(t, root, "worktree", "add", "-q", "-b", "w", wt)
			value := root
			if key == "core.bare" {
				value = "true"
			}
			gittest.Run(t, root, "config", "--local", key, value)
			err := Install(context.Background(), git.Exec, root, wt)
			if err == nil || !strings.Contains(err.Error(), "move shared "+key) {
				t.Fatalf("Install = %v; want unsafe %s refusal", err, key)
			}
		})
	}
}
