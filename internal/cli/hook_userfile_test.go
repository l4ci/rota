package cli

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// hook install and uninstall rewrite a symlinked settings file through the
// link and keep its mode (#4438).
func TestHookInstallKeepsSymlinkedSettings(t *testing.T) {
	dir := orchProject(t, false)
	cfg := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", cfg)
	target := filepath.Join(t.TempDir(), "settings.json")
	if err := os.WriteFile(target, []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(cfg, "settings.json")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	for _, verb := range []string{"install", "uninstall"} {
		before, _ := os.ReadFile(target)
		if code, out, errOut := rotaIn(t, dir, "hook", verb, "--scope", "user", "--json"); code != 0 {
			t.Fatalf("%s: %d %s %s", verb, code, out, errOut)
		}
		if fi, err := os.Lstat(link); err != nil || fi.Mode()&os.ModeSymlink == 0 {
			t.Errorf("%s: settings.json is no longer a symlink: %v", verb, err)
		}
		after, _ := os.ReadFile(target)
		if string(after) == string(before) {
			t.Errorf("%s: target not updated: %s", verb, strings.TrimSpace(string(after)))
		}
		if fi, _ := os.Stat(target); fi.Mode().Perm() != 0o600 {
			t.Errorf("%s: mode = %o, want 600", verb, fi.Mode().Perm())
		}
	}
}

// Rule A (#4438): a project file linked out of the project is refused with
// exit 5, naming the link and its target, and the target is left alone.
// rota:tree-scan
func TestProjectFileLinkOutOfProjectIsRefused(t *testing.T) {
	dir := orchProject(t, false)
	t.Setenv("CLAUDE_CONFIG_DIR", t.TempDir())
	outside := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, ".claude"), 0o755); err != nil {
		t.Fatal(err)
	}
	os.Remove(filepath.Join(dir, "AGENTS.md"))
	for name, tc := range map[string]struct {
		link string
		args []string
	}{
		"settings.json": {".claude/settings.json", []string{"hook", "install", "--scope", "project", "--json"}},
		"CLAUDE.md":     {"CLAUDE.md", []string{"block", "knowledge", "--json"}},
	} {
		t.Run(name, func(t *testing.T) {
			target := filepath.Join(outside, name)
			if err := os.WriteFile(target, []byte("{}\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			link := filepath.Join(dir, filepath.FromSlash(tc.link))
			os.Remove(link)
			if err := os.Symlink(target, link); err != nil {
				t.Fatal(err)
			}
			code, out, errOut := rotaIn(t, dir, tc.args...)
			all := out + errOut
			if code != ExitUnavailable {
				t.Errorf("exit %d, want %d: %s", code, ExitUnavailable, all)
			}
			if !strings.Contains(all, link) || !strings.Contains(all, target) {
				t.Errorf("message must name the link and target: %s", all)
			}
			if raw, _ := os.ReadFile(target); string(raw) != "{}\n" {
				t.Errorf("target written: %s", raw)
			}
			if fi, err := os.Lstat(link); err != nil || fi.Mode()&os.ModeSymlink == 0 {
				t.Errorf("link replaced: %v", err)
			}
		})
	}
}

// A link rota cannot write through (target directory missing or read-only) is
// refused with exit 5, naming the link and its target, never exit 70.
func TestUserFileLinkIntoUnwritableDirIsRefused(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root writes into a read-only directory")
	}
	for name, tc := range map[string]struct {
		link, target string
		args         []string
	}{
		"settings missing":   {"cfg/settings.json", "gone/settings.json", []string{"hook", "install", "--scope", "user", "--json"}},
		"block missing":      {"CLAUDE.md", "gone/CLAUDE.md", []string{"block", "knowledge", "--json"}},
		"settings read-only": {"cfg/settings.json", "ro/settings.json", []string{"hook", "install", "--scope", "user", "--json"}},
		"block read-only":    {"CLAUDE.md", "ro/CLAUDE.md", []string{"block", "knowledge", "--json"}},
	} {
		t.Run(name, func(t *testing.T) {
			dir := orchProject(t, false)
			t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(dir, "cfg"))
			link := filepath.Join(dir, filepath.FromSlash(tc.link))
			if err := os.MkdirAll(filepath.Dir(link), 0o755); err != nil {
				t.Fatal(err)
			}
			// Inside the project, so the block case reaches the write.
			ro := filepath.Join(dir, "ro")
			if err := os.Mkdir(ro, 0o555); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { os.Chmod(ro, 0o755) })
			os.Remove(filepath.Join(dir, "AGENTS.md"))
			os.Remove(link)
			target := filepath.Join(dir, filepath.FromSlash(tc.target))
			if err := os.Symlink(target, link); err != nil {
				t.Fatal(err)
			}
			code, out, errOut := rotaIn(t, dir, tc.args...)
			all := out + errOut
			if code != ExitUnavailable {
				t.Errorf("exit %d, want %d: %s", code, ExitUnavailable, all)
			}
			if !strings.Contains(all, link) || !strings.Contains(all, target) || strings.Contains(all, "state file unreadable") {
				t.Errorf("message must name the link and target: %s", all)
			}
			if fi, err := os.Lstat(link); err != nil || fi.Mode()&os.ModeSymlink == 0 {
				t.Errorf("link replaced: %v", err)
			}
		})
	}
}

// A repository that links .claude out of the project gets no project-scope
// settings written or directories created there: the resolved path decides,
// not only the file's own link (#4438).
// rota:tree-scan
func TestHookInstallRefusesClaudeDirLinkedOutOfProject(t *testing.T) {
	for name, existing := range map[string]bool{"existing": true, "dangling": false} {
		t.Run(name, func(t *testing.T) {
			dir := orchProject(t, false)
			t.Setenv("CLAUDE_CONFIG_DIR", t.TempDir())
			outside := filepath.Join(t.TempDir(), "claude")
			if existing {
				if err := os.Mkdir(outside, 0o755); err != nil {
					t.Fatal(err)
				}
			}
			claude := filepath.Join(dir, ".claude")
			os.RemoveAll(claude)
			if err := os.Symlink(outside, claude); err != nil {
				t.Fatal(err)
			}
			code, out, errOut := rotaIn(t, dir, "hook", "install", "--scope", "project", "--json")
			all := out + errOut
			if code != ExitUnavailable {
				t.Errorf("exit %d, want %d: %s", code, ExitUnavailable, all)
			}
			if !strings.Contains(all, filepath.Join(claude, "settings.json")) || !strings.Contains(all, outside) {
				t.Errorf("message must name the path and its target: %s", all)
			}
			entries, err := os.ReadDir(outside)
			if existing && (err != nil || len(entries) != 0) {
				t.Errorf("written outside the project: %v %v", entries, err)
			}
			if !existing && !errors.Is(err, os.ErrNotExist) {
				t.Errorf("directory created outside the project: %v", err)
			}
		})
	}
}
