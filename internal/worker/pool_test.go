package worker

import (
	"context"
	"github.com/l4ci/rota/internal/exitcode"
	"github.com/l4ci/rota/internal/git"
	"github.com/l4ci/rota/internal/gittest"
	"github.com/l4ci/rota/internal/golden"
	"github.com/l4ci/rota/internal/repos"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Fixture goldens: the Go port runs on a freshly built project and must leave
// the .rota/workers.json the retired shell helper wrote, frozen under
// testdata/golden.

func goInit(t *testing.T, dir string, o InitOpts) (InitResult, error) {
	t.Helper()
	return Env{Config: diskConfig}.PoolInit(bg, dir, o, &Accounts{Env: Env{Config: diskConfig}})
}

func TestPoolInit(t *testing.T) {
	for name, cfg := range map[string]string{"tmux": `{}`, "herdr": `{"round":{"dispatch":"herdr"}}`} {
		t.Run(name, func(t *testing.T) {
			b := gittest.Project(t, cfg)
			got := map[string]string{}
			res, err := goInit(t, b, InitOpts{Slots: 3, Base: "main", Session: "s1"})
			if err != nil {
				t.Fatal(err)
			}
			got["after init"] = registry(t, b)
			if !res.Changed || len(res.Slots) != 3 {
				t.Errorf("result = %+v", res)
			}
			// Idempotent: a second run changes nothing, and grows with a larger count.
			again, err := goInit(t, b, InitOpts{Slots: 3, Base: "main", Session: "s1"})
			if err != nil || again.Changed {
				t.Errorf("re-init changed=%v err=%v", again.Changed, err)
			}
			goInit(t, b, InitOpts{Slots: 4, Base: "main", Session: "s1"})
			got["after grow"] = registry(t, b)
			golden.Check(t, map[string]any{"config": cfg, "steps": []string{"init --slots 3 --base main --session s1", "init --slots 4 --base main --session s1"}}, got)
			if _, err := os.Stat(filepath.Join(b, ".worktrees", "w4", ".git")); err != nil {
				t.Errorf("w4 worktree missing: %v", err)
			}
		})
	}
}

func TestPoolInitDefaultsToCurrentBranchAndHv(t *testing.T) {
	b := gittest.Project(t, `{}`)
	res, err := goInit(t, b, InitOpts{Slots: 1})
	if err != nil || res.Base != "main" || res.Session != "rota" {
		t.Fatalf("%+v %v", res, err)
	}
	golden.Check(t, map[string]any{"config": `{}`, "argv": "init --slots 1"}, map[string]string{"workers.json": registry(t, b)})
}

func TestPoolInitErrors(t *testing.T) {
	dir := gittest.Project(t, `{}`)
	_, err := goInit(t, dir, InitOpts{Slots: 1, Base: "nope"})
	if we, ok := err.(*exitcode.Error); !ok || we.Exit != exitcode.ExitResolution || !strings.Contains(we.Message, "base branch 'nope' does not exist") {
		t.Errorf("missing base: %v", err)
	}
	gittest.Run(t, dir, "checkout", "-q", "--detach")
	_, err = goInit(t, dir, InitOpts{Slots: 1})
	if we, ok := err.(*exitcode.Error); !ok || we.Exit != exitcode.ExitResolution || !strings.Contains(we.Message, "cannot resolve base branch") {
		t.Errorf("detached HEAD without --base: %v", err)
	}
}

func TestPoolInitMigratesWindowToHandleAndKeepsLiveTab(t *testing.T) {
	cfg := `{"round":{"dispatch":"herdr"}}`
	b := gittest.Project(t, cfg)
	goInit(t, b, InitOpts{Slots: 2, Base: "main"})
	// slot 1 had a live tab recorded; slot 2 is an unmigrated pre-herdr registry
	raw, _ := os.ReadFile(RegistryPath(b))
	s := strings.Replace(string(raw), `"handle": null,`, `"handle": "w9:t4",`, 1)
	s = strings.Replace(s, `"handle": null,`, `"window": "rota:w2",`, 1)
	os.WriteFile(RegistryPath(b), []byte(s), 0o644)
	goInit(t, b, InitOpts{Slots: 2, Base: "main"})
	golden.Check(t, map[string]any{"config": cfg, "steps": []string{"init --slots 2 --base main", "slot 1 handle w9:t4, slot 2 window rota:w2", "init --slots 2 --base main"}}, map[string]string{"workers.json": registry(t, b)})
	if got := registry(t, b); !strings.Contains(got, `"handle": "w9:t4"`) || !strings.Contains(got, `"handle": "rota:w2"`) || strings.Contains(got, `"window"`) {
		t.Errorf("window not migrated or live tab clobbered:\n%s", got)
	}
}

func TestPoolInitRegistersTheBranchActuallyCheckedOut(t *testing.T) {
	b := gittest.Project(t, `{}`)
	goInit(t, b, InitOpts{Slots: 1, Base: "main"})
	gittest.Run(t, filepath.Join(b, ".worktrees", "w1"), "switch", "-q", "-c", "rota-worker/w1-t9")
	goInit(t, b, InitOpts{Slots: 1, Base: "main"})
	golden.Check(t, map[string]any{"config": `{}`, "steps": []string{"init --slots 1 --base main", "git switch -c rota-worker/w1-t9 in w1", "init --slots 1 --base main"}}, map[string]string{"workers.json": registry(t, b)})
	if !strings.Contains(registry(t, b), `"branch": "rota-worker/w1-t9"`) {
		t.Error("init registered the init-time name, not the checked-out branch")
	}
}

// #79: a slot registered at a legacy path stays there; a foreign repo is refused.
func TestPoolInitLegacySlotStays(t *testing.T) {
	b := gittest.Project(t, `{}`)
	legacy := filepath.Join(b, ".claude", "worktrees", "rota-worker", "w1")
	gittest.Run(t, b, "worktree", "add", "-q", "-b", "rota-worker/w1", legacy, "main")
	reg := `{"session":"rota","slots":[{"name":"w1","branch":"rota-worker/w1","worktree":"` + legacy + `","base":"main","handle":"rota:w1","state":"idle","task":null,"pr":null,"relays":[],"configDir":null}]}`
	os.WriteFile(RegistryPath(b), []byte(reg), 0o644)
	res, err := goInit(t, b, InitOpts{Slots: 1, Base: "main"})
	if err != nil {
		t.Fatal(err)
	}
	golden.Check(t, map[string]any{"config": `{}`, "legacy slot": "w1 at <root>/.claude/worktrees/rota-worker/w1 on rota-worker/w1, handle rota:w1", "argv": "init --slots 1 --base main"}, map[string]string{"workers.json": registry(t, b)})
	if len(res.Warnings) != 1 || !strings.Contains(res.Warnings[0], "stays at") {
		t.Errorf("warnings = %v", res.Warnings)
	}
	if _, err := os.Stat(filepath.Join(b, ".worktrees", "w1")); err == nil {
		t.Error("a second worktree was created at the new root")
	}
}

func TestPoolInitRefusesForeignRepoWorktree(t *testing.T) {
	b, foreignB := gittest.Project(t, `{}`), gittest.Project(t, `{}`)
	reg := `{"session":"rota","slots":[{"name":"w1","branch":"main","worktree":"` + foreignB + `","base":"main","handle":null,"state":"idle","task":null,"pr":null,"relays":[],"configDir":null}]}`
	os.WriteFile(RegistryPath(b), []byte(reg), 0o644)
	before, _ := os.ReadFile(RegistryPath(b))
	_, err := goInit(t, b, InitOpts{Slots: 1, Base: "main"})
	we, ok := err.(*exitcode.Error)
	if !ok || we.Exit != exitcode.ExitResolution || !strings.Contains(we.Message, "slot w1 is registered at "+foreignB+", a worktree of another repository") {
		t.Fatalf("go: %v", err)
	}
	after, _ := os.ReadFile(RegistryPath(b))
	if string(before) != string(after) {
		t.Error("registry changed on a refusal")
	}
}

func TestPoolInitWarnsWhenWorktreesNotIgnored(t *testing.T) {
	dir := gittest.Project(t, `{}`)
	os.WriteFile(filepath.Join(dir, ".gitignore"), nil, 0o644)
	res, err := goInit(t, dir, InitOpts{Slots: 1, Base: "main"})
	if err != nil || len(res.Warnings) != 1 || !strings.Contains(res.Warnings[0], ".worktrees/ is not gitignored") {
		t.Errorf("%+v %v", res.Warnings, err)
	}
}

// A plain directory resolves to the parent's git directory. Installing its
// worker hook would change main's hooksPath, so provisioning refuses it.
func TestPoolInitRefusesAPlainDirInsideTheProject(t *testing.T) {
	b := gittest.Project(t, `{}`)
	dir := filepath.Join(b, ".worktrees", "w1")
	os.MkdirAll(dir, 0o755)
	os.WriteFile(filepath.Join(dir, "junk"), []byte("x"), 0o644)
	if _, err := goInit(t, b, InitOpts{Slots: 1, Base: "main"}); err == nil || !strings.Contains(err.Error(), "worktree root") {
		t.Fatalf("plain directory accepted: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "junk")); err != nil {
		t.Fatal(err)
	}
	r, err := git.Exec(bg, b, "config", "--get", "core.hooksPath")
	if err != nil || r.ExitCode == 0 {
		t.Fatalf("main hooks changed: %+v %v", r, err)
	}
}

func TestPoolReap(t *testing.T) {
	b := gittest.Project(t, `{}`)
	got := map[string]string{}
	goInit(t, b, InitOpts{Slots: 3, Base: "main"})

	reaped, err := Env{Config: diskConfig}.Reap(b, []string{"w2", "nope"}, false)
	if err != nil || len(reaped) != 1 || reaped[0] != "w2" {
		t.Fatalf("reaped = %v, %v", reaped, err)
	}
	got["after reap w2"] = registry(t, b)
	if _, err := os.Stat(filepath.Join(b, ".worktrees", "w2")); err == nil {
		t.Error("worktree survived the reap")
	}
	if out := gittest.Run(t, b, "branch", "--list", "rota-worker/w2"); out != "" {
		t.Errorf("branch survived: %s", out)
	}

	reaped, _ = Env{Config: diskConfig}.Reap(b, nil, true)
	if len(reaped) != 2 {
		t.Errorf("reaped = %v", reaped)
	}
	got["after reap --all"] = registry(t, b)
	golden.Check(t, map[string]any{"config": `{}`, "steps": []string{"init --slots 3 --base main", "reap --slot w2", "reap --all"}}, got)
}

func TestPoolReapWithoutRegistryIsANoop(t *testing.T) {
	dir := gittest.Project(t, `{}`)
	reaped, err := Env{Config: diskConfig}.Reap(dir, []string{"w1"}, false)
	if err != nil || len(reaped) != 0 {
		t.Errorf("%v %v", reaped, err)
	}
	if _, err := os.Stat(RegistryPath(dir)); err == nil {
		t.Error("a registry was created")
	}
}

func TestPoolReapDropsRemovedSlotsWhenPruneFails(t *testing.T) {
	b := gittest.Project(t, `{}`)
	if _, err := goInit(t, b, InitOpts{Slots: 3, Base: "main"}); err != nil {
		t.Fatal(err)
	}
	e := Env{Config: diskConfig, Git: func(ctx context.Context, dir string, args ...string) (git.Result, error) {
		if strings.Join(args, " ") == "worktree prune" {
			return git.Result{ExitCode: 1}, nil
		}
		return git.Exec(ctx, dir, args...)
	}}
	reaped, err := e.Reap(b, []string{"w1", "w2"}, false)
	if err == nil || !strings.Contains(err.Error(), "git worktree prune failed") {
		t.Fatalf("want prune error, got %v", err)
	}
	if strings.Join(reaped, ",") != "w1,w2" {
		t.Fatalf("reaped = %v, want [w1 w2]", reaped)
	}
	reg, err := LoadRegistry(b)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"w1", "w2"} {
		if _, err := os.Stat(filepath.Join(b, ".worktrees", name)); !os.IsNotExist(err) {
			t.Errorf("%s worktree survived: %v", name, err)
		}
		if out := gittest.Run(t, b, "branch", "--list", "rota-worker/"+name); out != "" {
			t.Errorf("%s branch survived: %s", name, out)
		}
		if reg.Slot(name) != nil {
			t.Errorf("%s still registered after its worktree and branch were removed", name)
		}
	}
	if len(reg.Slots()) != 1 || reg.Slot("w3") == nil {
		t.Error("unselected w3 should be the only remaining slot")
	}
}

func TestPoolListDropsNullFields(t *testing.T) {
	dir := gittest.Project(t, `{}`)
	goInit(t, dir, InitOpts{Slots: 1, Base: "main"})
	session, round, slots, _ := PoolList(dir)
	if session != "rota" || round != nil || len(slots) != 1 {
		t.Fatalf("%v %v %v", session, round, slots)
	}
	for _, k := range []string{"handle"} {
		if _, ok := slots[0].Get(k); !ok {
			t.Errorf("%s missing", k)
		}
	}
	for _, k := range []string{"task", "pr", "configDir"} {
		if _, ok := slots[0].Get(k); ok {
			t.Errorf("null field %s must be absent in data", k)
		}
	}
	if _, ok := slots[0].Get("relays"); !ok {
		t.Error("relays must stay (an empty array)")
	}
	dir2 := gittest.Project(t, `{}`)
	if s, _, sl, _ := PoolList(dir2); s != nil || len(sl) != 0 {
		t.Errorf("no registry: %v %v", s, sl)
	}
}

func TestPoolReapOnlyUnregistersAnExternalSlot(t *testing.T) {
	b := gittest.Project(t, `{}`)
	goInit(t, b, InitOpts{Slots: 1, Base: "main"})
	if _, err := UpdateSlot(b, "w1", func(s *Slot) { s.MarkExternal("12", "") }); err != nil {
		t.Fatal(err)
	}
	branch := LoadRegistryTolerant(b).Slot("w1").Branch()
	for _, all := range []bool{false, true} {
		reaped, err := Env{Config: diskConfig}.Reap(b, []string{"w1"}, all)
		if err != nil || len(reaped) != 1 || reaped[0] != "w1" {
			t.Fatalf("all=%v reaped = %v, %v", all, reaped, err)
		}
		if LoadRegistryTolerant(b).Slot("w1") != nil {
			t.Error("external slot still registered")
		}
		if fi, err := os.Stat(wt(b)); err != nil || !fi.IsDir() {
			t.Fatalf("worktree of an external slot was removed: %v", err)
		}
		if out := gittest.Run(t, b, "branch", "--list", branch); out == "" {
			t.Fatalf("branch %s of an external slot was deleted", branch)
		}
		if all {
			break
		}
		// Re-register it for the --all pass.
		if err := registerSlot(b, "w1", branch, wt(b), "main", "", ""); err != nil {
			t.Fatal(err)
		}
		UpdateSlot(b, "w1", func(s *Slot) { s.MarkExternal("12", "") })
	}
}

// A worktree git will not remove stays on disk: its slot must stay registered
// and the verb must say so, not drop the only record of it (#579).
func TestPoolReapKeepsTheSlotWhenTheWorktreeStays(t *testing.T) {
	b := gittest.Project(t, `{}`)
	goInit(t, b, InitOpts{Slots: 2, Base: "main"})
	gittest.Run(t, b, "worktree", "lock", filepath.Join(b, ".worktrees", "w2"))

	reaped, err := Env{Config: diskConfig}.Reap(b, []string{"w1", "w2"}, false)
	if err == nil || !strings.Contains(err.Error(), "w2") {
		t.Fatalf("want an error naming w2, got %v (reaped %v)", err, reaped)
	}
	reg := LoadRegistryTolerant(b)
	if reg.Slot("w2") == nil {
		t.Error("w2 dropped from the registry while its worktree is still on disk")
	}
	if reg.Slot("w1") != nil {
		t.Error("w1 was removed cleanly and should be gone")
	}
}

func TestPoolReapRefusesACorruptRegistry(t *testing.T) {
	b := gittest.Project(t, `{}`)
	goInit(t, b, InitOpts{Slots: 1, Base: "main"})
	os.WriteFile(RegistryPath(b), []byte(`{"slots": [`), 0o644)
	reaped, err := Env{Config: diskConfig}.Reap(b, nil, true)
	if err == nil || len(reaped) != 0 {
		t.Fatalf("want a refusal, got %v %v", reaped, err)
	}
	if _, serr := os.Stat(filepath.Join(b, ".worktrees", "w1")); serr != nil {
		t.Errorf("worktree removed on a corrupt registry: %v", serr)
	}
}

// A project reached through a symlink, with slots not created yet, resolves
// to the same registered paths as one reached directly: no "stays at" note.
func TestPoolInitThroughASymlinkedRootAgreesWithTheRegistry(t *testing.T) {
	b := gittest.Project(t, `{}`)
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(b, link); err != nil {
		t.Fatal(err)
	}
	for _, slots := range []int{1, 2} { // the second run adds w2 while w1 is registered
		res, err := goInit(t, link, InitOpts{Slots: slots, Base: "main"})
		if err != nil {
			t.Fatal(err)
		}
		if len(res.Warnings) != 0 {
			t.Errorf("slots=%d warnings = %v, want none", slots, res.Warnings)
		}
	}
	reg, err := LoadRegistry(link)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"w1", "w2"} {
		want := repos.Realpath(filepath.Join(b, WorktreeRoot, name))
		if s := reg.Slot(name); s == nil || s.Worktree() != want {
			t.Errorf("slot %s worktree = %v, want %s", name, s, want)
		}
	}
}
