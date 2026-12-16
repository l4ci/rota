package cli

import (
	"bytes"
	"fmt"
	_ "github.com/l4ci/rota/internal/testiso"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/l4ci/rota/internal/update"
)

func TestConfigUpdateIsPinned(t *testing.T) {
	deps := testDeps()
	deps.UpdateEnv = func() update.Env {
		return update.Env{ExeDir: "", Current: "1.0.0",
			Latest: func() string { return "2.0.0" }}
	}
	code, env, _ := umbRunWith(t, deps, "--json", "update")
	d := dataOf(env)
	// No binary path resolves, so the install type is unknown.
	if code != 0 || get(d, "status") != "behind" || get(d, "currentVersion") != "1.0.0" || get(d, "latestVersion") != "2.0.0" || get(d, "installType") != "unknown" {
		t.Errorf("code=%d env=%v", code, env)
	}
	if code, _, _ := umbRunWith(t, deps, "--json", "update", "extra"); code != ExitUsage {
		t.Errorf("positional: %d", code)
	}
	if code, _, _ := umbRunWith(t, deps, "--json", "update", "--repo", "x"); code != ExitUsage {
		t.Errorf("--repo: %d", code)
	}
}

func TestUpdateOnSupportMatchesMain(t *testing.T) {
	deps := testDeps()
	deps.UpdateEnv = func() update.Env {
		return update.Env{ExeDir: "/opt/homebrew/bin", Current: "1.0.0",
			Latest:           func() string { return "2.0.0" },
			SkillsNeedUpdate: func() bool { return false }}
	}
	root := supportProject(t)
	for _, role := range []string{"main", "support"} {
		t.Run(role, func(t *testing.T) {
			writeLocalConfig(t, root, `{"round":{"role":"`+role+`"}}`+"\n")
			code, env, stderr := rotaRunWith(t, deps, "--json", "-C", root, "update")
			if code != ExitOK {
				t.Fatalf("update: exit %d, env=%v stderr=%s", code, env, stderr)
			}
			d := dataOf(env)
			for key, want := range map[string]string{
				"status": "behind", "currentVersion": "1.0.0", "latestVersion": "2.0.0",
				"updateCommand": "brew update && brew upgrade rota && rota skills update",
			} {
				if got := get(d, key); got != want {
					t.Errorf("%s = %v, want %q", key, got, want)
				}
			}
			wd, _ := os.Getwd()
			defer os.Chdir(wd)
			var out, errb bytes.Buffer
			code = mainWith(deps, []string{"-C", root, "update"}, strings.NewReader(""), &out, &errb)
			const want = "rota 1.0.0 (brew), latest 2.0.0: behind\nupdate with: brew update && brew upgrade rota && rota skills update\n"
			if code != ExitOK || out.String() != want {
				t.Errorf("text update: exit %d, stdout=%q stderr=%s", code, out.String(), errb.String())
			}
		})
	}
}

func TestConfigRoundTrip(t *testing.T) {
	root := trackerProject(t, "{}\n")
	code, env, _ := rotaRun(t, "--json", "-C", root, "config", "set", "round.slots", "5")
	if code != 0 || get(dataOf(env), "changed") != true {
		t.Fatalf("set: %d %v", code, env)
	}
	code, env, _ = rotaRun(t, "--json", "-C", root, "config", "show", "round.slots")
	d := dataOf(env)
	rows, _ := get(d, "entries").([]any)
	// round.slots is a machine key: config set writes it to config.local.json (#1786).
	if code != 0 || len(rows) != 1 || get(rows[0], "source") != "local" {
		t.Errorf("show: %d %v", code, env)
	}
	if code, _, _ = rotaRun(t, "--json", "-C", root, "config", "show", "nope"); code != ExitResolution {
		t.Errorf("unknown key: %d", code)
	}
	if code, _, _ = rotaRun(t, "--json", "-C", root, "config", "show", "a", "b"); code != ExitUsage {
		t.Errorf("two keys: %d", code)
	}
	if code, _, _ = rotaRun(t, "--json", "-C", root, "config", "set", "nope", "1"); code != ExitUsage {
		t.Errorf("set non-schema: %d", code)
	}
	if code, _, _ = rotaRun(t, "--json", "-C", root, "config", "set", "work."); code != ExitUsage {
		t.Errorf("set one arg: %d", code)
	}
	code, env, _ = rotaRun(t, "--json", "-C", root, "config", "check")
	if code != ExitFailed || get(dataOf(env), "status") != "stale" {
		t.Errorf("check: %d %v", code, env)
	}
}

func TestConfigSetListRequiresJSON(t *testing.T) {
	root := trackerProject(t, "{}\n")
	before := readConfig(t, root)
	code, _, stderr := rotaRun(t, "--json", "-C", root, "config", "set", "test.full", "go test ./...")
	if code != ExitUsage || !strings.Contains(stderr, "expected list") || !strings.Contains(stderr, `["go test ./..."]`) {
		t.Fatalf("bare command: exit %d, stderr=%s", code, stderr)
	}
	if got := readConfig(t, root); got != before {
		t.Fatalf("refused set changed config: %s", got)
	}
	code, env, stderr := rotaRun(t, "--json", "-C", root, "config", "set", "test.full", `["go test ./..."]`)
	if code != ExitOK {
		t.Fatalf("JSON list: exit %d, stderr=%s", code, stderr)
	}
	value, _ := get(dataOf(env), "value").([]any)
	if len(value) != 1 || value[0] != "go test ./..." {
		t.Fatalf("saved value=%v, want one command in a list", value)
	}
}

func TestConfigSetLocalListWarnsAboutGlobalMask(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("ROTA_CONFIG_DIR", "")
	t.Setenv("XDG_CONFIG_HOME", "")
	globalPath := filepath.Join(home, ".config", "rota", "config.json")
	global := `{"test":{"fast":["global-check"]}}` + "\n"
	write(t, globalPath, global)
	for _, mode := range []string{"text", "json"} {
		t.Run(mode, func(t *testing.T) {
			root := trackerProject(t, "{}\n")
			localPath := filepath.Join(root, ".rota", "config.local.json")
			args := []string{"config", "set", "--local", "test.fast", `["local-check"]`}
			var code int
			var stderr string
			if mode == "json" {
				var env map[string]any
				code, env, stderr = rotaRun(t, append([]string{"--json", "-C", root}, args...)...)
				warnings, _ := env["warnings"].([]any)
				if len(warnings) != 1 {
					t.Errorf("warnings = %v, want a global masking warning", env["warnings"])
				} else {
					for _, want := range []string{"test.fast", localPath, globalPath, "replaces"} {
						if !strings.Contains(warnings[0].(string), want) {
							t.Errorf("JSON warning missing %q: %v", want, warnings)
						}
					}
				}
			} else {
				code, _, stderr = rotaIn(t, root, args...)
			}
			if code != ExitOK {
				t.Fatalf("local set: exit %d, stderr=%s", code, stderr)
			}
			for _, want := range []string{"warning:", "test.fast", localPath, globalPath, "replaces"} {
				if !strings.Contains(stderr, want) {
					t.Errorf("stderr missing %q: %s", want, stderr)
				}
			}
			body, err := os.ReadFile(localPath)
			if err != nil || !strings.Contains(string(body), `"local-check"`) {
				t.Errorf("local write: body=%s, err=%v", body, err)
			}
			if body, err := os.ReadFile(globalPath); err != nil || string(body) != global {
				t.Errorf("global changed: body=%s, err=%v", body, err)
			}
		})
	}
}

func TestConfigSetListMaskWarningBoundaries(t *testing.T) {
	for _, tc := range []struct {
		name, global, key, value, flag string
		wantWarning                    bool
		wantExit                       int
	}{
		{name: "non-list", global: `{"docs":{"path":"global-docs"}}`, key: "docs.path", value: "local-docs", flag: "--local"},
		{name: "absent-key", global: `{}`, key: "round.roster", value: `["sam"]`, flag: "--local"},
		{name: "empty-list", global: `{"test":{"fast":[]}}`, key: "test.fast", value: `["local-check"]`, flag: "--local"},
		{name: "null", global: `{"test":{"fast":null}}`, key: "test.fast", value: `["local-check"]`, flag: "--local"},
		{name: "missing-file", key: "test.fast", value: `["local-check"]`, flag: "--local"},
		{name: "corrupt-global", global: `{oops`, key: "test.fast", value: `["local-check"]`, flag: "--local"},
		{name: "project-write", global: `{"test":{"fast":["global-check"]}}`, key: "test.fast", value: `["project-check"]`, flag: "--project"},
		{name: "global-write", global: `{"test":{"fast":["global-check"]}}`, key: "test.fast", value: `["new-global-check"]`, flag: "--global"},
		{name: "empty-local-list", global: `{"test":{"fast":["global-check"]}}`, key: "test.fast", value: `[]`, flag: "--local", wantWarning: true},
		{name: "machine-routed", global: `{"round":{"harnesses":["claude"]}}`, key: "round.harnesses", value: `["codex"]`, wantWarning: true},
		{name: "account-list", global: `{"round":{"accounts":[{"kind":"claude","name":"global","dir":"/global"}]}}`, key: "round.accounts", value: `[{"kind":"codex","name":"local","dir":"/local"}]`, flag: "--local"},
		{name: "review-account-list", global: `{"review":{"accounts":[{"kind":"claude","name":"global","dir":"/global"}]}}`, key: "review.accounts", value: `[{"kind":"codex","name":"local","dir":"/local"}]`, flag: "--local"},
		{name: "empty-account-list", global: `{"round":{"accounts":[{"kind":"claude","name":"global","dir":"/global"}]}}`, key: "round.accounts", value: `[]`},
		{name: "invalid-value", global: `{"test":{"fast":["global-check"]}}`, key: "test.fast", value: `42`, flag: "--local", wantExit: ExitUsage},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			t.Setenv("ROTA_CONFIG_DIR", dir)
			if tc.global != "" {
				write(t, filepath.Join(dir, "config.json"), tc.global+"\n")
			}
			root := trackerProject(t, "{}\n")
			args := []string{"--json", "-C", root, "config", "set"}
			if tc.flag != "" {
				args = append(args, tc.flag)
			}
			args = append(args, tc.key, tc.value)
			code, env, stderr := rotaRun(t, args...)
			if code != tc.wantExit {
				t.Fatalf("exit %d, want %d: %s", code, tc.wantExit, stderr)
			}
			warnings, _ := env["warnings"].([]any)
			if got := len(warnings) > 0; got != tc.wantWarning {
				t.Errorf("warnings = %v, want masking warning %v; stderr=%s", warnings, tc.wantWarning, stderr)
			}
			if tc.wantWarning && !strings.Contains(fmt.Sprint(warnings), "replaces the entire list") {
				t.Errorf("missing masking explanation: %v", warnings)
			}
		})
	}
}

func TestConfigSetRejectsMismatchedTypes(t *testing.T) {
	for _, tc := range []struct{ key, raw, expected string }{
		{"test.full", `{}`, "list"},
		{"test.full", `42`, "list"},
		{"test.full", `null`, "list"},
		{"orchestrator.model", `[]`, "string"},
		{"ship.qa", `"yes"`, "bool"},
		{"round.slots", `1.5`, "int"},
		{"round.commands", `[]`, "object"},
	} {
		t.Run(tc.key+"="+tc.raw, func(t *testing.T) {
			root := trackerProject(t, "{}\n")
			code, _, stderr := rotaRun(t, "--json", "-C", root, "config", "set", tc.key, tc.raw)
			if code != ExitUsage || !strings.Contains(stderr, tc.key) || !strings.Contains(stderr, "expected "+tc.expected) {
				t.Fatalf("exit %d, stderr=%s", code, stderr)
			}
			if got := readConfig(t, root); got != "{}\n" {
				t.Fatalf("refused set changed project config: %s", got)
			}
			if _, err := os.Stat(filepath.Join(root, ".rota", "config.local.json")); !os.IsNotExist(err) {
				t.Fatalf("refused set created local config: %v", err)
			}
		})
	}
}

func TestConfigCheckReportsStoredTypeMismatch(t *testing.T) {
	root := trackerProject(t, `{"test":{"full":"go test ./..."}}`+"\n")
	if code, _, stderr := rotaRun(t, "--json", "-C", root, "config", "fill"); code != ExitOK {
		t.Fatalf("fill: exit %d, stderr=%s", code, stderr)
	}
	before := readConfig(t, root)
	code, env, stderr := rotaRun(t, "--json", "-C", root, "config", "check")
	invalid, _ := get(dataOf(env), "invalid").([]any)
	if code != ExitFailed || len(invalid) != 1 || !strings.Contains(stderr, "test.full") || !strings.Contains(stderr, "expected list") {
		t.Fatalf("check: exit %d, data=%v, stderr=%s", code, dataOf(env), stderr)
	}
	if get(dataOf(env), "upToDate") != false {
		t.Errorf("invalid config reported up to date: %v", dataOf(env))
	}
	if got := readConfig(t, root); got != before {
		t.Fatalf("check rewrote existing value: %s", got)
	}
}

func TestConfigNeedsProjectAndRegisteredRepo(t *testing.T) {
	if code, _, _ := rotaRun(t, "--json", "-C", t.TempDir(), "config", "check"); code != ExitResolution {
		t.Errorf("no .rota: %d", code)
	}
	root := trackerProject(t, "{}\n")
	if code, _, _ := rotaRun(t, "--json", "-C", root, "config", "check", "--repo", "web"); code != ExitResolution {
		t.Errorf("--repo outside umbrella: %d", code)
	}
}

func TestConfigSetNotObjectIs5(t *testing.T) {
	root := trackerProject(t, "[1]\n")
	if code, _, stderr := rotaRun(t, "--json", "-C", root, "config", "set", "docs.path", "x"); code != ExitUnavailable || !strings.Contains(stderr, "not a JSON object") {
		t.Errorf("code=%d %s", code, stderr)
	}
}

// A9 G1: fill brings a stale config up to date, then is a no-op.
func TestA9ConfigFill(t *testing.T) {
	root := trackerProject(t, `{"models": {"worker": "haiku"}}`+"\n")
	code, env, _ := rotaRun(t, "--json", "-C", root, "config", "fill")
	d := dataOf(env)
	filled, _ := get(d, "filled").([]any)
	if code != 0 || get(d, "changed") != true || len(filled) == 0 || filled[0] != "learn.promoteThreshold" {
		t.Fatalf("fill: %d %v", code, env)
	}
	if code, _, _ := rotaRun(t, "--json", "-C", root, "config", "check"); code != 0 {
		t.Errorf("check after fill: %d", code)
	}
	code, env, _ = rotaRun(t, "--json", "-C", root, "config", "fill")
	if d := dataOf(env); code != 0 || get(d, "changed") != false || len(get(d, "filled").([]any)) != 0 {
		t.Errorf("second fill: %d %v", code, env)
	}
	if code, _, _ := rotaRun(t, "--json", "-C", root, "config", "fill", "x"); code != ExitUsage {
		t.Errorf("positional: %d", code)
	}
	if code, _, _ := rotaRun(t, "--json", "-C", t.TempDir(), "config", "fill"); code != ExitResolution {
		t.Errorf("no .rota: %d", code)
	}
	bad := trackerProject(t, "{oops\n")
	if code, _, stderr := rotaRun(t, "--json", "-C", bad, "config", "fill"); code != ExitUnavailable || !strings.Contains(stderr, "not a valid JSON object") {
		t.Errorf("corrupt: %d %s", code, stderr)
	}
}

func TestConfigRepoVerbs(t *testing.T) {
	root := trackerProject(t, "")
	os.WriteFile(filepath.Join(root, ".rota", "repos.json"), []byte(`{"repos": [{"name": "web", "path": "web"}]}`), 0o644)
	code, env, _ := rotaRun(t, "--json", "-C", root, "repo", "umbrella")
	if code != 0 || get(dataOf(env), "umbrella") != true {
		t.Errorf("umbrella: %d %v", code, env)
	}
	code, env, _ = rotaRun(t, "--json", "-C", root, "repo", "resolve", "web", "web")
	rows, _ := get(dataOf(env), "repos").([]any)
	if code != 0 || len(rows) != 2 || get(rows[1], "name") != "web" {
		t.Errorf("resolve: %d %v", code, env)
	}
	if code, _, stderr := rotaRun(t, "--json", "-C", root, "repo", "resolve", "web", "x", "y"); code != ExitResolution || !strings.Contains(stderr, "x, y") {
		t.Errorf("resolve unknown: %d %s", code, stderr)
	}
	code, env, _ = rotaRun(t, "--json", "-C", root, "repo", "resolve")
	if code != 0 || len(get(dataOf(env), "repos").([]any)) != 0 {
		t.Errorf("resolve none: %d %v", code, env)
	}
	if code, _, _ = rotaRun(t, "--json", "-C", root, "repo", "resolve", "--repo", "web"); code != ExitUsage {
		t.Errorf("--repo on repo verb: %d", code)
	}
	code, env, _ = rotaRun(t, "--json", "-C", t.TempDir(), "repo", "umbrella")
	if code != ExitFailed || get(dataOf(env), "umbrella") != false {
		t.Errorf("no root umbrella: %d %v", code, env)
	}
}

// Diagnose every stored layer, including values hidden by higher layers.
func TestConfigCheckAutonomyLayers(t *testing.T) {
	for _, layer := range []string{"global", "project", "local"} {
		for _, value := range []string{"bogus", "loop", "off", "roundtrip", "auto"} {
			t.Run(layer+"/"+value, func(t *testing.T) {
				home := t.TempDir()
				t.Setenv("HOME", home)
				t.Setenv("ROTA_CONFIG_DIR", "")
				t.Setenv("XDG_CONFIG_HOME", "")
				root := filledProject(t, `{}`)
				globalPath := filepath.Join(home, ".config", "rota", "config.json")
				if err := os.MkdirAll(filepath.Dir(globalPath), 0o755); err != nil {
					t.Fatal(err)
				}
				paths := map[string]string{"global": globalPath, "project": filepath.Join(root, ".rota", "config.json"), "local": filepath.Join(root, ".rota", "config.local.json")}
				// The local auto masks either lower layer's value.
				if layer != "local" {
					writeLocalConfig(t, root, `{"autonomy":{"level":"auto"}}`)
				}
				if err := os.WriteFile(paths[layer], []byte(`{"autonomy":{"level":"`+value+`"}}`), 0o644); err != nil {
					t.Fatal(err)
				}
				code, env, _ := rotaRun(t, "--json", "-C", root, "config", "check")
				retired, _ := get(dataOf(env), "retired").([]any)
				if value == "off" || value == "roundtrip" || value == "auto" {
					if len(retired) != 0 {
						t.Fatalf("valid level flagged: %v", env)
					}
					return
				}
				wantLayer := map[string]string{"global": "global config", "project": ".rota/config.json", "local": ".rota/config.local.json"}[layer]
				if code != ExitFailed || len(retired) != 1 || !strings.Contains(retired[0].(string), wantLayer+": autonomy.level \""+value+"\"") {
					t.Fatalf("check: exit %d, data=%v; want offending value and layer %s", code, dataOf(env), wantLayer)
				}
				if value == "loop" && !strings.Contains(retired[0].(string), `"loop" was removed`) {
					t.Fatal(retired)
				}
				if code, out, _ := rotaIn(t, root, "config", "check"); code != ExitFailed || !strings.HasPrefix(out, "RETIRED: ") || !strings.Contains(out, wantLayer) {
					t.Fatalf("text: %d %q", code, out)
				}
			})
		}
	}
}

// The layered autonomy check must keep the other retired-policy diagnostics.
func TestConfigCheckKeepsOtherRetiredDiagnostics(t *testing.T) {
	for _, tc := range []struct {
		name, cfg string
		want      []string
	}{
		{"review", `{"ship":{"review":"heavy"}}`, []string{"ship.review"}},
		{"lenses", `{"review":{"lenses":{"style":{"paths":["a"]}}}}`, []string{"review.lenses"}},
		{"change", `{"change":{"smallBelow":-1}}`, []string{"change.smallBelow"}},
		{"account dirs", `{"round":{"accounts":[{"kind":"claude","name":"a","dir":".claude-a"},{"kind":"codex","name":"c","dir":"$HOME/.codex"},{"kind":"opencode","name":"o","dir":"~bob/x"}]}}`, []string{`"a"`, `"c"`, `"o"`}},
		{"valid account dirs", `{"round":{"accounts":[{"kind":"claude","name":"a","dir":"~/.claude-a"},{"kind":"codex","name":"c","dir":"~"},{"kind":"opencode","name":"o","dir":"~/.oc"}]}}`, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := filledProject(t, tc.cfg)
			code, env, _ := rotaRun(t, "--json", "-C", root, "config", "check")
			retired, _ := get(dataOf(env), "retired").([]any)
			if len(tc.want) > 0 && code != ExitFailed {
				t.Fatalf("exit %d, want failed: %v", code, env)
			}
			if len(retired) != len(tc.want) {
				t.Fatalf("retired = %v, want %v", retired, tc.want)
			}
			for i, want := range tc.want {
				if !strings.Contains(retired[i].(string), want) {
					t.Fatalf("retired[%d] = %v, want %q", i, retired[i], want)
				}
				if tc.name == "account dirs" && (!strings.Contains(retired[i].(string), "round.accounts") || !strings.Contains(retired[i].(string), "must be absolute or start with ~")) {
					t.Fatalf("account diagnostic lost the key or rule: %v", retired[i])
				}
			}
		})
	}
}

// config show --json carries each schema key's metadata, additively.
func TestConfigShowJSONMetadata(t *testing.T) {
	root := trackerProject(t, "{}\n")
	code, env, _ := rotaRun(t, "--json", "-C", root, "config", "show", "work.mergeStrategy")
	rows, _ := get(dataOf(env), "entries").([]any)
	if code != 0 || len(rows) != 1 {
		t.Fatalf("show: %d %v", code, env)
	}
	want := map[string]any{"type": "enum", "group": "work", "default": "direct", "value": "direct", "source": "default"}
	for k, v := range want {
		if got := get(rows[0], k); got != v {
			t.Errorf("%s = %v, want %v", k, got, v)
		}
	}
	if d, _ := get(rows[0], "desc").(string); d == "" {
		t.Error("desc is empty")
	}
	if c, _ := get(rows[0], "choices").([]any); len(c) != 2 || c[0] != "direct" || c[1] != "pr" {
		t.Errorf("choices = %v", get(rows[0], "choices"))
	}
	_, env, _ = rotaRun(t, "--json", "-C", root, "config", "show", "round.slots")
	rows, _ = get(dataOf(env), "entries").([]any)
	if has := get(rows[0], "choices"); has != nil {
		t.Errorf("a non-enum key lists choices: %v", rows[0])
	}
}

func TestConfigShowReportsEffectiveTierModels(t *testing.T) {
	root := trackerProject(t, `{"models":{"worker":"opus"},"round":{"profile":"budget","tiers":{"claude":{"heavy":"fable"},"codex":{"light":"c1","standard":"c2","heavy":"c3"}}}}`+"\n")
	code, env, _ := rotaRun(t, "--json", "-C", root, "config", "show")
	if code != 0 {
		t.Fatalf("show: %d %v", code, env)
	}
	got := map[string][2]any{}
	rows, _ := get(dataOf(env), "entries").([]any)
	for _, r := range rows {
		k, _ := get(r, "key").(string)
		if strings.HasPrefix(k, "round.tiers.") {
			got[k] = [2]any{get(r, "effective"), get(r, "effectiveSource")}
		}
	}
	want := map[string][2]any{
		"round.tiers.claude.light":    {"haiku", "profile"},
		"round.tiers.claude.standard": {"haiku", "profile"},
		"round.tiers.claude.heavy":    {"fable", "explicit"},
		"round.tiers.codex.standard":  {"c2", "explicit"},
		"round.tiers.opencode.light":  {"opencode/claude-haiku-5-5", "default"},
		"round.tiers.opencode.heavy":  {"opencode/claude-opus-5-5", "default"},
	}
	for k, w := range want {
		if got[k] != w {
			t.Errorf("%s: got %v, want %v", k, got[k], w)
		}
	}
	if len(got) != 9 {
		t.Errorf("want all nine tier keys, got %d", len(got))
	}
}

// #1511: config set and save-global say when they rewrite an old auto.
func TestConfigSetAndSaveGlobalSayAutoRewrite(t *testing.T) {
	t.Setenv("ROTA_CONFIG_DIR", t.TempDir())
	stale := `{"rota": {"version": "0.20.0"}, "autonomy": {"level": "auto"}}` + "\n"
	root := trackerProject(t, stale)
	code, out := textRun(t, "-C", root, "config", "save-global")
	if code != 0 || !strings.Contains(out, "rewrote: autonomy.level auto -> roundtrip") {
		t.Errorf("save-global: %d %q", code, out)
	}
	root = trackerProject(t, stale)
	code, out = textRun(t, "-C", root, "config", "set", "autonomy.level", "off")
	if code != 0 || !strings.Contains(out, "rewrote: autonomy.level auto -> roundtrip in config.json") {
		t.Errorf("set: %d %q", code, out)
	}
}

// #1552: the autonomy migration runs as one lifecycle that locks every layer
// before it rewrites any, so a set whose lock fails (config.json.lock is a
// directory) fails before config.local.json is rewritten and warns no rewrite
// line: nothing changed, so nothing is reported. The report on a failure after
// a rewrite is covered by TestAutonomySetErrorKeepsMigration (#1524).
func TestConfigSetLockFailureRewritesNothing(t *testing.T) {
	t.Setenv("ROTA_CONFIG_DIR", t.TempDir())
	root := trackerProject(t, `{"rota": {"version": "0.20.0"}}`+"\n")
	rota := filepath.Join(root, ".rota")
	local := `{"autonomy": {"level": "auto"}}` + "\n"
	write(t, filepath.Join(rota, "config.local.json"), local)
	if err := os.Mkdir(filepath.Join(rota, "config.json.lock"), 0o755); err != nil {
		t.Fatal(err)
	}
	code, out, errOut := rotaIn(t, root, "config", "set", "autonomy.level", "off")
	if code == 0 {
		t.Fatalf("set succeeded, want a failure: %q", out)
	}
	if got, _ := os.ReadFile(filepath.Join(rota, "config.local.json")); string(got) != local {
		t.Errorf("config.local.json rewritten despite the failed lock: %s", got)
	}
	if strings.Contains(errOut, "rewrote:") {
		t.Errorf("a failed set reported a rewrite that never happened: %q", errOut)
	}
}

// textRun runs rota without --json and returns the exit code and stdout.
func textRun(t *testing.T, args ...string) (int, string) {
	t.Helper()
	wd, _ := os.Getwd()
	defer os.Chdir(wd)
	var out, errb bytes.Buffer
	code := mainWith(testDeps(), args, strings.NewReader(""), &out, &errb)
	return code, out.String()
}

// #1786: config show prints each key's scope beside its source, in text and
// as scope in --json, for the project and the global config alike.
func TestConfigShowScope(t *testing.T) {
	t.Setenv("ROTA_CONFIG_DIR", t.TempDir())
	root := trackerProject(t, "{}\n")
	code, out := textRun(t, "-C", root, "config", "show", "round.accounts")
	if code != 0 || !strings.Contains(out, "(source: default, scope: machine)") {
		t.Errorf("text: %d %q", code, out)
	}
	for key, want := range map[string]string{"round.accounts": "machine", "work.isolation": "taste", "issues.source": "project"} {
		code, env, _ := rotaRun(t, "--json", "-C", root, "config", "show", key)
		rows, _ := get(dataOf(env), "entries").([]any)
		if code != 0 || len(rows) != 1 || get(rows[0], "scope") != want {
			t.Errorf("%s: %d %v, want scope %s", key, code, env, want)
		}
	}
	code, env, _ := rotaRun(t, "--json", "config", "show", "--global", "round.slots")
	rows, _ := get(dataOf(env), "entries").([]any)
	if code != 0 || len(rows) != 1 || get(rows[0], "scope") != "machine" {
		t.Errorf("--global: %d %v", code, env)
	}
}

// A config.local.json that is not an object is the user's file: exit 5 naming
// it, without the "bug in rota" hint the unclassified default adds.
func TestConfigSetLocalNotObjectIs5(t *testing.T) {
	root := trackerProject(t, "{}\n")
	write(t, filepath.Join(root, ".rota", "config.local.json"), "[1]\n")
	code, _, stderr := rotaRun(t, "--json", "-C", root, "config", "set", "--local", "docs.path", "x")
	if code != ExitUnavailable || !strings.Contains(stderr, "config.local.json is not a JSON object") {
		t.Fatalf("code=%d %s", code, stderr)
	}
	if strings.Contains(stderr, "bug in rota") {
		t.Errorf("a corrupt local config is not a rota bug: %s", stderr)
	}
}

// A global config that is not an object is the user's file too: exit 5 naming it.
func TestConfigSetGlobalNotObjectIs5(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("ROTA_CONFIG_DIR", dir)
	write(t, filepath.Join(dir, "config.json"), "[1]\n")
	root := trackerProject(t, "{}\n")
	code, _, stderr := rotaRun(t, "--json", "-C", root, "config", "set", "--global", "round.slots", "2")
	if code != ExitUnavailable || !strings.Contains(stderr, "global config is not a JSON object") || !strings.Contains(stderr, filepath.Join(dir, "config.json")) {
		t.Fatalf("code=%d %s", code, stderr)
	}
	if strings.Contains(stderr, "bug in rota") {
		t.Errorf("a corrupt global config is not a rota bug: %s", stderr)
	}
}

// #2924 AC-1: a project or local config that does not parse, or is not an
// object, exits 5 naming the file from the verbs that read or write it, and a
// writer leaves the file as it found it.
func TestConfigUnreadableLayerIs5(t *testing.T) {
	for _, layer := range []string{"config.json", "config.local.json"} {
		for _, body := range []string{"{oops", "[]"} {
			for _, args := range [][]string{
				{"config", "set", "docs.path", "x"},
				{"config", "set", "--local", "docs.path", "x"},
				{"config", "show"},
				{"config", "show", "docs.path"},
				{"config", "show", "--local"},
				{"config", "check"},
			} {
				t.Run(layer+" "+body+" "+strings.Join(args, " "), func(t *testing.T) {
					t.Setenv("ROTA_CONFIG_DIR", t.TempDir())
					root := trackerProject(t, "{}\n")
					path := filepath.Join(root, ".rota", layer)
					write(t, path, body)
					code, _, stderr := rotaRun(t, append([]string{"--json", "-C", root}, args...)...)
					// set/show --local never read the project file.
					// config check reports a bad project file as its corrupt verdict (exit 1).
					if layer == "config.json" && (slices.Contains(args, "--local") || args[1] == "check") {
						return
					}
					if code != ExitUnavailable || !strings.Contains(stderr, layer) || strings.Contains(stderr, "bug in rota") {
						t.Fatalf("code=%d, want 5 naming %s: %s", code, layer, stderr)
					}
					if got, _ := os.ReadFile(path); string(got) != body {
						t.Errorf("file was rewritten: %q", got)
					}
				})
			}
		}
	}
}

// Unbounded integer setters share the config.MaxInt ceiling and error wording.
func TestConfigSetNonNegativeReadSiteInts(t *testing.T) {
	for _, key := range []string{
		"test.audit.maxFullGateSeconds", "test.audit.prsBetweenAudits", "change.smallBelow",
		"knowledge.externalTTL", "knowledge.externalMaxBullets", "knowledge.externalMaxBytes", "knowledge.externalMaxTopics",
	} {
		t.Run(key, func(t *testing.T) {
			root := trackerProject(t, "{}\n")
			code, _, stderr := rotaRun(t, "--json", "-C", root, "config", "set", "--", key, "-1")
			if code != ExitUsage || !strings.Contains(stderr, key) || !strings.Contains(stderr, "an integer of 0 or more") {
				t.Errorf("negative value: exit %d, want usage error naming %s: %s", code, key, stderr)
			}
			for _, raw := range []string{"0", "1073741824"} {
				code, _, stderr := rotaRun(t, "--json", "-C", root, "config", "set", key, raw)
				if code != ExitOK {
					t.Errorf("%s=%s: exit %d, want success: %s", key, raw, code, stderr)
				}
			}
			for _, raw := range []string{"1073741825", "2000000000"} {
				code, _, stderr := rotaRun(t, "--json", "-C", root, "config", "set", key, raw)
				if code != ExitUsage || !strings.Contains(stderr, key) || !strings.Contains(stderr, "an integer of 0 or more") {
					t.Errorf("%s=%s: exit %d, want usage error with common ceiling wording: %s", key, raw, code, stderr)
				}
			}
		})
	}
}
