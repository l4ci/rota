package cli

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/l4ci/rota/internal/config"
	"github.com/l4ci/rota/internal/doctor"
	"github.com/l4ci/rota/internal/git"
	"github.com/l4ci/rota/internal/gittest"
	"github.com/l4ci/rota/internal/host"
	"github.com/l4ci/rota/internal/pidlive"
	"github.com/l4ci/rota/internal/skills"
)

// doctorFakes writes fake tools into a fresh dir and gives the test an empty
// HOME, returning the dir. Tests inject its lookup through Deps.LookPath.
func doctorFakes(t *testing.T, tools map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	// jq is a doctor check too; every fake PATH carries one unless a test sets its own.
	all := map[string]string{"jq": "exit 0"}
	for name, body := range tools {
		all[name] = body
	}
	for name, body := range all {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("HOME", t.TempDir()) // no skills, plugin or settings of the real user
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	return dir
}

// doctorDeps is testDeps whose doctor tool lookup is the fake dir.
func doctorDeps(t *testing.T, tools map[string]string) *Deps {
	t.Helper()
	d := testDeps()
	d.LookPath = fakeToolLookup(doctorFakes(t, tools))
	return d
}

func fakeToolLookup(dir string) func(string) (string, error) {
	return func(name string) (string, error) {
		if !strings.ContainsRune(name, os.PathSeparator) {
			name = filepath.Join(dir, name)
		}
		return exec.LookPath(name)
	}
}

func doctorData(t *testing.T, out string) (bool, map[string]map[string]any) {
	t.Helper()
	var env struct {
		Data struct {
			OK     bool             `json:"ok"`
			Checks []map[string]any `json:"checks"`
		} `json:"data"`
	}
	if err := json.Unmarshal([]byte(out), &env); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	byName := map[string]map[string]any{}
	order := ""
	for _, c := range env.Data.Checks {
		byName[c["name"].(string)] = c
		order += c["name"].(string) + ","
	}
	// The decisions line appears only when DECISIONS.md exists.
	order = strings.Replace(order, "decisions,", "", 1)
	// The agents line appears only in a project whose agent files are stale.
	order = strings.Replace(order, "agents,", "", 1)
	// The verify line appears only in a project with no test.full or test.e2e.
	order = strings.Replace(order, "verify,", "", 1)
	// The test line (lock width, shard count) appears in any project.
	order = strings.Replace(order, "test,", "", 1)
	// Agent sessions adds optional warnings or skips only inside a project.
	order = strings.ReplaceAll(order, "agent sessions,", "")
	if order != "git,jq,host,tracker,accounts,hook,statusline,stop-hook,guard-hook,switch,skills,codex,opencode,config dir,state dir," {
		t.Errorf("check order %s", order)
	}
	return env.Data.OK, byName
}

func TestDoctorPassesWithoutHv(t *testing.T) {
	// no .rota/: defaults, host skipped; git is a fake that says .worktrees/ is ignored
	d := doctorDeps(t, map[string]string{"git": `case "$1" in remote) exit 2;; esac; exit 0`})
	dir, _ := filepath.EvalSymlinks(t.TempDir())
	code, out, _ := rotaInWith(t, d, dir, "doctor", "--json")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, out)
	}
	ok, c := doctorData(t, out)
	if !ok || c["git"]["status"] != "pass" || c["host"]["status"] != "skip" || c["tracker"]["status"] != "skip" {
		t.Errorf("%v", c)
	}
	if _, has := c["git"]["hint"]; has {
		t.Error("a passing check has no hint")
	}
	var env map[string]any
	json.Unmarshal([]byte(out), &env)
	if _, has := env["data"].(map[string]any)["changed"]; has {
		t.Error("doctor is read-only: no changed")
	}
}

func TestDoctorFailsWithSameData(t *testing.T) {
	// herdr dispatch with an old herdr and no git on PATH
	d := doctorDeps(t, map[string]string{"herdr": `echo "herdr 0.8.2"`})
	dir, _ := filepath.EvalSymlinks(t.TempDir())
	os.MkdirAll(filepath.Join(dir, ".rota"), 0o755)
	os.WriteFile(filepath.Join(dir, ".rota", "config.json"), []byte(`{"round":{"dispatch":"herdr"}}`), 0o644)
	code, out, _ := rotaInWith(t, d, dir, "doctor", "--json")
	if code != 1 {
		t.Fatalf("exit %d, want 1: %s", code, out)
	}
	ok, c := doctorData(t, out)
	if ok || c["git"]["status"] != "fail" || c["host"]["status"] != "fail" {
		t.Fatalf("%v", c)
	}
	if c["host"]["detail"] != "herdr 0.8.2, need 0.9.x" || c["git"]["hint"] == "" {
		t.Errorf("%v", c)
	}
}

func TestDoctorRejectsArgsAndRepo(t *testing.T) {
	dir, _ := filepath.EvalSymlinks(t.TempDir())
	if code, _, _ := rotaIn(t, dir, "doctor", "extra"); code != 2 {
		t.Errorf("positional: %d", code)
	}
	if code, _, _ := rotaIn(t, dir, "doctor", "--repo", "x"); code != 2 {
		t.Errorf("--repo: %d", code)
	}
}

// --ui is gone: it is an unknown flag, exit 2 (#5041). The name is built so a
// grep for the dead flag finds no leftover caller.
func TestDoctorUIFlagIsUnknown(t *testing.T) {
	dir, _ := filepath.EvalSymlinks(t.TempDir())
	flagName := "--" + "ui"
	code, _, stderr := rotaIn(t, dir, "doctor", flagName)
	if code != 2 || !strings.Contains(stderr, `unknown flag "`+flagName+`"`) {
		t.Errorf("doctor %s: exit %d, stderr %q; want exit 2 and an unknown-flag message", flagName, code, stderr)
	}
}

// The skills check skips until rota skills install ran, passes after it, and
// fails when an installed file was edited.
func TestDoctorSkillsCheck(t *testing.T) {
	d := doctorDeps(t, map[string]string{"git": `case "$1" in remote) exit 2;; esac; exit 0`})
	dir, _ := filepath.EvalSymlinks(t.TempDir())
	home := os.Getenv("HOME")
	skills := func() map[string]any {
		_, out, _ := rotaInWith(t, d, dir, "doctor", "--json")
		_, c := doctorData(t, out)
		return c["skills"]
	}
	if c := skills(); c["status"] != "skip" || !strings.Contains(c["detail"].(string), "rota skills install") {
		t.Errorf("not installed: %v", c)
	}
	if code, out, _ := rotaInWith(t, d, dir, "skills", "install", "--agent", "claude"); code != 0 {
		t.Fatalf("install %d %s", code, out)
	}
	if c := skills(); c["status"] != "pass" {
		t.Errorf("installed: %v", c)
	}
	os.WriteFile(filepath.Join(home, ".claude", "skills", "rota-work", "SKILL.md"), []byte("mine\n"), 0o644)
	if c := skills(); c["status"] != "fail" || c["hint"] != "run: rota skills update --overwrite" {
		t.Errorf("edited: %v", c)
	}
}

// A manifest read failure remains a failed check, without repairing the install.
func TestDoctorSkillsReadFailure(t *testing.T) {
	for _, tc := range []struct {
		name, scope, agent string
		otherRoots         bool
	}{
		{"only installed root", "user", "claude", false},
		{"user claude beside healthy roots", "user", "claude", true},
		{"user codex beside healthy roots", "user", "codex", true},
		{"project claude beside healthy roots", "project", "claude", true},
		{"project codex beside healthy roots", "project", "codex", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := doctorDeps(t, map[string]string{"git": `case "$1" in remote) exit 2;; esac; exit 0`})
			dir, _ := filepath.EvalSymlinks(t.TempDir())
			gittest.Init(t, dir, "main")
			installScope, installAgent := tc.scope, tc.agent
			if tc.otherRoots {
				installScope, installAgent = "", "all"
			}
			if code, out, stderr := rotaInWith(t, d, dir, "skills", "install", "--scope", installScope, "--agent", installAgent); code != 0 {
				t.Fatalf("install: %d %s %s", code, out, stderr)
			}
			_, out, _ := rotaInWith(t, d, dir, "doctor", "--json")
			_, checks := doctorData(t, out)
			if c := checks["skills"]; c["status"] != "pass" {
				t.Fatalf("before corruption: %v", c)
			}
			base := os.Getenv("HOME")
			if tc.scope == "project" {
				base = dir
			}
			agentDir := ".claude"
			if tc.agent == skills.Codex {
				agentDir = ".agents"
			}
			root := filepath.Join(base, agentDir, "skills")
			manifest := filepath.Join(root, skills.ManifestName)
			if err := os.WriteFile(manifest, []byte("{"), 0o644); err != nil {
				t.Fatal(err)
			}
			snapshot := func() map[string]string {
				t.Helper()
				files := map[string]string{}
				if err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
					if err != nil || entry.IsDir() {
						return err
					}
					b, err := os.ReadFile(path)
					files[path] = string(b)
					return err
				}); err != nil {
					t.Fatal(err)
				}
				return files
			}
			before := snapshot()
			code, out, _ := rotaInWith(t, d, dir, "doctor", "--json")
			ok, checks := doctorData(t, out)
			c := checks["skills"]
			if code != 1 || ok || c["status"] != "fail" {
				t.Errorf("corrupt manifest: exit %d, ok %v, check %v", code, ok, c)
			}
			for _, want := range []string{root, "skills manifest is corrupt", "unexpected end of JSON input"} {
				if !strings.Contains(c["detail"].(string), want) {
					t.Errorf("detail %q must contain %q", c["detail"], want)
				}
			}
			if c["hint"] != "run: rota skills install" {
				t.Errorf("repair hint: %v", c)
			}
			if after := snapshot(); !reflect.DeepEqual(before, after) {
				t.Error("doctor changed the corrupt manifest or installed files")
			}
		})
	}
}

// An installed rota plugin counts as a skill root: doctor passes, and skills
// status reports it as a plugin row.
func TestDoctorSkillsPlugin(t *testing.T) {
	d := doctorDeps(t, map[string]string{"git": `case "$1" in remote) exit 2;; esac; exit 0`})
	t.Setenv("CLAUDE_CODE_PLUGIN_CACHE_DIR", "")
	dir, _ := filepath.EvalSymlinks(t.TempDir())
	home := os.Getenv("HOME")
	set, err := skills.Embedded()
	if err != nil {
		t.Fatal(err)
	}
	install := filepath.Join(home, ".claude", "plugins", "cache", "rota", "rota", "0.14.0")
	write := func(p, body string) {
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for _, p := range set.Paths() {
		b, _ := set.File(p)
		write(filepath.Join(install, "skills", filepath.FromSlash(p)), string(b))
	}
	write(filepath.Join(install, ".claude-plugin", "plugin.json"), `{"version":"0.14.0"}`)
	write(filepath.Join(home, ".claude", "plugins", "installed_plugins.json"),
		`{"version":2,"plugins":{"rota@rota":[{"scope":"user","installPath":"`+install+`"}]}}`)

	_, out, _ := rotaInWith(t, d, dir, "doctor", "--json")
	_, c := doctorData(t, out)
	if c["skills"]["status"] != "pass" {
		t.Errorf("plugin install: %v", c["skills"])
	}
	code, env, errOut := skillsRun(t, home, dir, "skills", "status")
	if code != 0 {
		t.Fatalf("status %d %s", code, errOut)
	}
	found := false
	for _, r := range skData(env)["roots"].([]any) {
		row := r.(map[string]any)
		if row["plugin"] == true {
			found = true
			if row["installed"] != true || row["current"] != true || row["version"] != "0.14.0" {
				t.Errorf("plugin row: %v", row)
			}
		} else if row["plugin"] != false {
			t.Errorf("row without plugin field: %v", row)
		}
	}
	if !found {
		t.Errorf("no plugin row: %v", env)
	}
}

// pluginsFile writes HOME's installed_plugins.json with body.
func pluginsFile(t *testing.T, body string) string {
	t.Helper()
	f := filepath.Join(os.Getenv("HOME"), ".claude", "plugins", "installed_plugins.json")
	if err := os.MkdirAll(filepath.Dir(f), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(f, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return f
}

// An unreadable installed_plugins.json is reported as a warning by skills
// status, not swallowed.
func TestSkillsStatusPluginWarning(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads anything")
	}
	doctorFakes(t, nil)
	t.Setenv("CLAUDE_CODE_PLUGIN_CACHE_DIR", "")
	dir, _ := filepath.EvalSymlinks(t.TempDir())
	f := pluginsFile(t, `{"plugins":{}}`)
	if err := os.Chmod(f, 0); err != nil {
		t.Fatal(err)
	}
	code, env, errOut := skillsRun(t, os.Getenv("HOME"), dir, "skills", "status")
	if code != 0 {
		t.Fatalf("status %d %s", code, errOut)
	}
	w, _ := skData(env)["warnings"].([]any)
	if len(w) != 1 || !strings.Contains(w[0].(string), f) {
		t.Errorf("warnings: %v", skData(env))
	}
}

// With only a plugin installed, skills update points at Claude Code's updater.
func TestSkillsUpdatePluginOnlyHint(t *testing.T) {
	doctorFakes(t, nil)
	t.Setenv("CLAUDE_CODE_PLUGIN_CACHE_DIR", "")
	dir, _ := filepath.EvalSymlinks(t.TempDir())
	skillsRun(t, os.Getenv("HOME"), dir, "skills", "status") // keep HOME stable
	pluginsFile(t, `{"plugins":{"rota@rota":[{"scope":"user","installPath":"`+filepath.Join(os.Getenv("HOME"), "nowhere")+`"}]}}`)
	code, _, errOut := skillsRun(t, os.Getenv("HOME"), dir, "skills", "update")
	if code == 0 || !strings.Contains(errOut, "claude plugin update rota@rota") || strings.Contains(errOut, "rota skills install") {
		t.Errorf("plugin only: %d %s", code, errOut)
	}
	pluginsFile(t, `{"plugins":{}}`)
	code, _, errOut = skillsRun(t, os.Getenv("HOME"), dir, "skills", "update")
	if code == 0 || !strings.Contains(errOut, "rota skills install") {
		t.Errorf("nothing installed: %d %s", code, errOut)
	}
}

// The agents check warns, naming the verb, until rota agents write ran, then
// disappears.
func TestDoctorAgentsCheck(t *testing.T) {
	d := doctorDeps(t, map[string]string{"git": `case "$1" in remote) exit 2;; esac; exit 0`})
	dir, _ := filepath.EvalSymlinks(t.TempDir())
	os.MkdirAll(filepath.Join(dir, ".rota"), 0o755)
	os.WriteFile(filepath.Join(dir, ".rota", "config.json"), []byte(`{}`), 0o644)
	_, out, _ := rotaInWith(t, d, dir, "doctor", "--json")
	_, c := doctorData(t, out)
	if c["agents"]["status"] != "warn" || !strings.Contains(c["agents"]["hint"].(string), "rota agents write") {
		t.Fatalf("%v", c["agents"])
	}
	if code, o, e := rotaInWith(t, d, dir, "agents", "write"); code != 0 {
		t.Fatalf("write: %d %s %s", code, o, e)
	}
	_, out, _ = rotaInWith(t, d, dir, "doctor", "--json")
	if _, c := doctorData(t, out); c["agents"] != nil {
		t.Fatalf("still reported: %v", c["agents"])
	}
}

// On a support machine the tracked .claude files are main's, so the agents
// check stays quiet about them instead of hinting a verb that skips them.
func TestDoctorAgentsCheckSupportSkipsTracked(t *testing.T) {
	d := doctorDeps(t, map[string]string{"git": `case "$1" in remote) exit 2;; esac; exit 0`})
	dir, _ := filepath.EvalSymlinks(t.TempDir())
	os.MkdirAll(filepath.Join(dir, ".rota"), 0o755)
	os.WriteFile(filepath.Join(dir, ".rota", "config.json"), []byte(`{"round":{"support":"mac"}}`), 0o644)
	writeLocalConfig(t, dir, `{"round":{"role":"support"}}`+"\n")
	_, out, _ := rotaInWith(t, d, dir, "doctor", "--json")
	if _, c := doctorData(t, out); c["agents"] != nil {
		t.Fatalf("support machine told to write tracked files: %v", c["agents"])
	}
}

// The verify check warns, never fails, while test.full and test.e2e are both
// empty, and disappears once either is set (#493).
func TestDoctorVerifyCheck(t *testing.T) {
	d := doctorDeps(t, map[string]string{"git": `case "$1" in remote) exit 2;; esac; exit 0`})
	dir, _ := filepath.EvalSymlinks(t.TempDir())
	if code, out, _ := rotaInWith(t, d, dir, "init"); code != 0 {
		t.Fatalf("init %d %s", code, out)
	}
	verify := func() map[string]any {
		_, out, _ := rotaInWith(t, d, dir, "doctor", "--json")
		_, c := doctorData(t, out)
		return c["verify"]
	}
	c := verify()
	if c["status"] != "warn" || !strings.Contains(c["hint"].(string), "rota config set test.full '[...]'") || !strings.Contains(c["detail"].(string), "merge gate will refuse") {
		t.Errorf("empty test.full: %v", c)
	}
	for _, key := range []string{"test.full", "test.e2e"} {
		rotaInWith(t, d, dir, "config", "set", "test.full", "[]")
		rotaInWith(t, d, dir, "config", "set", "test.e2e", "[]")
		if code, out, _ := rotaInWith(t, d, dir, "config", "set", key, `["true"]`); code != 0 {
			t.Fatalf("set %s: %d %s", key, code, out)
		}
		if c := verify(); c != nil {
			t.Errorf("%s set still warns: %v", key, c)
		}
	}
}

// Doctor resolves its skill roots from the injected cwd, home and git
// toplevel: no real git, no real working directory.
func TestDoctorSkillRootsFromInjectedDeps(t *testing.T) {
	cwd, home, top := t.TempDir(), t.TempDir(), t.TempDir()
	var gitDir string
	d := defaultDeps()
	d.Getwd = func() (string, error) { return cwd, nil }
	d.UserHomeDir = func() (string, error) { return home, nil }
	d.Getenv = func(k string) string {
		if k == "HOME" {
			return home
		}
		return ""
	}
	d.Git = func(_ context.Context, dir string, args ...string) (git.Result, error) {
		if len(args) == 2 && args[0] == "rev-parse" && args[1] == "--show-toplevel" {
			gitDir = dir
			return git.Result{Stdout: top + "\n"}, nil
		}
		return git.Result{ExitCode: 1}, nil
	}
	in := doctorInput(context.Background(), d)
	if in.Dir != cwd || in.Home != home {
		t.Errorf("dir %q home %q, want %q %q", in.Dir, in.Home, cwd, home)
	}
	if gitDir != cwd {
		t.Errorf("toplevel asked in %q, want the injected cwd %q", gitDir, cwd)
	}
	if in.Skills == nil {
		t.Fatal("skills report nil")
	}
	want := map[string]bool{
		filepath.Join(top, ".claude", "skills"):  false,
		filepath.Join(top, ".agents", "skills"):  false,
		filepath.Join(home, ".claude", "skills"): false,
	}
	for _, r := range in.Skills.Roots {
		if _, ok := want[r.Path]; ok {
			want[r.Path] = true
		}
	}
	for p, seen := range want {
		if !seen {
			t.Errorf("root %s missing from %+v", p, in.Skills.Roots)
		}
	}
}

// doctorInput reads the round's recorded host from the registry. With
// round.dispatch=subagent and no TMUX/HERDR_ENV in the environment, only the
// registry can make the host line read tmux (#1413).
func TestDoctorHostFromRegistry(t *testing.T) {
	d := doctorDeps(t, map[string]string{"git": `case "$1" in remote) exit 2;; esac; exit 0`, "tmux": "exit 0"})
	t.Setenv("TMUX", "")
	t.Setenv("HERDR_ENV", "")
	dir, _ := filepath.EvalSymlinks(t.TempDir())
	if code, out, _ := rotaInWith(t, d, dir, "init"); code != 0 {
		t.Fatalf("init %d %s", code, out)
	}
	if code, out, _ := rotaInWith(t, d, dir, "config", "set", "round.dispatch", "subagent"); code != 0 {
		t.Fatalf("config set %d %s", code, out)
	}
	hostCheck := func() map[string]any {
		_, out, _ := rotaInWith(t, d, dir, "doctor", "--json")
		_, c := doctorData(t, out)
		return c["host"]
	}
	if c := hostCheck(); c["status"] != "skip" {
		t.Fatalf("no registry: %v", c)
	}
	if err := os.WriteFile(filepath.Join(dir, ".rota", "workers.json"), []byte(`{"host":"tmux","slots":[]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if c := hostCheck(); c["detail"] != "tmux on PATH" {
		t.Fatalf("registry host tmux not wired into doctor: %v", c)
	}
}

// doctorInput takes the tracker keys from tracker.SettingsFromConfig and the
// round host from worker.ResolveHost instead of re-reading the keys (#1535).
func TestDoctorInputTrackerAndHostFromOwners(t *testing.T) {
	root := t.TempDir()
	cwd, err := filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(cwd, ".rota"), 0o755); err != nil {
		t.Fatal(err)
	}
	cfg := `{"round":{"dispatch":"tmux"},"issues":{"source":"jira","connection":" work ","jira":{"project":"PROJ"}}}`
	if err := os.WriteFile(filepath.Join(cwd, ".rota", "config.json"), []byte(cfg), 0o644); err != nil {
		t.Fatal(err)
	}
	d := defaultDeps()
	d.Getwd = func() (string, error) { return cwd, nil }
	d.Getenv = func(string) string { return "" }
	in := doctorInput(context.Background(), d)
	if in.Tracker.Source != config.SourceJira || in.Tracker.JiraProject != "PROJ" || in.Tracker.Connection != "work" {
		t.Errorf("tracker settings %+v", in.Tracker)
	}
	if in.RoundHost != host.Tmux {
		t.Errorf("round host %q, want tmux", in.RoundHost)
	}
}

// A bad issues.source still reaches the connection check: doctor reports both
// the source problem and the undefined connection (#1535).
func TestDoctorInputKeepsConnectionWithSourceProblem(t *testing.T) {
	cwd, _ := filepath.EvalSymlinks(t.TempDir())
	os.MkdirAll(filepath.Join(cwd, ".rota"), 0o755)
	os.WriteFile(filepath.Join(cwd, ".rota", "config.json"), []byte(`{"issues":{"source":"svn","connection":"work"}}`), 0o644)
	d := defaultDeps()
	d.Getwd = func() (string, error) { return cwd, nil }
	d.Getenv = func(string) string { return "" }
	in := doctorInput(context.Background(), d)
	if in.SourceProblem == "" {
		t.Error("no source problem for svn")
	}
	if in.Tracker.Connection != "work" || in.Connection == nil {
		t.Errorf("connection dropped: tracker %q, check %+v", in.Tracker.Connection, in.Connection)
	}
}

// Doctor and the host decision must share the injected PATH lookup even when
// a caller inherited the former smoke-test override.
func TestDoctorInputUsesInjectedLookPath(t *testing.T) {
	cwd, _ := filepath.EvalSymlinks(t.TempDir())
	os.MkdirAll(filepath.Join(cwd, ".rota"), 0o755)
	os.WriteFile(filepath.Join(cwd, ".rota", "config.json"), []byte(`{}`), 0o644)
	t.Setenv("ROTA_TEST_DOCTOR_PATH", "/ignored")
	for _, found := range []bool{false, true} {
		d := defaultDeps()
		d.Getwd = func() (string, error) { return cwd, nil }
		d.Getenv = func(k string) string {
			if k == "HERDR_ENV" {
				return "1"
			}
			return ""
		}
		d.LookPath = func(n string) (string, error) {
			if found && n == "herdr" {
				return "/injected/herdr", nil
			}
			return "", errors.New("not found")
		}
		in := doctorInput(context.Background(), d)
		want := host.Solo
		if found {
			want = host.Herdr
		}
		if in.RoundHost != want {
			t.Errorf("found=%v: round host %q, want %q", found, in.RoundHost, want)
		}
		if p, ok := in.Look("herdr"); ok != found || found && p != "/injected/herdr" {
			t.Errorf("found=%v: doctor lookup = %q, %v", found, p, ok)
		}
	}
}

func TestDoctorInputIgnoresDiskFixtureEnv(t *testing.T) {
	t.Setenv("ROTA_TEST_DOCTOR_DISK", "1:123")
	d := defaultDeps()
	d.Getwd = func() (string, error) { return t.TempDir(), nil }
	in := doctorInput(context.Background(), d)
	if in.Disk == nil || in.Disk.Total == 123 {
		t.Fatalf("doctor must read the real volume, got %+v", in.Disk)
	}
}

// The test line shows the lock width and the smoke shard count in a project.
func TestDoctorTestLine(t *testing.T) {
	d := doctorDeps(t, map[string]string{"git": `case "$1" in remote) exit 2;; esac; exit 0`})
	dir, _ := filepath.EvalSymlinks(t.TempDir())
	if code, out, _ := rotaInWith(t, d, dir, "init"); code != 0 {
		t.Fatalf("init %d %s", code, out)
	}
	line := func() map[string]any {
		_, out, _ := rotaInWith(t, d, dir, "doctor", "--json")
		_, c := doctorData(t, out)
		return c["test"]
	}
	c := line()
	if c == nil || c["status"] != "warn" || !strings.Contains(c["detail"].(string), "test lock width 1; smoke shards ") {
		t.Fatalf("default: %v", c)
	}
	rotaInWith(t, d, dir, "config", "set", "test.slots", "3")
	env := d.Getenv
	d.Getenv = func(k string) string {
		if k == "ROTA_SMOKE_SHARDS" {
			return "2"
		}
		return env(k)
	}
	if c := line(); !strings.Contains(c["detail"].(string), "width 3; smoke shards 2 (ROTA_SMOKE_SHARDS)") {
		t.Errorf("configured: %v", c)
	}
}

func TestDoctorTestLockRosterConfiguration(t *testing.T) {
	for _, tc := range []struct {
		name, cfg, status string
	}{
		{"missing round", `{}`, "pass"},
		{"missing roster", `{"round":{"slots":2}}`, "pass"},
		{"one slot", `{"round":{"roster":["ann"]}}`, "pass"},
		{"two slots", `{"round":{"roster":["ann","bo"]}}`, "warn"},
		{"five slots", `{"round":{"roster":["ann","bo","cy","di","ed"]}}`, "warn"},
		{"width two", `{"round":{"roster":["ann","bo"]},"test":{"slots":2}}`, "pass"},
		{"width three", `{"round":{"roster":["ann","bo"]},"test":{"slots":3}}`, "pass"},
		{"invalid round", `{"round":{"roster":["ann","bo"],"scope":"invalid"}}`, "pass"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := doctorDeps(t, map[string]string{"git": `case "$1" in remote) exit 2;; esac; exit 0`})
			dir, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			if err := os.MkdirAll(filepath.Join(dir, ".rota"), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, ".rota", "config.json"), []byte(tc.cfg), 0o644); err != nil {
				t.Fatal(err)
			}
			code, out, _ := rotaInWith(t, d, dir, "doctor", "--json")
			_, checks := doctorData(t, out)
			c := checks["test"]
			t.Logf("test check: %v", c)
			if code != 0 || c == nil || c["status"] != tc.status {
				t.Fatalf("exit %d, test check %v; want %s", code, c, tc.status)
			}
			if tc.status == "warn" && c["hint"] != "rota config set --global test.slots <n>" {
				t.Errorf("hint = %v", c["hint"])
			}
		})
	}
}

// fakeProcs is a recorded process table: only working directories are read.
type fakeProcs struct{ pidlive.Source }

func (fakeProcs) Cwd(pid int) string { return map[int]string{91: "/p/.worktrees/w1"}[pid] }

// Doctor reads a listener's working directory through the injected process
// source, not /proc or lsof itself.
func TestDoctorInputCarriesTheProcessSource(t *testing.T) {
	cwd, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(cwd, ".rota"), 0o755); err != nil {
		t.Fatal(err)
	}
	d := defaultDeps()
	d.Getwd = func() (string, error) { return cwd, nil }
	d.Getenv = func(string) string { return "" }
	d.Procs = fakeProcs{}
	in := doctorInput(context.Background(), d)
	if got := in.Procs.Cwd(91); got != "/p/.worktrees/w1" {
		t.Errorf("Procs.Cwd(91) = %q, want the fake table's directory", got)
	}
}

// A config value that fails to parse must fail doctor with a check naming the
// key, not skip the check that reads it (#3883). A valid config adds no line.
func TestDoctorFailsOnUnreadableConfigValue(t *testing.T) {
	cases := []struct{ name, cfg, key string }{
		{"valid", `{}`, ""},
		{"switchOnUsage", `{"orchestrator":{"switchOnUsage":"maybe"}}`, "orchestrator.switchOnUsage"},
		{"trainMax", `{"round":{"trainMax":"many"}}`, "round.trainMax"},
		{"trainFillMinutes", `{"round":{"trainFillMinutes":-1}}`, "round.trainFillMinutes"},
		{"testSlots", `{"test":{"slots":0}}`, "test.slots"},
		{"role", `{"round":{"role":"boss"}}`, "round.role"},
		{"minFreeDiskPercent", `{"doctor":{"minFreeDiskPercent":500}}`, "doctor.minFreeDiskPercent"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cwd, _ := filepath.EvalSymlinks(t.TempDir())
			os.MkdirAll(filepath.Join(cwd, ".rota"), 0o755)
			os.WriteFile(filepath.Join(cwd, ".rota", "config.json"), []byte(tc.cfg), 0o644)
			d := defaultDeps()
			d.Getwd = func() (string, error) { return cwd, nil }
			d.Getenv = func(string) string { return "" }
			d.LookPath = func(string) (string, error) { return "", errors.New("not found") }
			rep := doctor.Run(context.Background(), doctorInput(context.Background(), d))
			var found *doctor.Check
			for i, ch := range rep.Checks {
				if ch.Name == "config" {
					found = &rep.Checks[i]
				}
			}
			if tc.key == "" {
				if found != nil {
					t.Fatalf("valid config produced %+v", *found)
				}
				return
			}
			if found == nil || found.Status != doctor.Fail || !strings.Contains(found.Detail, tc.key) {
				t.Fatalf("no failed config check naming %s: %+v", tc.key, found)
			}
		})
	}
}
