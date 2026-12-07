package config

import (
	"errors"
	"github.com/l4ci/rota/internal/cfgdir"
	"github.com/l4ci/rota/internal/fsio"
	"github.com/l4ci/rota/internal/jsonx"
	_ "github.com/l4ci/rota/internal/testiso"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// dirEnv is an Env whose global config dir is gdir, so a test reaches the
// global layer through the seam instead of the process environment.
func dirEnv(t *testing.T, gdir string) cfgdir.Env {
	t.Helper()
	return cfgdir.Env{
		Getenv: func(k string) string {
			if k == "ROTA_CONFIG_DIR" {
				return gdir
			}
			return ""
		},
		Home: func() (string, error) { return t.TempDir(), nil },
	}
}

func layerRig(t *testing.T, global, project, local string) (root string, env cfgdir.Env) {
	t.Helper()
	gdir := t.TempDir()
	env = dirEnv(t, gdir)
	root = t.TempDir()
	write := func(path, body string) {
		if body == "" {
			return
		}
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write(GlobalPath(gdir), global)
	write(configPath(root), project)
	write(localPath(root), local)
	return root, env
}

func showOne(t *testing.T, env cfgdir.Env, root, key string) Entry {
	t.Helper()
	rows, err := Show(env, root, key, true)
	if err != nil || len(rows) != 1 {
		t.Fatalf("show %s: %v %v", key, rows, err)
	}
	return rows[0]
}

func TestGlobalIsALayerUnderProjectAndLocal(t *testing.T) {
	root, env := layerRig(t,
		`{"work":{"isolation":"worktree","mergeStrategy":"pr"},"ship":{"review":false}}`,
		`{"work":{"mergeStrategy":"direct"}}`,
		`{"ship":{"review":true}}`)
	cases := []struct {
		key  string
		want any
		src  string
	}{
		{"work.isolation", "worktree", "global"},
		{"work.mergeStrategy", "direct", "project"},
		{"ship.review", true, "local"},
	}
	for _, c := range cases {
		e := showOne(t, env, root, c.key)
		if e.Value != c.want || e.Source != c.src {
			t.Errorf("%s = %v (%s), want %v (%s)", c.key, e.Value, e.Source, c.want, c.src)
		}
		if v, _ := Lookup(Load(env, root), c.key); v != c.want {
			t.Errorf("Load %s = %v, want %v", c.key, v, c.want)
		}
	}
}

func TestGlobalNeverSuppliesIneligibleKeys(t *testing.T) {
	root, env := layerRig(t, `{"git":{"baseBranch":"trunk"},"umbrella":{"enabled":true},"rota":{"version":"9.9.9"},"round":{"role":"support","dispatch":"tmux"},"work":{"isolation":null}}`, `{}`, "")
	gdir, err := cfgdir.Dir(env)
	if err != nil {
		t.Fatal(err)
	}
	vals, err := LoadGlobal(gdir)
	if err != nil {
		t.Fatal(err)
	}
	if len(vals) != 1 || vals[RoundDispatchKey] != "tmux" {
		t.Errorf("LoadGlobal = %v, want only round.dispatch=tmux", vals)
	}
	for _, k := range []string{"git.baseBranch", "umbrella.enabled", VersionKey, RoundRoleKey, "work.isolation"} {
		if v, ok := Lookup(Load(env, root), k); ok {
			t.Errorf("%s read from global: %v", k, v)
		}
	}
	if e := showOne(t, env, root, RoundRoleKey); e.Value != "main" || e.Source != "default" {
		t.Errorf("round.role = %v (%s), want main (default)", e.Value, e.Source)
	}
	// Dropping a global role must leave the local role authoritative.
	if err := os.WriteFile(localPath(root), []byte(`{"round":{"role":"support"}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if e := showOne(t, env, root, RoundRoleKey); e.Value != "support" || e.Source != "local" {
		t.Errorf("round.role = %v (%s), want support (local)", e.Value, e.Source)
	}
}

func TestGlobalChangeReachesEveryProject(t *testing.T) {
	a, env := layerRig(t, `{"work":{"isolation":"worktree"}}`, `{}`, "")
	b := t.TempDir()
	if err := os.MkdirAll(filepath.Dir(configPath(b)), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(configPath(b), []byte(`{}`), 0o644); err != nil {
		t.Fatal(err)
	}
	gdir, _ := cfgdir.Dir(env)
	if err := os.WriteFile(GlobalPath(gdir), []byte(`{"work":{"isolation":"branch"}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, r := range []string{a, b} {
		if e := showOne(t, env, r, "work.isolation"); e.Value != "branch" || e.Source != "global" {
			t.Errorf("%s: %v (%s)", r, e.Value, e.Source)
		}
	}
}

func TestMissingOrCorruptGlobalIsSkipped(t *testing.T) {
	root, env := layerRig(t, "", `{"work":{"mergeStrategy":"pr"}}`, "")
	if e := showOne(t, env, root, "work.mergeStrategy"); e.Value != "pr" || e.Source != "project" {
		t.Errorf("missing global: %v (%s)", e.Value, e.Source)
	}
	root, env = layerRig(t, `{not json`, `{"work":{"mergeStrategy":"pr"}}`, "")
	if e := showOne(t, env, root, "work.mergeStrategy"); e.Value != "pr" {
		t.Errorf("corrupt global: %v", e.Value)
	}
	if e := showOne(t, env, root, "work.isolation"); e.Source != "default" {
		t.Errorf("corrupt global leaked: %v (%s)", e.Value, e.Source)
	}
}

func TestResetAppliesTheRequiredKeyRule(t *testing.T) {
	const key = "docs.path" // a required key
	cases := []struct {
		name, global string
		wantWritten  bool
	}{
		{"no global supplier", ``, true},
		{"global supplies it", `{"docs":{"path":"doc"}}`, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			root, env := layerRig(t, c.global, `{"docs":{"path":"doc"}}`, `{"docs":{"path":"manual"}}`)
			if err := Reset(root, env, key); err != nil {
				t.Fatal(err)
			}
			if _, ok := walk(fsio.LoadJSON(localPath(root), jsonx.NewObject()), key); ok {
				t.Errorf("local override survived Reset")
			}
			v, ok := walk(fsio.LoadJSON(configPath(root), jsonx.NewObject()), key)
			if ok != c.wantWritten {
				t.Fatalf("project holds %s = %v (present %v), want present %v", key, v, ok, c.wantWritten)
			}
			if ok && v != Default(keyByName(t, key)) {
				t.Errorf("project %s = %v, want the default", key, v)
			}
		})
	}
}

func keyByName(t *testing.T, name string) Key {
	t.Helper()
	for _, k := range Keys {
		if k.Name == name {
			return k
		}
	}
	t.Fatalf("no key %s", name)
	return Key{}
}

// The layered load finds the global dir through the Env it is handed, not the
// process environment.
func TestLoadResolvesGlobalFromInjectedEnv(t *testing.T) {
	gdir := t.TempDir()
	if err := os.WriteFile(GlobalPath(gdir), []byte(`{"work":{"isolation":"worktree"}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	env := dirEnv(t, gdir)
	if v, _ := Value(Load(env, root), "work.isolation"); v != "worktree" {
		t.Errorf("Load work.isolation = %v, want worktree from the injected global dir", v)
	}
	rows, err := Show(env, root, "work.isolation", true)
	if err != nil || len(rows) != 1 || rows[0].Source != "global" {
		t.Errorf("Show = %v, %v, want one row sourced from global", rows, err)
	}
	if err := GlobalError(env); err != nil {
		t.Errorf("GlobalError = %v, want nil", err)
	}
}

// #2924: save-global and set --global on a global config that is not an object
// name that file, not .rota/config.json.
func TestGlobalNotObjectNamesFile(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(GlobalPath(dir), []byte("[]"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, merr := MergeGlobal(dir, map[string]any{"round.slots": 2})
	_, serr := SetGlobal(dir, "round.slots", "2")
	for name, err := range map[string]error{"MergeGlobal": merr, "SetGlobal": serr} {
		if !errors.Is(err, ErrGlobalNotObject) || !strings.Contains(err.Error(), GlobalPath(dir)) {
			t.Errorf("%s: %v, want ErrGlobalNotObject naming %s", name, err, GlobalPath(dir))
		}
	}
}
