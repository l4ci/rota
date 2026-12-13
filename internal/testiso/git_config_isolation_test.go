package testiso

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

const hostileChild = "ROTA_TESTISO_HOSTILE_CHILD"

// A production git child (a plain exec that inherits the process environment,
// as internal/git does) must ignore the developer's signing config once testiso
// has run. The child is this test binary re-run under hostile config,
// so the init under test sees the hostile value as a real developer would.
func TestProductionGitIgnoresInheritedConfig(t *testing.T) {
	if os.Getenv(hostileChild) == "1" {
		dir := t.TempDir()
		for _, args := range [][]string{{"init", "-q"}, {"commit", "-q", "--allow-empty", "-m", "x"}} {
			cmd := exec.Command("git", args...)
			cmd.Dir = dir
			cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t")
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("git %v: %v\n%s", args, err, out)
			}
		}
		return
	}
	cfg := filepath.Join(t.TempDir(), "hostile.gitconfig")
	if err := os.WriteFile(cfg, []byte("[commit]\n\tgpgsign = true\n[gpg]\n\tprogram = false\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for name, env := range map[string][]string{
		"clean":      nil,
		"files":      {"GIT_CONFIG_GLOBAL=" + cfg, "GIT_CONFIG_SYSTEM=" + cfg},
		"count":      {"GIT_CONFIG_COUNT=2", "GIT_CONFIG_KEY_0=commit.gpgsign", "GIT_CONFIG_VALUE_0=true", "GIT_CONFIG_KEY_1=gpg.program", "GIT_CONFIG_VALUE_1=/bin/false"},
		"parameters": {"GIT_CONFIG_PARAMETERS='commit.gpgsign=true' 'gpg.program=/bin/false'"},
	} {
		t.Run(name, func(t *testing.T) {
			cmd := exec.Command(os.Args[0], "-test.run=^TestProductionGitIgnoresInheritedConfig$", "-test.count=1")
			cmd.Env = append(append(os.Environ(), hostileChild+"=1"), env...)
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("production git read inherited config: %v\n%s", err, strings.TrimSpace(string(out)))
			}
		})
	}
}

// A test that exercises git configuration itself can still pick its own file.
func TestExplicitGitConfigOverrideAfterInit(t *testing.T) {
	cfg := filepath.Join(t.TempDir(), "own.gitconfig")
	if err := os.WriteFile(cfg, []byte("[user]\n\tname = scratch\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for name, env := range map[string]map[string]string{
		"file":       {"GIT_CONFIG_GLOBAL": cfg},
		"count":      {"GIT_CONFIG_COUNT": "1", "GIT_CONFIG_KEY_0": "user.name", "GIT_CONFIG_VALUE_0": "scratch"},
		"parameters": {"GIT_CONFIG_PARAMETERS": "'user.name=scratch'"},
	} {
		t.Run(name, func(t *testing.T) {
			for key, value := range env {
				t.Setenv(key, value)
			}
			out, err := exec.Command("git", "config", "user.name").Output()
			if err != nil || strings.TrimSpace(string(out)) != "scratch" {
				t.Fatalf("explicit override lost: %v %q", err, out)
			}
		})
	}
}
