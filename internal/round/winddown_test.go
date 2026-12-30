package round

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/l4ci/rota/internal/exitcode"
	"github.com/l4ci/rota/internal/git"
	"github.com/l4ci/rota/internal/gittest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/l4ci/rota/internal/host"
	"github.com/l4ci/rota/internal/rotastate"
	"github.com/l4ci/rota/internal/roundlease"
	"github.com/l4ci/rota/internal/worker"
)

func (f *assignFixture) windDown(mod func(*WindDownOpts)) (WoundDown, error) {
	o := WindDownOpts{Settings: f.set}
	if mod != nil {
		mod(&o)
	}
	return f.env.WindDown(bg, f.root, f.be, o)
}

func (f *assignFixture) verifyWith(t *testing.T, cmds string) {
	t.Helper()
	cfg := `{"test":{"full":` + cmds + `}}`
	if err := os.WriteFile(filepath.Join(f.root, ".rota", "config.json"), []byte(cfg), 0o644); err != nil {
		t.Fatal(err)
	}
}

func outcomes(r WoundDown) map[string]string {
	m := map[string]string{}
	for _, s := range r.Slots {
		m[s.Name] = s.Outcome
	}
	return m
}

func TestWindDownParksReleasesAndSummarises(t *testing.T) {
	f := newAssignFixture(t)
	if _, err := f.assign("12", "ben", nil); err != nil {
		t.Fatal(err)
	}
	f.verifyWith(t, `["true"]`)
	res, err := f.windDown(nil)
	if err != nil {
		t.Fatal(err)
	}
	if res.Verdict != VerdictClean || !reflect.DeepEqual(res.Verified, []string{"true"}) || res.Lease != nil || res.Round != 1 {
		t.Fatalf("%+v", res)
	}
	if !reflect.DeepEqual(outcomes(res), map[string]string{"ben": OutcomeParked, "dana": OutcomeUnchanged}) {
		t.Fatalf("outcomes: %v", outcomes(res))
	}
	for _, s := range res.Slots {
		if s.Name == "ben" && s.Issue != "12" {
			t.Errorf("the summary keeps the issue the slot held: %+v", s)
		}
	}
	gres, _ := git.Exec(bg, filepath.Join(f.root, ".worktrees", "ben"), "symbolic-ref", "--short", "HEAD")
	out := gres.Stdout
	if got := out[:len(out)-1]; got != "park/ben" {
		t.Errorf("ben must be parked, on %q", got)
	}
	s := worker.LoadRegistryTolerant(f.root).Slot("ben")
	if s.Task() != "" || s.ClaimID() != "" || s.State() != "idle" {
		t.Errorf("a parked slot holds nothing: %v", s)
	}
	if _, held := f.be.claims["12"]; held {
		t.Error("the claim must be released")
	}
	if _, st, _ := f.env.ReadLease(bg, f.root); st != roundlease.None {
		t.Errorf("a clean wind-down releases the lease: %v", st)
	}
}

func TestWindDownClearsHandleSoReconcileSeesNoDeadTab(t *testing.T) {
	f := newAssignFixture(t)
	if _, err := f.assign("12", "ben", nil); err != nil {
		t.Fatal(err)
	}
	if worker.LoadRegistryTolerant(f.root).Slot("ben").Handle() == "" {
		t.Fatal("the fixture must dispatch ben into a tab")
	}
	f.verifyWith(t, `["true"]`)
	if _, err := f.windDown(nil); err != nil {
		t.Fatal(err)
	}
	if h := worker.LoadRegistryTolerant(f.root).Slot("ben").Handle(); h != "" {
		t.Errorf("a parked slot keeps no handle, got %q", h)
	}
	// The worker's tab closes after the round.
	f.env.Snapshot = func(context.Context) ([]host.Agent, error) { return nil, nil }
	rep, err := f.env.Status(bg, f.root)
	if err != nil {
		t.Fatal(err)
	}
	for _, fd := range rep.Findings {
		if fd.Kind == DeadTab {
			t.Errorf("reconcile after wind-down reports a dead-tab: %+v", fd)
		}
	}
}

func TestWindDownVerifyFailureKeepsTheLeaseButParks(t *testing.T) {
	f := newAssignFixture(t)
	if _, err := f.assign("12", "ben", nil); err != nil {
		t.Fatal(err)
	}
	f.verifyWith(t, `["true","exit 3"]`)
	res, err := f.windDown(nil)
	if err != nil {
		t.Fatal(err)
	}
	if res.Verdict != VerdictVerifyFailed || res.Lease == nil || !reflect.DeepEqual(res.Verified, []string{"true"}) {
		t.Fatalf("%+v", res)
	}
	if outcomes(res)["ben"] != OutcomeParked {
		t.Errorf("slots are parked whatever the verify said: %v", outcomes(res))
	}
	if _, st, _ := f.env.ReadLease(bg, f.root); st != roundlease.Live {
		t.Errorf("a red base keeps the lease: %v", st)
	}
}

func TestWindDownRefusesWhileASlotHoldsWork(t *testing.T) {
	f := newAssignFixture(t)
	if _, err := f.assign("12", "ben", nil); err != nil {
		t.Fatal(err)
	}
	wt := filepath.Join(f.root, ".worktrees", "ben")
	os.WriteFile(filepath.Join(wt, "wip.txt"), []byte("x"), 0o644)
	var killed []string
	f.wire(func(w *worker.Env) {
		w.NewHost = func(host.Kind) host.Host { return &killHost{hostFake: f.host, killed: &killed} }
	})
	res, err := f.windDown(nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(killed) != 0 || worker.LoadRegistryTolerant(f.root).Slot("ben").Handle() == "" {
		t.Errorf("a retained slot keeps its session and handle: killed %v", killed)
	}
	if res.Verdict != VerdictHoldsWork || !res.Retained || res.Lease == nil {
		t.Fatalf("%+v", res)
	}
	got := outcomes(res)
	if got["ben"] != OutcomeRetained || got["dana"] != OutcomeUnchanged {
		t.Fatalf("outcomes %v", got)
	}
	for _, s := range res.Slots {
		if s.Name == "ben" && len(s.Dirty) != 1 {
			t.Errorf("the dirty file is reported: %+v", s)
		}
	}
	if s := worker.LoadRegistryTolerant(f.root).Slot("ben"); s.Task() != "12" {
		t.Errorf("a retained slot keeps its task: %v", s)
	}
	if _, held := f.be.claims["12"]; !held {
		t.Error("a retained slot keeps its claim")
	}
	// Fix the slot and run again: now it completes.
	os.Remove(filepath.Join(wt, "wip.txt"))
	res, err = f.windDown(nil)
	if err != nil || res.Verdict != VerdictClean || outcomes(res)["ben"] != OutcomeParked {
		t.Fatalf("second run: %v %+v", err, res)
	}
}

func TestWindDownNeedsTheLeaseAndTheBase(t *testing.T) {
	f := newAssignFixture(t)
	var we *exitcode.Error
	if _, err := f.env.holder(999).WindDown(bg, f.root, f.be, WindDownOpts{Settings: f.set}); !errors.As(err, &we) || we.Exit != exitcode.ExitResolution {
		t.Fatalf("a process without the lease: %v", err)
	}
	f.verifyWith(t, `["true"]`)
	gittest.Run(t, f.root, "checkout", "-q", "-b", "side")
	if _, err := f.windDown(nil); !errors.As(err, &we) || we.Exit != exitcode.ExitResolution {
		t.Fatalf("the root must be on the base: %v", err)
	}
	if _, st, _ := f.env.ReadLease(bg, f.root); st != roundlease.Live {
		t.Errorf("a refusal keeps the lease: %v", st)
	}
	gittest.Run(t, f.root, "checkout", "-q", "main")
	// --no-verify needs neither commands nor the base.
	gittest.Run(t, f.root, "checkout", "-q", "side")
	res, err := f.windDown(func(o *WindDownOpts) { o.NoVerify = true })
	if err != nil || res.Verdict != VerdictClean || !res.VerifySkipped {
		t.Fatalf("no-verify: %v %+v", err, res)
	}
}

// A round started with --base verifies that branch, not the project's base.
func TestWindDownVerifiesTheRoundsRecordedBase(t *testing.T) {
	f := newAssignFixture(t)
	gittest.Run(t, f.root, "branch", "dev")
	o := startOpts("")
	o.Base = "dev"
	if _, err := f.env.Start(bg, f.root, o); err != nil {
		t.Fatal(err)
	}
	f.verifyWith(t, `["true"]`)
	var we *exitcode.Error
	if _, err := f.windDown(nil); !errors.As(err, &we) || we.Exit != exitcode.ExitResolution || !strings.Contains(we.Message, "not the base dev") {
		t.Fatalf("a root on main must be refused: %v", err)
	}
	gittest.Run(t, f.root, "checkout", "-q", "dev")
	f.env.BaseErr = "git.baseBranch gone" // --base bypasses the key
	res, err := f.windDown(nil)
	if err != nil || res.Base != "dev" || res.Verdict != VerdictClean || !reflect.DeepEqual(res.Verified, []string{"true"}) {
		t.Fatalf("on dev: %v %+v", err, res)
	}
}

// The registry keeps the last round's record after its lease is gone: a lease
// of another round, or one taken without a number, must not verify its base.
func TestWindDownIgnoresTheBaseOfAnotherRound(t *testing.T) {
	for name, round := range map[string]int{"unnumbered lease": 0, "later round": 2} {
		t.Run(name, func(t *testing.T) {
			f := newAssignFixture(t)
			gittest.Run(t, f.root, "branch", "dev")
			o := startOpts("")
			o.Base = "dev"
			if _, err := f.env.Start(bg, f.root, o); err != nil {
				t.Fatal(err)
			}
			cd, err := f.env.commonDir(bg, f.root)
			if err != nil {
				t.Fatal(err)
			}
			h := f.env.Lease.Discover(100, noEnv)
			if ok, err := f.env.Lease.Release(cd, h); err != nil || !ok {
				t.Fatalf("release: %v %v", ok, err)
			}
			if _, _, _, err := f.env.Lease.Acquire(cd, f.root, h, round); err != nil {
				t.Fatal(err)
			}
			f.verifyWith(t, `["true"]`)
			res, err := f.windDown(nil)
			if err != nil || res.Base != "main" || res.Verdict != VerdictClean {
				t.Fatalf("on main: %v %+v", err, res)
			}
		})
	}
}

func TestWindDownWithoutVerifyCommandsSaysSo(t *testing.T) {
	f := newAssignFixture(t)
	res, err := f.windDown(nil)
	if err != nil || res.Verdict != VerdictClean || !res.VerifySkipped || len(res.Warnings) == 0 {
		t.Fatalf("%v %+v", err, res)
	}
}

func TestWindDownEndsAParkedSlotsSession(t *testing.T) {
	f := newAssignFixture(t)
	if _, err := f.assign("12", "ben", nil); err != nil {
		t.Fatal(err)
	}
	var killed []string
	f.wire(func(w *worker.Env) {
		w.NewHost = func(host.Kind) host.Host { return &killHost{hostFake: f.host, killed: &killed} }
	})
	f.verifyWith(t, `["true"]`)
	if _, err := f.windDown(nil); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(killed, []string{"ben"}) {
		t.Errorf("wind-down kills the parked slot's session, once, and skips slots with no handle: %v", killed)
	}
}

type deadKillHost struct{ *hostFake }

func (deadKillHost) Kill(context.Context, string, string) error {
	return errors.New("close not proved")
}

func TestWindDownKeepsHandleWhenTheKillIsNotProved(t *testing.T) {
	f := newAssignFixture(t)
	if _, err := f.assign("12", "ben", nil); err != nil {
		t.Fatal(err)
	}
	f.wire(func(w *worker.Env) { w.NewHost = func(host.Kind) host.Host { return deadKillHost{f.host} } })
	f.verifyWith(t, `["true"]`)
	res, err := f.windDown(nil)
	if err != nil || res.Verdict != VerdictClean || outcomes(res)["ben"] != OutcomeParked {
		t.Fatalf("still parks: %v %+v", err, res)
	}
	if worker.LoadRegistryTolerant(f.root).Slot("ben").Handle() == "" {
		t.Error("an unproved kill keeps the handle")
	}
	found := false
	for _, w := range res.Warnings {
		found = found || strings.Contains(w, "SESSION-KEPT ben")
	}
	if !found {
		t.Errorf("warnings: %v", res.Warnings)
	}
}

// Wind-down shares the gate's runner: a cancelled verify returns while a
// grandchild still holds the output pipe.
func TestWindDownVerifyCancelReturnsWhileGrandchildHoldsPipe(t *testing.T) {
	f := newAssignFixture(t)
	f.verifyWith(t, `["sleep 30; sleep 30"]`)
	ctx, cancel := context.WithTimeout(bg, 300*time.Millisecond)
	defer cancel()
	start := time.Now()
	res, err := f.env.WindDown(ctx, f.root, f.be, WindDownOpts{Settings: f.set})
	if time.Since(start) > 10*time.Second {
		t.Fatalf("a cancelled wind-down verify hung for %v", time.Since(start))
	}
	if err == nil && res.Verdict != VerdictVerifyFailed {
		t.Errorf("verdict = %q, want %q", res.Verdict, VerdictVerifyFailed)
	}
}

// addExternal registers an adopted slot on a fresh branch and worktree.
func (f *assignFixture) addExternal(t *testing.T, name, branch, pr string) string {
	t.Helper()
	wt := filepath.Join(f.root, ".worktrees", name)
	gittest.Run(t, f.root, "worktree", "add", "-q", "-b", branch, wt, "main")
	if err := worker.RegisterExternal(f.root, name, branch, wt, "main", worker.IssueFromBranch(branch), pr); err != nil {
		t.Fatal(err)
	}
	return wt
}

func TestWindDownReleasesMergedExternalSlots(t *testing.T) {
	f := newAssignFixture(t)
	wt1 := f.addExternal(t, "ext-1", "codex/12-a", "https://github.com/o/r/pull/7")
	wt2 := f.addExternal(t, "ext-2", "codex/13-b", "https://github.com/o/r/pull/8")
	f.env.Forge = (&fakeRemote{states: map[int]string{7: "merged", 8: "open"}}).asForge()
	f.verifyWith(t, `["true"]`)
	res, err := f.windDown(nil)
	if err != nil {
		t.Fatal(err)
	}
	got := outcomes(res)
	if got["ext-1"] != OutcomeReleased || got["ext-2"] != OutcomeOpen {
		t.Fatalf("outcomes: %v", got)
	}
	reg := worker.LoadRegistryTolerant(f.root)
	if reg.Slot("ext-1") != nil || reg.Slot("ext-2") == nil {
		t.Errorf("registry after wind-down: ext-1=%v ext-2=%v", reg.Slot("ext-1"), reg.Slot("ext-2"))
	}
	for _, wt := range []string{wt1, wt2} {
		if _, err := os.Stat(wt); err != nil {
			t.Errorf("wind-down removed %s: %v", wt, err)
		}
	}
	if s := reg.Slot("ext-2"); s.Branch() != "codex/13-b" || s.Task() != "13" {
		t.Errorf("an open external slot must not be parked: %v", s)
	}
}

func TestWindDownLeavesExternalSlotsAloneWhenStatusIsUnreadable(t *testing.T) {
	f := newAssignFixture(t)
	f.addExternal(t, "ext-1", "codex/12-a", "https://github.com/o/r/pull/7")
	f.env.Forge = nil // PR state unreadable: nothing proves a merge
	f.verifyWith(t, `["true"]`)
	res, err := f.windDown(nil)
	if err != nil {
		t.Fatal(err)
	}
	if outcomes(res)["ext-1"] == OutcomeReleased || worker.LoadRegistryTolerant(f.root).Slot("ext-1") == nil {
		t.Errorf("released without proof of a merge: %v", outcomes(res))
	}
}

// A bad round.* key refuses the wind-down with a usage error before anything
// is parked or released, instead of losing the merge evidence silently.
func TestWindDownRefusesOnInvalidRoundConfig(t *testing.T) {
	f := newAssignFixture(t)
	if _, err := f.assign("12", "ben", nil); err != nil {
		t.Fatal(err)
	}
	f.env.RoundErr = errors.New(`round.stallMinutes must be a number (got "soon")`)
	_, err := f.windDown(nil)
	var ee *exitcode.Error
	if !errors.As(err, &ee) || ee.Exit != exitcode.ExitUsage || !strings.Contains(ee.Message, "round.stallMinutes") {
		t.Fatalf("err = %v, want a usage error naming round.stallMinutes", err)
	}
	if s := worker.LoadRegistryTolerant(f.root).Slot("ben"); s.Task() == "" {
		t.Error("nothing may be parked before the refusal")
	}
	if _, st, _ := f.env.ReadLease(bg, f.root); st == roundlease.None {
		t.Error("the lease must be kept")
	}
}

func TestTierSidecarPaths(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, ".rota"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, ".rota", "repos.json"), []byte(`{"repos":[{"name":"web","path":"web"}]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		in   string
		want string
	}{
		{" M .rota/knowledge-tier.json\n", ".rota/knowledge-tier.json"},
		{" M .rota/knowledge-tier.json\n M .rota/knowledge/web/knowledge-tier.json\n", ".rota/knowledge-tier.json .rota/knowledge/web/knowledge-tier.json"},
		{" M .rota/knowledge-tier.json\n M internal/x.go\n", ""},
		{" M .rota/knowledge/unknown/knowledge-tier.json\n", ""},
		{" M internal/x.go\n", ""},
		{"", ""},
	} {
		if got := strings.Join(tierSidecarPaths(root, c.in), " "); got != c.want {
			t.Errorf("tierSidecarPaths(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

// A single-repo project has no .rota/knowledge/: the hint names only the
// sidecar that is dirty, so it runs as typed in bash and zsh.
func TestRequireBaseHintNamesDirtySidecarOnly(t *testing.T) {
	f := newAssignFixture(t)
	rel := filepath.Join(".rota", "knowledge-tier.json")
	abs := filepath.Join(f.root, rel)
	if err := os.WriteFile(abs, []byte("{}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, a := range [][]string{{"add", rel}, {"commit", "-m", "sidecar"}} {
		if res, err := f.env.Git(bg, f.root, a...); err != nil || res.ExitCode != 0 {
			t.Fatalf("git %v: %v %s", a, err, res.Stderr)
		}
	}
	if err := os.WriteFile(abs, []byte("{\"x\":1}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	err := f.env.requireBase(bg, f.root)
	var ee *exitcode.Error
	if !errors.As(err, &ee) || !strings.Contains(ee.Hint, "git add "+rel+" &&") || strings.Contains(ee.Hint, "*") {
		t.Fatalf("err = %v, want a hint naming only %s with no glob", err, rel)
	}
}

func TestWindDownWarnsOnBufferedHits(t *testing.T) {
	f := newAssignFixture(t)
	f.verifyWith(t, `["true"]`)
	if err := os.WriteFile(filepath.Join(f.root, ".rota", "knowledge-hits.jsonl"), []byte("{\"topic\":\"a\",\"title\":\"b\",\"date\":\"2026-01-01\"}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	res, err := f.windDown(nil)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.Join(res.Warnings, "\n"), "rota knowledge tier fold") {
		t.Errorf("warnings = %v, want one naming rota knowledge tier fold", res.Warnings)
	}
	if !strings.Contains(strings.Join(res.Warnings, "\n"), "commit .rota/knowledge-tier.json") {
		t.Errorf("warnings = %v, want the sidecar path to commit", res.Warnings)
	}
}

// An umbrella sub-repo buffer needs its own fold command: the bare verb folds
// the root scope only.
func TestWindDownNamesFoldPerScopeBuffer(t *testing.T) {
	f := newAssignFixture(t)
	f.verifyWith(t, `["true"]`)
	if err := os.WriteFile(filepath.Join(f.root, ".rota", "repos.json"), []byte(`{"repos":[{"name":"web","path":"web"}]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(f.root, ".rota", "knowledge", "web")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	hit := []byte("{\"topic\":\"a\",\"title\":\"b\",\"date\":\"2026-01-01\"}\n")
	if err := os.WriteFile(filepath.Join(dir, "knowledge-hits.jsonl"), hit, 0o644); err != nil {
		t.Fatal(err)
	}
	res, err := f.windDown(nil)
	if err != nil {
		t.Fatal(err)
	}
	w := strings.Join(res.Warnings, "\n")
	if !strings.Contains(w, "rota --repo web knowledge tier fold") || strings.Contains(w, "`rota knowledge tier fold`") {
		t.Errorf("warnings = %v, want only the sub-repo fold command", res.Warnings)
	}
	if !strings.Contains(w, "commit .rota/knowledge/web/knowledge-tier.json") {
		t.Errorf("warnings = %v, want the sub-repo sidecar path to commit", res.Warnings)
	}
}

func TestWindDownQuotesRegisteredScope(t *testing.T) {
	for _, c := range []struct {
		name, command, sidecar string
	}{
		{"my app", "rota --repo 'my app' knowledge tier fold", "'.rota/knowledge/my app/knowledge-tier.json'"},
		{"app'$(echo unsafe);", `rota --repo 'app'\''$(echo unsafe);' knowledge tier fold`, `'.rota/knowledge/app'\''$(echo unsafe);/knowledge-tier.json'`},
		{"café", "rota --repo 'café' knowledge tier fold", "'.rota/knowledge/café/knowledge-tier.json'"},
		{"app\nname", "rota --repo 'app\nname' knowledge tier fold", "'.rota/knowledge/app\nname/knowledge-tier.json'"},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newAssignFixture(t)
			f.verifyWith(t, `["true"]`)
			registry, err := json.Marshal(map[string]any{"repos": []map[string]string{{"name": c.name, "path": c.name}}})
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(f.root, ".rota", "repos.json"), registry, 0o644); err != nil {
				t.Fatal(err)
			}
			dir := filepath.Join(f.root, ".rota", "knowledge", c.name)
			if err := os.MkdirAll(dir, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, "knowledge-hits.jsonl"), []byte("{}\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			res, err := f.windDown(nil)
			if err != nil {
				t.Fatal(err)
			}
			warning := strings.Join(res.Warnings, "\n")
			if !strings.Contains(warning, "`"+c.command+"`") || !strings.Contains(warning, "commit "+c.sidecar) {
				t.Fatalf("warnings = %v, want command %s and sidecar %s", res.Warnings, c.command, c.sidecar)
			}
			// Git quotes spaces, newlines and non-ASCII bytes in porcelain output.
			// Once folded, the clean-base refusal must still offer a usable hint.
			sidecar := filepath.Join(dir, "knowledge-tier.json")
			if err := os.WriteFile(sidecar, []byte("{}\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			for _, args := range [][]string{{"add", "--", sidecar}, {"commit", "-m", "sidecar"}} {
				if res, err := f.env.Git(bg, f.root, args...); err != nil || res.ExitCode != 0 {
					t.Fatalf("git %v: %v %s", args, err, res.Stderr)
				}
			}
			if err := os.WriteFile(sidecar, []byte("{\"hits\":1}\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			var ee *exitcode.Error
			if err := f.env.requireBase(bg, f.root); !errors.As(err, &ee) || ee.Hint != "commit it: git add "+c.sidecar+" && git commit -m 'Fold knowledge hits'" {
				t.Fatalf("requireBase = %v, want a quoted git add hint for %s", err, c.name)
			}
		})
	}
}

func TestWindDownWarnsOnUnregisteredHitScopes(t *testing.T) {
	f := newAssignFixture(t)
	if err := os.WriteFile(filepath.Join(f.root, ".rota", "repos.json"), []byte(`{"repos":[{"name":"registered","path":"registered"}]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	hit := `{"topic":"a","title":"b","date":"2026-01-01"}`
	buffers := map[string]string{
		"old app":    hit + "\n \n" + hit,
		"other":      hit + "\n",
		"empty":      " \n\n",
		"registered": hit + "\n",
	}
	for name, buffer := range buffers {
		dir := filepath.Join(f.root, ".rota", "knowledge", name)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "knowledge-hits.jsonl"), []byte(buffer), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	res, err := f.windDown(nil)
	if err != nil {
		t.Fatal(err)
	}
	want := "knowledge hits cannot be folded because these scopes are not registered: '.rota/knowledge/old app' (2 buffered hit(s)), .rota/knowledge/other (1 buffered hit(s)); register each repo again or delete its scope directory"
	count := 0
	for _, warning := range res.Warnings {
		if strings.Contains(warning, "scopes are not registered") {
			count++
			if warning != want {
				t.Errorf("orphan warning = %q, want %q", warning, want)
			}
		}
		if strings.Contains(warning, "--repo 'old app'") || strings.Contains(warning, "--repo other") {
			t.Errorf("unregistered scopes must not get unusable fold commands: %q", warning)
		}
	}
	if count != 1 {
		t.Errorf("got %d orphan warnings, want one listing both scopes: %v", count, res.Warnings)
	}
	for name, buffer := range buffers {
		got, err := os.ReadFile(filepath.Join(f.root, ".rota", "knowledge", name, "knowledge-hits.jsonl"))
		if err != nil || string(got) != buffer {
			t.Errorf("buffer %q changed: %q, %v", name, got, err)
		}
	}
}

func TestOrphanedHitScopesNamesUnreadableBuffer(t *testing.T) {
	root := t.TempDir()
	// A directory at the buffer path produces a real read error on any user.
	path := filepath.Join(root, ".rota", "knowledge", "old app", "knowledge-hits.jsonl")
	if err := os.MkdirAll(path, 0o755); err != nil {
		t.Fatal(err)
	}
	scopes := orphanedHitScopes(root)
	if len(scopes) != 1 || !strings.Contains(scopes[0], "'.rota/knowledge/old app' (hit count unavailable:") {
		t.Fatalf("orphaned scopes = %q, want the unreadable scope and its read error", scopes)
	}
}

// memStop is an in-memory AutopilotStop that records its writes.
type memStop struct {
	stopped, cleared bool
	reason           string
	failSet          error
}

func (m *memStop) Load(string, int) (bool, string, error) { return m.stopped, m.reason, nil }
func (m *memStop) Set(_ string, _ int, stopped bool, reason string) error {
	if m.failSet != nil {
		return m.failSet
	}
	m.stopped, m.reason = stopped, reason
	return nil
}
func (m *memStop) Clear(string) error { m.cleared = true; m.stopped, m.reason = false, ""; return nil }

func TestWindDownRedVerifyLeavesAutopilotStoppedWithReason(t *testing.T) {
	f := newAssignFixture(t)
	st := &memStop{}
	f.env.Stop = st
	f.verifyWith(t, `["exit 3"]`)
	res, err := f.windDown(nil)
	if err != nil || res.Verdict != VerdictVerifyFailed {
		t.Fatalf("%+v %v", res, err)
	}
	if !st.stopped || st.reason != StopVerifyFailed || st.cleared {
		t.Errorf("red verify must leave the stop with its reason: %+v", st)
	}
}

func TestWindDownGreenVerifyWithHeldWorkResumesAndKeepsState(t *testing.T) {
	f := newAssignFixture(t)
	st := &memStop{stopped: true, reason: StopVerifyFailed}
	f.env.Stop = st
	f.verifyWith(t, `["true"]`)
	if _, err := f.assign("12", "ben", nil); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.root, ".worktrees", "ben", "wip.txt"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	res, err := f.windDown(nil)
	if err != nil || !res.Retained {
		t.Fatalf("%+v %v", res, err)
	}
	if st.stopped || st.reason != "" || st.cleared {
		t.Errorf("green verify with held work must resume without clearing: %+v", st)
	}
}

func TestWindDownNoVerifyRestoresPriorStop(t *testing.T) {
	f := newAssignFixture(t)
	st := &memStop{stopped: true, reason: StopVerifyFailed}
	f.env.Stop = st
	if _, err := f.assign("12", "ben", nil); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.root, ".worktrees", "ben", "wip.txt"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := f.windDown(func(o *WindDownOpts) { o.NoVerify = true }); err != nil {
		t.Fatal(err)
	}
	if !st.stopped || st.reason != StopVerifyFailed {
		t.Errorf("--no-verify must restore the prior stop: %+v", st)
	}
}

func TestWindDownFinishedRoundClearsStopState(t *testing.T) {
	f := newAssignFixture(t)
	st := &memStop{}
	f.env.Stop = st
	f.verifyWith(t, `["true"]`)
	if res, err := f.windDown(nil); err != nil || res.Verdict != VerdictClean {
		t.Fatalf("%+v %v", res, err)
	}
	if !st.cleared {
		t.Errorf("a finished round must clear the state: %+v", st)
	}
}

func TestWindDownReportsStopWriteFailure(t *testing.T) {
	f := newAssignFixture(t)
	st := &memStop{failSet: errors.New("read-only common dir")}
	f.env.Stop = st
	f.verifyWith(t, `["exit 3"]`)
	res, err := f.windDown(nil)
	if err != nil || res.Verdict != VerdictVerifyFailed {
		t.Fatalf("%+v %v", res, err)
	}
	if res.StopErr == nil || !strings.Contains(res.StopErr.Error(), "read-only common dir") {
		t.Errorf("the stop write failure must be in the result: %v", res.StopErr)
	}
}

func TestWindDownReusesGateVerifiedBase(t *testing.T) {
	testWindDownGateVerifiedBase(t, false)
}

func TestWindDownReverifyOverridesGateVerifiedBase(t *testing.T) {
	testWindDownGateVerifiedBase(t, true)
}

func testWindDownGateVerifiedBase(t *testing.T, reverify bool) {
	t.Helper()
	f := newAssignFixture(t)
	if _, err := f.assign("12", "ben", nil); err != nil {
		t.Fatal(err)
	}
	f.verifyWith(t, `["touch ran-marker"]`)

	// A local gate exercises the real scratch verification and landing path.
	cfgPath := filepath.Join(f.root, ".rota", "config.json")
	if err := os.WriteFile(cfgPath, []byte(`{"forge":{"provider":"local"},"test":{"full":["touch ran-marker"]}}`), 0644); err != nil {
		t.Fatal(err)
	}
	wt := filepath.Join(f.root, ".worktrees", "ben")
	if err := os.WriteFile(filepath.Join(wt, "work.txt"), []byte("work"), 0644); err != nil {
		t.Fatal(err)
	}
	gittest.Run(t, wt, "add", "work.txt")
	gittest.Run(t, wt, "commit", "-qm", "work")
	gr, err := f.ws.WithDefaults().Gate(bg, f.root, worker.GateOpts{Slot: "ben", Base: "main"})
	if err != nil || gr.Verdict != "pass" {
		t.Fatalf("gate: %+v %v", gr, err)
	}
	res, err := f.windDown(func(o *WindDownOpts) { o.Reverify = reverify })
	if err != nil {
		t.Fatal(err)
	}
	if reverify {
		if _, err := os.Stat(filepath.Join(f.root, "ran-marker")); err != nil {
			t.Fatalf("--reverify did not run test.full: %v", err)
		}
		if res.VerifyReused != nil {
			t.Fatal("--reverify reused record")
		}
		return
	}
	if res.VerifyReused == nil {
		t.Error("reuse metadata missing")
	}
	if _, err := os.Stat(filepath.Join(f.root, "ran-marker")); !os.IsNotExist(err) {
		t.Error("test.full ran on a verified base: ran-marker exists")
	}
	if !strings.Contains(strings.Join(res.Warnings, "\n"), "VERIFY-REUSED") {
		t.Errorf("missing VERIFY-REUSED: %+v", res)
	}
	if !reflect.DeepEqual(res.Verified, []string{"touch ran-marker"}) || res.VerifySkipped {
		t.Errorf("reuse must retain verification: %+v", res)
	}
}

func TestWindDownReverifiesOnMismatch(t *testing.T) {
	for _, kind := range []string{"no record", "commands changed", "base moved by a small-tier merge", "base moved by a docs-tier merge", "local base behind recorded tree", "corrupt record"} {
		t.Run(kind, func(t *testing.T) {
			f := newAssignFixture(t)
			full := []string{"touch ran-marker"}
			f.verifyWith(t, `["touch ran-marker"]`)
			rec := worker.VerifiedBase{Base: "main", Commit: gittest.Run(t, f.root, "rev-parse", "HEAD"), Tree: gittest.Run(t, f.root, "rev-parse", "HEAD^{tree}"), By: "gate", Target: "ben", At: time.Now().UTC().Format(time.RFC3339), Commands: full}
			if kind == "commands changed" {
				rec.Commands = []string{"true"}
			}
			if kind == "local base behind recorded tree" {
				gittest.Run(t, f.root, "checkout", "-qb", "ahead")
				if err := os.WriteFile(filepath.Join(f.root, "ahead.txt"), []byte("ahead"), 0644); err != nil {
					t.Fatal(err)
				}
				gittest.Run(t, f.root, "add", "ahead.txt")
				gittest.Run(t, f.root, "commit", "-qm", "ahead")
				rec.Commit = gittest.Run(t, f.root, "rev-parse", "HEAD")
				rec.Tree = gittest.Run(t, f.root, "rev-parse", "HEAD^{tree}")
				gittest.Run(t, f.root, "checkout", "-q", "main")
			}
			if kind != "no record" {
				if err := worker.RecordVerifiedBase(bg, git.Exec, f.root, rec); err != nil {
					t.Fatal(err)
				}
			}
			if kind == "corrupt record" {
				cd, err := rotastate.CommonDirVia(bg, git.Exec, f.root)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(rotastate.File(cd, "verified-base.json"), []byte("{"), 0644); err != nil {
					t.Fatal(err)
				}
			}
			if strings.Contains(kind, "tier merge") {
				if _, err := f.assign("12", "ben", nil); err != nil {
					t.Fatal(err)
				}
				file, tier := "small.txt", "small"
				if strings.Contains(kind, "docs") {
					file, tier = "README.md", "docs"
				}
				cfg := `{"forge":{"provider":"local"},"test":{"full":["touch ran-marker"],"` + tier + `":["true"]},"change":{"smallBelow":100,"smallPaths":["*.txt"]}}`
				if err := os.WriteFile(filepath.Join(f.root, ".rota", "config.json"), []byte(cfg), 0644); err != nil {
					t.Fatal(err)
				}
				wt := filepath.Join(f.root, ".worktrees", "ben")
				if err := os.WriteFile(filepath.Join(wt, file), []byte("changed"), 0644); err != nil {
					t.Fatal(err)
				}
				gittest.Run(t, wt, "add", file)
				gittest.Run(t, wt, "commit", "-qm", "cheap merge")
				gr, err := f.ws.WithDefaults().Gate(bg, f.root, worker.GateOpts{Slot: "ben", Base: "main"})
				if err != nil || gr.Verdict != "pass" || gr.Tier != tier || len(gr.Skipped) == 0 {
					t.Fatalf("cheap gate: %+v %v", gr, err)
				}
			}
			res, err := f.windDown(nil)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := os.Stat(filepath.Join(f.root, "ran-marker")); err != nil {
				t.Fatalf("test.full did not run: reused a record for tree %s (%v)", rec.Tree, err)
			}
			if res.VerifyReused != nil || res.VerifySkipped || res.Verdict != VerdictClean {
				t.Fatalf("mismatch reused verification: %+v", res)
			}
		})
	}
}

// A landing process outlives its watch: wind-down waits for it with the
// autopilot stopped, before it verifies or parks anything, and says what it
// waited for. A wait that fails leaves the round as it was.
func TestWindDownWaitsForARunningLanding(t *testing.T) {
	for _, fail := range []bool{false, true} {
		f := newAssignFixture(t)
		if _, err := f.assign("12", "ben", nil); err != nil {
			t.Fatal(err)
		}
		landed := filepath.Join(t.TempDir(), "landed")
		f.verifyWith(t, `["test -e `+landed+`"]`)
		stop := &landingStop{}
		f.env.Stop = stop
		f.env.AwaitLanding = func(context.Context, string) (string, error) {
			if !stop.on {
				t.Error("the autopilot must be stopped before the wait")
			}
			if s := worker.LoadRegistryTolerant(f.root).Slot("ben"); s.Task() == "" {
				t.Error("ben was parked before the landing ended")
			}
			if fail {
				return "", errors.New("record unreadable")
			}
			return "the landing of ben", os.WriteFile(landed, nil, 0o644)
		}
		res, err := f.windDown(nil)
		if fail {
			if err == nil || stop.on || worker.LoadRegistryTolerant(f.root).Slot("ben").Task() == "" {
				t.Fatalf("err %v stopped %v: a failed wait must change nothing", err, stop.on)
			}
			continue
		}
		if err != nil || res.Verdict != VerdictClean || !strings.Contains(strings.Join(res.Warnings, "\n"), "the landing of ben") {
			t.Fatalf("%+v, %v: the verified base must hold the landing", res, err)
		}
	}
}

type landingStop struct{ on bool }

func (s *landingStop) Load(string, int) (bool, string, error)       { return s.on, "", nil }
func (s *landingStop) Set(_ string, _ int, on bool, _ string) error { s.on = on; return nil }
func (s *landingStop) Clear(string) error                           { s.on = false; return nil }
