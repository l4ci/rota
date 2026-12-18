package hvmigrate

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/l4ci/rota/internal/fsio"
	"github.com/l4ci/rota/internal/git"
	"github.com/l4ci/rota/internal/gittest"
	"github.com/l4ci/rota/internal/hook"
	"github.com/l4ci/rota/internal/jsonx"
	"github.com/l4ci/rota/internal/skills"
)

func TestRewriteMarkers(t *testing.T) {
	in := "<!-- hv-knowledge-start -->\nx\n<!-- hv-knowledge-end -->\n<!-- hv:decisions:start -->\n<!-- hv:decisions:end -->\n" +
		"<!-- hv-handoff: orchestrator -->\n<!-- hv:fields 1/2 -->\n<!-- hv:comment -->\n<!-- hv-skills-start -->\n<!-- rota:claim -->\nprose hv-knowledge-start\n"
	want := "<!-- rota-knowledge-start -->\nx\n<!-- rota-knowledge-end -->\n<!-- rota-decisions-start -->\n<!-- rota-decisions-end -->\n" +
		"<!-- rota-handoff: orchestrator -->\n<!-- rota:fields 1/2 -->\n<!-- rota:comment -->\n<!-- rota-skills-start -->\n<!-- rota:claim -->\nprose hv-knowledge-start\n"
	got, n := rewriteMarkers(in)
	if got != want || n != 8 {
		t.Errorf("n=%d\n%q", n, got)
	}
	if again, n := rewriteMarkers(got); again != got || n != 0 {
		t.Errorf("not idempotent: n=%d", n)
	}
}

func TestRewriteBlockHeadingsOnlyInsideBlocks(t *testing.T) {
	in := "## hv\nkeep\n<!-- rota-skills-start -->\n## hv\nbody\n## hv-skills\n<!-- rota-skills-end -->\n## hv-skills\n"
	got, n := rewriteBlockHeadings(in)
	want := "## hv\nkeep\n<!-- rota-skills-start -->\n## rota\nbody\n## rota\n<!-- rota-skills-end -->\n## hv-skills\n"
	if got != want || n != 2 {
		t.Errorf("n=%d %q", n, got)
	}
}

func TestRewriteGitignoreKeepsOrderAndOtherLines(t *testing.T) {
	in := "dist/\n# ── hv ──\n.hv/bin/\n.hv/status.json\n/.hv/x\n!.hv/keep\n.hv/**/*.lock\n.hvx\n.worktrees/\n"
	want := "dist/\n# ── rota ──\n.rota/bin/\n.rota/status.json\n/.rota/x\n!.rota/keep\n.rota/**/*.lock\n.hvx\n.worktrees/\n"
	got, n := rewriteGitignore(in)
	if got != want || n != 6 {
		t.Errorf("n=%d %q", n, got)
	}
}

func TestConvertConfigStampsVersionAndMovesKeys(t *testing.T) {
	cases := map[string]string{
		`{"hvSkills":{"version":"4.9.0"}}`:                            "4.9.0",
		`{"hv":{"version":"5.1.0","x":1},"version":"3.0.0"}`:          "5.1.0",
		`{"version":"3.4.0","work":{}}`:                               "3.4.0",
		`{"rota":{"version":"6.0.0"},"hvSkills":{"version":"4.9.0"}}`: "6.0.0",
	}
	for in, ver := range cases {
		out, ch, err := convertConfig([]byte(in), true, "")
		if err != nil || !ch {
			t.Fatalf("%s: ch=%v err=%v", in, ch, err)
		}
		v, _ := jsonx.Decode(out)
		obj := v.(*jsonx.Object)
		r, _ := getObj(obj, "rota")
		if getString(r, "version") != ver || hasKey(obj, "hv") || hasKey(obj, "hvSkills") || hasKey(obj, "version") {
			t.Errorf("%s -> %s", in, out)
		}
		if _, ch, _ := convertConfig(out, true, ""); ch {
			t.Errorf("%s: second pass changed", in)
		}
	}
	out, _, _ := convertConfig([]byte(`{"hv":{"version":"5.1.0","x":1}}`), true, "7.0.0")
	if !strings.Contains(string(out), `"x": 1`) || !strings.Contains(string(out), `"7.0.0"`) {
		t.Errorf("want installed version and moved key: %s", out)
	}
	// Without stamp the version keys stay: a killed run keeps the old one.
	out, ch, _ := convertConfig([]byte(`{"hv":{"version":"5.1.0","x":1}}`), false, "7.0.0")
	if !ch || !strings.Contains(string(out), `"5.1.0"`) || !strings.Contains(string(out), `"rota"`) {
		t.Errorf("unstamped: %s", out)
	}
}

const hvSettings = `{"hooks":{"Stop":[{"hooks":[{"type":"command","command":"hv hook stop # hv-hook"},{"type":"command","command":"keep-me"}]}],` +
	`"SessionStart":[{"matcher":"^(startup|clear)$","hooks":[{"type":"command","command":"hv hook session-start # hv-hook"}]}]},` +
	`"statusLine":{"type":"command","command":"hv statusline dump --then 'echo x'","hvWrapped":"echo x","hvWrappedFrom":"user"}}`

func TestRewriteSettingsMatchesHookInstall(t *testing.T) {
	v, _ := jsonx.Decode([]byte(hvSettings))
	o := v.(*jsonx.Object)
	if !rewriteSettings(o) {
		t.Fatal("nothing rewritten")
	}
	b, _ := jsonx.Marshal(o)
	got := string(b)
	for _, want := range []string{"rota hook stop # rota-hook", "rota hook session-start # rota-hook", "rota statusline dump --then 'echo x'", `"rotaWrapped"`, `"rotaWrappedFrom"`, "keep-me"} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in %s", want, got)
		}
	}
	if strings.Contains(got, "hv") {
		t.Errorf("hv left in %s", got)
	}
	if rewriteSettings(o) {
		t.Error("second rewrite changed the settings")
	}
	// What rota hook install does next only adds the prompt hook, which hv never had.
	files := map[hook.Scope]*jsonx.Object{hook.ScopeUser: o}
	out, err := hook.Install(hook.InstallIn{Scope: hook.ScopeUser, Files: files})
	if err != nil || !out.Changed || out.Blocked || out.Statusline != hook.SLKept {
		t.Errorf("install after migrate: %+v %v", out, err)
	}
	if out, err = hook.Install(hook.InstallIn{Scope: hook.ScopeUser, Files: files}); err != nil || out.Changed {
		t.Errorf("second install: %+v %v", out, err)
	}
}

func TestRewriteSettingsDropsHvHookNextToRotaOne(t *testing.T) {
	in := `{"hooks":{"Stop":[{"hooks":[{"type":"command","command":"rota hook stop # rota-hook"}]},{"hooks":[{"type":"command","command":"hv hook stop # hv-hook"}]}]}}`
	v, _ := jsonx.Decode([]byte(in))
	o := v.(*jsonx.Object)
	if !rewriteSettings(o) {
		t.Fatal("not rewritten")
	}
	b, _ := jsonx.Marshal(o)
	if strings.Count(string(b), "hook stop") != 1 || strings.Contains(string(b), "hv") {
		t.Errorf("duplicate kept: %s", b)
	}
}

func TestRewriteSettingsOwnership(t *testing.T) {
	cases := []struct {
		name, in, want string // want "" means unchanged
	}{
		{"quoted rota marker does not hide a legacy hook",
			`{"hooks":{"Stop":[{"hooks":[{"type":"command","command":"echo '# rota-hook'"},{"type":"command","command":"hv hook stop # hv-hook"}]}]}}`,
			`{"hooks":{"Stop":[{"hooks":[{"type":"command","command":"echo '# rota-hook'"},{"type":"command","command":"rota hook stop # rota-hook"}]}]}}`},
		{"quoted legacy marker is a foreign command",
			`{"hooks":{"Stop":[{"hooks":[{"type":"command","command":"echo '# hv-hook'"}]}]}}`, ""},
		{"marker as argument data is foreign",
			`{"hooks":{"Stop":[{"hooks":[{"type":"command","command":"other --note '# hv-hook'"}]}]}}`, ""},
		{"pathed legacy hook still migrates",
			`{"hooks":{"Stop":[{"hooks":[{"type":"command","command":"/usr/bin/hv hook stop # hv-hook"}]}]}}`,
			`{"hooks":{"Stop":[{"hooks":[{"type":"command","command":"rota hook stop # rota-hook"}]}]}}`},
		{"pathed rota hook blocks a duplicate",
			`{"hooks":{"Stop":[{"hooks":[{"type":"command","command":"/opt/rota hook stop # rota-hook"}]},{"hooks":[{"type":"command","command":"hv hook stop # hv-hook"}]}]}}`,
			`{"hooks":{"Stop":[{"hooks":[{"type":"command","command":"/opt/rota hook stop # rota-hook"}]}]}}`},
		{"lookalike statusline subcommand is foreign",
			`{"statusLine":{"type":"command","command":"hv statusline dumpling"}}`, ""},
		{"plain statusline dump migrates",
			`{"statusLine":{"type":"command","command":"hv statusline dump"}}`,
			`{"statusLine":{"type":"command","command":"rota statusline dump"}}`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			v, _ := jsonx.Decode([]byte(c.in))
			o := v.(*jsonx.Object)
			changed := rewriteSettings(o)
			b, _ := jsonx.Marshal(o)
			norm := func(s string) string {
				v, _ := jsonx.Decode([]byte(s))
				n, _ := jsonx.Marshal(v)
				return string(n)
			}
			if c.want == "" {
				if changed || string(b) != norm(c.in) {
					t.Errorf("foreign settings touched (changed=%v): %s", changed, b)
				}
				return
			}
			if !changed || string(b) != norm(c.want) {
				t.Errorf("changed=%v\n got %s\nwant %s", changed, b, c.want)
			}
			if rewriteSettings(o) {
				t.Error("second rewrite changed the settings")
			}
		})
	}
}

// ---- end to end ------------------------------------------------------------

func write(t *testing.T, path, text string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o777); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
}

func read(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func sha(s string) string { h := sha256.Sum256([]byte(s)); return hex.EncodeToString(h[:]) }

// hvProject writes a committed hv-era project into dir.
func hvProject(t *testing.T, dir string) {
	t.Helper()
	gittest.Init(t, dir, "main")
	write(t, filepath.Join(dir, ".gitignore"), "# ── hv ──\n.hv/bin/\n.hv/status.json\n.worktrees/\n")
	write(t, filepath.Join(dir, "AGENTS.md"), "# P\n<!-- hv-knowledge-start -->\n## Project Knowledge\n<!-- hv-knowledge-end -->\n<!-- hv:decisions:start -->\nold\n<!-- hv:decisions:end -->\n<!-- hv-skills-start -->\n## hv\nold\n<!-- hv-skills-end -->\n")
	write(t, filepath.Join(dir, ".hv", "config.json"), `{"hvSkills":{"version":"4.9.0"}}`+"\n")
	write(t, filepath.Join(dir, ".hv", "BACKLOG.md"), "# TODO\n- Detail: `.hv/features/F1.md`\n")
	write(t, filepath.Join(dir, ".hv", "features", "F1.md"), "<!-- hv:fields 1/2 -->\nbody\n")
	write(t, filepath.Join(dir, ".hv", "handoff", "main.md"), "<!-- hv-handoff: orchestrator -->\n")
	gittest.Run(t, dir, "add", "-A")
	gittest.Run(t, dir, "commit", "-qm", "init")
}

// hvSkillsRoot writes an hv install into root with one edited file, and a user
// skill beside it.
func hvSkillsRoot(t *testing.T, root string) {
	t.Helper()
	write(t, filepath.Join(root, "hv-work", "SKILL.md"), "work")
	write(t, filepath.Join(root, "hv-plan", "SKILL.md"), "edited by the user")
	write(t, filepath.Join(root, "mine", "SKILL.md"), "user skill")
	write(t, filepath.Join(root, legacyManifest), `{"schema":1,"version":"4.0.0","digest":"d","agent":"claude","files":{"hv-work/SKILL.md":"`+sha("work")+`","hv-plan/SKILL.md":"`+sha("original")+`"}}`)
}

func hvOpts(t *testing.T, dir, home string) HvOptions {
	t.Helper()
	set, err := skills.Embedded()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	return HvOptions{Cwd: dir, Home: home, ClaudeDir: filepath.Join(home, ".claude"), Version: "5.0.0", InstalledVersion: func() string { return "5.0.0" }, Skills: set}
}

func snapshot(t *testing.T, dir string) map[string]string {
	t.Helper()
	m := map[string]string{}
	_ = filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() && !strings.Contains(p, "/.git/") {
			b, _ := os.ReadFile(p)
			m[p] = string(b)
		}
		return nil
	})
	return m
}

func TestRunHvDryRunWritesNothing(t *testing.T) {
	dir, home := t.TempDir(), t.TempDir()
	hvProject(t, dir)
	hvSkillsRoot(t, filepath.Join(home, ".claude", "skills"))
	write(t, filepath.Join(home, ".claude", "settings.json"), hvSettings)
	gittest.Run(t, dir, "branch", "hv-worker/a-1")
	before := snapshot(t, dir)
	beforeHome := snapshot(t, home)
	rep, err := RunHv(hvOpts(t, dir, home))
	if err != nil {
		t.Fatal(err)
	}
	p := rep.Projects[0]
	if rep.Noop || rep.Applied || !p.Move || !p.Blocks || !p.Stamp || len(rep.Skills) != 1 || len(rep.Settings) != 1 || len(rep.WorkerBranches) != 1 {
		t.Errorf("plan: %+v", rep)
	}
	for k, v := range snapshot(t, dir) {
		if before[k] != v {
			t.Errorf("dry-run wrote %s", k)
		}
	}
	if len(snapshot(t, dir)) != len(before) || len(snapshot(t, home)) != len(beforeHome) {
		t.Error("dry-run added or removed files")
	}
}

func TestRunHvRefusesInvalidLegacyManifest(t *testing.T) {
	for _, raw := range []string{`{"schema":1,"files":`, `null`, `[]`, `"manifest"`} {
		for _, apply := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/apply=%v", raw, apply), func(t *testing.T) {
				dir, home := t.TempDir(), t.TempDir()
				hvProject(t, dir)
				root := filepath.Join(home, ".claude", "skills")
				hvSkillsRoot(t, root)
				mp := filepath.Join(root, legacyManifest)
				write(t, mp, raw)
				before, beforeHome := snapshot(t, dir), snapshot(t, home)
				o := hvOpts(t, dir, home)
				o.Apply = apply
				rep, err := RunHv(o)
				if !errors.Is(err, fsio.ErrUnreadable) || !strings.Contains(err.Error(), mp) {
					t.Errorf("RunHv = %+v, %v; want unreadable diagnosis naming %s", rep, err, mp)
				}
				if rep != nil {
					for _, s := range rep.Skills {
						if s.Removed != 0 || s.Reinstalled {
							t.Errorf("invalid manifest reported successful skills migration: %+v", s)
						}
					}
				}
				if !reflect.DeepEqual(before, snapshot(t, dir)) || !reflect.DeepEqual(beforeHome, snapshot(t, home)) {
					t.Error("invalid manifest migration changed project or skills bytes")
				}
			})
		}
	}
}

func TestRunHvReportsInvalidUTF8(t *testing.T) {
	for _, rel := range []string{".gitignore", "AGENTS.md", "CLAUDE.md", ".hv/BACKLOG.md", ".hv/config.json", ".hv/config.local.json", ".hv/MILESTONES.md"} {
		for _, apply := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/apply=%v", rel, apply), func(t *testing.T) {
				dir, home := t.TempDir(), t.TempDir()
				hvProject(t, dir)
				// A second valid instruction file triggers block regeneration
				// even when AGENTS.md is skipped by text planning.
				write(t, filepath.Join(dir, "CLAUDE.md"), "<!-- hv-knowledge-start -->\nold\n<!-- hv-knowledge-end -->\n")
				raw := "<!-- hv:fields -->\n`.hv/features/F1.md`\n\xff\r\n"
				write(t, filepath.Join(dir, rel), raw)
				gittest.Run(t, dir, "add", "-A")
				gittest.Run(t, dir, "commit", "-qm", "encoding fixture")
				before := snapshot(t, dir)
				o := hvOpts(t, dir, home)
				o.Apply, o.SkipSkills = apply, true
				rep, err := RunHv(o)
				if err != nil {
					t.Fatal(err)
				}
				found := false
				for _, msg := range rep.ManualReview {
					if strings.Contains(msg, filepath.FromSlash(rel)+":") && strings.Contains(msg, "invalid UTF-8") {
						found = true
					}
				}
				if !found {
					t.Errorf("no invalid UTF-8 diagnosis for %s: %v", rel, rep.ManualReview)
				}
				afterRel := rel
				if apply {
					afterRel = strings.Replace(rel, ".hv/", ".rota/", 1)
					if got := read(t, filepath.Join(dir, ".rota/features/F1.md")); !strings.HasPrefix(got, "<!-- rota:fields") {
						t.Errorf("valid text did not migrate: %q", got)
					}
				} else if !reflect.DeepEqual(before, snapshot(t, dir)) {
					t.Error("preview changed bytes")
				}
				if got := read(t, filepath.Join(dir, afterRel)); got != raw {
					t.Errorf("invalid UTF-8 bytes changed: got %q want %q", got, raw)
				}
			})
		}
	}
}

func TestRunHvExcludedPathsHaveNoEncodingWarnings(t *testing.T) {
	for _, apply := range []bool{false, true} {
		t.Run(fmt.Sprintf("apply=%v", apply), func(t *testing.T) {
			dir, home, outside := t.TempDir(), t.TempDir(), t.TempDir()
			hvProject(t, dir)
			write(t, filepath.Join(outside, "invalid.md"), "\xff")
			if err := os.Symlink(filepath.Join(outside, "invalid.md"), filepath.Join(dir, ".hv", "linked.md")); err != nil {
				t.Fatal(err)
			}
			if err := os.Mkdir(filepath.Join(dir, ".hv", "directory.md"), 0o755); err != nil {
				t.Fatal(err)
			}
			write(t, filepath.Join(dir, ".hv", "bin", "ignored.md"), "\xff")
			o := hvOpts(t, dir, home)
			o.Apply, o.SkipSkills = apply, true
			rep, err := RunHv(o)
			if err != nil {
				t.Fatal(err)
			}
			for _, msg := range rep.ManualReview {
				if strings.Contains(msg, "UTF-8") {
					t.Errorf("spurious encoding warning: %s", msg)
				}
			}
			if read(t, filepath.Join(outside, "invalid.md")) != "\xff" {
				t.Error("symlink target changed")
			}
		})
	}
}

func TestRunHvLegacyManifestCompatibility(t *testing.T) {
	for _, empty := range []bool{false, true} {
		t.Run(fmt.Sprintf("empty=%v", empty), func(t *testing.T) {
			dir, home, outside := t.TempDir(), t.TempDir(), t.TempDir()
			hvProject(t, dir)
			root := filepath.Join(home, ".claude", "skills")
			hvSkillsRoot(t, root)
			write(t, filepath.Join(outside, "SKILL.md"), "keep")
			if err := os.Symlink(outside, filepath.Join(root, "hv-link")); err != nil {
				t.Fatal(err)
			}
			if err := os.MkdirAll(filepath.Join(root, "hv-dir", "SKILL.md"), 0o755); err != nil {
				t.Fatal(err)
			}
			manifest := fmt.Sprintf(`{"schema":1,"files":{"hv-work/SKILL.md":%q,"hv-plan/SKILL.md":%q,"mine/SKILL.md":%q,"hv-alone":%q,"../outside":%q,"hv-link/SKILL.md":%q,"hv-dir/SKILL.md":%q}}`,
				sha("work"), sha("original"), sha("user skill"), sha("keep"), sha("keep"), sha("keep"), sha("keep"))
			if empty {
				manifest = `{"schema":1,"files":{}}`
			}
			write(t, filepath.Join(root, legacyManifest), manifest)
			write(t, filepath.Join(root, legacyManifest+".lock"), "")
			o := hvOpts(t, dir, home)
			o.Apply = true
			rep, err := RunHv(o)
			if err != nil {
				t.Fatal(err)
			}
			if len(rep.Skills) != 1 || !rep.Skills[0].Reinstalled {
				t.Fatalf("skills: %+v", rep.Skills)
			}
			s := rep.Skills[0]
			if empty {
				if s.Removed != 0 || len(s.Kept) != 0 || read(t, filepath.Join(root, "hv-work", "SKILL.md")) != "work" {
					t.Errorf("empty manifest changed legacy files: %+v", s)
				}
			} else {
				want := []string{"../outside", "hv-alone", "hv-dir/SKILL.md", "hv-link/SKILL.md", "hv-plan/SKILL.md", "mine/SKILL.md"}
				if s.Removed != 1 || !reflect.DeepEqual(s.Kept, want) {
					t.Errorf("guarded removal: %+v, want kept %v", s, want)
				}
				if _, err := os.Stat(filepath.Join(root, "hv-work")); !os.IsNotExist(err) {
					t.Errorf("empty managed directory was not pruned: %v", err)
				}
			}
			if read(t, filepath.Join(outside, "SKILL.md")) != "keep" || read(t, filepath.Join(root, "hv-plan", "SKILL.md")) != "edited by the user" || read(t, filepath.Join(root, "mine", "SKILL.md")) != "user skill" {
				t.Error("retained files changed")
			}
			if _, err := os.Stat(filepath.Join(root, legacyManifest+".lock")); err != nil {
				t.Fatal(err)
			}
			backup := filepath.Join(dir, rep.Projects[0].Backup, "external", "skills-0", legacyManifest)
			if read(t, backup) != manifest {
				t.Error("manifest backup changed bytes")
			}
		})
	}
}

func TestRunHvApplyIsCompleteAndIdempotent(t *testing.T) {
	dir, home := t.TempDir(), t.TempDir()
	hvProject(t, dir)
	root := filepath.Join(home, ".claude", "skills")
	hvSkillsRoot(t, root)
	legacyLock := filepath.Join(root, legacyManifest+".lock")
	write(t, legacyLock, "")
	write(t, filepath.Join(home, ".claude", "settings.json"), hvSettings)
	o := hvOpts(t, dir, home)
	o.Apply = true
	o.Now = func() time.Time { return time.Date(2031, 7, 9, 23, 59, 1, 0, time.Local) }
	rep, err := RunHv(o)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, ".hv")); err == nil {
		t.Error(".hv/ still there")
	}
	if _, err := os.Stat(filepath.Join(dir, ".rota", "migrate-backup", "20310709T235901")); err != nil {
		t.Errorf("backup folder is not named from the injected clock: %v", err)
	}
	ag := read(t, filepath.Join(dir, "AGENTS.md"))
	if strings.Contains(ag, "hv-knowledge") || strings.Contains(ag, "hv:decisions") || strings.Contains(ag, "hv-skills-") || strings.Contains(ag, "## hv\n") || !strings.Contains(ag, "<!-- rota-skills-start -->") || !strings.Contains(ag, "## rota") || !strings.Contains(ag, ".rota/KNOWLEDGE.md") {
		t.Errorf("AGENTS.md:\n%s", ag)
	}
	if g := read(t, filepath.Join(dir, ".gitignore")); g != "# ── rota ──\n.rota/bin/\n.rota/status.json\n.worktrees/\n" {
		t.Errorf(".gitignore = %q", g)
	}
	if got := read(t, filepath.Join(dir, ".rota", "BACKLOG.md")); !strings.Contains(got, "`.rota/features/F1.md`") {
		t.Errorf("BACKLOG: %q", got)
	}
	if got := read(t, filepath.Join(dir, ".rota", "features", "F1.md")); !strings.HasPrefix(got, "<!-- rota:fields 1/2 -->") {
		t.Errorf("F1: %q", got)
	}
	if got := read(t, filepath.Join(dir, ".rota", "handoff", "main.md")); !strings.HasPrefix(got, "<!-- rota-handoff: orchestrator -->") {
		t.Errorf("handoff: %q", got)
	}
	cfg := read(t, filepath.Join(dir, ".rota", "config.json"))
	if !strings.Contains(cfg, `"rota"`) || !strings.Contains(cfg, `"5.0.0"`) || strings.Contains(cfg, "hvSkills") {
		t.Errorf("config: %s", cfg)
	}
	if rep.Projects[0].Backup == "" {
		t.Error("no backup recorded")
	} else if read(t, filepath.Join(dir, rep.Projects[0].Backup, ".hv", "BACKLOG.md")) != "# TODO\n- Detail: `.hv/features/F1.md`\n" {
		t.Error("backup does not hold the original")
	}
	// Skills: managed hv files gone, edited one and user skill kept, rota installed.
	for p, want := range map[string]bool{"hv-work/SKILL.md": false, "hv-plan/SKILL.md": true, "mine/SKILL.md": true, "rota-work/SKILL.md": true, ".rota-manifest.json": true, legacyManifest: false} {
		_, err := os.Stat(filepath.Join(root, p))
		if (err == nil) != want {
			t.Errorf("%s exists=%v, want %v", p, err == nil, want)
		}
	}
	if len(rep.Skills) != 1 || rep.Skills[0].Removed != 1 || len(rep.Skills[0].Kept) != 1 || !rep.Skills[0].Reinstalled {
		t.Errorf("skills: %+v", rep.Skills)
	}
	if _, err := os.Stat(legacyLock); err != nil {
		t.Errorf("legacy manifest lock must remain: %v", err)
	}
	// Settings: rota hook install only adds the prompt hook, which hv never had.
	v, _ := jsonx.Decode([]byte(read(t, filepath.Join(home, ".claude", "settings.json"))))
	files := map[hook.Scope]*jsonx.Object{hook.ScopeUser: v.(*jsonx.Object)}
	out, err := hook.Install(hook.InstallIn{Scope: hook.ScopeUser, Files: files})
	if err != nil || !out.Changed {
		t.Errorf("hook install after migrate: %+v %v", out, err)
	}
	if out, err = hook.Install(hook.InstallIn{Scope: hook.ScopeUser, Files: files}); err != nil || out.Changed {
		t.Errorf("second hook install: %+v %v", out, err)
	}

	// A second run is a noop and writes nothing, committed or not.
	before := snapshot(t, dir)
	rep2, err := RunHv(o)
	if err != nil || !rep2.Noop || rep2.Changed {
		t.Fatalf("second run: %+v %v", rep2, err)
	}
	for k, v := range snapshot(t, dir) {
		if before[k] != v {
			t.Errorf("second run wrote %s", k)
		}
	}
	if len(snapshot(t, dir)) != len(before) {
		t.Error("second run added files")
	}
}

func TestRunHvBlockedReinstallHintNamesRoot(t *testing.T) {
	for _, tc := range []struct{ scope, agent, base string }{
		{"project", "codex", ".agents"},
		{"user", "claude", ".claude"},
	} {
		t.Run(tc.scope+"-"+tc.agent, func(t *testing.T) {
			dir, home := t.TempDir(), t.TempDir()
			hvProject(t, dir)
			base := home
			if tc.scope == "project" {
				base = dir
			}
			root := filepath.Join(base, tc.base, "skills")
			hvSkillsRoot(t, root)
			write(t, filepath.Join(root, "rota-pause", "SKILL.md"), "my unmanaged skill\n")
			// The migration checks the project tree before applying changes.
			gittest.Run(t, dir, "add", "AGENTS.md", ".gitignore", ".hv")
			if tc.scope == "project" {
				gittest.Run(t, dir, "add", tc.base)
			}
			gittest.Run(t, dir, "commit", "--allow-empty", "-qm", "seed skills")
			o := hvOpts(t, dir, home)
			o.Apply = true
			rep, err := RunHv(o)
			if err != nil {
				t.Fatal(err)
			}
			if len(rep.Skills) != 1 || rep.Skills[0].Reinstalled {
				t.Fatalf("blocked reinstall: %+v", rep.Skills)
			}
			want := root + ": rota skills not fully installed (unmanaged); run: rota skills install --scope " + tc.scope + " --agent " + tc.agent + " --overwrite"
			found := false
			for _, line := range rep.ManualReview {
				if line == want {
					found = true
				}
			}
			if !found {
				t.Fatalf("manual review = %q, want %q", rep.ManualReview, want)
			}
			if got := read(t, filepath.Join(root, "rota-pause", "SKILL.md")); got != "my unmanaged skill\n" {
				t.Fatalf("blocked reinstall overwrote user content: %q", got)
			}
		})
	}
}

func TestRunHvRefusals(t *testing.T) {
	blocked := func(err error, want string) {
		t.Helper()
		var r *Refusal
		if !errors.As(err, &r) || r.Blocked != want {
			t.Errorf("err = %v, want refusal %s", err, want)
		}
	}
	t.Run("dirty", func(t *testing.T) {
		dir, home := t.TempDir(), t.TempDir()
		hvProject(t, dir)
		write(t, filepath.Join(dir, "src.txt"), "x")
		_, err := RunHv(hvOpts(t, dir, home))
		blocked(err, "dirty-tree")
	})
	t.Run("dirty names unusual paths verbatim", func(t *testing.T) {
		dir, home := t.TempDir(), t.TempDir()
		hvProject(t, dir)
		write(t, filepath.Join(dir, "my notes é.txt"), "x")
		// Under .hv/ a quoted-looking name is still filtered by prefix.
		write(t, filepath.Join(dir, ".hv", "ünï cöde", "a b.txt"), "x")
		_, err := RunHv(hvOpts(t, dir, home))
		var r *Refusal
		if !errors.As(err, &r) || r.Blocked != "dirty-tree" {
			t.Fatalf("err = %v, want dirty-tree refusal", err)
		}
		if !strings.Contains(err.Error(), "\n  my notes é.txt\n") || strings.Contains(err.Error(), "ünï") || strings.Contains(err.Error(), `"`) {
			t.Errorf("refusal misnames the path: %v", err)
		}
	})
	t.Run("both dirs", func(t *testing.T) {
		dir, home := t.TempDir(), t.TempDir()
		hvProject(t, dir)
		if err := os.Mkdir(filepath.Join(dir, ".rota"), 0o777); err != nil {
			t.Fatal(err)
		}
		_, err := RunHv(hvOpts(t, dir, home))
		blocked(err, "both-dirs")
	})
	t.Run("cwd in backup", func(t *testing.T) {
		dir, home := t.TempDir(), t.TempDir()
		hvProject(t, dir)
		bk := filepath.Join(dir, ".hv", "migrate-backup", "x")
		os.MkdirAll(bk, 0o777)
		o := hvOpts(t, dir, home)
		o.Cwd = bk
		_, err := RunHv(o)
		blocked(err, "backup-dir")
	})
	t.Run("lock held", func(t *testing.T) {
		dir, home := t.TempDir(), t.TempDir()
		hvProject(t, dir)
		lock := filepath.Join(dir, ".hv", "status.json.lock")
		f, err := os.OpenFile(lock, os.O_RDWR|os.O_CREATE, 0o644)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
			t.Fatal(err)
		}
		_, err = RunHv(hvOpts(t, dir, home))
		blocked(err, "lock-held")
		if _, err := os.Stat(filepath.Join(dir, ".hv")); err != nil {
			t.Error("refusal moved .hv/")
		}
	})
	t.Run("no git", func(t *testing.T) {
		dir, home := t.TempDir(), t.TempDir()
		write(t, filepath.Join(dir, ".hv", "config.json"), "{}")
		_, err := RunHv(hvOpts(t, dir, home))
		if !errors.Is(err, ErrGit) {
			t.Errorf("err = %v", err)
		}
	})
	t.Run("no state", func(t *testing.T) {
		_, err := RunHv(hvOpts(t, t.TempDir(), t.TempDir()))
		if !errors.Is(err, ErrNoState) {
			t.Errorf("err = %v", err)
		}
	})
}

func TestRunHvResumesAfterTheMove(t *testing.T) {
	dir, home := t.TempDir(), t.TempDir()
	hvProject(t, dir)
	if err := os.Rename(filepath.Join(dir, ".hv"), filepath.Join(dir, ".rota")); err != nil {
		t.Fatal(err)
	}
	o := hvOpts(t, dir, home)
	o.Apply = true
	rep, err := RunHv(o)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Noop || rep.Projects[0].Move {
		t.Errorf("resume: %+v", rep.Projects)
	}
	if got := read(t, filepath.Join(dir, ".rota", "features", "F1.md")); !strings.HasPrefix(got, "<!-- rota:fields") {
		t.Errorf("F1 = %q", got)
	}
	if rep, err := RunHv(o); err != nil || !rep.Noop {
		t.Errorf("after resume: %+v %v", rep, err)
	}
}

func TestRunHvSkipSkillsLeavesInstallsAlone(t *testing.T) {
	dir, home := t.TempDir(), t.TempDir()
	hvProject(t, dir)
	root := filepath.Join(home, ".agents", "skills")
	hvSkillsRoot(t, root)
	write(t, filepath.Join(home, ".claude", "skills", legacyManifest), `{"files":`)
	beforeHome := snapshot(t, home)
	o := hvOpts(t, dir, home)
	o.Apply, o.SkipSkills = true, true
	rep, err := RunHv(o)
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Skills) != 0 {
		t.Errorf("skills touched: %+v", rep.Skills)
	}
	if !reflect.DeepEqual(beforeHome, snapshot(t, home)) {
		t.Error("skip-skills changed valid or malformed legacy installs")
	}
	if read(t, filepath.Join(root, "hv-work", "SKILL.md")) != "work" {
		t.Error("hv skill removed")
	}
	if _, err := os.Stat(filepath.Join(root, "rota-work")); err == nil {
		t.Error("rota skills installed")
	}
}

func TestRunHvMigratesRegisteredSubRepoWithItsOwnBackup(t *testing.T) {
	dir, home := t.TempDir(), t.TempDir()
	hvProject(t, dir)
	sub := filepath.Join(dir, "web")
	os.MkdirAll(sub, 0o777)
	hvProject(t, sub)
	write(t, filepath.Join(dir, ".hv", "repos.json"), `{"repos":[{"name":"web","path":"web"}]}`)
	write(t, filepath.Join(dir, ".gitignore"), "# ── hv ──\n.hv/bin/\nweb/\n")
	gittest.Run(t, dir, "add", "-A")
	gittest.Run(t, dir, "commit", "-qm", "umbrella")
	o := hvOpts(t, dir, home)
	o.Apply = true
	rep, err := RunHv(o)
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Projects) != 2 || rep.Projects[0].Backup == "" || rep.Projects[1].Backup == "" || rep.Projects[0].Dir == rep.Projects[1].Dir {
		t.Fatalf("projects: %+v", rep.Projects)
	}
	for _, d := range []string{dir, sub} {
		if _, err := os.Stat(filepath.Join(d, ".hv")); err == nil {
			t.Errorf("%s still has .hv/", d)
		}
		if _, err := os.Stat(filepath.Join(d, ".rota", "config.json")); err != nil {
			t.Errorf("%s: no .rota/config.json", d)
		}
	}
}

func TestLegacySkillRootsCoverAccountDirs(t *testing.T) {
	dir, home := t.TempDir(), t.TempDir()
	hvProject(t, dir)
	acct := filepath.Join(home, "acct")
	hvSkillsRoot(t, filepath.Join(acct, "skills"))
	write(t, filepath.Join(dir, ".hv", "config.json"), `{"hvSkills":{"version":"4.9.0"},"work":{"accounts":[{"configDir":"`+acct+`"}]}}`+"\n")
	o := hvOpts(t, dir, home)
	rep, err := RunHv(o)
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Skills) != 1 || rep.Skills[0].Path != filepath.Join(acct, "skills") {
		t.Errorf("skills: %+v", rep.Skills)
	}
}

// gitFake wraps a real runner, counts calls and can fail one subcommand.
type gitFake struct {
	calls map[string]int
	fail  string
}

func (g *gitFake) run(ctx context.Context, dir string, args ...string) (git.Result, error) {
	if g.calls == nil {
		g.calls = map[string]int{}
	}
	g.calls[args[0]]++
	if g.fail != "" && args[0] == g.fail {
		return git.Result{}, errors.New("fake git failure")
	}
	return git.Exec(ctx, dir, args...)
}

func TestRunHvRunsGitThroughTheInjectedRunner(t *testing.T) {
	dir, home := t.TempDir(), t.TempDir()
	hvProject(t, dir)
	g := &gitFake{}
	o := hvOpts(t, dir, home)
	o.Git = g.run
	if _, err := RunHv(o); err != nil {
		t.Fatal(err)
	}
	for _, sub := range []string{"status", "rev-parse", "for-each-ref"} {
		if g.calls[sub] == 0 {
			t.Errorf("git %s did not go through the injected runner: %v", sub, g.calls)
		}
	}
}

func TestRunHvReportsGitErrors(t *testing.T) {
	for _, sub := range []string{"for-each-ref", "rev-parse"} {
		dir, home := t.TempDir(), t.TempDir()
		hvProject(t, dir)
		g := &gitFake{fail: sub}
		o := hvOpts(t, dir, home)
		o.Git = g.run
		if _, err := RunHv(o); err == nil {
			t.Errorf("git %s failing was dropped", sub)
		}
	}
}

func TestRunHvReportsUnreadableFile(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads any file")
	}
	dir, home := t.TempDir(), t.TempDir()
	hvProject(t, dir)
	p := filepath.Join(dir, ".hv", "BACKLOG.md")
	if err := os.Chmod(p, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(p, 0o644) })
	if _, err := RunHv(hvOpts(t, dir, home)); err == nil {
		t.Error("an unreadable file was skipped silently")
	}
}

// Apply writes the text the plan holds; it does not convert a second time.
func TestApplyHvWritesThePlansText(t *testing.T) {
	dir, home := t.TempDir(), t.TempDir()
	hvProject(t, dir)
	pl, err := planProject(dir, "umbrella", legacyDir, "5.0.0")
	if err != nil {
		t.Fatal(err)
	}
	for i := range pl.edits {
		if pl.edits[i].rel == filepath.Join(legacyDir, "BACKLOG.md") {
			pl.edits[i].text = "from the plan\n"
		}
	}
	o := hvOpts(t, dir, home)
	o.SkipSkills = true
	rep := &HvReport{Applied: true}
	if err := applyHv(o, []*hvProj{{dir: dir, scope: "umbrella", plan: pl}}, nil, nil, rep, "5.0.0"); err != nil {
		t.Fatal(err)
	}
	if got := read(t, filepath.Join(dir, ".rota", "BACKLOG.md")); got != "from the plan\n" {
		t.Errorf("apply re-converted instead of writing the plan: %q", got)
	}
}
