package pushhook

import (
	"context"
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
	old := executable
	executable = func() (string, error) { return exe, nil }
	t.Cleanup(func() { executable = old })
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
