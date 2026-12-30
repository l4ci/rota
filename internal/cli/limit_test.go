package cli

import (
	"bytes"
	"context"
	"encoding/hex"
	"github.com/l4ci/rota/internal/bugreport"
	"github.com/l4ci/rota/internal/keepstate"
	"github.com/l4ci/rota/internal/usagelimit"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/l4ci/rota/internal/cfgdir"
	"github.com/l4ci/rota/internal/config"
	"github.com/l4ci/rota/internal/fsio"
	"github.com/l4ci/rota/internal/git"
	"github.com/l4ci/rota/internal/harness"
	"github.com/l4ci/rota/internal/hook"
	"github.com/l4ci/rota/internal/host"
	"github.com/l4ci/rota/internal/jsonx"
	"github.com/l4ci/rota/internal/limits"
	"github.com/l4ci/rota/internal/rotastatetest"
	"github.com/l4ci/rota/internal/roundlease"
	"github.com/l4ci/rota/internal/worker"
)

// limFake is a host that records what the watcher types and reads nothing:
// it stands in for tmux and herdr so no test reaches a real pane.
type limFake struct {
	host.Host
	mu    sync.Mutex
	sent  []string
	panes map[string]string
	// slow is how long a capture takes; a cancelled capture reads nothing, as
	// tmux killed by its context does.
	slow time.Duration
	// sendErr is what a slot-addressed Send answers instead of delivering.
	sendErr error
}

func (f *limFake) Kind() host.Kind { return host.Tmux }

func (f *limFake) Capabilities() host.Capabilities { return host.CapabilitiesOf(f) }
func (f *limFake) Require() error                  { return nil }
func (f *limFake) PaneOf(_ context.Context, slot, handle string) string {
	return handle
}
func (f *limFake) CapturePane(ctx context.Context, pane string, _ int) string {
	if f.slow > 0 {
		select {
		case <-time.After(f.slow):
		case <-ctx.Done():
			return ""
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.panes[pane]
}
func (f *limFake) SendPane(_ context.Context, pane, text string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sent = append(f.sent, pane+": "+text)
	return nil
}

func (f *limFake) Send(_ context.Context, _, handle, file string) error {
	b, err := os.ReadFile(file)
	if err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.sendErr != nil {
		return f.sendErr
	}
	f.sent = append(f.sent, handle+": "+string(b))
	return nil
}

func limDeps() (*Deps, *limFake) {
	f := &limFake{panes: map[string]string{}}
	d := testDeps()
	d.Host = func(host.Kind) host.Host { return f }
	return d, f
}

func limProject(t *testing.T) string {
	t.Helper()
	dir := gitRepo(t)
	os.WriteFile(filepath.Join(dir, ".rota", "config.json"), []byte(`{"git":{"baseBranch":"feat/x"}}`), 0o644)
	return dir
}

func TestLimitsLoopCommonDirUsesWatcherContext(t *testing.T) {
	root, common := trProject(t, "{}"), t.TempDir()
	d, _ := limDeps()
	var lookups []context.Context
	d.Git = func(ctx context.Context, _ string, _ ...string) (git.Result, error) {
		lookups = append(lookups, ctx)
		return git.Result{Stdout: common}, nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	loop := limitsLoop(&Ctx{Deps: d}, root, config.Load(cfgdir.OSEnv(), root), limits.Settings{}, os.Getpid(), nil)
	loop(ctx)
	if len(lookups) < 2 {
		t.Fatalf("common-dir lookups = %d, want watcher setup and watching record", len(lookups))
	}
	if got := lookups[1].Err(); got != context.Canceled {
		t.Fatalf("watching-record context error = %v, want canceled watcher context", got)
	}
}

func TestLimitsLoopReportsMarkerWriteFailure(t *testing.T) {
	dir := limProject(t)
	cd, err := rotastatetest.CommonDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	// A directory at the marker path makes the atomic write fail on every OS.
	if err := os.MkdirAll(limits.WatchPath(cd), 0o755); err != nil {
		t.Fatal(err)
	}
	d, _ := limDeps()
	// Let the canceled loop reach the write, without asking git to run under
	// a canceled context first.
	d.Git = func(context.Context, string, ...string) (git.Result, error) {
		return git.Result{Stdout: cd}, nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	loop := limitsLoop(&Ctx{Deps: d}, dir, config.Load(cfgdir.OSEnv(), dir), limits.Settings{}, os.Getpid(), nil)
	warnings := strings.Join(loop(ctx), "\n")
	if !strings.Contains(warnings, "usage-limit watcher not started") || !strings.Contains(warnings, limits.WatchPath(cd)) {
		t.Fatalf("marker write failure must be reported, got warnings %q", warnings)
	}
}

func addLimit(t *testing.T, root string, e limits.Entry) limits.Entry {
	t.Helper()
	got, err := limits.Append(root, e)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func waitingEntry(resets time.Time) limits.Entry {
	return limits.Entry{Session: limits.Orchestrator, Window: usagelimit.WindowFiveHour, Source: limits.SourceData,
		DetectedAt: limits.Time(resets.Add(-time.Hour)), ResetsAt: limits.Time(resets), Action: limits.ActionSleep, Status: limits.StatusWaiting}
}

func TestLimitWatchGuardConcurrentClaims(t *testing.T) {
	dir := limProject(t)
	cd, err := rotastatetest.CommonDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	le := roundlease.DefaultEnv()
	var ownerChecks atomic.Int32
	le.Alive = func(pid int) bool {
		if pid == 4240 || pid == 4242 || pid == 4243 {
			ownerChecks.Add(1)
			// Check the real lock from inside the claim's liveness callback.
			// This fails even if an unlocked check-then-write happens to
			// produce one winner in this particular goroutine schedule.
			release, acquired, err := fsio.TryLock(fsio.LockPath(limits.WatchPath(cd)))
			if release != nil {
				release()
			}
			if err != nil || acquired {
				t.Errorf("watcher ownership check must hold the marker lock: acquired=%v err=%v", acquired, err)
			}
		}
		return pid >= 4241 && pid <= 4243
	}
	le.StartTime = func(int) (uint64, bool) { return 99, true }
	if _, _, _, err := le.Acquire(cd, dir, roundlease.Holder{PID: 4241, Start: 99}, 1); err != nil {
		t.Fatal(err)
	}
	// A stale owner ensures even the first claimant checks liveness.
	if _, held, err := limits.WriteWatching(le, cd, limits.Watching{PID: 4240, Mode: limits.ModeWatch}); held || err != nil {
		t.Fatalf("seed stale watcher: held=%v err=%v", held, err)
	}
	type claim struct {
		pid int
		err error
	}
	start := make(chan struct{})
	results := make(chan claim, 2)
	for _, pid := range []int{4242, 4243} {
		d, _ := limDeps()
		d.PID = func() int { return pid }
		d.HolderPID = func() int { return 4241 }
		d.Getenv = func(string) string { return "" }
		d.LeaseEnv = func() roundlease.Env { return le }
		go func() {
			<-start
			_, err := limitWatchGuard(&Ctx{Deps: d}, dir, cd)
			results <- claim{pid: pid, err: err}
		}()
	}
	close(start)
	wins, winner := 0, 0
	for range 2 {
		r := <-results
		if r.err == nil {
			wins++
			winner = r.pid
		} else if e, ok := r.err.(*Error); !ok || e.Exit != ExitRefused || !strings.Contains(e.Message, "already running") {
			t.Errorf("unexpected claim error: %v", r.err)
		}
	}
	t.Logf("successful marker claims = %d", wins)
	if wins != 1 {
		t.Fatalf("successful marker claims = %d, want 1", wins)
	}
	if ownerChecks.Load() == 0 {
		t.Fatal("no watcher ownership check exercised the marker lock")
	}
	if w, found := limits.ReadWatching(cd); !found || w.PID != winner {
		t.Fatalf("marker = %+v, found %v; want winner pid %d", w, found, winner)
	}
}

func TestLimitStatusReadsTheLogBack(t *testing.T) {
	dir := limProject(t)
	code, out, _ := rotaIn(t, dir, "limit", "status", "--json")
	d := data(t, out)
	if code != 0 || d["watching"] != false || len(d["limits"].([]any)) != 0 {
		t.Fatalf("empty: %d %v", code, d)
	}
	if code, text, errOut := rotaIn(t, dir, "limit", "status"); code != 0 || text != "no usage limits recorded\n" {
		t.Fatalf("empty text: %d %q %s", code, text, errOut)
	}
	cd, _ := rotastatetest.CommonDir(dir)
	limits.WriteWatching(roundlease.DefaultEnv(), cd, limits.Watching{PID: os.Getpid(), StartedAt: "x", Mode: limits.ModeWatch})
	if code, text, errOut := rotaIn(t, dir, "limit", "status"); code != 0 || text != "watching\n" {
		t.Fatalf("watching without limits: %d %q %s", code, text, errOut)
	}
	e := addLimit(t, dir, waitingEntry(time.Date(2026, 10, 3, 15, 0, 0, 0, time.UTC)))
	code, out, _ = rotaIn(t, dir, "limit", "status", "--json")
	d = data(t, out)
	rows := d["limits"].([]any)
	if code != 0 || len(rows) != 1 {
		t.Fatalf("one: %d %v", code, d)
	}
	row := rows[0].(map[string]any)
	if row["id"] != e.ID || row["status"] != "waiting" || row["resetsAt"] != "2026-10-03T15:00:00Z" || row["cycles"] != float64(0) {
		t.Errorf("row %v", row)
	}
	if _, text, _ := rotaIn(t, dir, "limit", "status"); !strings.Contains(text, "l1\twaiting\torchestrator\tfive_hour") {
		t.Errorf("text %q", text)
	}
	limits.WriteWatching(roundlease.DefaultEnv(), cd, limits.Watching{PID: os.Getpid(), StartedAt: "x", Mode: limits.ModeWatch})
	if _, out, _ = rotaIn(t, dir, "limit", "status", "--json"); data(t, out)["watching"] != true {
		t.Errorf("a live watcher record must read as watching: %s", out)
	}
	if code, text, errOut := rotaIn(t, dir, "limit", "status"); code != 0 || !strings.HasSuffix(text, "\nwatching\n") {
		t.Fatalf("watching after limits: %d %q %s", code, text, errOut)
	}
	limits.RemoveWatching(cd, os.Getpid())
	limits.WriteWatching(roundlease.DefaultEnv(), cd, limits.Watching{PID: 1 << 30, StartedAt: "x", Mode: limits.ModeWatch})
	if _, out, _ = rotaIn(t, dir, "limit", "status", "--json"); data(t, out)["watching"] != false {
		t.Errorf("a dead watcher record must not: %s", out)
	}
	if code, _, _ := rotaIn(t, t.TempDir(), "limit", "status"); code != 3 {
		t.Errorf("outside a project: %d", code)
	}
}

func TestLimitWatchRefusals(t *testing.T) {
	dir := limProject(t)
	deps := testDeps()
	for _, argv := range [][]string{{"limit", "watch", "x"}, {"limit", "watch", "--timeout", "-1"}, {"limit", "watch", "--settle", "0"}} {
		if code, _, _ := rotaInWith(t, deps, dir, argv...); code != 2 {
			t.Errorf("%v: exit %d, want 2", argv, code)
		}
	}
	if code, _, _ := rotaInWith(t, deps, t.TempDir(), "limit", "watch"); code != 3 {
		t.Errorf("outside a project: exit %d, want 3", code)
	}
	// no lease: this process holds nothing
	code, out, _ := rotaInWith(t, deps, dir, "limit", "watch", "--json")
	if d := data(t, out); code != 4 || d["blockedBy"] != "no round" || d["changed"] != false {
		t.Fatalf("no lease: %d %v", code, d)
	}
	// a lease held by someone else
	cd, _ := rotastatetest.CommonDir(dir)
	env := roundlease.DefaultEnv()
	if _, _, _, err := env.Acquire(cd, dir, roundlease.Holder{PID: 1, Start: mustStart(env, 1)}, 2); err != nil {
		t.Fatal(err)
	}
	if code, out, _ = rotaInWith(t, deps, dir, "limit", "watch", "--json"); code != 4 || data(t, out)["blockedBy"] != "no round" {
		t.Fatalf("foreign lease: %d %s", code, out)
	}
	// a live supervisor holds it
	os.Remove(roundlease.Path(cd))
	self := env.Discover(os.Getpid(), os.Getenv)
	if _, _, _, err := env.Acquire(cd, dir, self, 0); err != nil {
		t.Fatal(err)
	}
	keepstate.WriteState(keepstate.StatePath(cd), keepstate.State{PID: os.Getpid(), Status: keepstate.StatusRunning, StartedAt: "x", RunStartedAt: "x"})
	if code, out, _ = rotaInWith(t, deps, dir, "limit", "watch", "--json"); code != 4 || data(t, out)["blockedBy"] != "supervised" {
		t.Fatalf("supervised: %d %s", code, out)
	}
	// the supervisor is gone: the holder may watch, once
	keepstate.WriteState(keepstate.StatePath(cd), keepstate.State{PID: 1 << 30, Status: keepstate.StatusRunning, StartedAt: "x", RunStartedAt: "x"})
	limits.WriteWatching(roundlease.DefaultEnv(), cd, limits.Watching{PID: 1, StartedAt: "x", Mode: limits.ModeWatch})
	deps.HolderPID = func() int { return os.Getpid() }
	if code, out, _ = rotaInWith(t, deps, dir, "limit", "watch", "--json"); code != 4 || data(t, out)["blockedBy"] != "watching" {
		t.Fatalf("watching: %d %s", code, out)
	}
	// a record whose pid was reused by another process does not count
	limits.RemoveWatching(cd, 1)
	limits.WriteWatching(roundlease.DefaultEnv(), cd, limits.Watching{PID: 1, Host: env.Host, Start: mustStart(env, 1) + 1, StartedAt: "x", Mode: limits.ModeWatch})
	if code, out, _ = rotaInWith(t, deps, dir, "limit", "watch", "--timeout", "1", "--settle", "0.05", "--json"); code == 4 && data(t, out)["blockedBy"] == "watching" {
		t.Fatalf("a reused pid must not block the watcher: %s", out)
	}
	// another bad limits key is the user's to fix too (#4838)
	os.WriteFile(filepath.Join(dir, ".rota", "config.json"), []byte(`{"limits":{"resumePrompt":""}}`), 0o644)
	if code, _, _ = rotaInWith(t, deps, dir, "limit", "watch"); code != ExitUnavailable {
		t.Errorf("bad limits.resumePrompt: exit %d, want 5", code)
	}
}

func TestBadLimitsModeIsTheUsersToFix(t *testing.T) {
	for _, argv := range [][]string{{"limit", "watch"}, {"keepalive", "run", "--", "true"}} {
		t.Run(argv[0], func(t *testing.T) {
			dir := kaProject(t, `{"git":{"baseBranch":"feat/x"},"limits":{"mode":"wait"}}`)
			code, env, stderr := rotaRunWith(t, recordingDeps(), append([]string{"--json", "-C", dir}, argv...)...)
			if code != ExitUnavailable {
				t.Errorf("exit %d, want %d: %v %s", code, ExitUnavailable, env, stderr)
			}
			if msg, _ := get(env, "error", "message").(string); !strings.Contains(msg, "limits.mode") {
				t.Errorf("message does not name the key: %q", msg)
			}
			records, err := bugreport.Load(context.Background(), git.Exec, dir)
			if err != nil {
				t.Fatal(err)
			}
			if len(records) != 0 || strings.Contains(stderr, "bug in rota") {
				t.Errorf("recorded a rota mistake: %+v %s", records, stderr)
			}
		})
	}
}

func TestLimitWatchResumesAnEntryWhoseResetPassed(t *testing.T) {
	dir := limProject(t)
	deps, f := limDeps()
	t.Setenv("TMUX_PANE", "%9")
	pinHolder(deps, os.Getpid())
	pinNow(deps, "2026-10-03T16:00:00Z")
	cd, _ := rotastatetest.CommonDir(dir)
	env := roundlease.DefaultEnv()
	if _, _, _, err := env.Acquire(cd, dir, env.Discover(os.Getpid(), os.Getenv), 1); err != nil {
		t.Fatal(err)
	}
	addLimit(t, dir, waitingEntry(time.Date(2026, 10, 3, 15, 0, 0, 0, time.UTC)))

	code, out, errOut := rotaInWith(t, deps, dir, "limit", "watch", "--timeout", "1", "--settle", "0.05", "--json")
	if code != 0 {
		t.Fatalf("exit %d: %s %s", code, out, errOut)
	}
	d := data(t, out)
	if d["resumed"] != float64(1) || d["waiting"] != float64(0) || d["failed"] != float64(0) || d["changed"] != true {
		t.Fatalf("data %v", d)
	}
	if len(f.sent) != 1 || f.sent[0] != "%9: The usage limit has reset. Continue where you left off." {
		t.Errorf("sent %v", f.sent)
	}
	if got := limits.Load(dir); len(got) != 1 || got[0].Status != limits.StatusResumed || got[0].Cycles != 1 {
		t.Errorf("log %+v", got)
	}
	if _, found := limits.ReadWatching(cd); found {
		t.Error("the watcher record must be removed on exit")
	}
}

func TestLimitWatchTextOnTheOrchestratorPane(t *testing.T) {
	dir := limProject(t)
	deps, f := limDeps()
	f.panes["%9"] = "work\nClaude usage limit reached. Your limit will reset at 5pm.\n"
	t.Setenv("TMUX_PANE", "%9")
	pinHolder(deps, os.Getpid())
	pinNow(deps, "2026-10-03T12:00:00Z")
	t.Setenv("TZ", "UTC")
	cd, _ := rotastatetest.CommonDir(dir)
	env := roundlease.DefaultEnv()
	env.Acquire(cd, dir, env.Discover(os.Getpid(), os.Getenv), 1)

	code, out, _ := rotaInWith(t, deps, dir, "limit", "watch", "--timeout", "0.5", "--settle", "0.05", "--json")
	d := data(t, out)
	if code != 0 || d["waiting"] != float64(1) {
		t.Fatalf("exit %d: %v", code, d)
	}
	e := d["limits"].([]any)[0].(map[string]any)
	if e["source"] != "text" || e["session"] != "orchestrator" || e["action"] != "sleep" || e["window"] != "unknown" {
		t.Errorf("entry %v", e)
	}
	if _, err := time.Parse(time.RFC3339, e["resetsAt"].(string)); err != nil {
		t.Errorf("resetsAt %v", e["resetsAt"])
	}
	if len(f.sent) != 0 {
		t.Errorf("nothing is due yet: %v", f.sent)
	}
}

// A loaded machine can take longer than --timeout to capture the panes once.
// The timeout bounds the watching, never the first pass: a run that has not
// looked at every pane reports nothing it can stand on.
func TestLimitWatchTimeoutNeverCutsTheFirstPass(t *testing.T) {
	dir := limProject(t)
	deps, f := limDeps()
	f.panes["%9"] = "work\nClaude usage limit reached. Your limit will reset at 5pm.\n"
	f.slow = 300 * time.Millisecond
	t.Setenv("TMUX_PANE", "%9")
	pinHolder(deps, os.Getpid())
	pinNow(deps, "2026-10-03T12:00:00Z")
	t.Setenv("TZ", "UTC")
	cd, _ := rotastatetest.CommonDir(dir)
	env := roundlease.DefaultEnv()
	env.Acquire(cd, dir, env.Discover(os.Getpid(), os.Getenv), 1)

	code, out, _ := rotaInWith(t, deps, dir, "limit", "watch", "--timeout", "0.05", "--settle", "1", "--json")
	if d := data(t, out); code != 0 || d["waiting"] != float64(1) || d["changed"] != true {
		t.Fatalf("the first pass must finish past --timeout: exit %d: %v", code, d)
	}
}

func TestBuildLimitsExpiresOrchestratorDataWithInvalidHookSettings(t *testing.T) {
	for _, tc := range []struct {
		name string
		cfg  string
	}{
		{"valid", `{}`},
		{"invalid threshold", `{"orchestrator":{"handoffThreshold":"invalid"}}`},
		{"invalid context guard", `{"orchestrator":{"contextGuard":"invalid"}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := limProject(t)
			if err := os.WriteFile(filepath.Join(dir, ".rota", "config.json"), []byte(tc.cfg), 0o644); err != nil {
				t.Fatal(err)
			}
			cd, err := rotastatetest.CommonDir(dir)
			if err != nil {
				t.Fatal(err)
			}
			now := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)
			at := now.Add(-time.Hour)
			payload := `{"session_id":"orchestrator","cwd":"` + dir + `","rate_limits":{"five_hour":{"used_percentage":40,"resets_at":` + strconv.FormatInt(now.Add(time.Hour).Unix(), 10) + `}}}`
			if err := hook.Dump(cd, mustPayload(t, payload), at); err != nil {
				t.Fatal(err)
			}
			deps, _ := limDeps()
			rig, err := buildLimits(context.Background(), &Ctx{Deps: deps}, dir, config.Load(cfgdir.OSEnv(), dir), limits.Settings{}, os.Getpid(), time.Second, nil, func(string, ...any) {})
			if err != nil {
				t.Fatal(err)
			}
			defer rig.Cancel()
			if got := rig.W.OrchestratorData(at.Add(time.Second)); !got.Known || got.Limited {
				t.Fatalf("fresh session must report available headroom: %+v", got)
			}
			if got := rig.W.OrchestratorData(now); got.Known {
				t.Fatalf("stale session must be unknown even with invalid hook settings: %+v", got)
			}
		})
	}
}

func TestOrchestratorDataIsTheNewestSessionFileOfTheRoot(t *testing.T) {
	dir := limProject(t)
	cd, _ := rotastatetest.CommonDir(dir)
	now := time.Date(2026, 10, 3, 12, 0, 0, 0, time.UTC)
	write := func(id, cwd string, at time.Time, used int, reset time.Time) {
		payload := `{"session_id":"` + id + `","cwd":"` + cwd + `","rate_limits":{"five_hour":{"used_percentage":` + strconv.Itoa(used) + `,"resets_at":` + strconv.FormatInt(reset.Unix(), 10) + `}}}`
		if err := hook.Dump(cd, mustPayload(t, payload), at); err != nil {
			t.Fatal(err)
		}
	}
	write("old", dir, now.Add(-time.Hour), 100, now.Add(time.Hour))
	write("slot", filepath.Join(dir, ".worktrees", "ben"), now.Add(-time.Second), 100, now.Add(5*time.Hour))
	read := orchestratorData(cd, dir, 120*time.Second)
	d := read(now)
	if !d.Limited || !d.ResetsAt.Equal(now.Add(time.Hour)) {
		t.Fatalf("a limit older than the max age still counts: %+v", d)
	}
	write("new", dir, now.Add(-10*time.Second), 40, now.Add(time.Hour))
	if d := read(now); d.Limited || !d.Known {
		t.Fatalf("the newest file of the root wins: %+v", d)
	}
	if d := read(now.Add(10 * time.Minute)); d.Known {
		t.Fatalf("a stale file that shows no limit is no data: %+v", d)
	}
}

// A session belongs to the directory it was launched in: the statusline cwd
// follows every `cd`, so it must neither hide the orchestrator nor turn a slot's
// session into it.
func TestOrchestratorDataFollowsTheLaunchDirectory(t *testing.T) {
	dir := limProject(t)
	cd, _ := rotastatetest.CommonDir(dir)
	now := time.Date(2026, 10, 3, 12, 0, 0, 0, time.UTC)
	slot := filepath.Join(dir, ".worktrees", "ben")
	write := func(id, cwd, project string, at time.Time, used int) {
		payload := `{"session_id":"` + id + `","cwd":"` + cwd + `","workspace":{"current_dir":"` + cwd + `","project_dir":"` + project + `"},"rate_limits":{"five_hour":{"used_percentage":` + strconv.Itoa(used) + `,"resets_at":` + strconv.FormatInt(now.Add(time.Hour).Unix(), 10) + `}}}`
		if err := hook.Dump(cd, mustPayload(t, payload), at); err != nil {
			t.Fatal(err)
		}
	}
	read := orchestratorData(cd, dir, 120*time.Second)
	write("old", dir, dir, now.Add(-time.Hour), 100)
	write("moved", filepath.Join(dir, "docs"), dir, now.Add(-10*time.Second), 40)
	if d := read(now); !d.Known || d.Limited {
		t.Fatalf("the orchestrator below the root must win over an older spent session: %+v", d)
	}
	write("slot", dir, slot, now.Add(-time.Second), 100)
	if d := read(now); !d.Known || d.Limited {
		t.Fatalf("a slot's session that moved to the root is not the orchestrator: %+v", d)
	}
}

// The watcher hands its receiver straight to round.Transfer. Through the
// IdleSlot callback buildLimits wires, a busy slot, an adopted slot and a slot
// outside the roster must never be picked, and the idle one on the account is.
func TestLimitWatcherIdleSlotNeverPicksASlotTransferRefuses(t *testing.T) {
	dir := limProject(t)
	cfg := `{"git":{"baseBranch":"feat/x"},"round":{"roster":["ext","busy","held","dana"],"slots":4}}`
	if err := os.WriteFile(filepath.Join(dir, ".rota", "config.json"), []byte(cfg), 0o644); err != nil {
		t.Fatal(err)
	}
	mk := func(name, branch string, mod func(*jsonx.Object)) *worker.Slot {
		s := worker.NewSlot(name, branch, filepath.Join(dir, ".worktrees", name), "main", "")
		s.Raw().Set("account", "b")
		if mod != nil {
			mod(s.Raw())
		}
		return s
	}
	slots := []*worker.Slot{
		mk("ext", "park/ext", func(o *jsonx.Object) { o.Set("provenance", worker.ProvenanceExternal) }),
		mk("busy", "park/busy", func(o *jsonx.Object) { o.Set("state", "busy") }),
		mk("held", "held/5-x", nil),
		mk("out", "park/out", nil), // idle, but not on the roster
		mk("dana", "park/dana", nil),
	}
	if err := worker.Update(dir, func(d *worker.Doc) { d.SetSlots(slots) }); err != nil {
		t.Fatal(err)
	}
	deps, _ := limDeps()
	c := &Ctx{Deps: deps}
	rig, err := buildLimits(context.Background(), c, dir, config.Load(cfgdir.OSEnv(), dir), limits.Settings{}, os.Getpid(), time.Second, nil, func(string, ...any) {})
	if err != nil {
		t.Fatal(err)
	}
	defer rig.Cancel()
	if got, ok := rig.W.Move.IdleSlot(context.Background(), "", "b"); !ok || got != "dana" {
		t.Fatalf("receiver = %q, %v; want dana", got, ok)
	}
	if got, ok := rig.W.Move.IdleSlot(context.Background(), "", "c"); ok {
		t.Fatalf("no slot is idle on account c, got %q", got)
	}
}

func TestLimitWatcherBindsPersistedWaitToRegistryRecipient(t *testing.T) {
	for _, change := range []string{"same", "attempt", "issue", "account", "kind", "handle"} {
		t.Run(change, func(t *testing.T) {
			dir := limProject(t)
			s := worker.NewSlot("ben", "ben/67-work", filepath.Join(dir, ".worktrees", "ben"), "main", "old-terminal")
			s.Raw().Set("task", "67")
			s.Raw().Set("attempt", "attempt-1")
			s.Raw().Set("account", "old-account")
			save := func() {
				t.Helper()
				if err := worker.Update(dir, func(d *worker.Doc) { d.SetSlots([]*worker.Slot{s}) }); err != nil {
					t.Fatal(err)
				}
			}
			save()
			deps, f := limDeps()
			deps.Getenv = func(string) string { return "" }
			now := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
			deps.Now = func() time.Time { return now }
			set := limits.Settings{Mode: limits.ModeSleep, Fallback: time.Hour, Margin: time.Minute, MaxResumes: 3, Prompt: "Continue."}
			build := func() *limitRig {
				t.Helper()
				rig, err := buildLimits(context.Background(), &Ctx{Deps: deps}, dir, config.Load(cfgdir.OSEnv(), dir), set, os.Getpid(), time.Second, nil, func(string, ...any) {})
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(rig.Cancel)
				return rig
			}
			rig := build()
			// Use the real target builder, storage and watcher; only host I/O and
			// the account endpoint are replaced at their boundaries.
			rig.W.Meter = nil
			f.panes["old-terminal"] = "You've hit your usage limit."
			rig.W.Step(context.Background(), nil, true)
			entries := limits.Load(dir)
			if len(entries) != 1 {
				t.Fatalf("detection: %+v", entries)
			}
			old := entries[0]
			if old.Issue != "67" || old.Attempt != "attempt-1" || old.Handle != "old-terminal" ||
				old.Pane != "old-terminal" || old.Account != "old-account" || old.Kind != "" {
				t.Fatalf("production target lost recipient identity: %+v", old)
			}
			switch change {
			case "attempt":
				s.Raw().Set("attempt", "attempt-2")
			case "issue":
				s.Raw().Set("task", "9999")
			case "account":
				s.Raw().Set("account", "new-account")
			case "kind":
				s.Raw().Set("kind", "codex")
			case "handle":
				s.SetHandle("new-terminal")
			}
			save()
			now = now.Add(time.Hour + time.Minute)
			// Restarting the watcher must preserve the same eligibility rule.
			rig = build()
			rig.W.Step(context.Background(), nil, false)
			entries = limits.Load(dir)
			if change == "same" {
				if len(f.sent) != 1 || f.sent[0] != "old-terminal: <rota-relay n=\"1\" round=\"1\" from=\"orchestrator\">\nContinue.\n</rota-relay>\n" || entries[0].Status != limits.StatusResumed {
					t.Fatalf("matching recipient did not resume: %v, %+v", f.sent, entries)
				}
			} else if len(f.sent) != 0 || entries[0] != old {
				t.Fatalf("replacement received old action: %v, %+v", f.sent, entries)
			}
		})
	}
}

// A codex or opencode session blocks text its slot's key did not sign, so a
// resume counts only when the prompt check would let the sent text through.
func TestLimitResumeReachesASlotThatChecksItsPrompts(t *testing.T) {
	key := bytes.Repeat([]byte{7}, 32)
	for _, tc := range []struct {
		name, kind string
		slotDir    func(commonDir, slot string) string
		noKey      bool
		sendErr    error
		status     string
	}{
		{name: "codex", kind: harness.Codex, slotDir: harness.CodexSlotDir, status: limits.StatusResumed},
		{name: "opencode", kind: harness.OpenCode, slotDir: harness.OpencodeSlotDir, status: limits.StatusResumed},
		{name: "codex without a key", kind: harness.Codex, noKey: true, status: limits.StatusFailed},
		{name: "opencode without a key", kind: harness.OpenCode, noKey: true, status: limits.StatusFailed},
		{name: "not submitted", kind: harness.Codex, slotDir: harness.CodexSlotDir, sendErr: host.ErrNotSubmitted, status: limits.StatusFailed},
		{name: "queued", kind: harness.Codex, slotDir: harness.CodexSlotDir, sendErr: host.ErrQueued, status: limits.StatusResumed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := limProject(t)
			cd, err := rotastatetest.CommonDir(dir)
			if err != nil {
				t.Fatal(err)
			}
			if !tc.noKey {
				home := tc.slotDir(cd, "ben")
				if err := os.MkdirAll(home, 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(home, harness.PromptKeyFile), []byte(hex.EncodeToString(key)+"\n"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			s := worker.NewSlot("ben", "ben/67-work", filepath.Join(dir, ".worktrees", "ben"), "main", "term")
			s.Raw().Set("task", "67")
			s.Raw().Set("attempt", "attempt-1")
			s.Raw().Set("kind", tc.kind)
			if err := worker.Update(dir, func(d *worker.Doc) { d.SetSlots([]*worker.Slot{s}) }); err != nil {
				t.Fatal(err)
			}
			deps, f := limDeps()
			f.sendErr = tc.sendErr
			deps.Getenv = func(string) string { return "" }
			now := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
			deps.Now = func() time.Time { return now }
			set := limits.Settings{Mode: limits.ModeSleep, Fallback: time.Hour, Margin: time.Minute, MaxResumes: 3, Prompt: "Continue where you left off."}
			rig, err := buildLimits(context.Background(), &Ctx{Deps: deps}, dir, config.Load(cfgdir.OSEnv(), dir), set, os.Getpid(), time.Second, nil, func(string, ...any) {})
			if err != nil {
				t.Fatal(err)
			}
			defer rig.Cancel()
			rig.W.Meter = nil
			notices := 0
			rig.W.Notify = func(string, string) { notices++ }
			const banner = "You've hit your usage limit.\n"
			f.panes["term"] = banner
			rig.W.Step(context.Background(), nil, true)
			now = now.Add(time.Hour + time.Minute)
			rig.W.Step(context.Background(), nil, false)

			got := limits.Load(dir)
			if len(got) != 1 || got[0].Status != tc.status {
				t.Fatalf("entries %+v, want one %s", got, tc.status)
			}
			if tc.status == limits.StatusFailed {
				if len(f.sent) != 0 || notices != 1 || got[0].Cycles != 0 {
					t.Fatalf("a resume that did not arrive must be raised: sent %q, notices %d, %+v", f.sent, notices, got[0])
				}
				return
			}
			if tc.sendErr != nil {
				return
			}
			if len(f.sent) != 1 {
				t.Fatalf("sent %q", f.sent)
			}
			first := strings.TrimPrefix(f.sent[0], "term: ")
			if ok, why := harness.CheckPrompt(key, first); !ok || !strings.Contains(first, set.Prompt) {
				t.Fatalf("the session's prompt check blocks the resume (%s): %q", why, first)
			}
			if slot := worker.LoadRegistryTolerant(dir).Slot("ben"); len(slot.Relays()) != 0 || slot.RelayPending() != 0 {
				t.Errorf("a resume is not a relay to log or wait for: %v", slot.Raw())
			}

			// The echoed resume answers the banner above it. A banner below it is
			// the next cycle, whose payload must differ from the first: hosts read
			// an identical one as already delivered.
			f.panes["term"] = banner + first + "\n"
			now = now.Add(time.Minute)
			rig.W.Step(context.Background(), nil, true)
			if got := limits.Load(dir); len(got) != 1 || got[0].Status != limits.StatusResumed {
				t.Fatalf("an answered banner started a cycle: %+v", got)
			}
			f.panes["term"] += "\n" + banner
			rig.W.Step(context.Background(), nil, true)
			now = now.Add(time.Hour + time.Minute)
			rig.W.Step(context.Background(), nil, false)
			if got := limits.Load(dir); len(got) != 1 || got[0].Cycles != 2 || len(f.sent) != 2 || f.sent[1] == f.sent[0] {
				t.Fatalf("second cycle: %+v, sent %q", got, f.sent)
			}
		})
	}
}

func mustPayload(t *testing.T, s string) hook.Payload {
	t.Helper()
	p, err := hook.ParsePayload([]byte(s))
	if err != nil {
		t.Fatal(err)
	}
	return p
}
