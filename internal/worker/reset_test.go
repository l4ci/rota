package worker

import (
	"context"
	"errors"
	"github.com/l4ci/rota/internal/exitcode"
	"github.com/l4ci/rota/internal/git"
	"github.com/l4ci/rota/internal/gittest"
	"github.com/l4ci/rota/internal/golden"
	"github.com/l4ci/rota/internal/tracker"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// slotProject builds a project with one initialised slot.
func slotProject(t *testing.T) string {
	t.Helper()
	b := gittest.Project(t, `{}`)
	if _, err := goInit(t, b, InitOpts{Slots: 1, Base: "main"}); err != nil {
		t.Fatal(err)
	}
	return b
}

func wt(d string) string { return filepath.Join(d, ".worktrees", "w1") }

func commitIn(t *testing.T, dir, file string) {
	t.Helper()
	os.WriteFile(filepath.Join(dir, file), []byte(file+"\n"), 0o644)
	gittest.Run(t, dir, "add", file)
	gittest.Run(t, dir, "commit", "-q", "-m", "add "+file)
}

func TestResetCleanSlotCutsTaskBranch(t *testing.T) {
	b := slotProject(t)
	res, err := Env{Config: diskConfig}.Reset(b, "w1", "T-7/Fix Me", false)
	if err != nil {
		t.Fatal(err)
	}
	golden.Check(t, map[string]any{"config": `{}`, "pool": "init --slots 1 --base main", "argv": "reset --slot w1 --task 'T-7/Fix Me'"}, map[string]string{"workers.json": registry(t, b)})
	if res.Branch != "rota-worker/w1-t-7-fix-me" || !res.Changed || !res.Clean || res.Retained {
		t.Errorf("%+v", res)
	}
	if want := gittest.Run(t, b, "rev-parse", "--short", "main"); res.SHA != want {
		t.Errorf("sha = %s, want %s", res.SHA, want)
	}
	if got := gittest.Run(t, wt(b), "symbolic-ref", "--short", "HEAD"); got != "rota-worker/w1-t-7-fix-me" {
		t.Errorf("worktree on %s", got)
	}
	if out := gittest.Run(t, b, "branch", "--list", "rota-worker/w1"); out != "" {
		t.Errorf("old per-task branch not dropped: %s", out)
	}
}

func TestResetCheckOnlyChangesNothing(t *testing.T) {
	b := slotProject(t)
	before := registry(t, b)
	res, err := Env{Config: diskConfig}.Reset(b, "w1", "T1", true)
	if err != nil || !res.Clean || res.Changed || res.Branch != "" || res.SHA != "" {
		t.Fatalf("%+v %v", res, err)
	}
	mustEqual(t, "registry", before, registry(t, b))
	if got := gittest.Run(t, wt(b), "symbolic-ref", "--short", "HEAD"); got != "rota-worker/w1" {
		t.Errorf("--check-only moved the worktree to %s", got)
	}
}

func TestResetRefusesDirtyWorktree(t *testing.T) {
	b := slotProject(t)
	os.WriteFile(filepath.Join(wt(b), "untracked.txt"), []byte("x"), 0o644)
	before := registry(t, b)
	res, err := Env{Config: diskConfig}.Reset(b, "w1", "T2", false)
	we, ok := err.(*exitcode.Error)
	if !ok || we.Exit != exitcode.ExitRefused || !strings.Contains(we.Message, "REFUSED w1 — uncommitted changes") {
		t.Fatalf("err = %v", err)
	}
	if res.Clean || res.Changed || len(res.Dirty) != 1 || res.Dirty[0] != "?? untracked.txt" || len(res.Unmerged) != 0 {
		t.Errorf("%+v", res)
	}
	for _, want := range []string{"removes the slot, its worktree and its branch", "rota worker pool init --slots <n> --base main"} {
		if !strings.Contains(we.Message, want) {
			t.Errorf("dirty refusal lacks %q: %s", want, we.Message)
		}
	}
	if rd, _ := we.Data.(ResetResult); rd.Dirty == nil {
		t.Errorf("failure data missing: %#v", we.Data)
	}
	mustEqual(t, "registry", before, registry(t, b))
	// the same refusal is exit 1 under --check-only
	_, err = Env{Config: diskConfig}.Reset(b, "w1", "T2", true)
	if we, ok := err.(*exitcode.Error); !ok || we.Exit != exitcode.ExitFailed {
		t.Errorf("--check-only err = %v", err)
	}
}

func TestResetRefusesUnmergedCommits(t *testing.T) {
	b := slotProject(t)
	commitIn(t, wt(b), "work.txt")
	res, err := Env{Config: diskConfig}.Reset(b, "w1", "T3", false)
	we, ok := err.(*exitcode.Error)
	if !ok || we.Exit != exitcode.ExitRefused || !strings.Contains(we.Message, "REFUSED w1 — 1 commit(s) not on main") {
		t.Fatalf("err = %v", err)
	}
	for _, want := range []string{"removes the slot, its worktree and its branch", "rota worker pool init --slots <n> --base main"} {
		if !strings.Contains(we.Message, want) {
			t.Errorf("unmerged refusal lacks %q: %s", want, we.Message)
		}
	}
	if len(res.Unmerged) != 1 || !strings.HasSuffix(res.Unmerged[0], " add work.txt") || len(res.Dirty) != 0 {
		t.Errorf("%+v", res)
	}
}

// git cherry compares by patch: a cherry-picked merge counts as merged.
func TestResetTreatsACherryPickedCommitAsMerged(t *testing.T) {
	b := slotProject(t)
	commitIn(t, wt(b), "work.txt")
	sha := gittest.Run(t, wt(b), "rev-parse", "HEAD")
	gittest.Run(t, b, "cherry-pick", sha)
	res, err := Env{Config: diskConfig}.Reset(b, "w1", "", true)
	if err != nil || !res.Clean {
		t.Errorf("%+v %v", res, err)
	}
}

func TestResetRetryKeepsTheTasksOwnWork(t *testing.T) {
	b := slotProject(t)
	if _, err := (Env{Config: diskConfig}).Reset(b, "w1", "T4", false); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(wt(b), "wip.txt"), []byte("wip"), 0o644)
	// dispatch records the task on the slot; the guard compares against it
	raw, _ := os.ReadFile(RegistryPath(b))
	os.WriteFile(RegistryPath(b), []byte(strings.Replace(string(raw), `"task": null`, `"task": "T4"`, 1)), 0o644)
	before := registry(t, b)
	res, err := Env{Config: diskConfig}.Reset(b, "w1", "T4", false)
	if err != nil || !res.Retained || res.Changed || res.Clean || res.Branch != "rota-worker/w1-t4" {
		t.Fatalf("%+v %v", res, err)
	}
	mustEqual(t, "registry", before, registry(t, b))
	golden.Check(t, map[string]any{"config": `{}`, "pool": "init --slots 1 --base main",
		"steps": []string{"reset --slot w1 --task T4", "write wip.txt in w1, record task T4 on the slot", "reset --slot w1 --task T4"}}, map[string]string{"workers.json": registry(t, b)})
	if _, err := os.Stat(filepath.Join(wt(b), "wip.txt")); err != nil {
		t.Error("the WIP was dropped")
	}
	// a DIFFERENT task on the same dirty slot is still refused
	if _, err := (Env{Config: diskConfig}).Reset(b, "w1", "T5", false); err == nil {
		t.Error("a new task must not inherit the last task's WIP")
	}
}

func TestResetResolutionFailures(t *testing.T) {
	dir := gittest.Project(t, `{}`)
	exit := func(err error) int {
		if we, ok := err.(*exitcode.Error); ok {
			return we.Exit
		}
		return -1
	}
	_, err := Env{Config: diskConfig}.Reset(dir, "w1", "", false)
	if exit(err) != exitcode.ExitResolution || !strings.Contains(err.Error(), "no worker pool") {
		t.Errorf("no registry: %v", err)
	}
	goInit(t, dir, InitOpts{Slots: 1, Base: "main"})
	if _, err = (Env{Config: diskConfig}).Reset(dir, "w9", "", false); exit(err) != exitcode.ExitResolution || !strings.Contains(err.Error(), "slot 'w9' is not in the pool") {
		t.Errorf("unknown slot: %v", err)
	}
	gittest.Run(t, dir, "branch", "-m", "main", "trunk")
	if _, err = (Env{Config: diskConfig}).Reset(dir, "w1", "", false); exit(err) != exitcode.ExitResolution || !strings.Contains(err.Error(), "base 'main' does not exist") {
		t.Errorf("missing base: %v", err)
	}
	os.RemoveAll(wt(dir))
	if _, err = (Env{Config: diskConfig}).Reset(dir, "w1", "", false); exit(err) != exitcode.ExitResolution || !strings.Contains(err.Error(), "worktree missing") {
		t.Errorf("missing worktree: %v", err)
	}
}

func TestBranchFor(t *testing.T) {
	for _, c := range []struct{ task, want string }{
		{"", "rota-worker/w1"},
		{"T-7", "rota-worker/w1-t-7"},
		{"F42 Add/Thing", "rota-worker/w1-f42-add-thing"},
		{"a.b_c-d", "rota-worker/w1-a.b_c-d"},
		{"ä", "rota-worker/w1---"}, // tr works bytewise: two bytes, two dashes
	} {
		if got := BranchFor("w1", c.task); got != c.want {
			t.Errorf("BranchFor(%q) = %q, want %q", c.task, got, c.want)
		}
	}
}

func TestBranchForMatchesTr(t *testing.T) {
	for _, task := range []string{"B07", "Fix: login (v2)", "x\ty", "ÄÖ-1"} {
		old := sh(t, t.TempDir(), "bash", "-c", `printf '%s' "$1" | tr '[:upper:]' '[:lower:]' | tr -c 'a-z0-9._\n-' '-'`, "_", task)
		if got := BranchFor("w1", task); got != "rota-worker/w1-"+old {
			t.Errorf("BranchFor(%q) = %q, tr gives %q", task, got, old)
		}
	}
}

// A git call that fails must not read as "clean": the reset would then switch
// -C over unpushed commits. The retired shell helper aborted here under set -e.
func TestResetTreatsAFailingGitAsUnavailableNotClean(t *testing.T) {
	for _, failing := range []string{"status", "cherry"} {
		b := slotProject(t)
		commitIn(t, wt(b), "unpushed.txt")
		before := registry(t, b)
		e := Env{Config: diskConfig, Git: func(ctx context.Context, dir string, args ...string) (git.Result, error) {
			if len(args) > 0 && args[0] == failing {
				return git.Result{Stderr: "fatal: boom", ExitCode: 128}, nil
			}
			return git.Exec(ctx, dir, args...)
		}}
		for _, checkOnly := range []bool{true, false} {
			res, err := e.Reset(b, "w1", "T9", checkOnly)
			we, ok := err.(*exitcode.Error)
			if !ok || we.Exit != exitcode.ExitUnavailable || !strings.Contains(we.Message, "git "+failing) || res.Clean || res.Changed {
				t.Errorf("%s checkOnly=%v: %+v %v", failing, checkOnly, res, err)
			}
		}
		if got := gittest.Run(t, wt(b), "symbolic-ref", "--short", "HEAD"); got != "rota-worker/w1" {
			t.Errorf("%s: the worktree was switched to %s", failing, got)
		}
		mustEqual(t, "registry", before, registry(t, b))
		if _, err := os.Stat(filepath.Join(wt(b), "unpushed.txt")); err != nil {
			t.Errorf("%s: unpushed work lost", failing)
		}
	}
	// a git that cannot run at all (code 127) is the same
	e := Env{Config: diskConfig, Git: func(context.Context, string, ...string) (git.Result, error) {
		return git.Result{}, os.ErrNotExist
	}}
	b := slotProject(t)
	if _, err := e.Reset(b, "w1", "", false); err == nil {
		t.Error("an unrunnable git must fail the reset")
	}
}

func TestExecGitHonoursCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(bg)
	cancel()
	res, err := git.Exec(ctx, t.TempDir(), "status")
	if err == nil && res.ExitCode == 0 {
		t.Error("a cancelled context must stop git")
	}
}

// The gate matches git's English messages (CONFLICT), so git.Exec pins the
// locale whatever the caller has.
func TestExecGitRunsInTheCLocale(t *testing.T) {
	t.Setenv("LC_ALL", "de_DE.UTF-8")
	t.Setenv("LANGUAGE", "de")
	res, err := git.Exec(bg, t.TempDir(), "-c", "alias.loc=!echo $LC_ALL/$LANGUAGE", "loc")
	if err != nil || res.ExitCode != 0 || strings.TrimSpace(res.Stdout) != "C/C" {
		t.Errorf("%q %d %v", res.Stdout, res.ExitCode, err)
	}
}

// Contract: each unmerged entry is `<sha7> <subject>`.
func TestResetUnmergedEntriesAreSevenCharSHAAndSubject(t *testing.T) {
	b := slotProject(t)
	gittest.Run(t, b, "config", "core.abbrev", "12")
	commitIn(t, wt(b), "work.txt")
	res, err := Env{Config: diskConfig}.Reset(b, "w1", "T1", true)
	if err == nil || len(res.Unmerged) != 1 {
		t.Fatalf("%+v %v", res, err)
	}
	sha, subject, _ := strings.Cut(res.Unmerged[0], " ")
	if len(sha) != 7 || subject != "add work.txt" {
		t.Errorf("entry = %q", res.Unmerged[0])
	}
}

func TestResetToRefusesAnExternalSlot(t *testing.T) {
	b := slotProject(t)
	if _, err := UpdateSlot(b, "w1", func(s *Slot) { s.MarkExternal("12", "") }); err != nil {
		t.Fatal(err)
	}
	before := gittest.Run(t, wt(b), "symbolic-ref", "--short", "HEAD")
	for _, check := range []bool{true, false} {
		_, err := Env{Config: diskConfig}.ResetTo(b, "w1", "", "park/w1", check)
		var we *exitcode.Error
		if !errors.As(err, &we) || we.Exit != exitcode.ExitRefused {
			t.Fatalf("check=%v: want exit 4, got %v", check, err)
		}
		if bd, ok := we.Data.(BlockData); !ok || bd.BlockedBy != "external" {
			t.Errorf("check=%v: data = %#v", check, we.Data)
		}
	}
	if got := gittest.Run(t, wt(b), "symbolic-ref", "--short", "HEAD"); got != before {
		t.Errorf("worktree moved from %s to %s", before, got)
	}
}

// #1843: resetting a done slot whose PR merged ends the done state.
func TestResetParksADoneSlotWhoseRecordedPRIsMerged(t *testing.T) {
	b := slotProject(t)
	gittest.Run(t, b, "remote", "add", "origin", "https://github.com/o/r.git")
	if _, err := UpdateSlot(b, "w1", func(s *Slot) {
		s.SetPR("https://github.com/o/r/pull/9")
		_ = s.MarkState("done", "")
	}); err != nil {
		t.Fatal(err)
	}
	e := Env{Config: diskConfig}
	e.Forge = func(string, string, tracker.Settings) (Forge, error) { return stateForge{state: "MERGED"}, nil }
	realGit := git.Exec
	e.Git = func(ctx context.Context, d string, args ...string) (git.Result, error) {
		if len(args) >= 2 && args[0] == "remote" && args[1] == "get-url" {
			return git.Result{Stdout: "https://github.com/o/r.git\n"}, nil
		}
		return realGit(ctx, d, args...)
	}
	if _, err := e.Reset(b, "w1", "T-8", false); err != nil {
		t.Fatal(err)
	}
	reg, err := LoadRegistry(b)
	if err != nil {
		t.Fatal(err)
	}
	if s := reg.Slot("w1"); s.State() != "idle" || s.PR() != "" {
		t.Errorf("state %q pr %q, want idle and no PR", s.State(), s.PR())
	}
}

// rebindForge answers MERGED and, as it does, lets a concurrent assign re-bind
// the slot.
type rebindForge struct {
	Forge
	rebind func()
}

func (f rebindForge) PRView(context.Context, int) (tracker.PRInfo, error) {
	f.rebind()
	return tracker.PRInfo{State: "MERGED"}, nil
}

// #1843: an assign that re-binds the slot between the PR lookup and the write
// must not be wiped by the done-state reset.
func TestResetKeepsASlotReboundDuringTheLookup(t *testing.T) {
	b := slotProject(t)
	gittest.Run(t, b, "remote", "add", "origin", "https://github.com/o/r.git")
	if _, err := UpdateSlot(b, "w1", func(s *Slot) {
		s.SetPR("https://github.com/o/r/pull/9")
		_ = s.MarkState("done", "")
	}); err != nil {
		t.Fatal(err)
	}
	e := Env{Config: diskConfig}
	e.Forge = func(string, string, tracker.Settings) (Forge, error) {
		return rebindForge{rebind: func() {
			if _, err := UpdateSlot(b, "w1", func(s *Slot) {
				s.SetPR("https://github.com/o/r/pull/10")
				_ = s.MarkState("busy", "")
			}); err != nil {
				t.Error(err)
			}
		}}, nil
	}
	realGit := git.Exec
	e.Git = func(ctx context.Context, d string, args ...string) (git.Result, error) {
		if len(args) >= 2 && args[0] == "remote" && args[1] == "get-url" {
			return git.Result{Stdout: "https://github.com/o/r.git\n"}, nil
		}
		return realGit(ctx, d, args...)
	}
	if _, err := e.Reset(b, "w1", "T-8", false); err != nil {
		t.Fatal(err)
	}
	reg, err := LoadRegistry(b)
	if err != nil {
		t.Fatal(err)
	}
	if s := reg.Slot("w1"); strings.ToLower(s.State()) != "busy" || s.PR() != "https://github.com/o/r/pull/10" {
		t.Errorf("state %q pr %q, want the re-bound busy slot on pull/10", s.State(), s.PR())
	}
}

// headForge answers a PR lookup with a state and head commit.
type headForge struct {
	Forge
	state, head string
}

func (f headForge) PRView(context.Context, int) (tracker.PRInfo, error) {
	return tracker.PRInfo{State: f.state, HeadSHA: f.head}, nil
}

func mergedPREnv(state, head string) Env {
	e := Env{Config: diskConfig}
	e.Forge = func(string, string, tracker.Settings) (Forge, error) { return headForge{state: state, head: head}, nil }
	realGit := git.Exec
	e.Git = func(ctx context.Context, d string, args ...string) (git.Result, error) {
		if len(args) >= 2 && args[0] == "remote" && args[1] == "get-url" {
			return git.Result{Stdout: "https://github.com/o/r.git\n"}, nil
		}
		return realGit(ctx, d, args...)
	}
	return e
}

// A squash merge leaves the slot's commits unmerged by patch (`git cherry`);
// the merged PR whose head is the slot's HEAD proves they landed.
func TestResetEndsDoneForASquashMergedPR(t *testing.T) {
	for _, tc := range []struct {
		name     string
		headSame bool
		wantErr  bool
	}{{"head is the PR head", true, false}, {"commits past the PR head", false, true}} {
		t.Run(tc.name, func(t *testing.T) {
			b := slotProject(t)
			gittest.Run(t, b, "remote", "add", "origin", "https://github.com/o/r.git")
			commitIn(t, wt(b), "work.txt")
			head := gittest.Run(t, wt(b), "rev-parse", "HEAD")
			if !tc.headSame {
				head = "0000000000000000000000000000000000000000"
			}
			if _, err := UpdateSlot(b, "w1", func(s *Slot) {
				s.SetPR("https://github.com/o/r/pull/9")
				_ = s.MarkState("done", "")
			}); err != nil {
				t.Fatal(err)
			}
			_, err := mergedPREnv("MERGED", head).Reset(b, "w1", "T-8", false)
			if (err != nil) != tc.wantErr {
				t.Fatalf("err = %v, want error %v", err, tc.wantErr)
			}
			s := LoadRegistryTolerant(b).Slot("w1")
			if done := IsDone(s.State()); done != tc.wantErr {
				t.Errorf("state %q: still done = %v, want %v", s.State(), done, tc.wantErr)
			}
		})
	}
}

// Ending done clears the binding the way Park does, not only the PR.
func TestResetDoneEndClearsTheTask(t *testing.T) {
	b := slotProject(t)
	gittest.Run(t, b, "remote", "add", "origin", "https://github.com/o/r.git")
	if _, err := UpdateSlot(b, "w1", func(s *Slot) {
		s.SetPR("https://github.com/o/r/pull/9")
		s.SetTask("T-7")
		s.SetClaimID("c1")
		_ = s.MarkState("done", "")
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := mergedPREnv("MERGED", "").Reset(b, "w1", "T-8", false); err != nil {
		t.Fatal(err)
	}
	if s := LoadRegistryTolerant(b).Slot("w1"); s.Task() != "" || s.ClaimID() != "" || s.PR() != "" {
		t.Errorf("task %q claim %q pr %q left on the idle slot", s.Task(), s.ClaimID(), s.PR())
	}
}

// A round's slots come back through `round start`: pool init would create w1..wN, not the reaped name.
func TestResetRefusalNamesRoundStartInARound(t *testing.T) {
	b := slotProject(t)
	os.WriteFile(filepath.Join(wt(b), "untracked.txt"), []byte("x"), 0o644)
	data, err := os.ReadFile(RegistryPath(b))
	if err != nil {
		t.Fatal(err)
	}
	patched := strings.Replace(string(data), "{", `{"slotCount": 1,`, 1)
	if err := os.WriteFile(RegistryPath(b), []byte(patched), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err = Env{Config: diskConfig}.Reset(b, "w1", "T2", false)
	we, ok := err.(*exitcode.Error)
	if !ok {
		t.Fatalf("err = %v", err)
	}
	for _, want := range []string{"removes the slot, its worktree and its branch", "rota round start"} {
		if !strings.Contains(we.Message, want) {
			t.Errorf("round refusal lacks %q: %s", want, we.Message)
		}
	}
	if strings.Contains(we.Message, "pool init") {
		t.Errorf("round refusal names pool init: %s", we.Message)
	}
}

// taskBranchProject is a slot project with a bare origin holding main.
func taskBranchProject(t *testing.T) (b, origin string) {
	t.Helper()
	b = slotProject(t)
	origin = gittest.TempDir(t)
	gittest.Run(t, origin, "init", "-q", "--bare")
	gittest.Run(t, b, "remote", "add", "origin", origin)
	gittest.Run(t, b, "push", "-q", "origin", "main")
	return b, origin
}

const taskBranch = "ag/7-fix"

func TestResetReusesATaskBranchPushedToOrigin(t *testing.T) {
	b, _ := taskBranchProject(t)
	gittest.Run(t, b, "switch", "-q", "-c", taskBranch, "main")
	commitIn(t, b, "earlier.txt")
	gittest.Run(t, b, "push", "-q", "origin", taskBranch)
	gittest.Run(t, b, "switch", "-q", "main")
	gittest.Run(t, b, "branch", "-q", "-D", taskBranch)
	if _, err := (Env{Config: diskConfig}).ResetTo(b, "w1", "7", taskBranch, false); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(wt(b), "earlier.txt")); err != nil {
		t.Errorf("earlier commit missing: %v", err)
	}
	if got := gittest.Run(t, wt(b), "rev-parse", "--abbrev-ref", taskBranch+"@{upstream}"); got != "origin/"+taskBranch {
		t.Errorf("upstream = %q", got)
	}
}

func TestResetKeepsALocalOnlyTaskBranchAheadOfTheBase(t *testing.T) {
	b, _ := taskBranchProject(t)
	gittest.Run(t, b, "switch", "-q", "-c", taskBranch, "main")
	commitIn(t, b, "local.txt")
	tip := gittest.Run(t, b, "rev-parse", taskBranch)
	gittest.Run(t, b, "switch", "-q", "main")
	if _, err := (Env{Config: diskConfig}).ResetTo(b, "w1", "7", taskBranch, false); err != nil {
		t.Fatal(err)
	}
	if got := gittest.Run(t, b, "rev-parse", taskBranch); got != tip {
		t.Errorf("branch moved to %s, want %s", got, tip)
	}
	if got := gittest.Run(t, wt(b), "symbolic-ref", "--short", "HEAD"); got != taskBranch {
		t.Errorf("worktree on %s", got)
	}
}

func TestResetRefusesADivergedTaskBranch(t *testing.T) {
	b, _ := taskBranchProject(t)
	gittest.Run(t, b, "switch", "-q", "-c", taskBranch, "main")
	commitIn(t, b, "pushed.txt")
	gittest.Run(t, b, "push", "-q", "origin", taskBranch)
	gittest.Run(t, b, "reset", "-q", "--hard", "main")
	commitIn(t, b, "other.txt")
	tip := gittest.Run(t, b, "rev-parse", taskBranch)
	gittest.Run(t, b, "switch", "-q", "main")
	_, err := (Env{Config: diskConfig}).ResetTo(b, "w1", "7", taskBranch, false)
	we, ok := err.(*exitcode.Error)
	if !ok || we.Exit != exitcode.ExitRefused || !strings.Contains(we.Message, taskBranch) {
		t.Fatalf("err = %v", err)
	}
	if got := gittest.Run(t, b, "rev-parse", taskBranch); got != tip {
		t.Errorf("branch was reset to %s", got)
	}
}

func TestResetStillCutsAMissingTaskBranchFromTheBase(t *testing.T) {
	b, _ := taskBranchProject(t)
	if _, err := (Env{Config: diskConfig}).ResetTo(b, "w1", "7", taskBranch, false); err != nil {
		t.Fatal(err)
	}
	if got, want := gittest.Run(t, wt(b), "rev-parse", "HEAD"), gittest.Run(t, b, "rev-parse", "main"); got != want {
		t.Errorf("HEAD = %s, want base %s", got, want)
	}
}

// milestoneProject is taskBranchProject plus origin/milestone/M02 cut from
// main's tip; a commit made afterwards lands on main only (activation, #4122).
func milestoneProject(t *testing.T) string {
	t.Helper()
	b, _ := taskBranchProject(t)
	gittest.Run(t, b, "push", "-q", "origin", "main:refs/heads/milestone/M02")
	gittest.Run(t, b, "fetch", "-q", "origin")
	return b
}

// A slot parked on main carries a commit that is on origin/main but not on the
// milestone branch it is reset onto: that commit is merged, not unmerged work.
func TestResetFromIgnoresCommitsOnThePlainBase(t *testing.T) {
	b := milestoneProject(t)
	commitIn(t, wt(b), "activation.txt")
	tip := gittest.Run(t, wt(b), "rev-parse", "HEAD")
	gittest.Run(t, b, "push", "-q", "origin", tip+":main")
	if _, err := (Env{Config: diskConfig}).ResetFrom(b, "w1", "", "park/w1", "origin/milestone/M02", false); err != nil {
		t.Fatalf("slot with a base-only commit refused: %v", err)
	}
}

// A slot routed to a milestone parks on its registered base: a commit that
// landed there only is not its work, one that landed nowhere still is.
func TestResetParksARoutedSlotOnItsRegisteredBase(t *testing.T) {
	b := milestoneProject(t)
	gittest.Run(t, b, "branch", "-q", "milestone/M02", "origin/milestone/M02")
	commitIn(t, wt(b), "activation.txt")
	tip := gittest.Run(t, wt(b), "rev-parse", "HEAD")
	gittest.Run(t, b, "push", "-q", "origin", tip+":main")
	if _, err := UpdateSlot(b, "w1", func(s *Slot) { s.RouteBase("milestone/M02") }); err != nil {
		t.Fatal(err)
	}
	if _, err := (Env{Config: diskConfig}).ResetTo(b, "w1", "", "park/w1", false); err != nil {
		t.Fatalf("slot with a base-only commit refused: %v", err)
	}
	if got := gittest.Run(t, wt(b), "rev-parse", "HEAD"); got != tip {
		t.Errorf("parked at %s, want the registered base %s", got, tip)
	}
	commitIn(t, wt(b), "mine.txt")
	_, err := (Env{Config: diskConfig}).ResetTo(b, "w1", "", "park/w1", false)
	if we, ok := err.(*exitcode.Error); !ok || we.Exit != exitcode.ExitRefused || !strings.Contains(we.Message, "add mine.txt") {
		t.Fatalf("unmerged work must refuse: %v", err)
	}
}

// A commit on neither the project base nor the milestone is still unmerged,
// and the refusal does not offer a reap that re-provisioning would undo.
func TestResetFromStillRefusesUnpushedWork(t *testing.T) {
	b := milestoneProject(t)
	commitIn(t, wt(b), "activation.txt")
	tip := gittest.Run(t, wt(b), "rev-parse", "HEAD")
	gittest.Run(t, b, "push", "-q", "origin", tip+":main")
	commitIn(t, wt(b), "mine.txt")
	_, err := (Env{Config: diskConfig}).ResetFrom(b, "w1", "", "park/w1", "origin/milestone/M02", false)
	we, ok := err.(*exitcode.Error)
	if !ok || we.Exit != exitcode.ExitRefused {
		t.Fatalf("err = %v", err)
	}
	if !strings.Contains(we.Message, "1 commit(s) not on origin/milestone/M02") || !strings.Contains(we.Message, "add mine.txt") || strings.Contains(we.Message, "add activation.txt") || strings.Contains(we.Message, "pool reap") || !strings.Contains(we.Message, "nor on the project base") {
		t.Errorf("message = %s", we.Message)
	}
}
