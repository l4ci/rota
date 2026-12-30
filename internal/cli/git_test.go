package cli

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/l4ci/rota/internal/git"
	"github.com/l4ci/rota/internal/gittest"
)

// newRepo makes a repo in dir/name with one commit on branch.
func newRepo(t *testing.T, dir, name, branch string) string {
	t.Helper()
	p := filepath.Join(dir, name)
	gittest.Init(t, p, branch)
	gittest.Run(t, p, "commit", "-q", "--allow-empty", "-m", "init")
	return p
}

func write(t *testing.T, path, text string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
}

// umbrella builds root/.rota with repos.json registering svc and web (both
// repos on main) and a ghost entry whose directory does not exist.
func umbrella(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	newRepo(t, root, "svc", "main")
	newRepo(t, root, "web", "main")
	write(t, filepath.Join(root, ".rota", "config.json"), `{}`)
	write(t, filepath.Join(root, ".rota", "repos.json"),
		`{"repos":[{"name":"svc","path":"svc"},{"name":"web","path":"web"},{"name":"ghost","path":"ghost"}]}`)
	return root
}

type gitCase struct {
	name string
	dir  string
	args []string
	code int
	data map[string]any // compared key by key against the envelope
}

func runGitCases(t *testing.T, cases []gitCase) {
	t.Helper()
	for _, c := range cases {
		o := trRun(t, c.dir, "", append(append([]string{}, c.args...), "--json")...)
		if o.code != c.code {
			t.Errorf("%s: exit %d, want %d\n%s%s", c.name, o.code, c.code, o.stdout, o.stderr)
			continue
		}
		env := envelope(t, o.stdout)
		data, _ := env["data"].(map[string]any)
		for k, want := range c.data {
			if got := data[k]; !reflect.DeepEqual(got, want) {
				t.Errorf("%s: data.%s = %#v, want %#v", c.name, k, got, want)
			}
		}
		if c.data != nil && len(data) != len(c.data) {
			t.Errorf("%s: data %v has keys beyond %v", c.name, data, c.data)
		}
	}
}

func TestGitBase(t *testing.T) {
	d := t.TempDir()
	main := newRepo(t, d, "main", "main")
	master := newRepo(t, d, "master", "master")
	dev := newRepo(t, d, "dev", "dev")
	write(t, filepath.Join(dev, ".rota", "config.json"), `{"git":{"baseBranch":"dev"}}`)
	stale := newRepo(t, d, "stale", "main")
	write(t, filepath.Join(stale, ".rota", "config.json"), `{"git":{"baseBranch":"gone"}}`)
	fresh := filepath.Join(d, "fresh")
	os.Mkdir(fresh, 0o755)
	gittest.Run(t, fresh, "init", "-q")
	remote := newRepo(t, d, "remote", "develop")
	gittest.Run(t, remote, "update-ref", "refs/remotes/origin/develop", "HEAD")
	gittest.Run(t, remote, "symbolic-ref", "refs/remotes/origin/HEAD", "refs/remotes/origin/develop")
	gittest.Run(t, remote, "branch", "-m", "develop", "work")

	u := umbrella(t)
	gittest.Run(t, filepath.Join(u, "svc"), "branch", "-m", "main", "trunk")
	// A stray .rota/ in a registered sub-repo masks its config.
	masked := filepath.Join(u, "web")
	gittest.Run(t, masked, "branch", "dev")
	write(t, filepath.Join(masked, ".rota", "config.json"), `{"git":{"baseBranch":"dev"}}`)

	b := func(s string) map[string]any { return map[string]any{"base": s} }
	runGitCases(t, []gitCase{
		{name: "main", dir: main, args: []string{"git", "base"}, data: b("main")},
		{name: "master", dir: master, args: []string{"git", "base"}, data: b("master")},
		{name: "configured", dir: dev, args: []string{"git", "base"}, data: b("dev")},
		{name: "configured missing", dir: stale, args: []string{"git", "base"}, code: 3},
		{name: "origin/HEAD", dir: remote, args: []string{"git", "base"}, data: b("develop")},
		{name: "none", dir: fresh, args: []string{"git", "base"}, code: 3},
		{name: "umbrella root", dir: u, args: []string{"git", "base"}, code: 2},
		{name: "--repo", dir: u, args: []string{"git", "base", "--repo", "svc"}, data: b("trunk")},
		{name: "masked", dir: masked, args: []string{"git", "base"}, data: b("main")},
	})
}

// /rota-debug cuts its branch or worktree from HEAD right after this guard, so an
// uncommitted capture must refuse: the item would be missing from the worktree.
func TestGitGuardCleanRefusesBacklogFiles(t *testing.T) {
	root := workRepo(t, "")
	ignoreRuntime(t, root)
	runOKWith(t, workDeps(""), root, 0, "item", "create", "--kind", "bugs", "--title", "Crash on empty queue", "--tag", "P1", "--desc", "It exits")
	if o := trRun(t, root, "", "git", "guard", "clean"); o.code != ExitFailed {
		t.Fatalf("%+v; want exit 1", o)
	}
}

// An open cycle's worktree is not a user change, from any directory of the
// project. A loose file beside it and a worktree in the index are.
func TestGitGuardCleanBesideOpenWorktree(t *testing.T) {
	root := oldIgnoreWorktrees(t)
	guard := func(dir, state string, code int) {
		t.Helper()
		if o := trRun(t, dir, "", "git", "guard", "clean"); o.code != code {
			t.Errorf("%s: %+v, want exit %d", state, o, code)
		}
	}
	guard(root, "open worktrees", 0)
	guard(filepath.Join(root, ".rota"), "open worktrees, from a subdirectory", 0)
	notes := filepath.Join(root, ".claude", "worktrees", "notes.md")
	write(t, notes, "mine\n")
	guard(root, "loose file", ExitFailed)
	if err := os.Remove(notes); err != nil {
		t.Fatal(err)
	}
	gittest.Run(t, root, "add", ".claude/worktrees/rota/b01-first")
	guard(root, "worktree in the index", ExitFailed)
}

// The umbrella walk applies the same rule to each sub-repo.
func TestGitGuardCleanUmbrellaBesideOpenWorktree(t *testing.T) {
	u := umbrella(t)
	web := filepath.Join(u, "web")
	gittest.Run(t, web, "worktree", "add", "-q", "-b", "rota/b01", ".claude/worktrees/rota/b01")
	runGitCases(t, []gitCase{{name: "worktree in web", dir: u, args: []string{"git", "guard", "clean"}, code: 1,
		data: map[string]any{"clean": false, "greenfield": false, "dirtyRepos": []any{"ghost (not a git repo at ghost)"}}}})
}

func TestGitGuardClean(t *testing.T) {
	d := t.TempDir()
	clean := newRepo(t, d, "clean", "main")
	dirty := newRepo(t, d, "dirty", "main")
	write(t, filepath.Join(dirty, "f"), "x")
	fresh := filepath.Join(d, "fresh")
	os.Mkdir(fresh, 0o755)
	gittest.Run(t, fresh, "init", "-q")
	write(t, filepath.Join(fresh, "f"), "x")
	plain := filepath.Join(d, "plain")
	os.Mkdir(plain, 0o755)

	u := umbrella(t)
	write(t, filepath.Join(u, "web", "f"), "x")

	res := func(clean, green bool, dirty ...string) map[string]any {
		ds := []any{}
		for _, x := range dirty {
			ds = append(ds, x)
		}
		return map[string]any{"clean": clean, "greenfield": green, "dirtyRepos": ds}
	}
	runGitCases(t, []gitCase{
		{name: "clean", dir: clean, args: []string{"git", "guard", "clean"}, data: res(true, false)},
		{name: "dirty", dir: dirty, args: []string{"git", "guard", "clean"}, code: 1, data: res(false, false)},
		{name: "fresh", dir: fresh, args: []string{"git", "guard", "clean"}, code: 1, data: res(false, true)},
		{name: "not a repo", dir: plain, args: []string{"git", "guard", "clean"}, code: 3},
		{name: "umbrella", dir: u, args: []string{"git", "guard", "clean", "--context", "/rota-work"}, code: 1,
			data: res(false, false, "web", "ghost (not a git repo at ghost)")},
		{name: "umbrella --repo clean", dir: u, args: []string{"git", "guard", "clean", "--repo", "svc"}, data: res(true, false)},
		{name: "umbrella --repo dirty", dir: u, args: []string{"git", "guard", "clean", "--repo", "web"}, code: 1, data: res(false, false)},
	})
	o := trRun(t, dirty, "", "git", "guard", "clean", "--context", "/rota-ship")
	if !strings.Contains(o.stderr, "before running /rota-ship") {
		t.Errorf("--context not in the message: %q", o.stderr)
	}
}

func TestGitGuardFeatureBranch(t *testing.T) {
	d := t.TempDir()
	feat := newRepo(t, d, "feat", "main")
	gittest.Run(t, feat, "switch", "-q", "-c", "ben/1-x")
	onMain := newRepo(t, d, "onmain", "main")
	detached := newRepo(t, d, "detached", "main")
	gittest.Run(t, detached, "checkout", "-q", "--detach")
	fresh := filepath.Join(d, "fresh")
	os.Mkdir(fresh, 0o755)
	gittest.Run(t, fresh, "init", "-q", "-b", "trunk")
	u := umbrella(t)

	runGitCases(t, []gitCase{
		{name: "feature", dir: feat, args: []string{"git", "guard", "feature-branch"},
			data: map[string]any{"feature": true, "branch": "ben/1-x", "base": "main"}},
		{name: "on base", dir: onMain, args: []string{"git", "guard", "feature-branch"}, code: 1,
			data: map[string]any{"feature": false, "branch": "main", "base": "main", "reason": "base"}},
		{name: "named base", dir: feat, args: []string{"git", "guard", "feature-branch", "main"}, code: 1,
			data: map[string]any{"feature": false, "branch": "main", "base": "main", "reason": "base"}},
		{name: "detached", dir: detached, args: []string{"git", "guard", "feature-branch"}, code: 1,
			data: map[string]any{"feature": false, "reason": "detached"}},
		{name: "explicit HEAD", dir: feat, args: []string{"git", "guard", "feature-branch", "HEAD"}, code: 1,
			data: map[string]any{"feature": false, "reason": "detached"}},
		{name: "no base, conventional name", dir: fresh, args: []string{"git", "guard", "feature-branch", "trunk"}, code: 1,
			data: map[string]any{"feature": false, "branch": "trunk", "reason": "base"}},
		{name: "no base, other name", dir: fresh, args: []string{"git", "guard", "feature-branch", "x"},
			data: map[string]any{"feature": true, "branch": "x"}},
		{name: "umbrella root", dir: u, args: []string{"git", "guard", "feature-branch"}, code: 2},
		{name: "--repo", dir: u, args: []string{"git", "guard", "feature-branch", "--repo", "svc"}, code: 1,
			data: map[string]any{"feature": false, "branch": "main", "base": "main", "reason": "base"}},
	})
}

func TestGitBranch(t *testing.T) {
	u := umbrella(t)
	svc, web := filepath.Join(u, "svc"), filepath.Join(u, "web")
	gittest.Run(t, web, "branch", "taken")
	list := func(xs ...string) []any {
		out := []any{}
		for _, x := range xs {
			out = append(out, x)
		}
		return out
	}
	runGitCases(t, []gitCase{
		{name: "collision", dir: u, args: []string{"git", "branch", "taken", "--repos", "svc,web"}, code: 4,
			data: map[string]any{"branch": "taken", "repos": list("svc", "web"), "changed": false}},
		{name: "unknown", dir: u, args: []string{"git", "branch", "x", "--repos", "svc,nope"}, code: 3},
		{name: "spaces", dir: u, args: []string{"git", "branch", "x", "--repos", "svc, web"}, code: 2},
		{name: "empty entry", dir: u, args: []string{"git", "branch", "x", "--repos", "svc,"}, code: 2},
		{name: "no repos", dir: u, args: []string{"git", "branch", "x"}, code: 2},
		{name: "no name", dir: u, args: []string{"git", "branch", "--repos", "svc"}, code: 2},
		{name: "git refuses", dir: u, args: []string{"git", "branch", "bad..name", "--repos", "svc"}, code: 5},
		{name: "create", dir: u, args: []string{"git", "branch", "feat/x", "--repos", "svc,web"},
			data: map[string]any{"branch": "feat/x", "repos": list("svc", "web"), "changed": true}},
	})
	// A failure after the first repo names the repos that got the branch.
	gittest.Run(t, web, "branch", "half") // refs/heads/half blocks half/x in web only
	o := trRun(t, u, "", "git", "branch", "half/x", "--repos", "svc,web")
	if o.code != 5 || !strings.Contains(o.stderr, "failed to create 'half/x' in web") ||
		!strings.Contains(o.stderr, "already created in: svc") {
		t.Errorf("partial failure: %+v", o)
	}
	o = trRun(t, u, "", "git", "branch", "half/y", "--repos", "web,svc")
	if o.code != 5 || !strings.Contains(o.stderr, "created nowhere") {
		t.Errorf("failure on the first repo: %+v", o)
	}
	if gittest.Run(t, svc, "branch", "--list", "taken") != "" {
		t.Error("a collision must create nothing anywhere")
	}
	for _, r := range []string{svc, web} {
		if gittest.Run(t, r, "branch", "--list", "feat/x") == "" || gittest.Run(t, r, "rev-parse", "--abbrev-ref", "HEAD") != "main" {
			t.Errorf("%s: branch missing or HEAD moved", r)
		}
	}
}

func TestGitWorktreePath(t *testing.T) {
	u := umbrella(t)
	real, _ := filepath.EvalSymlinks(u)
	want := real + "/.claude/worktrees/svc/feat/x"
	runGitCases(t, []gitCase{
		{name: "path", dir: u, args: []string{"git", "worktree-path", "--repo", "svc", "feat/x"},
			data: map[string]any{"path": want}},
		{name: "from a sub-repo", dir: filepath.Join(u, "svc"), args: []string{"git", "worktree-path", "--repo", "svc", "feat/x"},
			data: map[string]any{"path": want}},
		{name: "no --repo", dir: u, args: []string{"git", "worktree-path", "feat/x"}, code: 2},
		{name: "unknown repo", dir: u, args: []string{"git", "worktree-path", "--repo", "nope", "feat/x"}, code: 3},
		{name: "no branch", dir: u, args: []string{"git", "worktree-path", "--repo", "svc"}, code: 2},
	})
}

func TestDiffErrKeepsExitClassAndStderr(t *testing.T) {
	err := diffErr(&git.ExitError{Args: "diff --numstat x", ExitCode: 128, Stderr: "fatal: bad revision 'x'\n"})
	var ce *Error
	if !errors.As(err, &ce) || ce.Exit != ExitUnavailable || !strings.Contains(ce.Error(), "git diff failed: fatal: bad revision 'x'") {
		t.Fatalf("got %#v", err)
	}
	if err := diffErr(&git.ExitError{ExitCode: 1}); !strings.Contains(err.Error(), "git diff failed: exit 1") {
		t.Fatalf("got %v", err)
	}
}
