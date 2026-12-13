package gittest

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestTempDirResolvesSymlinks(t *testing.T) {
	base := t.TempDir()
	link := filepath.Join(base, "link")
	if err := os.Mkdir(filepath.Join(base, "real"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(base, "real"), link); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	// A subtest has its own temp dir, created lazily under TMPDIR, so the
	// unresolved path goes through the symlink on every platform.
	t.Run("sub", func(t *testing.T) {
		t.Setenv("TMPDIR", link)
		if raw := t.TempDir(); !strings.HasPrefix(raw, link) {
			t.Fatalf("t.TempDir = %q, want it under the symlink %q", raw, link)
		}
		dir := TempDir(t)
		want, err := filepath.EvalSymlinks(dir)
		if err != nil || dir != want {
			t.Errorf("TempDir = %q, want resolved %q (%v)", dir, want, err)
		}
		if strings.HasPrefix(dir, link) {
			t.Errorf("TempDir %q still goes through the symlink %q", dir, link)
		}
	})
}

func TestWrite(t *testing.T) {
	root := t.TempDir()
	Write(t, root, "a/b/c.txt", "hi")
	got, err := os.ReadFile(filepath.Join(root, "a", "b", "c.txt"))
	if err != nil || string(got) != "hi" {
		t.Errorf("read = (%q, %v)", got, err)
	}
	Write(t, root, "a/b/c.txt", "over")
	got, _ = os.ReadFile(filepath.Join(root, "a", "b", "c.txt"))
	if string(got) != "over" {
		t.Errorf("overwrite = %q", got)
	}
}

func TestInitQuietsRepo(t *testing.T) {
	dir := filepath.Join(TempDir(t), "sub", "repo")
	Init(t, dir, "trunk")
	if got := Run(t, dir, "symbolic-ref", "--short", "HEAD"); got != "trunk" {
		t.Errorf("branch = %q, want trunk", got)
	}
	for key, want := range map[string]string{
		"gc.auto": "0", "gc.autoDetach": "false", "maintenance.auto": "false", "receive.autogc": "false",
	} {
		if got := Run(t, dir, "config", "--get", key); got != want {
			t.Errorf("config %s = %q, want %q", key, got, want)
		}
	}
}

func TestNewRepoAndCommit(t *testing.T) {
	dir := NewRepo(t, "main")
	if got := Run(t, dir, "log", "--format=%s"); got != "first" {
		t.Errorf("log = %q, want first", got)
	}
	short := Commit(t, dir, "second", "x/y.txt", "data\n")
	if full := Run(t, dir, "rev-parse", "HEAD"); !strings.HasPrefix(full, short) {
		t.Errorf("short %q is not a prefix of %q", short, full)
	}
	if got := Run(t, dir, "log", "-1", "--format=%s %an <%ae>"); got != "second t <t@t>" {
		t.Errorf("last commit = %q, want identity t <t@t>", got)
	}
	if got := Run(t, dir, "status", "--porcelain"); got != "" {
		t.Errorf("status after Commit = %q, want clean", got)
	}
}

func TestRunnerEnvReplacesDefault(t *testing.T) {
	dir := NewRepo(t, "main")
	r := Runner{Env: append([]string{
		"GIT_AUTHOR_NAME=other", "GIT_AUTHOR_EMAIL=o@o", "GIT_COMMITTER_NAME=other", "GIT_COMMITTER_EMAIL=o@o",
	}, "PATH="+os.Getenv("PATH"), "HOME="+t.TempDir())}
	// Explicit complete environments retain caller-owned command-scope config.
	r.Env = append(r.Env, "GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=rota.owned", "GIT_CONFIG_VALUE_0=count",
		"GIT_CONFIG_PARAMETERS='rota.parameters=owned'")
	if got := r.Run(t, dir, "config", "rota.owned"); got != "count" {
		t.Fatalf("explicit COUNT config = %q", got)
	}
	if got := r.Run(t, dir, "config", "rota.parameters"); got != "owned" {
		t.Fatalf("explicit PARAMETERS config = %q", got)
	}
	r.Commit(t, dir, "by other", "f", "1")
	if got := Run(t, dir, "log", "-1", "--format=%an"); got != "other" {
		t.Errorf("author = %q, want other", got)
	}
}

func TestSetIdentity(t *testing.T) {
	keys := []string{"GIT_AUTHOR_NAME", "GIT_AUTHOR_EMAIL", "GIT_COMMITTER_NAME", "GIT_COMMITTER_EMAIL"}
	for _, k := range keys {
		t.Setenv(k, "") // registers restore of the original value
	}
	tests := []struct {
		name  string
		args  []string
		check map[string]string
	}{
		{"default identity", nil, map[string]string{"GIT_AUTHOR_NAME": "t", "GIT_COMMITTER_EMAIL": "t@t"}},
		{"custom pairs", []string{"GIT_AUTHOR_NAME=zed", "GIT_AUTHOR_EMAIL=z@z"}, map[string]string{"GIT_AUTHOR_NAME": "zed", "GIT_AUTHOR_EMAIL": "z@z"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			SetIdentity(tc.args...)
			for k, want := range tc.check {
				if got := os.Getenv(k); got != want {
					t.Errorf("%s = %q, want %q", k, got, want)
				}
			}
		})
	}
}

// TestQuietEnvMatchesQuiet: the env form reaches repos Quiet never sees and
// must carry the same keys, so the two cannot drift.
func TestQuietEnvMatchesQuiet(t *testing.T) {
	dir := filepath.Join(TempDir(t), "repo")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	r := Runner{Env: append(os.Environ(), QuietEnv()...)}
	r.Run(t, dir, "init", "-q")
	for key, want := range map[string]string{
		"gc.auto": "0", "gc.autoDetach": "false", "maintenance.auto": "false", "receive.autogc": "false",
	} {
		if got := r.Run(t, dir, "config", "--get", key); got != want {
			t.Errorf("env config %s = %q, want %q", key, got, want)
		}
	}
}

// Cross the subprocess seam so environment config reaches setup itself, not
// just Git after setup. Cover fixture children and SetIdentity's process setup.
func TestGitIgnoresInheritedConfig(t *testing.T) {
	if mode := os.Getenv("ROTA_GITTEST_CONFIG_CHILD"); mode != "" {
		var dir string
		want := "parent <p@p> parent <p@p>"
		if mode == "runner" {
			dir = NewRepo(t, "main")
		} else {
			ident := FixtureIdentity
			want = "Fixture <fixture@example.com> Fixture <fixture@example.com>"
			if mode == "cli" {
				ident = CLIGoldenIdentity
				want = "t <t@x> t <t@x>"
			}
			SetIdentity(ident...)
			dir = t.TempDir()
			for _, args := range [][]string{{"init", "-q", "-b", "main"}, {"commit", "-q", "--allow-empty", "-m", "seed"}} {
				cmd := exec.Command("git", args...)
				cmd.Dir = dir
				if out, err := cmd.CombinedOutput(); err != nil {
					t.Fatalf("process git %v: %v\n%s", args, err, out)
				}
			}
		}
		if got := Run(t, dir, "log", "-1", "--format=%an <%ae> %cn <%ce>"); got != want {
			t.Fatalf("commit identity = %q, want %q", got, want)
		}
		if got := Run(t, dir, "log", "-1", "--format=%G?"); got != "N" {
			t.Fatalf("signature = %q, want unsigned", got)
		}
		return
	}
	home := TempDir(t)
	hooks := filepath.Join(home, "hooks")
	Write(t, hooks, "pre-commit", "#!/bin/sh\nexit 1\n")
	if err := os.Chmod(filepath.Join(hooks, "pre-commit"), 0o755); err != nil {
		t.Fatal(err)
	}
	Write(t, home, "hostile.gitconfig", "[commit]\n\tgpgsign = true\n[gpg]\n\tprogram = /bin/false\n[core]\n\thooksPath = "+hooks+"\n")
	t.Setenv("HOME", home)
	for name, env := range map[string][]string{
		"clean":      nil,
		"files":      {"GIT_CONFIG_GLOBAL=" + filepath.Join(home, "hostile.gitconfig"), "GIT_CONFIG_SYSTEM=" + filepath.Join(home, "hostile.gitconfig")},
		"count":      {"GIT_CONFIG_COUNT=2", "GIT_CONFIG_KEY_0=commit.gpgsign", "GIT_CONFIG_VALUE_0=true", "GIT_CONFIG_KEY_1=gpg.program", "GIT_CONFIG_VALUE_1=/bin/false"},
		"parameters": {"GIT_CONFIG_PARAMETERS='commit.gpgsign=true' 'gpg.program=/bin/false'"},
	} {
		for _, mode := range []string{"runner", "fixture", "cli"} {
			t.Run(name+"/"+mode, func(t *testing.T) {
				cmd := exec.Command(os.Args[0], "-test.run=^TestGitIgnoresInheritedConfig$", "-test.count=1")
				cmd.Env = append(append(os.Environ(), "ROTA_GITTEST_CONFIG_CHILD="+mode,
					"GIT_AUTHOR_NAME=parent", "GIT_AUTHOR_EMAIL=p@p", "GIT_COMMITTER_NAME=parent", "GIT_COMMITTER_EMAIL=p@p"), env...)
				if out, err := cmd.CombinedOutput(); err != nil {
					t.Fatalf("Git isolation failed: %v\n%s", err, out)
				}
			})
		}
	}
}

func TestProjectSeedsRotaAndCommit(t *testing.T) {
	dir := Project(t, `{"a":1}`)
	if got := Run(t, dir, "rev-parse", "--abbrev-ref", "HEAD"); got != "main" {
		t.Errorf("branch = %q, want main", got)
	}
	cfg, err := os.ReadFile(filepath.Join(dir, ".rota", "config.json"))
	if err != nil || string(cfg) != `{"a":1}` {
		t.Errorf("config = %q, %v", cfg, err)
	}
	if got := Run(t, dir, "rev-list", "--count", "HEAD"); got != "1" {
		t.Errorf("commits = %s, want 1", got)
	}
	if got := Run(t, dir, "status", "--porcelain", "--ignored=no"); got != "?? .rota/" {
		t.Errorf("status = %q, want only untracked .rota/", got)
	}
	Write(t, dir, ".worktrees/x/f", "1")
	if got := Run(t, dir, "status", "--porcelain"); strings.Contains(got, ".worktrees") {
		t.Errorf(".worktrees not ignored: %q", got)
	}
}

// rota:tree-scan
func TestProjectEmptyConfigLeavesRotaDirEmpty(t *testing.T) {
	dir := Project(t, "")
	ents, err := os.ReadDir(filepath.Join(dir, ".rota"))
	if err != nil || len(ents) != 0 {
		t.Errorf(".rota = %v, %v; want empty dir", ents, err)
	}
}
