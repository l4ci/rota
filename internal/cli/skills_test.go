package cli

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/l4ci/rota/internal/gittest"
	"github.com/l4ci/rota/internal/skills"
	"github.com/l4ci/rota/internal/update"
)

// skillsRun runs rota in dir with HOME pointed at home and CLAUDE_CONFIG_DIR unset.
func skillsRun(t *testing.T, home, dir string, args ...string) (int, map[string]any, string) {
	t.Helper()
	return skillsRunCfg(t, home, "", dir, args...)
}

// skillsRunCfg also sets CLAUDE_CONFIG_DIR to cfg ("" leaves it unset).
func skillsRunCfg(t *testing.T, home, cfg, dir string, args ...string) (int, map[string]any, string) {
	t.Helper()
	return skillsRunDeps(t, testDeps(), home, cfg, dir, args...)
}

// skillsRunDeps is skillsRunCfg with the given deps.
func skillsRunDeps(t *testing.T, d *Deps, home, cfg, dir string, args ...string) (int, map[string]any, string) {
	t.Helper()
	t.Setenv("HOME", home)
	t.Setenv("CLAUDE_CONFIG_DIR", cfg)
	old, _ := os.Getwd()
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}
	defer os.Chdir(old)
	code, out, errOut := runMainWith(d, append(args, "--json")...)
	var env map[string]any
	if strings.TrimSpace(out) != "" {
		if err := json.Unmarshal([]byte(out), &env); err != nil {
			t.Fatalf("%v: %q", err, out)
		}
	}
	return code, env, errOut
}

func skData(env map[string]any) map[string]any {
	d, _ := env["data"].(map[string]any)
	return d
}

func TestSkillsInstallStatusUpdateUninstall(t *testing.T) {
	home, work := t.TempDir(), t.TempDir()
	code, env, errOut := skillsRun(t, home, work, "skills", "install")
	if code != 0 {
		t.Fatalf("install %d %s", code, errOut)
	}
	d := skData(env)
	roots := d["roots"].([]any)
	if len(roots) != 2 || d["changed"] != true {
		t.Fatalf("%v", d)
	}
	r0 := roots[0].(map[string]any)
	if r0["agent"] != "claude" || r0["scope"] != "user" || r0["root"] != filepath.Join(home, ".claude", "skills") {
		t.Errorf("%v", r0)
	}
	if _, err := os.Stat(filepath.Join(home, ".agents", "skills", "rota-pause", "SKILL.md")); err != nil {
		t.Error(err)
	}

	_, env, _ = skillsRun(t, home, work, "skills", "status")
	st := skData(env)
	for _, r := range st["roots"].([]any) {
		m := r.(map[string]any)
		if m["scope"] == "user" && (m["installed"] != true || m["current"] != true) {
			t.Errorf("status %v", m)
		}
	}

	// Idempotent: nothing changed.
	_, env, _ = skillsRun(t, home, work, "skills", "install")
	if skData(env)["changed"] != false {
		t.Error("second install changed")
	}

	// An edit survives update (exit 4) and --overwrite replaces it.
	edited := filepath.Join(home, ".claude", "skills", "rota-pause", "SKILL.md")
	os.WriteFile(edited, []byte("mine\n"), 0o644)
	code, env, _ = skillsRun(t, home, work, "skills", "update")
	if code != ExitRefused || skData(env)["blockedBy"] != "edited" {
		t.Fatalf("update %d %v", code, env)
	}
	if kept := skData(env)["kept"].([]any); len(kept) != 1 || kept[0] != edited {
		t.Errorf("kept %v", kept)
	}
	if b, _ := os.ReadFile(edited); string(b) != "mine\n" {
		t.Error("edit lost")
	}
	if code, _, _ = skillsRun(t, home, work, "skills", "update", "--overwrite"); code != 0 {
		t.Errorf("overwrite %d", code)
	}
	if b, _ := os.ReadFile(edited); string(b) == "mine\n" {
		t.Error("--overwrite kept the edit")
	}

	code, env, _ = skillsRun(t, home, work, "skills", "uninstall")
	if code != 0 || skData(env)["changed"] != true {
		t.Fatalf("uninstall %d %v", code, env)
	}
	if _, err := os.Stat(filepath.Join(home, ".claude", "skills", "rota-pause")); err == nil {
		t.Error("skill left behind")
	}
	// Nothing installed any more: update fails with the install hint.
	code, env, errOut = skillsRun(t, home, work, "skills", "update")
	if code != ExitFailed || !strings.Contains(errOut, "rota skills install") {
		t.Errorf("update with nothing: %d %s", code, errOut)
	}
	if rs := skData(env)["roots"].([]any); len(rs) != 0 {
		t.Errorf("%v", rs)
	}
}

func TestSkillsAgentFlagAndUsage(t *testing.T) {
	home, work := t.TempDir(), t.TempDir()
	_, env, _ := skillsRun(t, home, work, "skills", "install", "--agent", "codex")
	if rs := skData(env)["roots"].([]any); len(rs) != 1 || rs[0].(map[string]any)["agent"] != "codex" {
		t.Errorf("%v", rs)
	}
	if _, err := os.Stat(filepath.Join(home, ".claude")); err == nil {
		t.Error("claude root created")
	}
	for _, args := range [][]string{
		{"skills", "install", "--agent", "gemini"},
		{"skills", "install", "--scope", "everywhere"},
		{"skills", "install", "extra"},
		{"skills", "status", "--overwrite"},
	} {
		if code, _, _ := skillsRun(t, home, work, args...); code != ExitUsage {
			t.Errorf("%v: exit %d", args, code)
		}
	}
}

func TestSkillsProjectScope(t *testing.T) {
	home, plain := t.TempDir(), t.TempDir()
	if code, _, _ := skillsRun(t, home, plain, "skills", "install", "--scope", "project"); code != ExitResolution {
		t.Errorf("outside git: %d", code)
	}
	repo := t.TempDir()
	gittest.Init(t, repo, "main")
	sub := filepath.Join(repo, "a", "b")
	os.MkdirAll(sub, 0o755)
	code, env, errOut := skillsRun(t, home, sub, "skills", "install", "--scope", "project", "--agent", "claude")
	if code != 0 {
		t.Fatalf("%d %s", code, errOut)
	}
	root := skData(env)["roots"].([]any)[0].(map[string]any)["root"].(string)
	if real, _ := filepath.EvalSymlinks(repo); root != filepath.Join(real, ".claude", "skills") && root != filepath.Join(repo, ".claude", "skills") {
		t.Errorf("root %s", root)
	}
	if _, err := os.Stat(filepath.Join(repo, ".claude", "skills", ".rota-manifest.json")); err != nil {
		t.Error(err)
	}
	if _, err := os.Stat(filepath.Join(home, ".claude")); err == nil {
		t.Error("project install touched the user root")
	}
	// Status with no scope sees the project root as installed.
	_, env, _ = skillsRun(t, home, sub, "skills", "status")
	found := false
	for _, r := range skData(env)["roots"].([]any) {
		m := r.(map[string]any)
		if m["scope"] == "project" && m["agent"] == "claude" && m["installed"] == true {
			found = true
		}
	}
	if !found {
		t.Errorf("%v", env)
	}
}

// CLAUDE_CONFIG_DIR moves the user Claude root; the Codex root stays under
// HOME.
func TestSkillsClaudeConfigDir(t *testing.T) {
	home, cfg, work := t.TempDir(), t.TempDir(), t.TempDir()
	code, _, errOut := skillsRunCfg(t, home, cfg, work, "skills", "install")
	if code != 0 {
		t.Fatalf("%d %s", code, errOut)
	}
	if _, err := os.Stat(filepath.Join(cfg, "skills", "rota-pause", "SKILL.md")); err != nil {
		t.Error(err)
	}
	if _, err := os.Stat(filepath.Join(home, ".agents", "skills", "rota-pause", "SKILL.md")); err != nil {
		t.Error(err)
	}
	if _, err := os.Stat(filepath.Join(home, ".claude")); err == nil {
		t.Error("the default Claude dir was used")
	}
}

// With no way to find the user roots the verb exits 3 instead of dropping them.
func TestSkillsNoHome(t *testing.T) {
	work := t.TempDir()
	t.Setenv("HOME", "")
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	old, _ := os.Getwd()
	os.Chdir(work)
	defer os.Chdir(old)
	for _, args := range [][]string{{"skills", "install"}, {"skills", "status"}, {"skills", "install", "--agent", "codex"}} {
		if code, _, errOut := runMain(args...); code != ExitResolution || !strings.Contains(errOut, "HOME") {
			t.Errorf("%v: %d %s", args, code, errOut)
		}
	}
	// A config dir alone is enough for the Claude root.
	cfg := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", cfg)
	if code, _, errOut := runMain("skills", "install", "--agent", "claude"); code != 0 {
		t.Errorf("claude with CLAUDE_CONFIG_DIR only: %d %s", code, errOut)
	}
}

// With HOME unset and only CLAUDE_CONFIG_DIR known, every verb reports
// Codex unavailable while still operating on the Claude root.
func TestSkillsCodexUnavailable(t *testing.T) {
	work, cfg := t.TempDir(), t.TempDir()
	t.Setenv("HOME", "")
	t.Setenv("CLAUDE_CONFIG_DIR", cfg)
	old, _ := os.Getwd()
	if err := os.Chdir(work); err != nil {
		t.Fatal(err)
	}
	defer os.Chdir(old)
	for _, jsonMode := range []bool{false, true} {
		for _, step := range []struct {
			verb string
			exit int
		}{
			{"install", 0}, {"status", 0}, {"update", 0}, {"uninstall", 0}, {"update", ExitFailed},
		} {
			args := []string{"skills", step.verb}
			if jsonMode {
				args = append(args, "--json")
			}
			code, out, errOut := runMain(args...)
			// The update after uninstall reports unavailable agents on exit 1 too.
			if code != step.exit {
				t.Fatalf("%v: %d %s", args, code, errOut)
			}
			if jsonMode {
				var env map[string]any
				if err := json.Unmarshal([]byte(out), &env); err != nil {
					t.Fatal(err)
				}
				got, _ := skData(env)["unavailable"].([]any)
				if len(got) != 1 || got[0] != skills.Codex {
					t.Errorf("%v: unavailable = %v", args, got)
				}
			} else if !strings.Contains(out, "codex: unavailable (HOME unset, so no Codex user root)") {
				t.Errorf("%v: missing unavailable report: %s", args, out)
			}
		}
	}
	code, env, errOut := skillsRunCfg(t, "", cfg, work, "skills", "install", "--agent", "claude")
	if code != 0 {
		t.Fatalf("claude: %d %s", code, errOut)
	}
	if _, ok := skData(env)["unavailable"]; ok {
		t.Error("Claude-only install reports an unavailable agent")
	}
}

// A refused manifest must not prevent the other agent's root from updating.
func TestSkillsUpdateContinuesPastCorruptRoot(t *testing.T) {
	for _, badAgent := range []string{"claude", "codex"} {
		t.Run(badAgent, func(t *testing.T) {
			home, work := t.TempDir(), t.TempDir()
			if code, _, errOut := skillsRun(t, home, work, "skills", "install"); code != 0 {
				t.Fatalf("install: %d %s", code, errOut)
			}
			dirs := map[string]string{"claude": ".claude", "codex": ".agents"}
			bad := filepath.Join(home, dirs[badAgent], "skills")
			manifest := filepath.Join(bad, skills.ManifestName)
			if err := os.WriteFile(manifest, []byte("{"), 0o644); err != nil {
				t.Fatal(err)
			}
			code, env, errOut := skillsRun(t, home, work, "skills", "update", "--full")
			if code != ExitUnavailable {
				t.Errorf("update: %d %v %s", code, env, errOut)
			}
			if !strings.Contains(errOut, bad) || !strings.Contains(errOut, "rota skills install") {
				t.Errorf("missing refused root or repair hint: %s", errOut)
			}
			data := skData(env)
			roots, _ := data["roots"].([]any)
			if data["changed"] != true || len(roots) != 1 {
				t.Fatalf("missing successful update: %v", env)
			}
			good := roots[0].(map[string]any)
			if good["agent"] == badAgent || good["mode"] != "full" {
				t.Errorf("updated root: %v", good)
			}
			m, found, err := skills.ReadManifest(good["root"].(string))
			if err != nil || !found || m.Mode != skills.ModeFull {
				t.Errorf("healthy root not updated: %+v %v %v", m, found, err)
			}
			if b, err := os.ReadFile(manifest); err != nil || string(b) != "{" {
				t.Errorf("corrupt manifest changed: %q %v", b, err)
			}
		})
	}
}

// accountProject is a rota project whose round.accounts name two existing
// config dirs and one that does not exist.
func accountProject(t *testing.T, home string) (proj, a, b, gone string) {
	t.Helper()
	proj = t.TempDir()
	a, b, gone = filepath.Join(home, ".claude-a"), filepath.Join(home, ".claude-b"), filepath.Join(home, ".claude-gone")
	for _, d := range []string{a, b, filepath.Join(proj, ".rota")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	cfg := `{"round":{"accounts":[{"name":"a","configDir":"` + a + `"},{"name":"b","configDir":"` + b + `"},{"name":"gone","configDir":"` + gone + `"},{"name":"dup","configDir":"` + filepath.Join(home, ".claude") + `/"}]}}`
	if err := os.WriteFile(filepath.Join(proj, ".rota", "config.json"), []byte(cfg), 0o644); err != nil {
		t.Fatal(err)
	}
	return proj, a, b, gone
}

func TestSkillsCoverWorkAccounts(t *testing.T) {
	home := t.TempDir()
	proj, a, b, gone := accountProject(t, home)
	code, env, errOut := skillsRun(t, home, proj, "skills", "install", "--agent", "claude")
	if code != 0 {
		t.Fatalf("install %d %s", code, errOut)
	}
	d := skData(env)
	var got []string
	for _, r := range d["roots"].([]any) {
		got = append(got, r.(map[string]any)["root"].(string))
	}
	want := []string{filepath.Join(home, ".claude", "skills"), filepath.Join(a, "skills"), filepath.Join(b, "skills")}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Errorf("roots %v, want %v", got, want)
	}
	if sk, _ := d["skipped"].([]any); len(sk) != 1 || sk[0] != gone {
		t.Errorf("skipped %v", d["skipped"])
	}
	if _, err := os.Stat(gone); err == nil {
		t.Error("missing config dir was created")
	}

	// One account goes stale: status flags it, update refreshes it.
	mp := filepath.Join(b, "skills", ".rota-manifest.json")
	raw, err := os.ReadFile(mp)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	m["digest"], m["version"] = "stale", "0.0.1"
	raw, _ = json.Marshal(m)
	if err := os.WriteFile(mp, raw, 0o644); err != nil {
		t.Fatal(err)
	}
	_, env, _ = skillsRun(t, home, proj, "skills", "status", "--agent", "claude", "--scope", "user")
	current := map[string]any{}
	for _, r := range skData(env)["roots"].([]any) {
		rm := r.(map[string]any)
		current[rm["root"].(string)] = rm["current"]
	}
	if current[filepath.Join(a, "skills")] != true || current[filepath.Join(b, "skills")] != false {
		t.Errorf("status %v", current)
	}
	if code, _, errOut = skillsRun(t, home, proj, "skills", "update", "--agent", "claude"); code != 0 {
		t.Fatalf("update %d %s", code, errOut)
	}
	_, env, _ = skillsRun(t, home, proj, "skills", "status", "--agent", "claude", "--scope", "user")
	for _, r := range skData(env)["roots"].([]any) {
		if r.(map[string]any)["current"] != true {
			t.Errorf("still stale: %v", r)
		}
	}

	// Exercise doctor's CLI seam, including each configured account root.
	deps := doctorDeps(t, map[string]string{"git": `case "$1" in remote) exit 2;; esac; exit 0`})
	t.Setenv("HOME", home)
	_, out, _ := rotaInWith(t, deps, proj, "doctor", "--json")
	_, checks := doctorData(t, out)
	if c := checks["skills"]; c["status"] != "pass" || !strings.Contains(c["detail"].(string), "3 roots match") {
		t.Errorf("doctor account roots: %v", c)
	}

	code, env, _ = skillsRun(t, home, proj, "skills", "uninstall", "--agent", "claude")
	if code != 0 || len(skData(env)["roots"].([]any)) != 3 {
		t.Errorf("uninstall %d %v", code, env)
	}
	if _, err := os.Stat(filepath.Join(b, "skills", "rota-pause")); err == nil {
		t.Error("account b skill left behind")
	}
}

func TestSkillsCurrentAccountFlag(t *testing.T) {
	home := t.TempDir()
	proj, a, _, _ := accountProject(t, home)
	_, env, _ := skillsRun(t, home, proj, "skills", "install", "--agent", "claude", "--current-account")
	d := skData(env)
	if rs := d["roots"].([]any); len(rs) != 1 || rs[0].(map[string]any)["root"] != filepath.Join(home, ".claude", "skills") {
		t.Errorf("%v", rs)
	}
	if _, ok := d["skipped"]; ok {
		t.Errorf("skipped reported: %v", d["skipped"])
	}
	if _, err := os.Stat(filepath.Join(a, "skills")); err == nil {
		t.Error("account dir written despite --current-account")
	}
}

func TestSkillsProjectScopeIgnoresAccounts(t *testing.T) {
	home := t.TempDir()
	proj, a, _, _ := accountProject(t, home)
	gittest.Init(t, proj, "main")
	_, env, _ := skillsRun(t, home, proj, "skills", "install", "--agent", "claude", "--scope", "project")
	if rs := skData(env)["roots"].([]any); len(rs) != 1 {
		t.Errorf("%v", rs)
	}
	if _, err := os.Stat(filepath.Join(a, "skills")); err == nil {
		t.Error("project scope touched an account dir")
	}
}

func TestSkillsListAndGet(t *testing.T) {
	home, work := t.TempDir(), t.TempDir()
	t.Setenv("ROTA_CACHE_DIR", t.TempDir())
	code, env, errOut := skillsRun(t, home, work, "skills", "list")
	if code != 0 {
		t.Fatalf("list %d %s", code, errOut)
	}
	names, _ := skData(env)["skills"].([]any)
	found := false
	for _, n := range names {
		found = found || n == "rota-pause"
	}
	if v, _ := skData(env)["version"].(string); !found || v == "" {
		t.Fatalf("%v", skData(env))
	}
	if d, _ := skData(env)["digest"].(string); d == "" {
		t.Fatalf("no digest: %v", skData(env))
	}
	code, env, _ = skillsRun(t, home, work, "skills", "get", "rota-pause")
	text, _ := skData(env)["text"].(string)
	_, body, _ := strings.Cut(text, "\n\n")
	if code != 0 || !strings.HasPrefix(text, "Base directory for this skill: ") || !strings.HasPrefix(body, "---\nname: rota-pause\n") {
		t.Fatalf("get %d %q", code, text[:min(len(text), 200)])
	}
	code, env, _ = skillsRun(t, home, work, "skills", "get", "rota-pause", "--references")
	refs, _ := skData(env)["references"].([]any)
	if code != 0 || len(refs) == 0 {
		t.Fatalf("references %d %v", code, env)
	}
	code, env, _ = skillsRun(t, home, work, "skills", "get", "rota-pause", "--reference", refs[0].(string))
	if rt, _ := skData(env)["text"].(string); code != 0 || rt == "" {
		t.Fatalf("reference %d %v", code, env)
	}
	for _, args := range [][]string{
		{"skills", "get", "nope"},
		{"skills", "get", "rota-pause", "--reference", "nope.md"},
		{"skills", "get", "rota-pause", "--reference", "../rota-work/SKILL.md"},
	} {
		if code, _, _ = skillsRun(t, home, work, args...); code != 2 {
			t.Errorf("%v exit %d, want 2", args, code)
		}
	}
}

func TestSkillsGetLocalReference(t *testing.T) {
	home, work := t.TempDir(), t.TempDir()
	t.Setenv("ROTA_CACHE_DIR", t.TempDir())
	code, env, errOut := skillsRun(t, home, work, "skills", "get", "rota-review", "--reference", "reviewer-briefs.md")
	if text, _ := skData(env)["text"].(string); code != 0 || !strings.HasPrefix(text, "# Reviewer briefs (Step 7)\n") {
		t.Fatalf("local reference: exit %d, text %q, stderr %s", code, text, errOut)
	}
	code, env, errOut = skillsRun(t, home, work, "skills", "get", "rota-review", "--references")
	found := false
	for _, ref := range skData(env)["references"].([]any) {
		found = found || ref == "reviewer-briefs.md"
	}
	if code != 0 || !found {
		t.Fatalf("local reference missing from listing: exit %d, %v, stderr %s", code, skData(env), errOut)
	}
	refs := skData(env)["references"].([]any)
	code, _, errOut = skillsRun(t, home, work, "skills", "get", "rota-review", "--reference", "missing-reference.md")
	if code != 2 {
		t.Fatalf("unknown reference: exit %d, want 2", code)
	}
	for _, ref := range refs {
		if !strings.Contains(errOut, ref.(string)) {
			t.Errorf("unknown reference hint omits %q: %s", ref, errOut)
		}
	}
}

func TestSkillsInstallStub(t *testing.T) {
	home, work := t.TempDir(), t.TempDir()
	if code, _, errOut := skillsRun(t, home, work, "skills", "install", "--agent", "codex"); code != 0 {
		t.Fatalf("stub install %d %s", code, errOut)
	}
	root := filepath.Join(home, ".agents", "skills", "rota-pause")
	b, err := os.ReadFile(filepath.Join(root, "SKILL.md"))
	if err != nil || !strings.Contains(string(b), "rota skills get rota-pause") || !strings.HasPrefix(string(b), "---\nname: rota-pause\n") {
		t.Fatalf("%v %q", err, b)
	}
	if _, err := os.Stat(filepath.Join(root, "references")); err == nil {
		t.Error("stub install kept references")
	}
	code, env, _ := skillsRun(t, home, work, "skills", "status", "--scope", "user", "--agent", "codex")
	r := skData(env)["roots"].([]any)[0].(map[string]any)
	if code != 0 || r["current"] != true {
		t.Fatalf("status %d %v", code, r)
	}
	// --full afterwards writes the full text.
	if code, _, _ := skillsRun(t, home, work, "skills", "install", "--agent", "codex", "--full"); code != 0 {
		t.Fatalf("full install %d", code)
	}
	b, _ = os.ReadFile(filepath.Join(root, "SKILL.md"))
	if strings.Contains(string(b), "rota skills get") {
		t.Error("full install left the stub")
	}
	if _, err := os.Stat(filepath.Join(root, "references")); err != nil {
		t.Error(err)
	}
}

func TestSkillsGetTextMode(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("ROTA_CACHE_DIR", t.TempDir())
	code, out, errOut := runMain("skills", "get", "rota-pause")
	if code != 0 || !strings.HasPrefix(out, "Base directory for this skill: ") || !strings.Contains(out, "\n\n---\nname: rota-pause\n") || !strings.HasSuffix(out, "\n") || strings.HasSuffix(out, "\n\n") {
		t.Fatalf("%d %q %s", code, out[:min(len(out), 80)], errOut)
	}
}

func TestSkillsModeFlags(t *testing.T) {
	home, work := t.TempDir(), t.TempDir()
	root := filepath.Join(home, ".agents", "skills")
	mode := func() string {
		b, _ := os.ReadFile(filepath.Join(root, skills.ManifestName))
		var m skills.Manifest
		json.Unmarshal(b, &m)
		return m.Mode
	}
	run := func(want int, args ...string) {
		t.Helper()
		if code, _, errOut := skillsRun(t, home, work, append([]string{"skills"}, args...)...); code != want {
			t.Fatalf("%v: exit %d, want %d: %s", args, code, want, errOut)
		}
	}
	run(0, "install", "--agent", "codex")
	if m := mode(); m != "stub" {
		t.Fatalf("default install recorded %q", m)
	}
	run(0, "update", "--agent", "codex")
	if m := mode(); m != "stub" {
		t.Fatalf("update changed stub to %q", m)
	}
	run(0, "update", "--agent", "codex", "--full")
	if m := mode(); m != "full" {
		t.Fatalf("update --full recorded %q", m)
	}
	run(0, "update", "--agent", "codex")
	if m := mode(); m != "full" {
		t.Fatalf("update changed full to %q", m)
	}
	run(0, "update", "--agent", "codex", "--stub")
	if m := mode(); m != "stub" {
		t.Fatalf("update --stub recorded %q", m)
	}
	run(2, "update", "--agent", "codex", "--stub", "--full")
	run(2, "install", "--agent", "codex", "--stub", "--full")
}

func TestUpdateCommandSkipsSkillsUpdateForCurrentStubs(t *testing.T) {
	home, work := t.TempDir(), t.TempDir()
	d := testDeps()
	updateEnv := d.UpdateEnv
	d.UpdateEnv = func() update.Env {
		e := updateEnv()
		e.Current = "99.0.0"
		e.Latest = func() string { return "99.0.0" }
		return e
	}
	cmd := func() string {
		t.Helper()
		code, env, errOut := skillsRunDeps(t, d, home, "", work, "update")
		if code != 0 {
			t.Fatalf("update %d %s", code, errOut)
		}
		c, _ := skData(env)["updateCommand"].(string)
		return c
	}
	if c := cmd(); !strings.Contains(c, "rota skills update") {
		t.Errorf("no roots installed: %q", c)
	}
	skillsRunDeps(t, d, home, "", work, "skills", "install", "--agent", "codex")
	if c := cmd(); c == "" || strings.Contains(c, "rota skills update") {
		t.Errorf("current stub root: %q", c)
	}
	skillsRunDeps(t, d, home, "", work, "skills", "install", "--agent", "codex", "--full")
	if c := cmd(); !strings.Contains(c, "rota skills update") {
		t.Errorf("full root: %q", c)
	}
}

// A link inside a fence or code span is not a link: `skills links` is the one
// definition the footer and test/validate-skills.py share.
func TestSkillsLinks(t *testing.T) {
	home, work := t.TempDir(), t.TempDir()
	body := "See [a](a.md), [r](references/r.md#sec) and [up](../rota-b/SKILL.md \"title\").\n" +
		"Not links: `[x](code.md)` inline, [web](https://example.com/x.md), [m](mailto:a@b.c), [h](#here), [abs](/etc/x.md), [e]().\n" +
		"```\n[f](fenced.md)\n```\n" +
		"~~~\n[t](tilde.md)\n~~~\n" +
		"Again [a](a.md) and [both `code` text](b.md).\n"
	if err := os.WriteFile(filepath.Join(work, "SKILL.md"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(work, "empty.md"), []byte("none\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	code, env, errOut := skillsRun(t, home, work, "skills", "links", "SKILL.md", "empty.md")
	if code != 0 {
		t.Fatalf("links %d %s", code, errOut)
	}
	files, _ := skData(env)["files"].([]any)
	if len(files) != 2 {
		t.Fatalf("%v", skData(env))
	}
	first := files[0].(map[string]any)
	if first["file"] != "SKILL.md" || fmt.Sprint(first["links"]) != "[a.md references/r.md ../rota-b/SKILL.md b.md]" {
		t.Errorf("SKILL.md links = %v", first)
	}
	if l, _ := files[1].(map[string]any)["links"].([]any); len(l) != 0 {
		t.Errorf("empty.md links = %v", l)
	}
	// siblings: the flat-sibling subset, decided by the binary (skills.FlatSibling).
	if fmt.Sprint(first["siblings"]) != "[a.md b.md]" {
		t.Errorf("SKILL.md siblings = %v", first["siblings"])
	}
	for _, args := range [][]string{{"skills", "links"}, {"skills", "links", "missing.md"}} {
		if code, _, _ = skillsRun(t, home, work, args...); code == 0 {
			t.Errorf("%v exited 0", args)
		}
	}
}

func TestSkillsLinksNestedFences(t *testing.T) {
	for _, char := range []string{"`", "~"} {
		for _, closeLen := range []int{4, 5} {
			t.Run(fmt.Sprintf("%s/close%d", char, closeLen), func(t *testing.T) {
				home, work := t.TempDir(), t.TempDir()
				other := "~"
				if char == "~" {
					other = "`"
				}
				body := "[before](before.md)\n" + strings.Repeat(char, 4) + "markdown\n" +
					strings.Repeat(char, 3) + "\n[inner](missing.md)\n" +
					strings.Repeat(other, 5) + "\n[mixed](mixed.md)\n" +
					strings.Repeat(char, closeLen) + "\n[after](after.md)\n"
				if err := os.WriteFile(filepath.Join(work, "example.md"), []byte(body), 0o644); err != nil {
					t.Fatal(err)
				}
				code, env, errOut := skillsRun(t, home, work, "skills", "links", "example.md")
				if code != 0 {
					t.Fatalf("links %d %s", code, errOut)
				}
				first := skData(env)["files"].([]any)[0].(map[string]any)
				if got := fmt.Sprint(first["links"]); got != "[before.md after.md]" {
					t.Errorf("links = %s, want [before.md after.md]", got)
				}
			})
		}
	}
}

func TestSkillsLayoutListsUnsupportedFiles(t *testing.T) {
	home, work := t.TempDir(), t.TempDir()
	for rel, body := range map[string]string{
		"rota-a/SKILL.md":           "a\n",
		"rota-a/topic.md":           "t\n",
		"rota-a/agents/openai.yaml": "p: 1\n",
		"rota-a/sub/deep.md":        "deep\n",
		"rota-a/notes.txt":          "n\n",
		"references/shared.md":      "s\n",
	} {
		p := filepath.Join(work, "skills", filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink("../references", filepath.Join(work, "skills/rota-a/references")); err != nil {
		t.Fatal(err)
	}
	code, env, errOut := skillsRun(t, home, work, "skills", "layout", "skills")
	if code != 0 {
		t.Fatalf("layout %d %s", code, errOut)
	}
	got := fmt.Sprint(skData(env)["violations"])
	if got != "[rota-a/notes.txt rota-a/sub/deep.md]" {
		t.Errorf("violations = %s", got)
	}
	os.RemoveAll(filepath.Join(work, "skills/rota-a/sub"))
	os.Remove(filepath.Join(work, "skills/rota-a/notes.txt"))
	_, env, _ = skillsRun(t, home, work, "skills", "layout", "skills")
	if got := fmt.Sprint(skData(env)["violations"]); got != "[]" {
		t.Errorf("clean tree violations = %s", got)
	}
	if code, _, _ = skillsRun(t, home, work, "skills", "layout"); code == 0 {
		t.Error("layout without a dir exited 0")
	}
}

// `rota skills files` prints what Load ships for each skill: the codex-plugin
// build copies exactly this list, so a reference no skill cites stays out.
func TestSkillsFilesListsLoadClosure(t *testing.T) {
	home, work := t.TempDir(), t.TempDir()
	for rel, body := range map[string]string{
		"rota-a/SKILL.md":           "see references/shared.md\n",
		"rota-a/topic.md":           "t\n",
		"rota-a/agents/openai.yaml": "p: 1\n",
		"references/shared.md":      "s\n",
		"references/unused.md":      "u\n",
	} {
		p := filepath.Join(work, "skills", filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	code, env, errOut := skillsRun(t, home, work, "skills", "files", "skills")
	if code != 0 {
		t.Fatalf("files %d %s", code, errOut)
	}
	want := "[rota-a/SKILL.md rota-a/agents/openai.yaml rota-a/references/shared.md rota-a/topic.md]"
	if got := fmt.Sprint(skData(env)["files"]); got != want {
		t.Errorf("files = %s, want %s", got, want)
	}
	// Each file also names its source under the skills dir: a reference lives
	// in the shared references/ folder, so the build script only copies.
	wantPairs := "[rota-a/SKILL.md=rota-a/SKILL.md rota-a/agents/openai.yaml=rota-a/agents/openai.yaml rota-a/references/shared.md=references/shared.md rota-a/topic.md=rota-a/topic.md]"
	var pairs []string
	rows, ok := skData(env)["pairs"].([]any)
	if !ok {
		t.Fatalf("files data lacks pairs: %v", skData(env))
	}
	for _, p := range rows {
		o := p.(map[string]any)
		pairs = append(pairs, fmt.Sprint(o["path"])+"="+fmt.Sprint(o["source"]))
	}
	if got := "[" + strings.Join(pairs, " ") + "]"; got != wantPairs {
		t.Errorf("pairs = %s, want %s", got, wantPairs)
	}
	old, _ := os.Getwd()
	if err := os.Chdir(work); err != nil {
		t.Fatal(err)
	}
	_, textOut, _ := runMainWith(testDeps(), "skills", "files", "skills")
	os.Chdir(old)
	if !strings.Contains(textOut, "rota-a/references/shared.md\treferences/shared.md\n") {
		t.Errorf("text mode lacks the dest<TAB>source pair: %q", textOut)
	}
	if code, _, _ = skillsRun(t, home, work, "skills", "files"); code == 0 {
		t.Error("files without a dir exited 0")
	}
}

func TestSkillsStatusNamesUnmanagedFile(t *testing.T) {
	home, work := t.TempDir(), t.TempDir()
	mine := filepath.Join(home, ".claude", "skills", "rota-pause", "SKILL.md")
	os.MkdirAll(filepath.Dir(mine), 0o755)
	os.WriteFile(mine, []byte("mine\n"), 0o644)
	if code, env, _ := skillsRun(t, home, work, "skills", "install"); code != ExitRefused {
		t.Fatalf("install %d %v", code, env)
	}
	_, env, _ := skillsRun(t, home, work, "skills", "status")
	var got []any
	for _, r := range skData(env)["roots"].([]any) {
		if m := r.(map[string]any); m["agent"] == "claude" && m["scope"] == "user" {
			got, _ = m["unmanaged"].([]any)
		}
	}
	if len(got) != 1 || got[0] != "rota-pause/SKILL.md" {
		t.Errorf("unmanaged %v", got)
	}
}
