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
			for _, name := range []string{"custom-hook", "pre-commit"} {
				got, err := os.Readlink(filepath.Join(dir, name))
				if err != nil || got != filepath.Join(project, name) {
					t.Fatalf("%s link = %q, %v", name, got, err)
				}
			}
			// A dangling standard hook link becomes runnable without reinstalling.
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
