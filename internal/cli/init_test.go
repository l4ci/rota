package cli

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/l4ci/rota/internal/config"
	"github.com/l4ci/rota/internal/jsonx"
)

func initRun(t *testing.T, dir string, args ...string) (int, *jsonx.Object, string) {
	t.Helper()
	return initRunWith(t, testDeps(), dir, args...)
}

func initRunWith(t *testing.T, d *Deps, dir string, args ...string) (int, *jsonx.Object, string) {
	t.Helper()
	wd, _ := os.Getwd() // -C changes the process directory; put it back
	t.Cleanup(func() { os.Chdir(wd) })
	code, out, errOut := runMainWith(d, append([]string{"-C", dir}, append(args, "--json")...)...)
	v, err := jsonx.Decode([]byte(out))
	if err != nil {
		t.Fatalf("%v: %v\n%s", args, err, out)
	}
	return code, v.(*jsonx.Object), errOut
}

func initData(env *jsonx.Object) *jsonx.Object {
	d, _ := env.Get("data")
	o, _ := d.(*jsonx.Object)
	return o
}

func TestInitVerbSeedsAndRunsBlocks(t *testing.T) {
	dir := t.TempDir()
	code, env, _ := initRun(t, dir, "init")
	d := initData(env)
	if code != 0 || d == nil {
		t.Fatalf("exit %d %v", code, env)
	}
	if ch, _ := d.Get("changed"); ch != true {
		t.Error("first run not changed")
	}
	blocks, _ := d.Get("blocks")
	list, _ := blocks.([]any)
	var keys []string
	for _, b := range list {
		k, _ := b.(*jsonx.Object).Get("key")
		keys = append(keys, k.(string))
	}
	if strings.Join(keys, ",") != "skills,knowledge,milestones,decisions,map,qa" {
		t.Errorf("blocks %v", keys)
	}
	if _, ok := d.Get("instructions"); !ok {
		t.Error("no instructions")
	}
	for _, f := range []string{"AGENTS.md", "CLAUDE.md", ".rota/BACKLOG.md"} {
		if _, err := os.Stat(filepath.Join(dir, f)); err != nil {
			t.Error(err)
		}
	}
	// a second run changes nothing
	_, env, _ = initRun(t, dir, "init")
	if ch, _ := initData(env).Get("changed"); ch != false {
		t.Errorf("second run changed: %v", env)
	}
}

func TestInitNoBlocksSeedsOnly(t *testing.T) {
	dir := t.TempDir()
	code, env, _ := initRun(t, dir, "init", "--no-blocks")
	d := initData(env)
	if code != 0 {
		t.Fatal(env)
	}
	if _, ok := d.Get("blocks"); ok {
		t.Error("blocks present")
	}
	if _, ok := d.Get("instructions"); ok {
		t.Error("instructions present")
	}
	if _, err := os.Stat(filepath.Join(dir, "AGENTS.md")); err == nil {
		t.Error("AGENTS.md written")
	}
}

func TestInitCorruptCountersExits70(t *testing.T) {
	dir := t.TempDir()
	os.MkdirAll(filepath.Join(dir, ".rota"), 0o755)
	os.WriteFile(filepath.Join(dir, ".rota", "counters.json"), []byte("{oops"), 0o644)
	if code, _, _ := initRun(t, dir, "init", "--no-blocks"); code != 70 {
		t.Errorf("exit %d", code)
	}
}

func TestInitCheckVerb(t *testing.T) {
	dir := t.TempDir()
	code, env, _ := initRun(t, dir, "init", "check")
	d := initData(env)
	if code != 1 {
		t.Errorf("uninitialized exit %d", code)
	}
	if d == nil {
		t.Fatalf("no data on failure: %v", env)
	}
	if v, _ := d.Get("initialized"); v != false {
		t.Errorf("%v", d)
	}
	initRun(t, dir, "init", "--no-blocks")
	code, env, _ = initRun(t, dir, "init", "check")
	if v, _ := initData(env).Get("initialized"); code != 0 || v != true {
		t.Errorf("exit %d %v", code, env)
	}
}

func TestInitCheckDoesNotWalkUp(t *testing.T) {
	root := t.TempDir()
	initRun(t, root, "init", "--no-blocks")
	sub := filepath.Join(root, "sub")
	os.MkdirAll(sub, 0o755)
	if code, _, _ := initRun(t, sub, "init", "check"); code != 1 {
		t.Errorf("walked up: exit %d", code)
	}
}

func TestInitCheckWarnsOnVersionDrift(t *testing.T) {
	dir := t.TempDir()
	initRun(t, dir, "init", "--no-blocks")
	d := testDeps()
	d.InstalledVersion = func() string { return "5.0.0" }
	os.WriteFile(filepath.Join(dir, ".rota", "config.json"), []byte(`{"rota":{"version":"4.9.0"}}`), 0o644)
	code, env, errOut := initRunWith(t, d, dir, "init", "check")
	w, _ := env.Get("warnings")
	if l, _ := w.([]any); code != 0 || len(l) != 1 || !strings.Contains(l[0].(string), "project at 4.9.0, binary at 5.0.0") || !strings.Contains(errOut, "drift") {
		t.Errorf("exit %d warnings %v stderr %q", code, w, errOut)
	}
}

// initCode runs rota with -C and returns the exit code, restoring the cwd.
func initCode(t *testing.T, args ...string) int {
	t.Helper()
	wd, _ := os.Getwd()
	t.Cleanup(func() { os.Chdir(wd) })
	code, _, _ := runMain(args...)
	return code
}

func TestInitRemovedCodexFlagsExitUsage(t *testing.T) {
	for _, args := range [][]string{{"--codex"}, {"--skills-dir", "/x"}, {"--codex", "--skills-dir", "/x"}} {
		dir := t.TempDir()
		code := initCode(t, append([]string{"-C", dir, "init"}, args...)...)
		if code != 2 {
			t.Errorf("%v: exit %d", args, code)
		}
		if ents, _ := os.ReadDir(dir); len(ents) != 0 {
			t.Errorf("%v: wrote %v", args, ents)
		}
	}
}

func TestInitDefaultHasNoCodex(t *testing.T) {
	dir := t.TempDir()
	_, env, _ := initRun(t, dir, "init", "--no-blocks")
	if _, ok := initData(env).Get("codex"); ok {
		t.Error("codex in data")
	}
	if _, err := os.Lstat(filepath.Join(dir, ".agents")); err == nil {
		t.Error(".agents created")
	}
	gi, _ := os.ReadFile(filepath.Join(dir, ".gitignore"))
	if strings.Contains(string(gi), ".agents") {
		t.Error("gitignore mentions .agents")
	}
}

func TestInitFillsConfigAndStampsVersion(t *testing.T) {
	cfgPath := func(dir string) string { return filepath.Join(dir, ".rota", "config.json") }
	check := func(t *testing.T, deps *Deps, dir string) string {
		t.Helper()
		_, env, _ := initRunWith(t, deps, dir, "config", "check")
		s, _ := initData(env).Get("status")
		st, _ := s.(string)
		return st
	}
	cases := []struct {
		name    string
		version string
		seed    string // config.json before the first init ("" = none)
		wantCfg map[string]any
		stamped string
	}{
		{"fresh", "5.0.0", "", map[string]any{"rota.version": "5.0.0"}, "5.0.0"},
		{"custom value kept", "5.0.0", `{"docs":{"path":"mydocs"},"rota":{"version":"4.9.0"}}`,
			map[string]any{"docs.path": "mydocs", "rota.version": "5.0.0"}, "5.0.0"},
		{"legacy key migrated", "5.0.0", `{"hv":{"version":"4.9.0"}}`,
			map[string]any{"rota.version": "5.0.0", "hv.version": nil}, "5.0.0"},
		{"dev binary stamps nothing", "", "", map[string]any{"rota.version": ""}, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			deps := testDeps()
			deps.InstalledVersion = func() string { return tc.version }
			dir := t.TempDir()
			if tc.seed != "" {
				os.MkdirAll(filepath.Join(dir, ".rota"), 0o755)
				os.WriteFile(cfgPath(dir), []byte(tc.seed), 0o644)
			}
			code, env, _ := initRunWith(t, deps, dir, "init", "--no-blocks")
			d := initData(env)
			if code != 0 {
				t.Fatal(env)
			}
			if v, _ := d.Get("versionStamped"); v != tc.stamped {
				t.Errorf("versionStamped %v, want %q", v, tc.stamped)
			}
			f, _ := d.Get("configFilled")
			if l, _ := f.([]any); len(l) == 0 {
				t.Error("nothing filled")
			}
			if st := check(t, deps, dir); st != "upToDate" {
				t.Errorf("config check %q after init", st)
			}
			cfg := readCfg(t, cfgPath(dir))
			for k, want := range tc.wantCfg {
				if got, _ := lookupDotted(cfg, k); got != want {
					t.Errorf("%s = %v, want %v", k, got, want)
				}
			}
			// second run: nothing to fill or stamp, file untouched
			before, _ := os.ReadFile(cfgPath(dir))
			_, env, _ = initRunWith(t, deps, dir, "init", "--no-blocks")
			d = initData(env)
			f, _ = d.Get("configFilled")
			if l, _ := f.([]any); len(l) != 0 {
				t.Errorf("second run filled %v", l)
			}
			if v, _ := d.Get("versionStamped"); v != "" {
				t.Errorf("second run stamped %v", v)
			}
			if ch, _ := d.Get("changed"); ch != false {
				t.Errorf("second run changed: %v", env)
			}
			if after, _ := os.ReadFile(cfgPath(dir)); string(after) != string(before) {
				t.Error("second run rewrote config.json")
			}
		})
	}
}

func TestInitClearsVersionDrift(t *testing.T) {
	d := testDeps()
	d.InstalledVersion = func() string { return "5.0.0" }
	dir := t.TempDir()
	initRunWith(t, d, dir, "init", "--no-blocks")
	os.WriteFile(filepath.Join(dir, ".rota", "config.json"), []byte(`{"rota":{"version":"4.9.0"}}`), 0o644)
	initRunWith(t, d, dir, "init", "--no-blocks")
	_, env, _ := initRunWith(t, d, dir, "init", "check")
	if w, _ := env.Get("warnings"); w != nil {
		t.Errorf("drift not cleared: %v", w)
	}
}

func TestInitUmbrellaEnablesUmbrella(t *testing.T) {
	deps := testDeps()
	deps.InstalledVersion = func() string { return "5.0.0" }
	dir := t.TempDir()
	os.MkdirAll(filepath.Join(dir, "api", ".git"), 0o755)
	code, env, _ := initRunWith(t, deps, dir, "init", "umbrella", "--all")
	d := initData(env)
	if code != 0 {
		t.Fatal(env)
	}
	if v, _ := d.Get("umbrellaEnabled"); v != true {
		t.Errorf("umbrellaEnabled %v", v)
	}
	cfg := readCfg(t, filepath.Join(dir, ".rota", "config.json"))
	if got, _ := lookupDotted(cfg, "umbrella.enabled"); got != true {
		t.Errorf("umbrella.enabled = %v", got)
	}
	_, env, _ = initRunWith(t, deps, dir, "init", "umbrella", "--all")
	if v, _ := initData(env).Get("umbrellaEnabled"); v != false {
		t.Errorf("second run umbrellaEnabled %v", v)
	}
}

func lookupDotted(cfg any, key string) (any, bool) { return config.Lookup(cfg, key) }

func readCfg(t *testing.T, path string) any {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	v, err := jsonx.Decode(raw)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

// Ruling (#405): init writes the agent files; --no-blocks does not.
func TestInitWritesAgentFiles(t *testing.T) {
	dir, _ := filepath.EvalSymlinks(t.TempDir())
	if code, _, e := rotaIn(t, dir, "init"); code != 0 {
		t.Fatalf("init: %d %s", code, e)
	}
	if _, err := os.Stat(filepath.Join(dir, ".claude/agents/rota-implementer.md")); err != nil {
		t.Fatal(err)
	}
	bare, _ := filepath.EvalSymlinks(t.TempDir())
	if code, _, e := rotaIn(t, bare, "init", "--no-blocks"); code != 0 {
		t.Fatalf("init --no-blocks: %d %s", code, e)
	}
	if _, err := os.Stat(filepath.Join(bare, ".claude")); err == nil {
		t.Fatal("--no-blocks wrote agent files")
	}
}

func TestInitWarnsForSymlinkedPromptDirectory(t *testing.T) {
	dir := t.TempDir()
	state := t.TempDir()
	if err := os.Symlink(state, filepath.Join(dir, ".rota")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	code, env, errOut := initRun(t, dir, "init")
	if code != 0 {
		t.Fatalf("init: %d %v %s", code, env, errOut)
	}
	warnings, _ := env.Get("warnings")
	if got := fmt.Sprint(warnings); !strings.Contains(got, "agent files not written:") || !strings.Contains(got, ".rota is a symlink") {
		t.Fatalf("missing prompt-store warning: %v", warnings)
	}
	if _, err := os.Stat(filepath.Join(dir, ".claude", "agents", "rota-explorer.md")); !os.IsNotExist(err) {
		t.Fatalf("agent file created despite symlinked prompt directory: %v", err)
	}
}

// init ends with one line about the empty test.full, and drops it once set (#493).
func TestInitWarnsEmptyTestFull(t *testing.T) {
	dir := t.TempDir()
	code, env, _ := initRun(t, dir, "init")
	if code != 0 {
		t.Fatalf("exit %d", code)
	}
	if nv, _ := initData(env).Get("noVerify"); nv != true {
		t.Errorf("noVerify = %v", nv)
	}
	if c, _, _ := rotaIn(t, dir, "config", "set", "test.full", `["true"]`); c != 0 {
		t.Fatal("config set")
	}
	_, env, _ = initRun(t, dir, "init")
	if nv, _ := initData(env).Get("noVerify"); nv != false {
		t.Errorf("noVerify with test.full set = %v", nv)
	}
}

// A pre-release binary (VERSION=0.20.0) must not lower a stamp already at the
// autonomy gate (0.21.0), or a deliberate auto set afterwards is rewritten to
// roundtrip by the next init (#1489).
func TestInitKeepsStampAtOrAboveAutonomyGate(t *testing.T) {
	deps := testDeps()
	deps.InstalledVersion = func() string { return "0.20.0" }
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, ".rota", "config.json")
	os.MkdirAll(filepath.Join(dir, ".rota"), 0o755)
	os.WriteFile(cfgPath, []byte(`{"rota":{"version":"0.21.0"},"autonomy":{"level":"auto"}}`), 0o644)
	for i := 0; i < 2; i++ {
		code, env, _ := initRunWith(t, deps, dir, "init", "--no-blocks")
		if code != 0 {
			t.Fatal(env)
		}
		if v, _ := initData(env).Get("versionStamped"); v != "" {
			t.Errorf("run %d stamped %v, want none", i, v)
		}
		cfg := readCfg(t, cfgPath)
		if got, _ := lookupDotted(cfg, "rota.version"); got != "0.21.0" {
			t.Errorf("run %d rota.version = %v, want 0.21.0", i, got)
		}
		if got, _ := lookupDotted(cfg, "autonomy.level"); got != "auto" {
			t.Errorf("run %d autonomy.level = %v, want auto", i, got)
		}
	}
}

// #1786: init writes no machine or taste key, so a fresh project inherits
// them from the global config or the defaults.
func TestInitWritesNoMachineKeys(t *testing.T) {
	gdir := isolateGlobal(t)
	writeFile(t, config.GlobalPath(gdir), `{"round":{"slots":5}}`)
	dir := t.TempDir()
	if code, env, e := initRun(t, dir, "init"); code != 0 {
		t.Fatalf("init: %d %v %s", code, env, e)
	}
	raw := readConfig(t, dir)
	for _, k := range []string{"accounts", "dispatch", "slots", "workerCommand", "operatorCommand", `"models"`, "isolation", "mergeStrategy"} {
		if strings.Contains(raw, k) {
			t.Errorf("init wrote %s:\n%s", k, raw)
		}
	}
	for key, src := range map[string]string{"round.slots": "global", "round.dispatch": "default"} {
		_, env, _ := rotaRun(t, "--json", "-C", dir, "config", "show", key)
		rows, _ := get(dataOf(env), "entries").([]any)
		if len(rows) != 1 || get(rows[0], "source") != src {
			t.Errorf("%s: %v, want source %s", key, env, src)
		}
	}
}

// lowerMax narrows a schema key's upper bound for one test.
func lowerMax(t *testing.T, name string, max int) {
	t.Helper()
	k, ok := config.SchemaKey(name)
	if !ok || k.Max == nil {
		t.Fatalf("%s has no upper bound", name)
	}
	old := *k.Max
	*k.Max = max
	t.Cleanup(func() { *k.Max = old })
}

// init seeds an unset global test.slots to the roster size (#4092) and never
// overwrites a value the machine already has, 1 included.
func TestInitSeedsGlobalTestSlots(t *testing.T) {
	var rosterSize int
	run := func(t *testing.T, seed string) (cfgDir, text string) {
		t.Helper()
		d := doctorDeps(t, map[string]string{"git": `case "$1" in remote) exit 2;; esac; exit 0`})
		xdg := t.TempDir()
		t.Setenv("XDG_CONFIG_HOME", xdg)
		t.Setenv("ROTA_CONFIG_DIR", "")
		cfgDir = filepath.Join(xdg, "rota")
		if err := os.MkdirAll(cfgDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if seed != "" {
			if err := os.WriteFile(filepath.Join(cfgDir, "config.json"), []byte(seed), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		dir, _ := filepath.EvalSymlinks(t.TempDir())
		code, out, _ := rotaInWith(t, d, dir, "init")
		if code != 0 {
			t.Fatalf("init %d %s", code, out)
		}
		_, rout, _ := rotaInWith(t, d, dir, "config", "show", "round.roster", "--json")
		var shown struct {
			Data struct {
				Entries []struct{ Value []any } `json:"entries"`
			} `json:"data"`
		}
		_ = json.Unmarshal([]byte(rout), &shown)
		if len(shown.Data.Entries) == 1 {
			rosterSize = len(shown.Data.Entries[0].Value)
		}
		_, dout, _ := rotaInWith(t, d, dir, "doctor", "--json")
		_, c := doctorData(t, dout)
		if seed == "" {
			if c["test"]["status"] != "pass" {
				t.Errorf("doctor test line after init: %v", c["test"])
			}
		}
		return cfgDir, out
	}
	slots := func(t *testing.T, cfgDir string) any {
		t.Helper()
		vals, err := config.LoadGlobal(cfgDir)
		if err != nil {
			t.Fatal(err)
		}
		return vals["test.slots"]
	}
	t.Run("the seed is capped at the schema bound", func(t *testing.T) {
		lowerMax(t, "test.slots", 2)
		cfgDir, _ := run(t, "")
		if got := slots(t, cfgDir); fmt.Sprint(got) != "2" {
			t.Errorf("test.slots %v, want the bound 2", got)
		}
	})
	t.Run("unset is seeded to the roster size", func(t *testing.T) {
		cfgDir, out := run(t, "")
		if got := slots(t, cfgDir); fmt.Sprint(got) != fmt.Sprint(rosterSize) {
			t.Errorf("test.slots %v, want roster size %d", got, rosterSize)
		}
		if !strings.Contains(out, "test.slots") {
			t.Errorf("init output does not say so: %s", out)
		}
	})
	for _, seed := range []string{`{"test":{"slots":1}}`, `{"test":{"slots":2}}`} {
		t.Run("kept "+seed, func(t *testing.T) {
			cfgDir, out := run(t, seed)
			want := "1"
			if strings.Contains(seed, "2") {
				want = "2"
			}
			if got := slots(t, cfgDir); fmt.Sprint(got) != want {
				t.Errorf("test.slots %v, want %v kept", got, want)
			}
			if strings.Contains(out, "test.slots") {
				t.Errorf("init reported a seed over an existing value: %s", out)
			}
		})
	}
}

// A reconciliation rewrite is a change: init names the removed keys and the
// migrations, and reports changed true (#5044).
func TestInitReportsReconciliationRewrites(t *testing.T) {
	d := testDeps()
	d.InstalledVersion = func() string { return "5.0.0" }
	dir := t.TempDir()
	initRunWith(t, d, dir, "init", "--no-blocks")
	cfgFile := filepath.Join(dir, ".rota", "config.json")
	raw, _ := os.ReadFile(cfgFile)
	v, err := jsonx.Decode(raw)
	if err != nil {
		t.Fatal(err)
	}
	cfg := v.(*jsonx.Object)
	iss, _ := cfg.Get("issues")
	iss.(*jsonx.Object).Set("filterMineOnly", true)
	b, _ := jsonx.Marshal(cfg)
	if err := os.WriteFile(cfgFile, b, 0o644); err != nil {
		t.Fatal(err)
	}
	code, env, _ := initRunWith(t, d, dir, "init", "--no-blocks")
	if code != 0 {
		t.Fatalf("exit %d", code)
	}
	data := initData(env)
	if ch, _ := data.Get("changed"); ch != true {
		t.Errorf("changed = %v after a removed key was stripped", ch)
	}
	rm, _ := data.Get("configRemoved")
	if l, _ := rm.([]any); len(l) != 1 || l[0] != "issues.filterMineOnly" {
		t.Errorf("configRemoved = %v", rm)
	}
	_, out, _ := runMainWith(d, "-C", dir, "init", "--no-blocks")
	if !strings.Contains(out, "noop") {
		t.Errorf("third run should be noop:\n%s", out)
	}
}
