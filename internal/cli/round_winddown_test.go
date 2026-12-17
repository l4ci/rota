package cli

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/l4ci/rota/internal/backlog"
	"github.com/l4ci/rota/internal/rotastate"
	"github.com/l4ci/rota/internal/worker"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/l4ci/rota/internal/bugreport"
	"github.com/l4ci/rota/internal/gate"
	"github.com/l4ci/rota/internal/git"
	"github.com/l4ci/rota/internal/gittest"
	"github.com/l4ci/rota/internal/receipt"
	"github.com/l4ci/rota/internal/rotastatetest"
	"github.com/l4ci/rota/internal/round"
	"github.com/l4ci/rota/internal/roundlease"
	"github.com/l4ci/rota/internal/roundtick"
	"github.com/l4ci/rota/internal/roundwatch"
)

func TestWindDownPrintsSummary(t *testing.T) {
	dir := workerProject(t, `{}`)
	seedLedger(t, dir)
	obj, text, ok := windDownSummary(dir, 2)
	if !ok || !strings.Contains(text, "Gate audit") || !strings.Contains(text, "ben") {
		t.Fatalf("ok=%v text:\n%s", ok, text)
	}
	if obj == nil {
		t.Fatal("no summary object")
	}
	if _, _, ok := windDownSummary(workerProject(t, `{}`), 2); ok {
		t.Error("a project with no ledger must add nothing")
	}
}

// Exercise the real status reads through wind-down, failing only the git
// boundary. A failed final read cannot establish a clean drift count.
func TestWindDownReportsStatusReadFailures(t *testing.T) {
	for _, tc := range []struct {
		name                  string
		failBefore, failAfter bool
	}{
		{"before parking", true, false},
		{"after parking", false, true},
		{"both reads", true, true},
		{"both succeed", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir, _, _ := startedRound(t, `"true"`)
			chdirForTest(t, dir)
			d := testDeps()
			orig := d.RoundEnv
			d.RoundEnv = func(ctx context.Context, root string, o RoundOpts) round.Env {
				e := orig(ctx, root, o)
				gitRun := e.Git
				reads := 0
				e.Git = func(ctx context.Context, dir string, args ...string) (git.Result, error) {
					if strings.Join(args, " ") == "worktree list --porcelain" {
						reads++
						if reads == 1 && tc.failBefore || reads == 2 && tc.failAfter {
							return git.Result{ExitCode: 1, Stderr: "status probe unavailable"}, nil
						}
					}
					return gitRun(ctx, dir, args...)
				}
				return e
			}
			var so, se strings.Builder
			code := mainWith(d, []string{"round", "wind-down", "--json", "--no-verify", "--holder-pid", strconv.Itoa(os.Getpid())}, strings.NewReader(""), &so, &se)
			if code != 0 {
				t.Fatalf("exit %d: %s%s", code, so.String(), se.String())
			}
			var out struct {
				Data struct {
					Drift json.RawMessage `json:"drift"`
				} `json:"data"`
				Warnings []string `json:"warnings"`
			}
			if err := json.Unmarshal([]byte(so.String()), &out); err != nil {
				t.Fatal(err)
			}
			wantDrift := "0"
			if tc.failAfter {
				wantDrift = "null"
			}
			if string(out.Data.Drift) != wantDrift {
				t.Errorf("drift = %s, want %s", out.Data.Drift, wantDrift)
			}
			var statusWarnings []string
			for _, w := range out.Warnings {
				if strings.Contains(w, "status probe unavailable") {
					statusWarnings = append(statusWarnings, w)
				}
			}
			var wantWarnings []string
			if tc.failBefore {
				wantWarnings = append(wantWarnings, "status before parking: git worktree list failed: status probe unavailable")
			}
			if tc.failAfter {
				wantWarnings = append(wantWarnings, "status after parking: git worktree list failed: status probe unavailable; drift is unknown")
			}
			if strings.Join(statusWarnings, "\n") != strings.Join(wantWarnings, "\n") {
				t.Errorf("status warnings = %q, want %q", statusWarnings, wantWarnings)
			}
			for _, w := range wantWarnings {
				if !strings.Contains(se.String(), w) {
					t.Errorf("stderr lacks warning %q: %s", w, se.String())
				}
			}
		})
	}
}

// A wind-down that errors after collecting warnings must still print them:
// the buffered-hits warning names the fold command the maintainer needs.
func TestWindDownPrintsWarningsOnError(t *testing.T) {
	dir := workerProject(t, `{}`)
	cd, err := rotastatetest.CommonDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	le := roundlease.DefaultEnv()
	if _, _, _, err := le.Acquire(cd, dir, roundlease.Holder{PID: os.Getpid(), Start: 1}, 1); err != nil {
		t.Fatal(err)
	}
	le.Alive = func(p int) bool { return p == os.Getpid() }
	le.StartTime = func(p int) (uint64, bool) { return 1, p == os.Getpid() }
	hits := filepath.Join(dir, ".rota", "knowledge-hits.jsonl")
	if err := os.WriteFile(hits, []byte("{}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// An unreadable registry makes WindDown fail after the warnings are set.
	if err := os.WriteFile(filepath.Join(dir, ".rota", "workers.json"), []byte("{not json"), 0o644); err != nil {
		t.Fatal(err)
	}
	old, _ := os.Getwd()
	os.Chdir(dir)
	defer os.Chdir(old)
	d := testDeps()
	d.LeaseEnv = func() roundlease.Env { return le }
	var so, se strings.Builder
	code := mainWith(d, []string{"round", "wind-down", "--no-verify", "--holder-pid", strconv.Itoa(os.Getpid())}, strings.NewReader(""), &so, &se)
	if code == 0 {
		t.Fatalf("want an error exit, got 0: %s", so.String())
	}
	if !strings.Contains(se.String(), "rota knowledge tier fold") {
		t.Errorf("buffered-hits warning dropped on error (exit %d):\n%s", code, se.String())
	}
	// An error outcome resumes the autopilot (only a failed verify keeps it stopped).
	st, err := roundtick.LoadState(cd, 1)
	if err != nil {
		t.Fatal(err)
	}
	if st.Stopped {
		t.Error("an errored wind-down left the autopilot stopped")
	}
}

// The offer is one non-blocking line, printed only when open bug records exist.
func TestWindDownOffersBugreports(t *testing.T) {
	for _, records := range []int{0, 2} {
		dir := workerProject(t, `{}`)
		cd, err := rotastatetest.CommonDir(dir)
		if err != nil {
			t.Fatal(err)
		}
		le := roundlease.DefaultEnv()
		if _, _, _, err := le.Acquire(cd, dir, roundlease.Holder{PID: os.Getpid(), Start: 1}, 1); err != nil {
			t.Fatal(err)
		}
		le.Alive = func(p int) bool { return p == os.Getpid() }
		le.StartTime = func(p int) (uint64, bool) { return 1, p == os.Getpid() }
		for i := 0; i < records; i++ {
			if _, err := bugreport.Add(context.Background(), git.Exec, dir, bugreport.Env{}, bugreport.Record{Source: bugreport.SourceAgent, Summary: "mistake " + strconv.Itoa(i)}, time.Now()); err != nil {
				t.Fatal(err)
			}
		}
		chdirForTest(t, dir)
		d := testDeps()
		d.LeaseEnv = func() roundlease.Env { return le }
		var so, se strings.Builder
		code := mainWith(d, []string{"round", "wind-down", "--no-verify", "--holder-pid", strconv.Itoa(os.Getpid())}, strings.NewReader(""), &so, &se)
		if code != 0 {
			t.Fatalf("%d records: exit %d\n%s%s", records, code, so.String(), se.String())
		}
		if has := strings.Contains(so.String(), "/rota-bugreport"); has != (records > 0) {
			t.Errorf("%d records: offer present=%v\n%s", records, has, so.String())
		}
	}
}

// A failed verify keeps the lease, so the round is not over: the tick memory
// and the receipts a retry replays must survive the wind-down.
func TestWindDownVerifyFailureKeepsTickStateAndReceipts(t *testing.T) {
	dir := workerProject(t, `{"test":{"full":["exit 3"]}}`)
	cd, err := rotastatetest.CommonDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	le := roundlease.DefaultEnv()
	if _, _, _, err := le.Acquire(cd, dir, roundlease.Holder{PID: os.Getpid(), Start: 1}, 1); err != nil {
		t.Fatal(err)
	}
	le.Alive = func(p int) bool { return p == os.Getpid() }
	le.StartTime = func(p int) (uint64, bool) { return 1, p == os.Getpid() }
	if err := roundtick.SaveState(cd, 1, roundtick.Result{Held: map[string]string{"ben": "12"}}); err != nil {
		t.Fatal(err)
	}
	rp := filepath.Join(dir, filepath.FromSlash(receipt.File))
	if err := os.MkdirAll(filepath.Dir(rp), 0o777); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(rp, []byte("{}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	chdirForTest(t, dir)
	d := testDeps()
	d.LeaseEnv = func() roundlease.Env { return le }
	var so, se strings.Builder
	code := mainWith(d, []string{"round", "wind-down", "--holder-pid", strconv.Itoa(os.Getpid())}, strings.NewReader(""), &so, &se)
	if !strings.Contains(so.String(), "verify-failed") {
		t.Fatalf("want a verify-failed verdict (exit %d):\n%s%s", code, so.String(), se.String())
	}
	if _, status, err := le.Read(cd); err != nil || status != roundlease.Live {
		t.Errorf("a failed verify keeps the lease: status %v, err %v", status, err)
	}
	st, err := roundtick.LoadState(cd, 1)
	if err != nil {
		t.Fatal(err)
	}
	if st.Held["ben"] != "12" || !st.Stopped {
		t.Errorf("tick state lost or not stopped after a failed verify: %+v", st)
	}
	if !strings.Contains(so.String(), "autopilot\tstays stopped") {
		t.Errorf("output lacks the autopilot-stopped line:\n%s", so.String())
	}
	if _, err := os.Stat(rp); err != nil {
		t.Errorf("receipts pruned after a failed verify: %v", err)
	}
}

// startedRound is a project with a live round (one slot, ben) held by this
// process and a tick state holding ben's merge for 12.
func startedRound(t *testing.T, testFull string) (dir, cd string, rnd int) {
	t.Helper()
	dir = workerProject(t, `{"git":{"baseBranch":"main"},"autonomy":{"level":"auto"},"round":{"slots":1,"roster":["ben"]},"test":{"full":[`+testFull+`]}}`)
	os.WriteFile(filepath.Join(dir, ".rota", "BACKLOG.md"), []byte("# TODO\n\n## Bugs\n\n## Features\n\n## Tasks\n\n## Completed\n"), 0o644)
	if code, out, errOut := rotaStdin(t, dir, "", "round", "start", "--holder-pid", strconv.Itoa(os.Getpid()), "--base", "main", "--slots", "1"); code != 0 {
		t.Fatalf("round start: %d %s %s", code, out, errOut)
	}
	var err error
	if cd, err = rotastatetest.CommonDir(dir); err != nil {
		t.Fatal(err)
	}
	l, _, err := roundlease.DefaultEnv().Read(cd)
	if err != nil {
		t.Fatal(err)
	}
	if err := roundtick.SaveState(cd, l.Round, roundtick.Result{Held: map[string]string{"ben": "12"}}); err != nil {
		t.Fatal(err)
	}
	return dir, cd, l.Round
}

func windDown(t *testing.T, dir string, args ...string) (int, string, string) {
	t.Helper()
	return rotaStdin(t, dir, "", append([]string{"round", "wind-down", "--holder-pid", strconv.Itoa(os.Getpid())}, args...)...)
}

// A red verify followed by a later error still leaves the autopilot stopped.
func TestWindDownVerifyFailedThenErrorStaysStopped(t *testing.T) {
	dir, cd, rnd := startedRound(t, `"exit 3"`)
	// An unreadable registry fails WindDown after the verify went red.
	if err := os.WriteFile(filepath.Join(dir, ".rota", "workers.json"), []byte("{not json"), 0o644); err != nil {
		t.Fatal(err)
	}
	code, out, errOut := windDown(t, dir)
	if code == 0 || strings.Contains(out, "verdict") {
		t.Fatalf("want an error exit before any result (exit %d)\n%s%s", code, out, errOut)
	}
	st, err := roundtick.LoadState(cd, rnd)
	if err != nil {
		t.Fatal(err)
	}
	if !st.Stopped || st.StoppedReason != roundtick.StopVerifyFailed {
		t.Errorf("a red verify then an error must stay stopped with its reason: %+v\n%s%s", st, out, errOut)
	}
	if !strings.Contains(errOut, "autopilot stays stopped") {
		t.Errorf("error path lacks the stays-stopped line:\n%s", errOut)
	}
}

// A wind-down that fails before it verifies restores the stopped state it
// found: main may still be red from an earlier call.
func TestWindDownPreVerifyErrorRestoresStopped(t *testing.T) {
	dir, cd, rnd := startedRound(t, `"true"`)
	if err := roundtick.SetStop(cd, rnd, true, roundtick.StopVerifyFailed); err != nil {
		t.Fatal(err)
	}
	// A base that is not checked out is refused before the verify runs.
	gittest.Run(t, dir, "checkout", "-q", "-b", "elsewhere")
	code, out, errOut := windDown(t, dir)
	if code == 0 {
		t.Fatalf("want a refusal, got 0\n%s%s", out, errOut)
	}
	st, err := roundtick.LoadState(cd, rnd)
	if err != nil {
		t.Fatal(err)
	}
	if !st.Stopped || st.StoppedReason != roundtick.StopVerifyFailed {
		t.Errorf("a pre-verify error must restore the prior stop and its reason: %+v\n%s%s", st, out, errOut)
	}
}

// After a red verify the tick says the base failed; a plain wind-down stop
// (still running) says only that wind-down has the round.
func TestTickStoppedMessagesNameTheReason(t *testing.T) {
	dir, cd, rnd := startedRound(t, `"true"`)
	tick := func() string {
		code, out, errOut := rotaStdin(t, dir, "", "round", "tick", "--holder-pid", strconv.Itoa(os.Getpid()))
		if code == 0 {
			t.Fatalf("a stopped tick must refuse\n%s%s", out, errOut)
		}
		return out + errOut
	}
	if err := roundtick.SetStop(cd, rnd, true, roundtick.StopVerifyFailed); err != nil {
		t.Fatal(err)
	}
	if got := tick(); !strings.Contains(got, "failed the wind-down verify") || !strings.Contains(got, "rota round wind-down") || strings.Contains(got, "lease") {
		t.Errorf("red-base tick message wrong:\n%s", got)
	}
	if err := roundtick.SetStop(cd, rnd, true, ""); err != nil {
		t.Fatal(err)
	}
	if got := tick(); !strings.Contains(got, "stopped by `rota round wind-down`") || strings.Contains(got, "failed the wind-down verify") || strings.Contains(got, "round start takes the lease") {
		t.Errorf("plain-stop tick message wrong:\n%s", got)
	}
}

// The autopilot watch ends the same way and names the same reason in its note.
func TestWatchStoppedNoteNamesTheReason(t *testing.T) {
	c, root, _ := fillTickFixture(t, `"light"`, true, true)
	cd, err := rotastatetest.CommonDir(root)
	if err != nil {
		t.Fatal(err)
	}
	set, err := c.deps().roundSettings(root, roundConfigRequired)
	if err != nil {
		t.Fatal(err)
	}
	watch := func() string {
		now := c.deps().Now()
		env := roundwatch.Env{
			Now:   func() time.Time { return now },
			Local: func() roundwatch.Snapshot { return roundwatch.Snapshot{} },
			Wait: func(_ context.Context, d time.Duration) (*roundwatch.SlotNews, error) {
				now = now.Add(d)
				return nil, nil
			},
			Sleep: func(_ context.Context, d time.Duration) { now = now.Add(d) },
		}
		res, err := autopilotWatch(c, context.Background(), env, roundwatch.Opts{Heartbeat: 2 * time.Minute, Poll: time.Minute}, set, root, cd, c.deps().LeaseEnv(), "", scopePID, time.Minute)
		if err != nil {
			t.Fatal(err)
		}
		return res.Text
	}
	if err := roundtick.SetStop(cd, 1, true, roundtick.StopVerifyFailed); err != nil {
		t.Fatal(err)
	}
	if got := watch(); !strings.Contains(got, "autopilot\tstopped\t") || !strings.Contains(got, "failed the wind-down verify") || strings.Contains(got, "lease") {
		t.Errorf("red-base watch note wrong:\n%s", got)
	}
	if err := roundtick.SetStop(cd, 1, true, ""); err != nil {
		t.Fatal(err)
	}
	if got := watch(); !strings.Contains(got, "stopped by `rota round wind-down`") || strings.Contains(got, "failed the wind-down verify") {
		t.Errorf("plain-stop watch note wrong:\n%s", got)
	}
}

func TestWindDownVerifiedBaseJSONAndReverify(t *testing.T) {
	for _, force := range []bool{false, true} {
		t.Run(strconv.FormatBool(force), func(t *testing.T) {
			dir := workerProject(t, `{"test":{"full":["touch ran-marker"]}}`)
			cd, err := rotastatetest.CommonDir(dir)
			if err != nil {
				t.Fatal(err)
			}
			le := roundlease.DefaultEnv()
			if _, _, _, err := le.Acquire(cd, dir, roundlease.Holder{PID: os.Getpid(), Start: 1}, 1); err != nil {
				t.Fatal(err)
			}
			le.Alive = func(p int) bool { return p == os.Getpid() }
			le.StartTime = func(p int) (uint64, bool) { return 1, p == os.Getpid() }
			rec := worker.VerifiedBase{Base: "main", Commit: gittest.Run(t, dir, "rev-parse", "HEAD"), Tree: gittest.Run(t, dir, "rev-parse", "HEAD^{tree}"), By: "gate", Target: "ben", At: "2026-12-04T20:00:00Z", Commands: []string{"touch ran-marker"}}
			if err := worker.RecordVerifiedBase(context.Background(), git.Exec, dir, rec); err != nil {
				t.Fatal(err)
			}
			chdirForTest(t, dir)
			d := testDeps()
			d.LeaseEnv = func() roundlease.Env { return le }
			args := []string{"round", "wind-down", "--json", "--holder-pid", strconv.Itoa(os.Getpid())}
			if force {
				args = append(args, "--reverify")
			}
			var so, se strings.Builder
			code := mainWith(d, args, strings.NewReader(""), &so, &se)
			if code != 0 {
				t.Fatalf("exit %d: %s%s", code, so.String(), se.String())
			}
			var out struct {
				Data struct {
					VerifyReused *worker.VerifiedBase `json:"verifyReused"`
					Verified     []string             `json:"verified"`
				} `json:"data"`
			}
			if err := json.Unmarshal([]byte(so.String()), &out); err != nil {
				t.Fatal(err)
			}
			if (out.Data.VerifyReused != nil) == force {
				t.Fatalf("reuse metadata: %s", so.String())
			}
			if len(out.Data.Verified) != 1 {
				t.Fatalf("verified commands missing: %s", so.String())
			}
			_, markerErr := os.Stat(filepath.Join(dir, "ran-marker"))
			if force && markerErr != nil || !force && !os.IsNotExist(markerErr) {
				t.Fatalf("force=%v marker error=%v", force, markerErr)
			}
			if !force && (out.Data.VerifyReused.Commit != rec.Commit || !strings.Contains(se.String(), "VERIFY-REUSED")) {
				t.Fatalf("record missing: %s%s", so.String(), se.String())
			}
		})
	}
}

func TestWindDownRefusesNoVerifyWithReverify(t *testing.T) {
	dir := workerProject(t, `{"test":{"full":["touch ran-marker"]}}`)
	chdirForTest(t, dir)
	var so, se strings.Builder
	code := mainWith(testDeps(), []string{"round", "wind-down", "--no-verify", "--reverify"}, strings.NewReader(""), &so, &se)
	if code != ExitUsage || !strings.Contains(se.String(), "--no-verify") || !strings.Contains(se.String(), "--reverify") {
		t.Fatalf("exit %d, want %d naming both flags: %s%s", code, ExitUsage, so.String(), se.String())
	}
	if _, err := os.Stat(filepath.Join(dir, "ran-marker")); !os.IsNotExist(err) {
		t.Fatalf("test.full ran on a refused call: %v", err)
	}
}

// A tracker that will not open cannot release a claim: wind-down refuses
// before it parks, so the slot keeps its claim id for the retry. A slot with
// no claim loses nothing, and the round ends with a warning.
func TestWindDownWithBrokenTrackerKeepsClaims(t *testing.T) {
	for _, tc := range []struct{ name, claim string }{{"claim held", "ben@1"}, {"no claim", ""}} {
		t.Run(tc.name, func(t *testing.T) {
			dir, _, _ := startedRound(t, `"true"`)
			if _, err := worker.UpdateSlot(dir, "ben", func(s *worker.Slot) { s.SetTask("7"); s.SetClaimID(tc.claim) }); err != nil {
				t.Fatal(err)
			}
			cfg := filepath.Join(dir, ".rota", "config.json")
			raw, err := os.ReadFile(cfg)
			if err != nil {
				t.Fatal(err)
			}
			broken := strings.Replace(string(raw), "{", `{"forge":{"provider":"github"},"issues":{"source":"github"},`, 1)
			if err := os.WriteFile(cfg, []byte(broken), 0o644); err != nil {
				t.Fatal(err)
			}
			chdirForTest(t, dir)
			d := testDeps()
			d.NewTracker = func(context.Context, string, any) (backlog.Tracker, error) { return nil, errors.New("tracker offline") }
			orig := d.RoundEnv
			d.RoundEnv = func(ctx context.Context, root string, o RoundOpts) round.Env {
				e := orig(ctx, root, o)
				e.Forge = nil // the tracker is down; no test reaches a real forge
				return e
			}
			var so, se strings.Builder
			code := mainWith(d, []string{"round", "wind-down", "--no-verify", "--holder-pid", strconv.Itoa(os.Getpid())}, strings.NewReader(""), &so, &se)
			reg, err := worker.LoadRegistry(dir)
			if err != nil {
				t.Fatal(err)
			}
			var got string
			for _, s := range reg.Slots() {
				if s.Name() == "ben" {
					got = s.ClaimID()
				}
			}
			if got != tc.claim {
				t.Errorf("claim id = %q, want %q (exit %d)\n%s%s", got, tc.claim, code, so.String(), se.String())
			}
			if !strings.Contains(se.String(), "tracker offline") {
				t.Errorf("the tracker error is not reported:\n%s", se.String())
			}
			if want := map[bool]int{true: ExitUnavailable, false: 0}[tc.claim != ""]; code != want {
				t.Errorf("exit %d, want %d\n%s%s", code, want, so.String(), se.String())
			}
		})
	}
}

func TestWindDownUnreadableStateRefusesBeforeVerify(t *testing.T) {
	dir, cd, _ := startedRound(t, `"touch verified"`)
	path := rotastate.File(cd, roundtick.StateFile)
	const truncated = `{"round":1,"stopped":true,`
	if err := os.WriteFile(path, []byte(truncated), 0o644); err != nil {
		t.Fatal(err)
	}
	code, out, errOut := windDown(t, dir)
	if code == 0 || !strings.Contains(errOut, "state file unreadable") {
		t.Fatalf("want unreadable state refusal, exit %d: %s%s", code, out, errOut)
	}
	if _, err := os.Stat(filepath.Join(dir, "verified")); !os.IsNotExist(err) {
		t.Fatalf("verify ran despite unreadable stop: %v", err)
	}
	got, err := os.ReadFile(path)
	if err != nil || string(got) != truncated {
		t.Fatalf("state overwritten: %q, %v", got, err)
	}
}

// An unreadable gate audit shows in the summary table instead of passing as a
// round with no gate data: `round summary` and wind-down tell the same story (#5612).
func TestSummaryNamesAnUnreadableAudit(t *testing.T) {
	dir := workerProject(t, `{}`)
	seedLedger(t, dir)
	if err := os.MkdirAll(filepath.Join(dir, gate.AuditFile), 0o755); err != nil { // a directory cannot be read as the log
		t.Fatal(err)
	}
	_, text, ok := windDownSummary(dir, 2)
	if !ok || !strings.Contains(text, "gate audit unreadable") {
		t.Errorf("wind-down summary lacks the audit warning:\n%s", text)
	}
	code, out, _ := rotaInWith(t, testDeps(), dir, "round", "summary")
	if code != 0 || !strings.Contains(out, "gate audit unreadable") {
		t.Errorf("round summary: exit %d, lacks the audit warning:\n%s", code, out)
	}
}
