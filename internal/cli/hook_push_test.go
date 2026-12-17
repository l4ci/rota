package cli

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/l4ci/rota/internal/git"
	"github.com/l4ci/rota/internal/gittest"
	"github.com/l4ci/rota/internal/pushhook"
	"github.com/l4ci/rota/internal/worker"
)

func TestWorkerPrePushMissingPoolRoot(t *testing.T) {
	root := gittest.Project(t, `{}`)
	wt := filepath.Join(t.TempDir(), "worker")
	gittest.Run(t, root, "worktree", "add", "-b", "worker", wt)
	dir, err := pushhook.Directory(context.Background(), git.Exec, wt)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "pool-root")
	code, _, stderr := rotaInWith(t, testDeps(), wt, "hook", "pre-push", "origin", "unused")
	t.Logf("missing pool-root: exit %d", code)
	if code != 4 {
		t.Fatalf("exit = %d, want refusal (4): %s", code, stderr)
	}
	for _, want := range []string{path, "no such file", "rota round start", "rota worker pool init"} {
		if !strings.Contains(stderr, want) {
			t.Errorf("stderr = %q, want %q", stderr, want)
		}
	}
}

func TestWorkerPrePushInvalidPoolRoot(t *testing.T) {
	for _, state := range []string{"relative", "empty", "unreadable"} {
		t.Run(state, func(t *testing.T) {
			root := gittest.Project(t, `{}`)
			wt := filepath.Join(t.TempDir(), "worker")
			gittest.Run(t, root, "worktree", "add", "-b", "worker", wt)
			dir, err := pushhook.Directory(context.Background(), git.Exec, wt)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.MkdirAll(dir, 0o755); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(dir, "pool-root")
			if state == "unreadable" {
				// A directory fails ReadFile even when the tests run as root.
				if err := os.Mkdir(path, 0o755); err != nil {
					t.Fatal(err)
				}
			} else {
				value := ""
				if state == "relative" {
					value = "../pool"
				}
				if err := os.WriteFile(path, []byte(value), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			code, _, stderr := rotaInWith(t, testDeps(), wt, "hook", "pre-push", "origin", "unused")
			t.Logf("%s pool-root: exit %d", state, code)
			if code != 4 {
				t.Fatalf("exit = %d, want refusal (4): %s", code, stderr)
			}
			for _, want := range []string{path, "rota round start", "rota worker pool init"} {
				if !strings.Contains(stderr, want) {
					t.Errorf("stderr = %q, want %q", stderr, want)
				}
			}
		})
	}
}

func TestWorkerPrePushRealGit(t *testing.T) {
	for _, project := range []bool{false, true} {
		name := "plain"
		if project {
			name = "project"
		}
		t.Run(name, func(t *testing.T) {
			root := gittest.Project(t, `{}`)
			remote := filepath.Join(t.TempDir(), "remote.git")
			gittest.Run(t, root, "init", "--bare", remote)
			gittest.Run(t, root, "remote", "add", "origin", remote)
			gittest.Run(t, root, "push", "origin", "main")
			hookDir := filepath.Join(root, ".git", "hooks")
			if project {
				// Tracked project hooks are present in every new worktree, like husky.
				hookDir = filepath.Join(root, ".project-hooks")
				gittest.Run(t, root, "config", "core.hooksPath", ".project-hooks")
			}
			if err := os.MkdirAll(hookDir, 0o755); err != nil {
				t.Fatal(err)
			}
			trace := filepath.Join(t.TempDir(), "trace")
			script := "#!/bin/sh\nprintf '%s\\n' \"$@\" >> '" + trace + "'\ncat >> '" + trace + "'\n"
			if err := os.WriteFile(filepath.Join(hookDir, "pre-push"), []byte(script), 0o755); err != nil {
				t.Fatal(err)
			}
			if project {
				gittest.Run(t, root, "add", ".project-hooks")
				gittest.Run(t, root, "commit", "-m", "project hook")
			}
			env := worker.Env{Config: func(string) any { return map[string]any{} }}
			if _, err := env.PoolInit(context.Background(), root, worker.InitOpts{Slots: 2, Base: "main"}, nil); err != nil {
				t.Fatal(err)
			}
			wt := filepath.Join(root, ".worktrees", "w1")
			own := "rota-worker/w1"
			otherWT := filepath.Join(root, ".worktrees", "w2")
			gittest.Run(t, wt, "push", "origin", "HEAD:"+own)
			rows, err := os.ReadFile(trace)
			if err != nil || !strings.Contains(string(rows), "refs/heads/"+own) || !strings.HasPrefix(string(rows), "origin\n"+remote+"\n") {
				t.Fatalf("project hook lost args/input: %q %v", rows, err)
			}
			gittest.Run(t, root, "commit", "--allow-empty", "-m", "remote future")
			future := gittest.Run(t, root, "rev-parse", "HEAD")
			gittest.Run(t, root, "push", "origin", "HEAD:other", "HEAD:"+own)
			gittest.Run(t, wt, "commit", "--allow-empty", "-m", "worker change")
			// Every denied case really requests a non-fast-forward or delete.
			denied := [][]string{
				{"push", "origin", "HEAD:main"},
				{"push", "--force", "origin", "HEAD:other"},
				{"push", "origin", "+HEAD:other"},
				{"push", "origin", ":other"},
			}
			for _, args := range denied {
				r, err := git.Exec(context.Background(), wt, args...)
				if err != nil || r.ExitCode == 0 || !strings.Contains(r.Stderr, "rota pre-push") {
					t.Fatalf("%v: %+v %v", args, r, err)
				}
				if got := gittest.Run(t, root, "ls-remote", "origin", "refs/heads/other"); !strings.HasPrefix(got, future) {
					t.Fatalf("denied push changed remote: %s", got)
				}
			}
			gittest.Run(t, wt, "branch", "mybranch", "HEAD")
			gittest.Run(t, wt, "config", "remote.origin.push", "mybranch:other")
			r, err := git.Exec(context.Background(), wt, "push", "--force", "origin")
			if err != nil || r.ExitCode == 0 || !strings.Contains(r.Stderr, "rota pre-push") {
				t.Fatalf("configured push: %+v %v", r, err)
			}
			gittest.Run(t, wt, "config", "--unset", "remote.origin.push")
			gittest.Run(t, wt, "push", "--force", "origin", "HEAD:"+own)
			gittest.Run(t, wt, "push", "origin", ":"+own)
			// Registry ownership, not the current branch, controls force permission.
			gittest.Run(t, otherWT, "switch", "-c", "different")
			r, err = git.Exec(context.Background(), otherWT, "push", "--force", "origin", "HEAD:other")
			if err != nil || r.ExitCode == 0 || !strings.Contains(r.Stderr, "rota pre-push") {
				t.Fatalf("second worker bypassed: %+v %v", r, err)
			}
			// Main can push the base even with a misleading worker env.
			t.Setenv("ROTA_SLOT", "w1")
			gittest.Run(t, root, "push", "origin", "HEAD:main")
			outsider := filepath.Join(t.TempDir(), "unregistered")
			gittest.Run(t, root, "worktree", "add", "-b", "unregistered", outsider)
			gittest.Run(t, outsider, "commit", "--allow-empty", "-m", "non-worker change")
			gittest.Run(t, outsider, "push", "origin", "HEAD:main")
			// The project's own refusal still propagates after a policy pass.
			path := filepath.Join(hookDir, "pre-push")
			if project {
				path = filepath.Join(wt, ".project-hooks", "pre-push")
			}
			if err := os.WriteFile(path, []byte("#!/bin/sh\nexit 23\n"), 0o755); err != nil {
				t.Fatal(err)
			}
			r, err = git.Exec(context.Background(), wt, "push", "origin", "HEAD:"+own)
			if err != nil || r.ExitCode == 0 || !strings.Contains(r.Stderr, "project pre-push hook") {
				t.Fatalf("project refusal lost: %+v %v", r, err)
			}
		})
	}
}
