package cli

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/l4ci/rota/internal/bugreport"
	"github.com/l4ci/rota/internal/git"
	"github.com/l4ci/rota/internal/gittest"
)

func editProject(t *testing.T, names ...string) string {
	t.Helper()
	root := trackerProject(t, "")
	root, _ = filepath.EvalSymlinks(root)
	for _, n := range names {
		gittest.Init(t, filepath.Join(root, n), "main")
	}
	return root
}

func registryOf(t *testing.T, root string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(root, ".rota", "repos.json"))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestRepoAddRm(t *testing.T) {
	root := editProject(t, "web", "api")

	code, env, stderr := rotaRun(t, "--json", "-C", root, "repo", "add", "web")
	if code != 0 || get(dataOf(env), "changed") != true {
		t.Fatalf("add: exit %d %v %s", code, env, stderr)
	}
	if code, _, stderr = rotaRun(t, "--json", "-C", root, "repo", "add", "api", "--name", "backend"); code != 0 {
		t.Fatalf("add --name: exit %d %s", code, stderr)
	}
	got := registryOf(t, root)
	if strings.Index(got, `"backend"`) > strings.Index(got, `"web"`) || !strings.Contains(got, `"path": "./api"`) {
		t.Fatalf("registry not sorted or wrong path:\n%s", got)
	}
	if _, err := os.Stat(filepath.Join(root, ".rota", "knowledge", "web")); err != nil {
		t.Fatalf("knowledge dir not seeded: %v", err)
	}

	// Same entry again is a no-op; the file does not change.
	code, env, _ = rotaRun(t, "--json", "-C", root, "repo", "add", "web")
	if code != 0 || get(dataOf(env), "changed") != false || registryOf(t, root) != got {
		t.Fatalf("re-add: exit %d %v", code, env)
	}
	// Name taken by another directory, and directory taken by another name.
	os.Mkdir(filepath.Join(root, "other"), 0o755)
	gittest.Init(t, filepath.Join(root, "other"), "main")
	if code, _, _ = rotaRun(t, "-C", root, "repo", "add", "other", "--name", "web"); code != ExitRefused {
		t.Fatalf("name clash: exit %d", code)
	}
	if code, _, _ = rotaRun(t, "-C", root, "repo", "add", "web", "--name", "front"); code != ExitRefused {
		t.Fatalf("path clash: exit %d", code)
	}
	// Not a git repo, missing, outside the umbrella.
	os.Mkdir(filepath.Join(root, "plain"), 0o755)
	for _, p := range []string{"plain", "nope", t.TempDir(), "."} {
		if code, _, _ = rotaRun(t, "-C", root, "repo", "add", p); code != ExitResolution {
			t.Fatalf("add %q: exit %d", p, code)
		}
	}
	if got2 := registryOf(t, root); got2 != got {
		t.Fatalf("failed adds changed the registry:\n%s", got2)
	}

	code, env, _ = rotaRun(t, "--json", "-C", root, "repo", "rm", "web")
	if code != 0 || strings.Contains(registryOf(t, root), `"web"`) {
		t.Fatalf("rm: exit %d %v", code, env)
	}
	if _, err := os.Stat(filepath.Join(root, "web", ".git")); err != nil {
		t.Fatalf("rm touched the repo: %v", err)
	}
	if code, _, _ = rotaRun(t, "-C", root, "repo", "rm", "web"); code != ExitResolution {
		t.Fatalf("rm unknown: exit %d", code)
	}
}

func TestRepoRmWarnsOnReferences(t *testing.T) {
	root := editProject(t, "web")
	os.WriteFile(filepath.Join(root, ".rota", "repos.json"), []byte(`{"repos": [{"name": "web", "path": "./web"}]}`), 0o644)
	os.WriteFile(filepath.Join(root, ".rota", "BACKLOG.md"), []byte("# TODO\n\n## Bugs\n- **[B01] [P1] First.** x Repos: web\n- **[B02] [P1] Other.** y\n\n## Completed\n"), 0o644)
	os.WriteFile(filepath.Join(root, ".rota", "status.json"), []byte(`{"active": [{"branch": "b", "repo": "web", "items": ["B01"], "startedAt": "2026-09-01T10:00:00Z"}]}`), 0o644)

	code, env, stderr := rotaRun(t, "--json", "-C", root, "repo", "rm", "web")
	if code != 0 {
		t.Fatalf("exit %d %s", code, stderr)
	}
	data := dataOf(env)
	if items, _ := get(data, "openItems").([]any); len(items) != 1 || items[0] != "B01" {
		t.Fatalf("openItems = %v", get(data, "openItems"))
	}
	if s, _ := get(data, "activeStreams").([]any); len(s) != 1 || s[0] != "b" {
		t.Fatalf("activeStreams = %v", get(data, "activeStreams"))
	}
	if !strings.Contains(stderr, "B01") || !strings.Contains(stderr, "active stream") {
		t.Fatalf("warnings missing: %s", stderr)
	}
}

func TestRepoEditsRejectCorruptRegistry(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"malformed", "nope\n"},
		{"null", "null\n"},
		{"array", "[]\n"},
		{"scalar", `"text"` + "\n"},
	} {
		for _, verb := range []string{"add", "rm"} {
			t.Run(tc.name+"/"+verb, func(t *testing.T) {
				body := tc.body
				root := editProject(t, "web")
				gittest.Init(t, root, "main")
				path := filepath.Join(root, ".rota", "repos.json")
				if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
					t.Fatal(err)
				}
				code, env, stderr := rotaRunWith(t, recordingDeps(), "--json", "-C", root, "repo", verb, "web")
				unchanged := registryOf(t, root) == body
				records, err := bugreport.Load(context.Background(), git.Exec, root)
				if err != nil {
					t.Fatal(err)
				}
				t.Logf("exit=%d unchanged=%t mistakeRecords=%d", code, unchanged, len(records))
				if code != ExitUnavailable {
					t.Errorf("exit %d, want %d: %v %s", code, ExitUnavailable, env, stderr)
				}
				message, _ := get(env, "error", "message").(string)
				if !strings.Contains(message, path) || !strings.Contains(message, "fix or remove it") {
					t.Errorf("missing registry recovery message: %q", message)
				}
				if hint, _ := get(env, "error", "hint").(string); hint != "" || strings.Contains(stderr, "bug in rota") {
					t.Errorf("unexpected bug hint: %q %s", hint, stderr)
				}
				if !unchanged {
					t.Error("corrupt registry was changed")
				}
				if len(records) != 0 {
					t.Errorf("recorded rota mistakes: %+v", records)
				}
			})
		}
	}
}
