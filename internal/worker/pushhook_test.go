package worker

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/l4ci/rota/internal/git"
	"github.com/l4ci/rota/internal/gittest"
)

func TestPoolInstallsWorktreePushHook(t *testing.T) {
	b := slotProject(t)
	r, err := git.Exec(context.Background(), wt(b), "config", "--worktree", "--get", "core.hooksPath")
	if err != nil {
		t.Fatal(err)
	}
	if r.ExitCode != 0 || strings.TrimSpace(r.Stdout) == "" {
		t.Fatal("worker has no per-worktree push hook")
	}
	hook := filepath.Join(strings.TrimSpace(r.Stdout), "pre-push")
	content, err := os.ReadFile(hook)
	if err != nil || !strings.Contains(string(content), "rota hook pre-push") {
		t.Fatalf("hook = %q, err = %v", content, err)
	}
	if got := gittest.Run(t, b, "config", "--get", "extensions.worktreeConfig"); got != "true" {
		t.Fatal(got)
	}
	r, err = git.Exec(context.Background(), b, "config", "--get", "core.hooksPath")
	if err != nil || strings.Contains(r.Stdout, "rota-hooks") {
		t.Fatalf("main inherited worker hook: %+v %v", r, err)
	}
}

func TestResetRestoresPushHook(t *testing.T) {
	b := slotProject(t)
	gittest.Run(t, wt(b), "config", "--worktree", "--unset", "core.hooksPath")
	res, err := (Env{Config: diskConfig}).Reset(b, "w1", "5157", false)
	if err != nil {
		t.Fatal(err)
	}
	hookDir := gittest.Run(t, wt(b), "config", "--worktree", "--get", "core.hooksPath")
	if _, err := os.Stat(filepath.Join(hookDir, "pre-push")); err != nil {
		t.Fatal(err)
	}
	if res.Branch != "rota-worker/w1-5157" {
		t.Fatalf("branch: %s", res.Branch)
	}
	// Rebuilding a missing worktree cannot inherit a removed config.worktree.
	gittest.Run(t, b, "worktree", "remove", wt(b))
	if _, err := goInit(t, b, InitOpts{Slots: 1, Base: "main"}); err != nil {
		t.Fatal(err)
	}
	hookDir = gittest.Run(t, wt(b), "config", "--worktree", "--get", "core.hooksPath")
	if _, err := os.Stat(filepath.Join(hookDir, "pre-push")); err != nil {
		t.Fatal(err)
	}
}
