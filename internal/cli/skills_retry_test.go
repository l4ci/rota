package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/l4ci/rota/internal/gittest"
)

// rota:tree-scan
func TestSkillsOverwriteHintPreservesInvocation(t *testing.T) {
	for _, tc := range []struct {
		name, verb, flags, wantFlags string
	}{
		{"install-project-full", "install", "--scope project --agent codex --full", "--scope project --agent codex --full"},
		{"install-project-stub", "install", "--scope project --agent claude --stub", "--scope project --agent claude --stub"},
		{"install-current-account", "install", "--scope user --agent claude --current-account --full", "--scope user --agent claude --current-account --full"},
		{"install-defaults", "install", "", "--scope user --agent all"},
		{"update-project-full", "update", "--scope project --agent codex --full", "--scope project --agent codex --full"},
		{"update-user-stub", "update", "--scope user --agent claude --stub", "--scope user --agent claude --stub"},
		{"update-both-recorded-modes", "update", "", "--agent all"},
		{"update-current-account", "update", "--scope user --agent claude --current-account --full", "--scope user --agent claude --current-account --full"},
		{"uninstall-project", "uninstall", "--scope project --agent codex", "--scope project --agent codex"},
		{"uninstall-current-account", "uninstall", "--scope user --agent claude --current-account", "--scope user --agent claude --current-account"},
		{"uninstall-defaults", "uninstall", "", "--scope user --agent all"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			proj, a, b, _ := accountProject(t, home)
			gittest.Init(t, proj, "main")
			for _, flags := range []string{"--scope user --full", "--scope project --stub"} {
				args := append([]string{"skills", "install"}, strings.Fields(flags)...)
				if code, env, errOut := skillsRun(t, home, proj, args...); code != 0 {
					t.Fatalf("seed install: %d %v %s", code, env, errOut)
				}
			}
			roots := []string{
				filepath.Join(home, ".claude", "skills"), filepath.Join(home, ".agents", "skills"),
				filepath.Join(a, "skills"), filepath.Join(b, "skills"),
				filepath.Join(proj, ".claude", "skills"), filepath.Join(proj, ".agents", "skills"),
			}
			for _, root := range roots {
				if err := os.WriteFile(filepath.Join(root, "rota-pause", "SKILL.md"), []byte("my edit\n"), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			args := append([]string{"skills", tc.verb}, strings.Fields(tc.flags)...)
			code, refused, _ := skillsRun(t, home, proj, args...)
			if code != ExitRefused || skData(refused)["blockedBy"] != "edited" {
				t.Fatalf("refusal: %d %v", code, refused)
			}
			hint := refused["error"].(map[string]any)["hint"].(string)
			want := "run: rota skills " + tc.verb + " " + tc.wantFlags + " --overwrite"
			if hint != want {
				t.Fatalf("hint = %q, want %q", hint, want)
			}
			code, retried, errOut := skillsRun(t, home, proj, strings.Fields(strings.TrimPrefix(hint, "run: rota "))...)
			if code != 0 {
				t.Fatalf("retry: %d %v %s", code, retried, errOut)
			}
			before, after := skData(refused)["roots"].([]any), skData(retried)["roots"].([]any)
			if len(before) != len(after) {
				t.Fatalf("retry roots = %v, refused roots = %v", after, before)
			}
			selected := map[string]bool{}
			for i, r := range before {
				original, retry := r.(map[string]any), after[i].(map[string]any)
				for _, key := range []string{"root", "scope", "agent", "mode"} {
					if retry[key] != original[key] {
						t.Errorf("retry %s = %v, refused = %v", key, retry[key], original[key])
					}
				}
				selected[original["root"].(string)] = true
			}
			for _, root := range roots {
				content, err := os.ReadFile(filepath.Join(root, "rota-pause", "SKILL.md"))
				if !selected[root] {
					if err != nil || string(content) != "my edit\n" {
						t.Errorf("retry touched unselected root %s: %q %v", root, content, err)
					}
				} else if tc.verb == "uninstall" {
					if !os.IsNotExist(err) {
						t.Errorf("retry did not remove selected file: %s, %v", root, err)
					}
				} else if err != nil || string(content) == "my edit\n" {
					t.Errorf("retry did not replace selected file: %s, %v", root, err)
				}
			}
		})
	}
}
