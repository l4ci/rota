package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/l4ci/rota/internal/backlog"
	"github.com/l4ci/rota/internal/backlog/trackertest"
	"github.com/l4ci/rota/internal/gittest"
	"github.com/l4ci/rota/internal/tracker"
)

// umbrellaCheckouts is umbrellaProject with a commit in each sub-repo, item
// api:3 with one criterion, and a Layout B worktree of api on branch fix/x.
func umbrellaCheckouts(t *testing.T) (root, wt string, deps *Deps, fakes map[string]*trackertest.Fake) {
	t.Helper()
	root, deps, fakes, _ = umbrellaProject(t)
	fakes["api"].Issues = append(fakes["api"].Issues, backlog.Issue{Key: tracker.NumKey(3), Title: "Api bug",
		Labels: []string{"type:bug"}, State: "open", Body: acceptBody})
	for _, name := range []string{"web", "api"} {
		gittest.Commit(t, filepath.Join(root, name), "seed "+name, name+".txt", name)
	}
	wt = filepath.Join(root, ".claude", "worktrees", "api", "fix-x")
	gittest.Run(t, filepath.Join(root, "api"), "worktree", "add", "-q", "-b", "fix/x", wt)
	gittest.Commit(t, wt, "fix", "fixed.txt", "x")
	return root, wt, deps, fakes
}

func abbrevHead(t *testing.T, dir string) string {
	t.Helper()
	return strings.TrimSpace(gittest.Run(t, dir, "log", "-1", "--format=%h"))
}

// A proof names a commit of the code it ran against, and in an umbrella that
// code is in the sub-repo, whether or not the umbrella root is a git repo.
func TestUmbrellaProofRunsInTheSubRepo(t *testing.T) {
	for _, rootGit := range []bool{false, true} {
		name := "plain root"
		if rootGit {
			name = "git root"
		}
		t.Run(name, func(t *testing.T) {
			root, wt, deps, _ := umbrellaCheckouts(t)
			if rootGit {
				gittest.Init(t, root, "main")
				gittest.Run(t, root, "commit", "-q", "--allow-empty", "-m", "umbrella")
			}
			run := func(dir string, want int, args ...string) map[string]any {
				t.Helper()
				code, env, stderr := rotaRunWith(t, deps, append([]string{"--json", "-C", dir}, args...)...)
				if code != want {
					t.Fatalf("%v in %s: exit %d, want %d: %s", args, dir, code, want, stderr)
				}
				if env["data"] == nil {
					return nil
				}
				return ddata(t, env)
			}
			api := filepath.Join(root, "api")
			for _, c := range []struct{ cwd, top, file string }{
				{filepath.Join(api, "src"), api, "api.txt"},
				{wt, wt, "fixed.txt"},
			} {
				head := abbrevHead(t, c.top)
				d := run(c.cwd, 0, "proof", "add", "api:3", "--check", "tests", "--result", "PASS", "--evidence", "ok")
				if d["sha"] != head {
					t.Errorf("proof add in %s: sha %v, want %s", c.cwd, d["sha"], head)
				}
				d = run(c.cwd, 0, "proof", "record", "api:3", "--", "test -f "+c.file)
				if d["sha"] != head || d["cwd"] != c.top || d["result"] != "PASS" {
					t.Errorf("proof record in %s: %v, want PASS at %s in %s", c.cwd, d, head, c.top)
				}
				run(c.cwd, 0, "plan", "pass", "3", "AC-1", "--proof", head+":tests")
			}
			d := run(wt, 0, "proof", "record", "api:3", "--base", "main", "--", "echo {files}")
			if d["check"] != "echo 'fixed.txt'" {
				t.Errorf("{files} in the worktree: %v", d["check"])
			}

			// No commit of the item's repo to name: nothing runs, no row.
			before := run(root, 0, "proof", "show", "api:3")["count"]
			for _, dir := range []string{root, filepath.Join(root, "web")} {
				run(dir, ExitUsage, "proof", "add", "api:3", "--check", "x", "--result", "PASS", "--evidence", "ok")
				run(dir, ExitUsage, "proof", "record", "api:3", "--", "touch ran.txt")
				if _, err := os.Stat(filepath.Join(dir, "ran.txt")); err == nil {
					t.Errorf("a refused record ran in %s", dir)
				}
			}
			if after := run(root, 0, "proof", "show", "api:3")["count"]; after != before {
				t.Errorf("a refused proof wrote a row: %v, then %v", before, after)
			}
			// An explicit --sha needs no checkout.
			if d := run(root, 0, "proof", "add", "api:3", "--check", "x", "--result", "PASS", "--evidence", "ok", "--sha", "abc1234"); d["sha"] != "abc1234" {
				t.Errorf("explicit sha: %v", d)
			}
		})
	}
}

// The counter's state lives at the umbrella root; the branch that keys it, and
// the commit a verdict names, are the sub-repo's.
func TestUmbrellaDebugCounterUsesTheSubRepo(t *testing.T) {
	root, wt, deps, _ := umbrellaCheckouts(t)
	web := filepath.Join(root, "web")
	session := func(dir, want string, args ...string) {
		t.Helper()
		d := debugIssueRun(t, deps, dir, 0, append([]string{"counter", "init"}, args...)...)
		if issueGet(d, "session") != want {
			t.Errorf("init %v in %s: session %v, want %s", args, dir, issueGet(d, "session"), want)
		}
		if _, err := os.Stat(filepath.Join(root, ".rota", "debug", want+".json")); err != nil {
			t.Error(err)
		}
	}
	session(filepath.Join(web, "src"), "main@web", "web:2")
	session(root, "main@api", "api:1", "--repo", "api") // same branch name, own session
	session(wt, "fix-x@api", "api:3")
	// fail and clear take no --repo, so --repo in a worktree must key as they do.
	session(wt, "fix-x@api", "api:3", "--repo", "api")

	debugIssueRun(t, deps, wt, 0, "counter", "record-attempt", "--hypothesis", "h", "--commit", "abc")
	d := debugIssueRun(t, deps, wt, 0, "verdict", "api:3", "--verdict", "FAIL")
	if sha, _ := issueGet(d, "sha").(string); sha == "" || !strings.HasPrefix(sha, abbrevHead(t, wt)) {
		t.Errorf("verdict sha %q is not the worktree's HEAD", sha)
	}
	if issueGet(d, "attempt") == nil {
		t.Errorf("verdict left the attempt open: %v", d)
	}
	debugIssueRun(t, deps, wt, 0, "counter", "show")
	debugIssueRun(t, deps, wt, 0, "counter", "summary")
	debugIssueRun(t, deps, wt, 0, "counter", "clear")
	debugIssueRun(t, deps, web, 0, "counter", "show")
	if code, _, _ := rotaRunWith(t, deps, "--json", "-C", root, "debug", "counter", "show"); code != ExitUnavailable {
		t.Errorf("at the git-less root: exit %d, want %d", code, ExitUnavailable)
	}
}

// {files} diffs against the remote the umbrella configures: the sub-repo has no
// config to read git.remote from.
func TestUmbrellaProofFilesUseTheConfiguredRemote(t *testing.T) {
	root, wt, deps, _ := umbrellaCheckouts(t)
	cfg := `{"forge": {"provider": "github"}, "issues": {"source": "github", "homeRepo": "web"}, "git": {"remote": "up"}}`
	if err := os.WriteFile(filepath.Join(root, ".rota", "config.json"), []byte(cfg), 0o644); err != nil {
		t.Fatal(err)
	}
	gittest.Run(t, wt, "update-ref", "refs/remotes/up/main", "HEAD") // fixed.txt has landed on up
	gittest.Write(t, wt, "new.txt", "n")
	code, env, stderr := rotaRunWith(t, deps, "--json", "-C", wt, "proof", "record", "api:3", "--", "echo {files}")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, stderr)
	}
	if d := ddata(t, env); d["check"] != "echo 'new.txt'" {
		t.Errorf("check %v, want only new.txt", d["check"])
	}
}
