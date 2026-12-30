package cli

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/l4ci/rota/internal/config"
	"github.com/l4ci/rota/internal/gittest"
	"github.com/l4ci/rota/internal/tracker"
	"github.com/l4ci/rota/internal/worker"
)

func writeLocalConfig(t *testing.T, root, body string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(root, ".rota", "config.local.json"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

// supportProject is a tracker project whose config.local.json makes this
// machine the support machine.
func supportProject(t *testing.T) string {
	t.Helper()
	root := trackerProject(t, `{"issues":{"source":"github"},"round":{"support":"mac"}}`+"\n")
	writeLocalConfig(t, root, `{"round":{"role":"support"}}`+"\n")
	return root
}

func TestSupportRoleConfigSetWritesLocal(t *testing.T) {
	root := trackerProject(t, `{"issues":{"source":"github"}}`+"\n")
	code, env, stderr := rotaRun(t, "--json", "-C", root, "config", "set", "round.role", "support")
	if code != ExitOK {
		t.Fatalf("exit %d: %s", code, stderr)
	}
	if got := envObj(env, "data")["scope"]; got != "local" {
		t.Errorf("scope = %v", got)
	}
	local, _ := os.ReadFile(filepath.Join(root, ".rota", "config.local.json"))
	if !strings.Contains(string(local), `"role": "support"`) {
		t.Errorf("config.local.json = %s", local)
	}
	tracked, _ := os.ReadFile(filepath.Join(root, ".rota", "config.json"))
	if strings.Contains(string(tracked), "role") {
		t.Errorf("config.json holds role: %s", tracked)
	}
	code, _, _ = rotaRun(t, "--json", "-C", root, "config", "set", "round.role", "main")
	if code != ExitOK {
		t.Fatalf("set main: exit %d", code)
	}
}

func TestRoleInTrackedConfigRefused(t *testing.T) {
	root := trackerProject(t, `{"round":{"role":"support","support":"mac"}}`+"\n")
	code, env, _ := rotaRun(t, "--json", "-C", root, "round", "status")
	if code != ExitRefused {
		t.Fatalf("exit %d, want %d: %v", code, ExitRefused, env)
	}
	if got := envObj(env, "data")["blockedBy"]; got != "config" {
		t.Errorf("blockedBy = %v", got)
	}
	hint, _ := envObj(env, "error")["hint"].(string)
	if !strings.Contains(hint, "config.local.json") {
		t.Errorf("hint = %q", hint)
	}
	// config and migrate verbs stay usable so the user can fix it.
	if code, _, _ := rotaRun(t, "--json", "-C", root, "config", "show"); code == ExitRefused {
		t.Error("config show refused over tracked round.role")
	}
}

func TestSupportFileModeRefused(t *testing.T) {
	root := trackerProject(t, "") // file backend
	for _, kv := range [][]string{{"round.support", "mac"}, {"round.role", "support"}} {
		code, env, _ := rotaRun(t, "--json", "-C", root, "config", "set", kv[0], kv[1])
		if code != ExitRefused {
			t.Fatalf("%v: exit %d: %v", kv, code, env)
		}
		if got := envObj(env, "data")["blockedBy"]; got != "backend" {
			t.Errorf("%v: blockedBy = %v", kv, got)
		}
		hint, _ := envObj(env, "error")["hint"].(string)
		if !strings.Contains(hint, "issues.source") {
			t.Errorf("%v: hint = %q", kv, hint)
		}
	}
	// The defaults stay settable in file mode.
	if code, _, _ := rotaRun(t, "--json", "-C", root, "config", "set", "round.role", "main"); code != ExitOK {
		t.Errorf("set round.role main in file mode: exit %d", code)
	}
	for _, cfg := range []string{
		`{"round":{"support":"mac"}}`,
		`{}`,
	} {
		root := trackerProject(t, cfg+"\n")
		if cfg == `{}` {
			writeLocalConfig(t, root, `{"round":{"role":"support"}}`+"\n")
		}
		code, env, _ := rotaRun(t, "--json", "-C", root, "round", "start")
		if code != ExitRefused {
			t.Fatalf("%s: exit %d: %v", cfg, code, env)
		}
		want := "backend"
		if cfg == `{}` {
			want = "config"
		} // An unnamed support role refuses before round setup.
		if got := envObj(env, "data")["blockedBy"]; got != want {
			t.Errorf("%s: blockedBy = %v, want %s", cfg, got, want)
		}
	}
}

func TestRoundStartSupportNeedsName(t *testing.T) {
	root := trackerProject(t, `{"issues":{"source":"github"}}`+"\n")
	writeLocalConfig(t, root, `{"round":{"role":"support"}}`+"\n")
	code, env, _ := rotaRun(t, "--json", "-C", root, "round", "start")
	if code != ExitRefused {
		t.Fatalf("exit %d: %v", code, env)
	}
	if got := envObj(env, "data")["blockedBy"]; got != "config" {
		t.Errorf("blockedBy = %v", got)
	}
	hint, _ := envObj(env, "error")["hint"].(string)
	if !strings.Contains(hint, "set round.support to this machine's name") {
		t.Errorf("hint = %q", hint)
	}
}

// The hint of a refused config unset names a command that works on a
// support machine: only --local does.
func TestSupportRoleConfigUnsetHintNamesLocal(t *testing.T) {
	root := supportProject(t)
	code, env, _ := rotaRun(t, "--json", "-C", root, "config", "unset", "round.role")
	if code != ExitRefused {
		t.Fatalf("exit %d: %v", code, env)
	}
	hint, _ := envObj(env, "error")["hint"].(string)
	if !strings.Contains(hint, "config unset --local round.role") {
		t.Fatalf("hint = %q", hint)
	}
	if code, env, _ = rotaRun(t, "--json", "-C", root, "config", "unset", "--local", "round.role"); code != ExitOK {
		t.Fatalf("the hinted command: exit %d: %v", code, env)
	}
}

func TestSupportRoleFencesWorkerGate(t *testing.T) {
	root := supportProject(t)
	code, env, _ := rotaRun(t, "--json", "-C", root, "worker", "gate", "ben")
	if code != ExitRefused {
		t.Fatalf("exit %d: %v", code, env)
	}
	data := envObj(env, "data")
	if data["blockedBy"] != "role" || data["role"] != "support" || data["changed"] != false {
		t.Errorf("data = %v", data)
	}
	e := envObj(env, "error")
	msg, _ := e["message"].(string)
	if !strings.Contains(msg, "rota worker gate is refused on a support machine (round.role support)") {
		t.Errorf("message = %q", msg)
	}
	hint, _ := e["hint"].(string)
	if !strings.Contains(hint, "unset round.role in .rota/config.local.json") {
		t.Errorf("hint = %q", hint)
	}
}

func TestMainRoleDoesNotHitSupportFence(t *testing.T) {
	root := trackerProject(t, "")
	_, env, _ := rotaRun(t, "--json", "-C", root, "worker", "gate", "ben")
	if got := envObj(env, "data")["blockedBy"]; got == "role" {
		t.Errorf("worker gate hit the support fence with no role set: %v", env)
	}
}

// An unrelated bad round.* key must not open the fence: it reads round.role alone.
func TestSupportFenceIgnoresUnrelatedBadKey(t *testing.T) {
	root := trackerProject(t, `{"issues":{"source":"github"},"round":{"support":"mac","scope":"nonsense"}}`+"\n")
	writeLocalConfig(t, root, `{"round":{"role":"support"}}`+"\n")
	code, env, _ := rotaRun(t, "--json", "-C", root, "worker", "gate", "ben")
	if code != ExitRefused {
		t.Fatalf("exit %d, want %d: %v", code, ExitRefused, env)
	}
	if got := envObj(env, "data")["blockedBy"]; got != "role" {
		t.Errorf("blockedBy = %v", got)
	}
}

// A round.role that cannot be read refuses a fenced verb instead of running it.
func TestSupportFenceRefusesUnreadableRole(t *testing.T) {
	root := trackerProject(t, `{"issues":{"source":"github"},"round":{"support":"mac"}}`+"\n")
	writeLocalConfig(t, root, `{"round":{"role":"helper"}}`+"\n")
	code, env, _ := rotaRun(t, "--json", "-C", root, "worker", "gate", "ben")
	if code != ExitRefused {
		t.Fatalf("exit %d, want %d: %v", code, ExitRefused, env)
	}
	if got := envObj(env, "data")["blockedBy"]; got != "config" {
		t.Errorf("blockedBy = %v", got)
	}
	hint, _ := envObj(env, "error")["hint"].(string)
	if !strings.Contains(hint, "round.role") {
		t.Errorf("hint = %q", hint)
	}
}

// On support, config set refuses a tracked key and allows round.role and --global.
func TestSupportConfigSetTrackedKeyRefused(t *testing.T) {
	root := supportProject(t)
	code, env, _ := rotaRun(t, "--json", "-C", root, "config", "set", "round.maxBounces", "5")
	if code != ExitRefused {
		t.Fatalf("tracked key: exit %d, want %d: %v", code, ExitRefused, env)
	}
	if got := envObj(env, "data")["blockedBy"]; got != "role" {
		t.Errorf("blockedBy = %v", got)
	}
	if code, env, _ := rotaRun(t, "--json", "-C", root, "config", "set", "round.role", "support"); code != ExitOK {
		t.Errorf("round.role: exit %d: %v", code, env)
	}
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	if code, env, _ := rotaRun(t, "--json", "-C", root, "config", "set", "--global", "round.maxBounces", "5"); code != ExitOK {
		t.Errorf("--global: exit %d: %v", code, env)
	}
}

// A config.local.json that does not decode must not read as role main: the
// fence stops instead of opening, with exit 5 for the user's file (#2924).
func TestSupportFenceRefusesMalformedLocalConfig(t *testing.T) {
	root := trackerProject(t, `{"issues":{"source":"github"},"round":{"support":"mac"}}`+"\n")
	writeLocalConfig(t, root, `{"round":{"role":"support"`+"\n")
	code, env, _ := rotaRun(t, "--json", "-C", root, "worker", "gate", "ben")
	if code != ExitUnavailable {
		t.Fatalf("exit %d, want %d: %v", code, ExitUnavailable, env)
	}
	msg, _ := envObj(env, "error")["message"].(string)
	if !strings.Contains(msg, "config.local.json") {
		t.Errorf("message = %q", msg)
	}
}

// The role belongs to the machine, so the fence stands in a worker slot too,
// where the gitignored config.local.json does not exist.
func TestSupportFenceHoldsInLinkedWorktree(t *testing.T) {
	root := supportProject(t)
	gittest.Run(t, root, "init", "-q", "-b", "main")
	gittest.Run(t, root, "add", filepath.Join(".rota", "config.json"))
	gittest.Run(t, root, "commit", "-q", "-m", "config")
	wt := filepath.Join(root, ".worktrees", "ben")
	gittest.Run(t, root, "worktree", "add", "-q", "-b", "park/ben", wt)

	code, env, _ := rotaRun(t, "--json", "-C", wt, "test", "lock", "--", "true")
	if code != ExitRefused || envObj(env, "data")["blockedBy"] != "role" {
		t.Errorf("test lock: exit %d, want %d blocked by role: %v", code, ExitRefused, env)
	}
	if code, env, _ := rotaRun(t, "--json", "-C", wt, "config", "show", "round.role"); code != ExitOK {
		t.Errorf("config show: exit %d: %v", code, env)
	}
	defs, _ := setupSuggestions(&Ctx{Deps: testDeps()}, wt, wt, nil)
	if got := defs[config.RoundRoleKey]; got != "support" {
		t.Errorf("setup in the worktree starts from role %q, want support", got)
	}
	writeLocalConfig(t, root, `{"round":`)
	if code, env, _ := rotaRun(t, "--json", "-C", wt, "test", "lock", "--", "true"); code != ExitUnavailable {
		t.Errorf("malformed local config: exit %d, want %d: %v", code, ExitUnavailable, env)
	}
}

// #1598 AC-2: only main splits the work; the support side cannot offer.
func TestRoundSupportOfferRefusedOnSupport(t *testing.T) {
	root := supportProject(t)
	code, env, _ := rotaRun(t, "--json", "-C", root, "round", "support", "offer", "12")
	if code != ExitRefused {
		t.Fatalf("exit %d, want %d: %v", code, ExitRefused, env)
	}
	if got := envObj(env, "data")["blockedBy"]; got != "role" {
		t.Errorf("blockedBy = %v", got)
	}
}

// The work split needs a tracker: file mode refuses it (D3).
func TestRoundSupportOfferRefusedInFileMode(t *testing.T) {
	root := trackerProject(t, `{"round":{"support":"mac"}}`+"\n")
	code, env, _ := rotaRun(t, "--json", "-C", root, "round", "support", "offer", "B01")
	if code != ExitRefused {
		t.Fatalf("exit %d, want %d: %v", code, ExitRefused, env)
	}
	if got := envObj(env, "data")["blockedBy"]; got != "backend" {
		t.Errorf("blockedBy = %v", got)
	}
}

func TestRoundSupportOfferUsage(t *testing.T) {
	root := trackerProject(t, `{"issues":{"source":"github"},"round":{"support":"mac"}}`+"\n")
	if code, env, _ := rotaRun(t, "--json", "-C", root, "round", "support", "offer"); code != ExitUsage {
		t.Errorf("no IDs: exit %d: %v", code, env)
	}
}

type noTrustIssues struct{}

func (noTrustIssues) Comments(context.Context, tracker.IssueKey) ([]tracker.Comment, error) {
	return nil, nil
}
func (noTrustIssues) AddComment(context.Context, tracker.IssueKey, string) (string, error) {
	return "1", nil
}
func (noTrustIssues) DeleteComment(context.Context, tracker.IssueKey, string) error { return nil }

// A forge that cannot say who has write access (GitLab) cannot back a support
// round: round start refuses with blockedBy forge and names GitHub.
func TestRoundStartSupportNeedsPushTrust(t *testing.T) {
	root := trackerProject(t, `{"issues":{"source":"gitlab"},"round":{"support":"mac"}}`+"\n")
	deps := testDeps()
	deps.WorkerEnv = func() worker.Env {
		return worker.Env{IssueComments: func(string, tracker.Settings) (worker.IssueComments, error) { return noTrustIssues{}, nil }}
	}
	code, env, _ := rotaRunWith(t, deps, "--json", "-C", root, "round", "start")
	if code != ExitRefused {
		t.Fatalf("exit %d: %v", code, env)
	}
	if got := envObj(env, "data")["blockedBy"]; got != "forge" {
		t.Errorf("blockedBy = %v", got)
	}
	hint, _ := envObj(env, "error")["hint"].(string)
	if !strings.Contains(hint, "GitHub") {
		t.Errorf("hint = %q", hint)
	}
}

// Any BounceStore failure other than a missing push trust stops round start
// instead of surfacing later.
func TestRoundStartSupportSurfacesStoreError(t *testing.T) {
	root := trackerProject(t, `{"issues":{"source":"github"},"round":{"support":"mac"}}`+"\n")
	deps := testDeps()
	deps.WorkerEnv = func() worker.Env {
		return worker.Env{IssueComments: func(string, tracker.Settings) (worker.IssueComments, error) {
			return nil, errors.New("tracker unreachable")
		}}
	}
	code, env, stderr := rotaRunWith(t, deps, "--json", "-C", root, "round", "start")
	if code == ExitOK || !strings.Contains(stderr+fmt.Sprint(env), "tracker unreachable") {
		t.Fatalf("exit %d: %v %s", code, env, stderr)
	}
}

// A verb registered without a fence class is refused on a support machine
// (fail closed) and runs on main: the gate walks the tree, so the class a verb
// declares on its Command is all it needs.
func TestUnclassifiedVerbRefusedOnSupport(t *testing.T) {
	ran := func(*Ctx, []string) (Result, error) { return Result{}, nil }
	tree := &Command{Name: "rota", Subs: []*Command{
		{Name: "grp", Subs: []*Command{
			{Name: "new", Verb: noFlags(ran)},
			{Name: "ok", Fence: fenceAllowed, Verb: noFlags(ran)},
		}},
	}}
	support := supportProject(t)
	main := trackerProject(t, `{"issues":{"source":"github"}}`+"\n")
	gate := func(dir, path string) error {
		wd, _ := os.Getwd()
		defer os.Chdir(wd) // -C chdirs the process; later tests need a live cwd
		var out, errb bytes.Buffer
		code := run(tree, testDeps(), append([]string{"-C", dir}, strings.Fields(path)[1:]...), strings.NewReader(""), &out, &errb)
		if code != ExitOK {
			return fmt.Errorf("exit %d: %s", code, errb.String())
		}
		return nil
	}
	if err := gate(support, "rota grp new"); err == nil {
		t.Error("unclassified verb ran on a support machine")
	}
	if err := gate(support, "rota grp ok"); err != nil {
		t.Errorf("classified verb refused on support: %v", err)
	}
	if err := gate(main, "rota grp new"); err != nil {
		t.Errorf("unclassified verb refused on main: %v", err)
	}
}
