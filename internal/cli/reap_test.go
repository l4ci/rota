package cli

import (
	"context"
	"fmt"
	"github.com/l4ci/rota/internal/gittest"
	"github.com/l4ci/rota/internal/skills"
	"github.com/l4ci/rota/internal/version"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/l4ci/rota/internal/git"
	"github.com/l4ci/rota/internal/host"
	"github.com/l4ci/rota/internal/reap"
	"github.com/l4ci/rota/internal/round"
	"github.com/l4ci/rota/internal/worker"
)

type reapTestHost struct{ tabs []host.Tab }

func (h reapTestHost) Tabs(context.Context) ([]host.Tab, error) { return h.tabs, nil }
func (reapTestHost) CloseTab(_ context.Context, id string) error {
	return fmt.Errorf("close %s: refused", id)
}

// reapProject: base feat/x; worktrees old (clean, merged), dirty (untracked
// file), live (an agent works in it); branch kit/9-gone merged and unowned.
func reapProject(t *testing.T, ops reap.HostOps, hostUp bool) (string, *Deps) {
	t.Helper()
	root := gitRepo(t)
	for name, br := range map[string]string{"old": "kit/1-old", "dirty": "kit/2-dirty", "live": "kit/3-live"} {
		gittest.Run(t, root, "worktree", "add", "-q", "-b", br, filepath.Join(root, ".worktrees", name), "HEAD")
	}
	gittest.Run(t, root, "branch", "kit/9-gone", "HEAD")
	if err := os.WriteFile(filepath.Join(root, ".worktrees", "dirty", "wip.txt"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	d := testDeps()
	// reap resolves the skill cache through Deps.Getenv: keep it under the temp
	// root so no test lists or removes the developer's real ~/.cache/rota/skills.
	cache := t.TempDir()
	real := d.Getenv
	d.Getenv = func(k string) string {
		if k == "ROTA_CACHE_DIR" {
			return cache
		}
		return real(k)
	}
	d.ReapEnv = func(context.Context, string) (round.Env, reap.HostOps) {
		e := (round.Env{Git: git.Exec, Base: "feat/x", HostName: "herdr"}).WithWorkerEnv(worker.Env{Config: worker.NoConfig})
		if hostUp {
			e.Snapshot = func(context.Context) ([]host.Agent, error) {
				return []host.Agent{{Tab: "w3:t1", Name: "live", Cwd: filepath.Join(root, ".worktrees", "live"), Status: host.AgentStatus{State: "working"}}}, nil
			}
		} else {
			e.HostErr = "fake: host down"
		}
		return e, ops
	}
	installedRota(t, d, `echo "rota 0.0.1"`)
	return root, d
}

func candIDs(d map[string]any) []string {
	var out []string
	for _, c := range d["candidates"].([]any) {
		m := c.(map[string]any)
		s := m["id"].(string)
		if m["held"] != nil {
			s += " held"
		}
		out = append(out, s)
	}
	return out
}

func TestReapSkillCacheStaysUnderTempRoot(t *testing.T) {
	_, deps := reapProject(t, nil, true)
	got := skills.CacheDir(deps.Getenv)
	if tmp := os.TempDir(); got == "" || !strings.HasPrefix(got, tmp+string(filepath.Separator)) {
		t.Fatalf("skill cache %q is not under the temp root %q", got, tmp)
	}
}

func TestReapKeepsRunningSkillCache(t *testing.T) {
	root, deps := reapProject(t, nil, true)
	set, err := skills.Embedded()
	if err != nil {
		t.Fatal(err)
	}
	cache := skills.CacheDir(deps.Getenv)
	current, err := skills.Extract(set, version.Get().Version, cache)
	if err != nil {
		t.Fatal(err)
	}
	stale := filepath.Join(cache, "old-build-abcdef012345")
	if err := os.MkdirAll(stale, 0o755); err != nil {
		t.Fatal(err)
	}
	code, out, errOut := rotaInWith(t, deps, root, "--json", "reap", "--kind", "skillcache", "--apply")
	if code != 0 {
		t.Fatalf("reap: %d %s %s", code, out, errOut)
	}
	if _, err := os.Stat(current); err != nil {
		t.Errorf("running binary's tree was removed: %v", err)
	}
	if _, err := os.Stat(stale); !os.IsNotExist(err) {
		t.Errorf("stale tree remains: %v", err)
	}
}

// installedRota puts a fake `rota` on deps' PATH that prints script's output
// for `rota version`, standing in for the installed release binary.
func installedRota(t *testing.T, deps *Deps, script string) {
	t.Helper()
	bin := doctorFakes(t, map[string]string{"rota": script})
	prev := deps.Getenv
	deps.Getenv = func(k string) string {
		if k == "PATH" {
			return bin
		}
		return prev(k)
	}
}

// A tree whose use cannot be decided is kept (#4469).
func TestReapHoldsSkillCacheWhenInstalledVersionUnknown(t *testing.T) {
	for name, setup := range map[string]func(*testing.T, *Deps){
		"version fails":  func(t *testing.T, d *Deps) { installedRota(t, d, "exit 1") },
		"foreign output": func(t *testing.T, d *Deps) { installedRota(t, d, "echo hello") },
		"no rota on PATH": func(t *testing.T, d *Deps) {
			prev, empty := d.Getenv, t.TempDir()
			d.Getenv = func(k string) string {
				if k == "PATH" {
					return empty
				}
				return prev(k)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			root, deps := reapProject(t, nil, true)
			setup(t, deps)
			tree := filepath.Join(skills.CacheDir(deps.Getenv), "0.37.0")
			if err := os.MkdirAll(tree, 0o755); err != nil {
				t.Fatal(err)
			}
			code, out, errOut := rotaInWith(t, deps, root, "--json", "reap", "--kind", "skillcache", "--apply")
			if code != 0 {
				t.Fatalf("reap: %d %s %s", code, out, errOut)
			}
			if got := candIDs(data(t, out)); !reflect.DeepEqual(got, []string{"skillcache:0.37.0 held"}) {
				t.Errorf("candidates = %v", got)
			}
			if _, err := os.Stat(tree); err != nil {
				t.Errorf("undecidable tree was removed: %v", err)
			}
		})
	}
}

// A dev build's reap must keep the installed release's tree (#4469).
func TestReapKeepsInstalledSkillCache(t *testing.T) {
	root, deps := reapProject(t, nil, true)
	installedRota(t, deps, `echo "rota 0.38.0 (abc1234, 2026-11-27)"`)
	cache := skills.CacheDir(deps.Getenv)
	kept := []string{"dev-aaaaaaaaaaaa", "0.38.0", "0.38.0-bbbbbbbbbbbb"}
	gone := []string{"0.37.0", "0.37.0-cccccccccccc", "0.38.0-rc1-dddddddddddd"}
	for _, d := range append(slices.Clone(kept[1:]), gone...) {
		if err := os.MkdirAll(filepath.Join(cache, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	set, err := skills.Embedded()
	if err != nil {
		t.Fatal(err)
	}
	running, err := skills.Extract(set, version.Get().Version, cache)
	if err != nil {
		t.Fatal(err)
	}
	kept[0] = filepath.Base(running)

	var want []string
	for _, d := range gone {
		want = append(want, "skillcache:"+d)
	}
	code, out, errOut := rotaInWith(t, deps, root, "--json", "reap", "--kind", "skillcache")
	if got := candIDs(data(t, out)); code != 0 || !reflect.DeepEqual(got, want) {
		t.Errorf("preview = %d %v, want %v %s", code, got, want, errOut)
	}
	if code, out, errOut = rotaInWith(t, deps, root, "--json", "reap", "--kind", "skillcache", "--apply"); code != 0 {
		t.Fatalf("apply: %d %s %s", code, out, errOut)
	}
	for _, d := range kept {
		if _, err := os.Stat(filepath.Join(cache, d)); err != nil {
			t.Errorf("tree in use was removed: %s", d)
		}
	}
	for _, d := range gone {
		if _, err := os.Stat(filepath.Join(cache, d)); !os.IsNotExist(err) {
			t.Errorf("unused tree remains: %s", d)
		}
	}
}

func TestReapPreviewThenApply(t *testing.T) {
	root, deps := reapProject(t, nil, true)
	code, out, errOut := rotaInWith(t, deps, root, "--json", "reap")
	d := data(t, out)
	if code != 0 || d["changed"] != false || len(d["reaped"].([]any)) != 0 || len(d["failed"].([]any)) != 0 {
		t.Fatalf("preview = %d %v", code, d)
	}
	want := []string{"worktree:dirty held", "worktree:old", "branch:kit/9-gone"}
	if got := candIDs(d); !reflect.DeepEqual(got, want) {
		t.Fatalf("candidates = %v", got)
	}
	if !strings.Contains(out, "preview only; pass --apply") && !strings.Contains(errOut, "preview only; pass --apply") {
		t.Errorf("no preview warning: %s %s", out, errOut)
	}
	if _, err := os.Stat(filepath.Join(root, ".worktrees", "old")); err != nil {
		t.Fatal("preview deleted a worktree")
	}

	code, out, _ = rotaInWith(t, deps, root, "--json", "reap", "--apply")
	d = data(t, out)
	if code != 0 || d["changed"] != true || !reflect.DeepEqual(d["reaped"], []any{"worktree:old", "branch:kit/9-gone", "branch:kit/1-old"}) {
		t.Fatalf("apply = %d %v", code, d)
	}
	for name, gone := range map[string]bool{"old": true, "dirty": false, "live": false} {
		_, err := os.Stat(filepath.Join(root, ".worktrees", name))
		if gone != (err != nil) {
			t.Errorf("worktree %s: gone=%v", name, err != nil)
		}
	}
	if _, out, _ = rotaInWith(t, deps, root, "--json", "reap"); !reflect.DeepEqual(candIDs(data(t, out)), []string{"worktree:dirty held"}) {
		t.Errorf("after apply: %s", out)
	}
}

func TestReapKindFilterAndUnknownKind(t *testing.T) {
	root, deps := reapProject(t, nil, true)
	_, out, _ := rotaInWith(t, deps, root, "--json", "reap", "--kind", "branch")
	if got := candIDs(data(t, out)); !reflect.DeepEqual(got, []string{"branch:kit/9-gone"}) {
		t.Errorf("--kind branch = %v", got)
	}
	if code, _, _ := rotaInWith(t, deps, root, "--json", "reap", "--kind", "bogus"); code != 2 {
		t.Errorf("unknown kind exit %d, want 2", code)
	}
	if code, _, _ := rotaInWith(t, deps, root, "--json", "reap", "--kind", "branch,nope"); code != 2 {
		t.Errorf("partly unknown kind exit %d, want 2", code)
	}
	if code, _, _ := rotaInWith(t, deps, root, "--json", "reap", "--repo", "x"); code != 2 {
		t.Errorf("--repo exit %d, want 2", code)
	}
}

func TestReapApplyClearsWorktreeAndItsBranch(t *testing.T) {
	for _, kinds := range []string{"", "process,systmp,worktree,branch", "worktree", "branch"} {
		t.Run(kinds, func(t *testing.T) {
			root, deps := reapProject(t, nil, true)
			gittest.Run(t, root, "branch", "-D", "kit/9-gone")
			args := []string{"--json", "reap", "--apply"}
			if kinds != "" {
				args = append(args, "--kind", kinds)
			}
			code, out, errOut := rotaInWith(t, deps, root, args...)
			if code != 0 {
				t.Fatalf("apply = %d %s %s", code, out, errOut)
			}
			got := data(t, out)["reaped"]
			want := []any{"worktree:old", "branch:kit/1-old"}
			if kinds == "worktree" {
				want = []any{"worktree:old"}
			} else if kinds == "branch" {
				want = []any{}
			}
			t.Logf("apply runs=1; reaped=%v", got)
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("reaped = %v, want %v", got, want)
			}
			res, err := git.Exec(context.Background(), root, "branch", "--list", "kit/1-old")
			if err != nil || res.ExitCode != 0 {
				t.Fatalf("read branches: %+v %v", res, err)
			}
			wantBranch := kinds == "worktree" || kinds == "branch"
			if (strings.TrimSpace(res.Stdout) != "") != wantBranch {
				t.Fatalf("branch exists = %v, want %v", res.Stdout, wantBranch)
			}
		})
	}
}

func TestReapRediscoveryFailureKeepsTheFreedBranch(t *testing.T) {
	root, deps := reapProject(t, nil, true)
	before := deps.ReapEnv
	removed := false
	deps.ReapEnv = func(ctx context.Context, root string) (round.Env, reap.HostOps) {
		e, ops := before(ctx, root)
		e.Git = func(ctx context.Context, dir string, args ...string) (git.Result, error) {
			if removed && strings.Join(args, " ") == "worktree list --porcelain" {
				return git.Result{ExitCode: 128, Stderr: "cannot read worktrees"}, nil
			}
			res, err := git.Exec(ctx, dir, args...)
			if len(args) > 1 && args[0] == "worktree" && args[1] == "remove" && err == nil && res.ExitCode == 0 {
				removed = true
			}
			return res, err
		}
		return e, ops
	}
	code, out, _ := rotaInWith(t, deps, root, "--json", "reap", "--apply", "--kind", "worktree,branch")
	d := data(t, out)
	failed := d["failed"].([]any)
	if code != 1 || len(failed) != 1 || failed[0].(map[string]any)["id"] != "rediscovery" {
		t.Fatalf("apply = %d %v", code, d)
	}
	if !reflect.DeepEqual(d["reaped"], []any{"worktree:old", "branch:kit/9-gone"}) || d["changed"] != true {
		t.Fatalf("completed removals lost: %v", d)
	}
	gittest.Run(t, root, "show-ref", "--verify", "refs/heads/kit/1-old")
}

func TestReapHostDownListsNoWorktrees(t *testing.T) {
	root, deps := reapProject(t, nil, false)
	code, out, errOut := rotaInWith(t, deps, root, "--json", "reap", "--apply")
	d := data(t, out)
	if code != 0 || !reflect.DeepEqual(candIDs(d), []string{"branch:kit/9-gone"}) {
		t.Fatalf("host down = %d %v", code, d)
	}
	if !strings.Contains(out+errOut, "host unavailable") {
		t.Errorf("no host warning: %s %s", out, errOut)
	}
	if _, err := os.Stat(filepath.Join(root, ".worktrees", "old")); err != nil {
		t.Error("a worktree was removed with no host data")
	}
}

func TestReapFailureExitsOneWithData(t *testing.T) {
	ops := reapTestHost{tabs: []host.Tab{{ID: "w9:t1", Cwds: []string{"/nowhere"}, Agentless: true}}}
	root, deps := reapProject(t, ops, true)
	ops.tabs[0].Cwds = []string{filepath.Join(root, ".worktrees", "old")} // a dead tab in the free checkout
	code, out, _ := rotaInWith(t, deps, root, "--json", "reap", "--apply")
	d := data(t, out)
	failed := d["failed"].([]any)
	if code != 1 || len(failed) != 1 || failed[0].(map[string]any)["id"] != "tab:w9:t1" {
		t.Fatalf("apply = %d %v", code, d)
	}
	if !reflect.DeepEqual(d["reaped"], []any{"worktree:old", "branch:kit/9-gone", "branch:kit/1-old"}) || d["changed"] != true {
		t.Errorf("the rest must still be removed: %v", d)
	}
}

// A host's tabs are reaped through the ops the env hands reap; a live agent's
// tab stays. (Replaces the ROTA_TEST_REAP_HOST smoke.)
func TestReapApplyClosesDeadTab(t *testing.T) {
	ops := &recordingReapOps{
		tabs: []host.Tab{{ID: "w5:t1", Agentless: true}, {ID: "w3:t1", Agentless: false}},
	}
	root, deps := reapProject(t, ops, true)
	ops.tabs[0].Cwds = []string{filepath.Join(root, ".worktrees", "old")}
	ops.tabs[1].Cwds = []string{filepath.Join(root, ".worktrees", "live")}
	_, out, _ := rotaInWith(t, deps, root, "--json", "reap", "--apply")
	d := data(t, out)
	if !reflect.DeepEqual(d["reaped"], []any{"worktree:old", "branch:kit/9-gone", "tab:w5:t1", "branch:kit/1-old"}) {
		t.Fatalf("reaped = %v", d["reaped"])
	}
	if !reflect.DeepEqual(ops.removed, []string{"tab w5:t1"}) {
		t.Errorf("host removals = %v", ops.removed)
	}
}

type recordingReapOps struct {
	tabs    []host.Tab
	removed []string
}

func (o *recordingReapOps) Tabs(context.Context) ([]host.Tab, error) { return o.tabs, nil }
func (o *recordingReapOps) CloseTab(_ context.Context, id string) error {
	o.removed = append(o.removed, "tab "+id)
	return nil
}

// One swap of Deps.Host reaches every hook that builds a host.
func TestDepsHostFactoryFeedsEveryHook(t *testing.T) {
	d := defaultDeps()
	var asked []host.Kind
	fake := &cliHost{}
	d.Host = func(kind host.Kind) host.Host { asked = append(asked, kind); return fake }
	if d.workerEnv().NewHost("tmux") != host.Host(fake) ||
		d.escalationEnv().Host("herdr") != host.Host(fake) ||
		d.orchestrateEnv().Host("herdr") != host.Host(fake) {
		t.Fatal("a hook built its own host instead of asking Deps.Host")
	}
	if want := []host.Kind{host.Tmux, host.Herdr, host.Herdr}; !reflect.DeepEqual(asked[:3], want) {
		t.Errorf("asked = %v, want prefix %v", asked, want)
	}
}

func TestDefaultReapEnvBuildsNoForge(t *testing.T) {
	root := trackerProject(t, "")
	gittest.Run(t, root, "init", "-q")
	d := testDeps()
	builds := forgeBuilds(d)
	e, _ := d.ReapEnv(context.Background(), root)
	if *builds != 0 || e.Forge != nil {
		t.Errorf("reap env built %d forge(s), Forge %v", *builds, e.Forge)
	}
}

type orcaReapTestHost struct{ cliHost }

func (h *orcaReapTestHost) Kind() host.Kind                 { return host.Orca }
func (h *orcaReapTestHost) Capabilities() host.Capabilities { return host.CapabilitiesOf(h) }
func (h *orcaReapTestHost) Snapshot(context.Context) ([]host.Agent, error) {
	return []host.Agent{}, nil
}
func (h *orcaReapTestHost) Tabs(context.Context) ([]host.Tab, error) {
	return []host.Tab{{ID: "orca-owned"}}, nil
}
func (h *orcaReapTestHost) CloseTab(context.Context, string) error { return nil }

func TestOrcaDefaultReapUsesTabCapability(t *testing.T) {
	root := trackerProject(t, "")
	gittest.Run(t, root, "init", "-q")
	d := testDeps()
	d.Host = func(host.Kind) host.Host { return &orcaReapTestHost{} }
	_, ops := defaultReapEnv(context.Background(), root, d)
	if ops == nil {
		t.Fatal("Orca tabs unavailable to reap")
	}
	tabs, err := ops.Tabs(context.Background())
	if err != nil || len(tabs) != 1 || tabs[0].ID != "orca-owned" {
		t.Fatalf("tabs=%+v err=%v", tabs, err)
	}
}

func TestReapApplyCatchesAnAgentThatAppearsAfterFind(t *testing.T) {
	root, deps := reapProject(t, nil, true)
	calls := 0
	inner := deps.ReapEnv
	deps.ReapEnv = func(ctx context.Context, r string) (round.Env, reap.HostOps) {
		e, ops := inner(ctx, r)
		e.Snapshot = func(context.Context) ([]host.Agent, error) {
			calls++
			if calls == 1 { // Find's read: no agent in old yet
				return nil, nil
			}
			return []host.Agent{{Tab: "w3:t1", Name: "late", Cwd: filepath.Join(root, ".worktrees", "old"), Status: host.AgentStatus{State: "working"}}}, nil
		}
		return e, ops
	}
	code, out, _ := rotaInWith(t, deps, root, "--json", "reap", "--apply", "--kind", "worktree")
	d := data(t, out)
	if code == 0 || len(d["failed"].([]any)) == 0 {
		t.Fatalf("apply = %d %v", code, d)
	}
	if _, err := os.Stat(filepath.Join(root, ".worktrees", "old")); err != nil {
		t.Fatal("worktree with a late agent was removed")
	}
}

// A long preview is not silent: each slow step is named on stderr (#4287).
func TestReapPrintsProgressOnStderr(t *testing.T) {
	root, deps := reapProject(t, nil, true)
	sys := t.TempDir()
	deps.TempDir = func() string { return sys }
	if err := os.MkdirAll(filepath.Join(sys, "rota-smoke.old"), 0o755); err != nil {
		t.Fatal(err)
	}
	deps.ProcessUses = func() ([]reap.ProcUse, error) { return nil, nil }
	code, out, errOut := rotaInWith(t, deps, root, "--json", "reap", "--kind", "tmp,systmp")
	data(t, out) // stdout stays one JSON envelope
	if code != 0 {
		t.Fatalf("preview = %d %s", code, errOut)
	}
	for _, want := range []string{"walking the system temp dir", "reading the process table"} {
		if !strings.Contains(errOut, "rota reap: "+want) {
			t.Errorf("stderr lacks %q: %q", want, errOut)
		}
		if strings.Contains(out, want) {
			t.Errorf("progress leaked to stdout: %q", out)
		}
	}
}
