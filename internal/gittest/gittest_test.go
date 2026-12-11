package gittest

import (
	"os"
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

// TestRunIgnoresUserGitConfig: a developer's global config (signing, hooks)
// must not reach a fixture commit.
func TestRunIgnoresUserGitConfig(t *testing.T) {
	home := TempDir(t)
	hooks := filepath.Join(home, "hooks")
	Write(t, hooks, "pre-commit", "#!/bin/sh\nexit 1\n")
	if err := os.Chmod(filepath.Join(hooks, "pre-commit"), 0o755); err != nil {
		t.Fatal(err)
	}
	Write(t, home, ".gitconfig", "[commit]\n\tgpgsign = true\n[gpg]\n\tprogram = false\n[core]\n\thooksPath = "+hooks+"\n")
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, "xdg"))
	t.Setenv("GIT_CONFIG_GLOBAL", filepath.Join(home, ".gitconfig"))
	t.Setenv("GIT_CONFIG_SYSTEM", filepath.Join(home, ".gitconfig"))
	dir := NewRepo(t, "main")
	if got := Run(t, dir, "log", "-1", "--format=%G?"); got != "N" {
		t.Errorf("signature status = %q, want N (unsigned)", got)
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
