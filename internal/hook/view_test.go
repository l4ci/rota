package hook

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/l4ci/rota/internal/jsonx"
)

func writeSettings(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestWorkerGuardScopes(t *testing.T) {
	for _, tc := range []struct {
		scope Scope
		want  bool
	}{{ScopeProjectLocal, false}, {ScopeProject, true}, {ScopeUser, true}, {Scope("unknown"), false}} {
		t.Run(string(tc.scope), func(t *testing.T) {
			root, user := t.TempDir(), t.TempDir()
			base := root
			if tc.scope == ScopeUser {
				base = user
			}
			files := map[Scope]*jsonx.Object{}
			if path := SettingsPath(tc.scope, base); path != "" {
				writeSettings(t, path, `{"hooks":{"PreToolUse":[{"hooks":[{"command":"rota hook guard # rota-hook"}]}]}}`)
				o, err := ReadSettings(path)
				if err != nil {
					t.Fatal(err)
				}
				files[tc.scope] = o
			}
			if got := GuardReachesWorkers(files); got != tc.want {
				t.Errorf("install guard reaches workers = %v, want %v", got, tc.want)
			}
			found := false
			for _, f := range LoadView(root, []string{user}).Worktree() {
				if _, ok := f.Events[EventGuard]; ok {
					found = true
				}
			}
			if found != tc.want {
				t.Errorf("doctor guard reaches workers = %v, want %v", found, tc.want)
			}
		})
	}
}

func TestLoadViewScopes(t *testing.T) {
	root, user := t.TempDir(), t.TempDir()
	writeSettings(t, SettingsPath(ScopeProject, root), `{"hooks":{"Stop":[{"hooks":[{"type":"command","command":"rota hook stop `+Marker+`"}]}]}}`)
	writeSettings(t, SettingsPath(ScopeProjectLocal, root), `{nope`)
	v := LoadView(root, []string{user})

	if got := len(v.InScope()); got != 3 {
		t.Fatalf("in scope = %d files, want local, shared and one user file", got)
	}
	if p := v.Project(); len(p) != 2 || p[0].Scope != ScopeProjectLocal || p[1].Scope != ScopeProject {
		t.Fatalf("project = %+v, want local then shared", p)
	}
	wt := v.Worktree()
	if len(wt) != 2 || wt[0].Scope != ScopeProject || wt[1].Scope != ScopeUser {
		t.Fatalf("worktree = %+v, want shared then user, never project-local", wt)
	}
	if !v.Local.Exists || v.Local.Err == nil {
		t.Fatalf("local = %+v, want existing but unreadable", v.Local)
	}
	if !v.Shared.Exists || v.Shared.Events["Stop"] == "" {
		t.Fatalf("shared = %+v, want Stop event read", v.Shared)
	}
	if v.Users[0].Exists {
		t.Fatalf("missing user file reported as existing: %+v", v.Users[0])
	}
}
