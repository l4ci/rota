package cli

import (
	"bytes"
	"context"
	"github.com/l4ci/rota/internal/config"
	"github.com/l4ci/rota/internal/harness"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/l4ci/rota/internal/cfgdir"
	"github.com/l4ci/rota/internal/gittest"
	"github.com/l4ci/rota/internal/proc"
	"github.com/l4ci/rota/internal/round"
	"github.com/l4ci/rota/internal/roundcfg"
	"github.com/l4ci/rota/internal/roundwatch"
	"github.com/l4ci/rota/internal/tracker"
	"github.com/l4ci/rota/internal/verdict"
	"github.com/l4ci/rota/internal/worker"
)

// reviewForge answers the GitHub calls of the review poll for PR 9: one
// reviewer comment on the thread, no reviews, and POSTs recorded.
type reviewForge struct {
	comments []string // thread comment bodies, oldest first
	posted   []string
	calls    []string
	// failReads makes the thread read fail.
	failReads bool
	// undated serves the comments without a created_at.
	undated     bool
	prState     string // the PR's state; "" is OPEN
	head        string // "" keeps the default head used by older fixtures
	prViewError string // forge CLI stderr when reading the PR fails
	// failPosts makes posting a comment fail.
	failPosts bool
	// openPRs is the JSON `gh pr list --state open` serves; "" means no open PR.
	openPRs string
}

func (f *reviewForge) exec(_ context.Context, cmd proc.Cmd) (proc.Result, error) {
	line := cmd.Name + " " + strings.Join(cmd.Args, " ")
	f.calls = append(f.calls, line)
	switch {
	case strings.HasPrefix(line, "gh pr view 9"):
		if f.prViewError != "" {
			return proc.Result{Stderr: f.prViewError, ExitCode: 1}, nil
		}
		state := f.prState
		if state == "" {
			state = "OPEN"
		}
		head := f.head
		if head == "" {
			head = "abc123"
		}
		return proc.Result{Stdout: `{"headRefName":"nia/577-x","headRefOid":"` + head + `","baseRefName":"main","state":"` + state + `"}`}, nil
	case strings.HasPrefix(line, "gh pr list --state open"):
		if f.openPRs == "" {
			return proc.Result{Stdout: "[]"}, nil
		}
		return proc.Result{Stdout: f.openPRs}, nil
	case strings.Contains(line, "-X POST"):
		if f.failPosts {
			return proc.Result{Stderr: "boom", ExitCode: 1}, nil
		}
		for _, a := range cmd.Args {
			if b, ok := strings.CutPrefix(a, "body="); ok {
				f.posted = append(f.posted, b)
			}
		}
		return proc.Result{Stdout: `{"id":77}`}, nil
	case strings.Contains(line, "issues/comments/77"):
		return proc.Result{Stdout: `{"id":77,"html_url":"https://github.com/o/r/pull/9#issuecomment-77"}`}, nil
	case f.failReads && strings.Contains(line, "issues/9/comments"):
		return proc.Result{Stderr: "boom", ExitCode: 1}, nil
	case strings.Contains(line, "issues/9/comments"):
		var rows []string
		for i, b := range f.comments {
			bj := strings.ReplaceAll(strings.ReplaceAll(b, `\`, `\\`), "\n", `\n`)
			bj = strings.ReplaceAll(bj, `"`, `\"`)
			at := `,"created_at":"2026-10-08T10:0` + string(rune('0'+i)) + `:00Z"`
			if f.undated {
				at = ""
			}
			rows = append(rows, `{"id":`+string(rune('1'+i))+`,"body":"`+bj+`","user":{"login":"rev"}`+at+`}`)
		}
		return proc.Result{Stdout: "[" + strings.Join(rows, ",") + "]"}, nil
	case strings.Contains(line, "pulls/9/reviews"), strings.Contains(line, "pulls/9/comments"):
		return proc.Result{Stdout: "[]"}, nil
	}
	return proc.Result{Stderr: "unexpected call: " + line, ExitCode: 2}, nil
}

func useReviewForge(f *reviewForge) *Deps {
	deps := testDeps()
	deps.TrackerOptions = []tracker.Option{tracker.WithExec(f.exec, func(n string) (string, error) { return "/fake/" + n, nil })}
	return deps
}

// doneSlot seeds slot nia as done on issue 577 with PR 9.
func doneSlot(t *testing.T, dir string) {
	t.Helper()
	write := func(p, s string) {
		if err := os.WriteFile(filepath.Join(dir, p), []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write(filepath.Join(".rota", "workers.json"), `{"slots":[{"name":"nia","task":"577","branch":"nia/577-x","state":"done","pr":"https://github.com/o/r/pull/9"}]}`)
}

func TestRoundReviewRelayNothingToRelay(t *testing.T) {
	dir := workerProject(t, ghCfg)
	doneSlot(t, dir)
	f := &reviewForge{}
	code, out, errOut := rotaInWith(t, useReviewForge(f), dir, "round", "review-relay", "nia", "--json")
	if d := data(t, out); code != 0 || d["items"] != 0.0 || d["changed"] != false {
		t.Fatalf("%d %v %s", code, d, errOut)
	}
}

func TestRoundReviewRelayIgnoresSuppressedReports(t *testing.T) {
	const head = "abcdef1234"
	dir := workerProject(t, ghCfg)
	doneSlot(t, dir)
	report := verdict.NewRecord(verdict.ReviewQuality, verdict.Fail, head, verdict.Body{Summary: "recovered failure"}, testNow)
	report.FromReport = true
	local := verdict.NewRecord(verdict.QA, verdict.Pass, head, verdict.Body{}, testNow)
	for _, r := range []verdict.Record{report, local} {
		if _, err := verdict.AddBranch(dir, "nia/577-x", r); err != nil {
			t.Fatal(err)
		}
	}
	f := &reviewForge{head: head}
	deps := useReviewForge(f)
	code, out, errs := rotaInWith(t, deps, dir, "round", "review-relay", "nia", "--json")
	if d := data(t, out); code != 0 || d["changed"] != false {
		t.Errorf("suppressed report triggered a relay: exit=%d, %v, %s", code, d, errs)
	}
	c := &Ctx{Deps: deps, ctx: context.Background(), Stderr: io.Discard}
	if got := watchForge(context.Background(), c, dir, &watchWarned{})[roundwatch.ReviewKey("nia")]; got != "" {
		t.Errorf("suppressed report is pending in the watch: %q", got)
	}
	reg := worker.LoadRegistryTolerant(dir)
	if reg.Bounces("577") != 0 || reg.Slot("nia").ReviewSeen() != "" {
		t.Fatal("suppressed report changed bounce count or review cursor")
	}
}

func TestRoundReviewRelayPRViewTrackerError(t *testing.T) {
	dir := workerProject(t, ghCfg)
	doneSlot(t, dir)
	report := verdict.NewRecord(verdict.ReviewQuality, verdict.Fail, "abcdef1234", verdict.Body{Summary: "recovered failure"}, testNow)
	report.FromReport = true
	if _, err := verdict.AddBranch(dir, "nia/577-x", report); err != nil {
		t.Fatal(err)
	}
	f := &reviewForge{prViewError: "To get started, please run: gh auth login"}
	code, out, errs := rotaInWith(t, useReviewForge(f), dir, "round", "review-relay", "nia", "--json")
	if code != 5 {
		t.Fatalf("PRView authentication error: exit=%d, want 5; stdout=%s stderr=%s", code, out, errs)
	}
	if strings.Contains(out+errs, "this is a bug in rota") {
		t.Fatalf("tracker error received an internal-error hint: %s %s", out, errs)
	}
	reg := worker.LoadRegistryTolerant(dir)
	if reg.Bounces("577") != 0 || reg.Slot("nia").ReviewSeen() != "" || len(f.posted) != 0 {
		t.Fatal("PRView error must stop the relay without consuming or posting review input")
	}
}

func TestReviewOptsKeepsOnlyApplicableReports(t *testing.T) {
	const head, old = "abcdef1234", "1234567abc"
	dir := workerProject(t, ghCfg)
	doneSlot(t, dir)
	for _, r := range []verdict.Record{
		{Kind: verdict.ReviewCross, Verdict: verdict.Fail, Sha: old, FromReport: true, RecordedAt: "2026-10-08T10:00:00Z", Findings: []verdict.Finding{{Severity: "major", Title: "obsolete finding"}}},
		{Kind: verdict.ReviewQuality, Verdict: verdict.Fail, Sha: head, FromReport: true, RecordedAt: "2026-10-08T11:00:00Z", Findings: []verdict.Finding{{Severity: "major", Title: "current finding"}}},
	} {
		if _, err := verdict.AddBranch(dir, "nia/577-x", r); err != nil {
			t.Fatal(err)
		}
	}
	c := &Ctx{Deps: useReviewForge(&reviewForge{head: head}), ctx: context.Background(), Stderr: io.Discard}
	o, err := reviewOpts(c, dir, roundcfg.Settings{}, "nia")
	if err != nil {
		t.Fatal(err)
	}
	if o.Verdict == nil || !strings.Contains(o.Verdict.Text, "current finding") || strings.Contains(o.Verdict.Text, "obsolete finding") {
		t.Fatalf("relay must keep the current report alone: %+v", o.Verdict)
	}
	if len(o.OpenFindings) != 1 || o.OpenFindings[0] != "[major] current finding" {
		t.Fatalf("fresh transfer findings = %v", o.OpenFindings)
	}
}

func TestRoundReviewRelayUnknownSlotAndBusySlot(t *testing.T) {
	dir := workerProject(t, ghCfg)
	doneSlot(t, dir)
	deps := useReviewForge(&reviewForge{comments: []string{"fix it"}})
	if code, _, _ := rotaInWith(t, deps, dir, "round", "review-relay", "zed"); code != 3 {
		t.Errorf("unknown slot: %d, want 3", code)
	}
	if err := worker.Update(dir, func(d *worker.Doc) { _ = d.Slot("nia").MarkState("busy", "") }); err != nil {
		t.Fatal(err)
	}
	code, out, _ := rotaInWith(t, deps, dir, "round", "review-relay", "nia", "--json")
	if d := data(t, out); code != 4 || d["blockedBy"] != "state" {
		t.Errorf("busy slot: %d %v", code, d)
	}
}

func TestWatchForgeReportsReviewInputOnADoneSlot(t *testing.T) {
	dir := workerProject(t, ghCfg)
	doneSlot(t, dir)
	f := &reviewForge{comments: []string{"please rename x"}}
	deps := useReviewForge(f)
	c := &Ctx{Deps: deps, ctx: context.Background(), Stderr: io.Discard}
	key := roundwatch.ReviewKey("nia")
	if got := watchForge(context.Background(), c, dir, &watchWarned{})[key]; got != "1 from rev https://github.com/o/r/pull/9 (batch 2026-10-08T10:00:00Z#n1)" {
		t.Fatalf("review key %q", got)
	}
	// Polling again reports the same thing: nothing consumed the batch.
	if got := watchForge(context.Background(), c, dir, &watchWarned{})[key]; got != "1 from rev https://github.com/o/r/pull/9 (batch 2026-10-08T10:00:00Z#n1)" {
		t.Fatalf("second poll %q", got)
	}
	// The worker's own reply and a consumed cursor are not review input.
	f.comments = []string{"Fixed in abc.\n<!-- rota:worker-reply nia -->"}
	if got, ok := watchForge(context.Background(), c, dir, &watchWarned{})[key]; ok {
		t.Fatalf("worker's own reply reported as review: %q", got)
	}
	f.comments = []string{"please rename x"}
	if err := worker.Update(dir, func(d *worker.Doc) { d.Slot("nia").SetReviewSeen("2026-10-08T10:00:00Z#n1") }); err != nil {
		t.Fatal(err)
	}
	if got, ok := watchForge(context.Background(), c, dir, &watchWarned{})[key]; ok {
		t.Fatalf("consumed batch reported again: %q", got)
	}
	// A busy slot is not polled.
	if err := worker.Update(dir, func(d *worker.Doc) { d.Slot("nia").SetReviewSeen(""); _ = d.Slot("nia").MarkState("busy", "") }); err != nil {
		t.Fatal(err)
	}
	if got, ok := watchForge(context.Background(), c, dir, &watchWarned{})[key]; ok {
		t.Fatalf("busy slot polled: %q", got)
	}
}

const prURL = "https://github.com/o/r/pull/9"

func reviewCtx(t *testing.T, f *reviewForge) (*Ctx, string, *bytes.Buffer) {
	t.Helper()
	dir := workerProject(t, ghCfg)
	doneSlot(t, dir)
	var errBuf bytes.Buffer
	c := &Ctx{Deps: useReviewForge(f), ctx: context.Background(), Stderr: &errBuf}
	return c, dir, &errBuf
}

// Under manual a waiting review is reported and never holds the merge.
func TestReviewStepManualReportsAndDoesNotHold(t *testing.T) {
	c, dir, _ := reviewCtx(t, &reviewForge{comments: []string{"please rename x"}})
	got := reviewStep(c, dir, roundcfg.Settings{MaxBounces: 3, ReviewLoop: roundcfg.ReviewLoopManual}, "nia")
	if !got.Pending || got.Hold || got.Relayed || got.Detail != "1 from rev "+prURL {
		t.Fatalf("%+v", got)
	}
}

// At the cap the pending batch maps to a held Pending outcome.
func TestReviewStepAutoAtTheCapIsPendingAndHeld(t *testing.T) {
	c, dir, _ := reviewCtx(t, &reviewForge{comments: []string{"please rename x"}})
	if err := worker.Update(dir, func(d *worker.Doc) { d.Slot("nia").SetHandle("w1:t1") }); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		if _, err := recordBounceVia(worker.Env{Config: worker.NoConfig}, dir, "577", "", ""); err != nil {
			t.Fatal(err)
		}
	}
	got := reviewStep(c, dir, roundcfg.Settings{MaxBounces: 2, ReviewLoop: roundcfg.ReviewLoopAuto}, "nia")
	if !got.Pending || !got.Hold || !strings.Contains(got.Detail, "bounce cap") {
		t.Fatalf("%+v", got)
	}
}

// The review poll must not skip silently when the round config cannot load.
func TestWatchForgeSurfacesABadRoundConfig(t *testing.T) {
	c, dir, errBuf := reviewCtx(t, &reviewForge{comments: []string{"x"}})
	if err := os.WriteFile(filepath.Join(dir, ".rota", "config.json"), []byte(`{"round":{"maxBounces":"many"}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := roundcfg.FromConfig(config.Load(cfgdir.OSEnv(), dir)); err == nil {
		t.Skip("config still loads")
	}
	warned := &watchWarned{}
	watchForge(context.Background(), c, dir, warned)
	watchForge(context.Background(), c, dir, warned)
	if n := strings.Count(errBuf.String(), "review poll skipped"); n != 1 {
		t.Fatalf("want one stderr note, got %d: %q", n, errBuf.String())
	}
	// The once-flag belongs to the watch's own state, not to Ctx: a fresh state notes again.
	watchForge(context.Background(), c, dir, &watchWarned{})
	if n := strings.Count(errBuf.String(), "review poll skipped"); n != 2 {
		t.Fatalf("a fresh watch state must note again, got %d: %q", n, errBuf.String())
	}
}

func TestFailVerdictReadsAFailReview(t *testing.T) {
	if failVerdict(nil) != nil {
		t.Fatal("a verdict from nowhere")
	}
	rec := verdict.NewRecord(verdict.ReviewSpec, verdict.Fail, "abcdef1234", verdict.Body{Summary: "bad", Findings: []verdict.Finding{{Severity: "major", Title: "no test", File: "a.go", Line: 3}}}, testNow)
	v := failVerdict([]verdict.Record{rec})
	if v == nil || !strings.Contains(v.Text, verdict.ReviewSpec+" FAIL at abcdef1: bad") || !strings.Contains(v.Text, "[major] no test (a.go:3)") {
		t.Fatalf("%+v", v)
	}
}

// A CONCERNS verdict with a blocking finding is Failing (it may be bounced) but
// not an effective FAIL: the relay input reads the narrow RelayFailing, so it relays
// nothing. Swapping the two predicates at either call site fails this test.
func TestRelayInputIgnoresConcernsWithABlocker(t *testing.T) {
	rec := verdict.NewRecord(verdict.ReviewQuality, verdict.Concerns, "abcdef1234", verdict.Body{Summary: "meh", Findings: []verdict.Finding{{Severity: "major", Title: "real"}}}, testNow)
	if !rec.Failing() {
		t.Fatal("fixture must be Failing, or the test proves nothing")
	}
	list := []verdict.Record{rec}
	if v := failVerdict(list); v != nil {
		t.Errorf("failVerdict relayed a CONCERNS verdict: %+v", v)
	}
	if got := openFindings(list); got != nil {
		t.Errorf("openFindings listed a CONCERNS verdict: %v", got)
	}
}

// A FAIL verdict whose timestamp does not parse cannot be ordered against the
// review cursor, so it is not relayed.
func TestFailVerdictIgnoresAnUnparseableTimestamp(t *testing.T) {
	rec := verdict.NewRecord(verdict.ReviewSpec, verdict.Fail, "abcdef1234", verdict.Body{Summary: "bad"}, testNow)
	rec.RecordedAt = "yesterday"
	if v := failVerdict([]verdict.Record{rec}); v != nil {
		t.Fatalf("%+v", v)
	}
}

func TestRelayInputCarriesBothCoreFailures(t *testing.T) {
	for _, reverse := range []bool{false, true} {
		spec := verdict.NewRecord(verdict.ReviewSpec, verdict.Fail, "abcdef1234", verdict.Body{Findings: []verdict.Finding{{Severity: "major", Title: "missing requirement"}}}, testNow)
		quality := verdict.NewRecord(verdict.ReviewQuality, verdict.Fail, "abcdef1234", verdict.Body{Findings: []verdict.Finding{{Severity: "major", Title: "unsafe implementation"}}}, testNow)
		list := []verdict.Record{spec, quality}
		if reverse {
			list = []verdict.Record{quality, spec}
		}
		v := failVerdict(list)
		if v == nil || !strings.Contains(v.Text, "review-spec FAIL") || !strings.Contains(v.Text, "review-quality FAIL") || !strings.Contains(v.Text, "missing requirement") || !strings.Contains(v.Text, "unsafe implementation") {
			t.Errorf("reverse=%v: relay lost a core failure: %+v", reverse, v)
		}
		if got := openFindings(list); len(got) != 2 || got[0] != "[major] missing requirement" || got[1] != "[major] unsafe implementation" {
			t.Errorf("reverse=%v: open findings = %v", reverse, got)
		}
	}
}

// review-relay reads the round settings once, from the round env: a faked
// Deps.RoundEnv decides the cap the verb reports, not a second config load.
func TestRoundReviewRelayTakesSettingsFromRoundEnv(t *testing.T) {
	dir := workerProject(t, ghCfg)
	doneSlot(t, dir)
	deps := useReviewForge(&reviewForge{})
	base := deps.RoundEnv
	deps.RoundEnv = func(ctx context.Context, root string, o RoundOpts) round.Env {
		e := base(ctx, root, o)
		e.Round.MaxBounces = 7
		return e
	}
	code, out, errOut := rotaInWith(t, deps, dir, "round", "review-relay", "nia", "--json")
	if d := data(t, out); code != 0 || d["max"] != 7.0 {
		t.Fatalf("%d %v %s", code, d, errOut)
	}
}

// An invalid round.* key keeps the verb's documented exit 3 (resolution).
func TestRoundReviewRelayBadRoundConfigExits3(t *testing.T) {
	dir := workerProject(t, ghCfg)
	doneSlot(t, dir)
	if err := os.WriteFile(filepath.Join(dir, ".rota", "config.json"), []byte(`{"round":{"maxBounces":"many"}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := roundcfg.FromConfig(config.Load(cfgdir.OSEnv(), dir)); err == nil {
		t.Skip("config still loads")
	}
	code, _, errOut := rotaInWith(t, useReviewForge(&reviewForge{}), dir, "round", "review-relay", "nia")
	if code != 3 || !strings.Contains(errOut, "round.maxBounces") {
		t.Fatalf("%d %s", code, errOut)
	}
}

// relaySlot seeds w1 as a done slot with PR 9 and a session, and returns the
// relay brief path.
func relaySlot(t *testing.T, f *reviewForge) (*Ctx, string, string) {
	t.Helper()
	deps := useReviewForge(f)
	useHost(deps, &cliHost{inSession: true})
	dir := workerProject(t, ghCfg)
	rotaInWith(t, deps, dir, "worker", "pool", "init", "--slots", "1", "--base", "main")
	rotaInWith(t, deps, dir, "worker", "dispatch", "w1", "--task", "577", "--body-file", filepath.Join(dir, "go.mod"))
	handBack(t, dir)
	brief := filepath.Join(t.TempDir(), "relay.md")
	if err := os.WriteFile(brief, []byte("REVIEW "+prURL+" (1 items)\nItem 1: please rename x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return &Ctx{Deps: deps, ctx: context.Background(), Stderr: io.Discard}, dir, brief
}

// handBack marks w1 done on PR 9: the worker handed the PR back.
func handBack(t *testing.T, dir string) {
	t.Helper()
	if err := worker.Update(dir, func(d *worker.Doc) {
		s := d.Slot("w1")
		s.SetPR(prURL)
		_ = s.MarkState("done", "")
	}); err != nil {
		t.Fatal(err)
	}
}

// `worker dispatch --relay --review-through` consumes the review input the
// relay carried: the next watch poll does not report it again, and a comment
// that landed after the read is reported (#1866).
func TestWorkerDispatchRelayConsumesWhatItCarried(t *testing.T) {
	f := &reviewForge{comments: []string{"please rename x"}} // dated 10:00:00
	c, dir, brief := relaySlot(t, f)
	key := roundwatch.ReviewKey("w1")
	if got := watchForge(context.Background(), c, dir, &watchWarned{})[key]; got == "" {
		t.Fatal("setup: the comment should be pending")
	}
	// A second comment lands after the orchestrator's read (10:00:30) and before the relay.
	f.comments = append(f.comments, "and the other thing") // dated 10:01:00
	if code, _, errOut := rotaInWith(t, c.Deps, dir, "worker", "dispatch", "w1", "--body-file", brief, "--relay", "--review-through", "2026-10-08T10:00:30Z"); code != 0 {
		t.Fatalf("relay: %d %s", code, errOut)
	}
	handBack(t, dir) // the worker reworks and hands the PR back
	if got := watchForge(context.Background(), c, dir, &watchWarned{})[key]; got != "1 from rev "+prURL+" (batch 2026-10-08T10:01:00Z#n2)" {
		t.Fatalf("only the later comment is pending: %q", got)
	}
	// With the later comment gone, nothing is pending: the relayed one was consumed.
	f.comments = f.comments[:1]
	if got, ok := watchForge(context.Background(), c, dir, &watchWarned{})[key]; ok {
		t.Fatalf("relayed batch reported again: %q", got)
	}
}

func TestWorkerDispatchExplicitPRConsumesItsReviewInput(t *testing.T) {
	for _, tc := range []struct {
		name            string
		queued, support bool
	}{
		{name: "own PR on main"},
		{name: "own PR on support", support: true},
		{name: "queued PR on support", queued: true, support: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := &reviewForge{comments: []string{"please rename x"}}
			c, dir, brief := relaySlot(t, f)
			gittest.Run(t, dir, "remote", "add", "origin", "https://github.com/o/r.git")
			fake := issueFixture()
			fake.Issues[0].Key = tracker.NumKey(577)
			c.Deps.NewTracker = withTracker(t, fake).NewTracker
			if tc.support {
				write(t, filepath.Join(dir, ".rota", "config.json"), `{"forge":{"provider":"github"},"issues":{"source":"github"},"round":{"support":"mac"}}`)
				writeLocalConfig(t, dir, `{"round":{"role":"support"}}`)
			}
			if err := worker.Update(dir, func(d *worker.Doc) {
				s := d.Slot("w1")
				s.SetTask("577")
				if tc.queued {
					d.QueuePR(worker.QueuedPR{From: "w1", Issue: s.HeldID(), PR: s.PR(), Branch: s.Branch(), Base: "main"})
					s.SetTask("578")
					// The queued record wins even while the slot still names this PR.
				}
			}); err != nil {
				t.Fatal(err)
			}
			code, out, errs := rotaInWith(t, c.Deps, dir, "worker", "dispatch", "w1", "--body-file", brief, "--relay", "--pr", "9", "--review-through", "2026-10-08T10:00:30Z")
			if code != 0 || strings.Contains(errs, "warning") || strings.Contains(errs, "no longer on the review list") {
				t.Errorf("targeted review relay: %d %s %s", code, out, errs)
			}
			reg := worker.LoadRegistryTolerant(dir)
			if tc.queued {
				if reg.QueuedPR("9").ReviewSeen == "" || reg.Slot("w1").ReviewSeen() != "" {
					t.Error("cursor must move only on the queued PR")
				}
				if len(reg.QueuedPR("9").Relays) != 1 || len(reg.Slot("w1").Relays()) != 0 {
					t.Error("relay must be logged only on the queued PR")
				}
			} else {
				if reg.Slot("w1").ReviewSeen() == "" {
					t.Error("cursor must move on the slot's own PR")
				}
				if len(reg.Slot("w1").Relays()) != 1 {
					t.Error("relay must be logged on the slot")
				}
			}
			comments := fake.Issues[0].Comments
			if tc.support {
				if len(comments) != 1 || !strings.Contains(comments[0].Body, "<!-- rota:relay round=") || !strings.Contains(comments[0].Body, "please rename x") {
					t.Errorf("support relay must post on issue 577: %v", comments)
				}
			} else if len(comments) != 0 {
				t.Error("main must not post a support relay")
			}
		})
	}
}

func TestWorkerDispatchReviewCursorPreservesNewestQueuedPR(t *testing.T) {
	f := &reviewForge{comments: []string{"please rename x"}}
	c, dir, brief := relaySlot(t, f)
	gittest.Run(t, dir, "remote", "add", "origin", "https://github.com/o/r.git")
	if err := worker.Update(dir, func(d *worker.Doc) {
		s := d.Slot("w1")
		d.QueuePR(worker.QueuedPR{From: "w1", Issue: "577", PR: s.PR(), Branch: s.Branch(), Base: "main"})
		d.QueuePR(worker.QueuedPR{From: "w1", Issue: "578", PR: "https://github.com/o/r/pull/10", Branch: "w1/578-next", Base: "main"})
		s.Park(false, "")
	}); err != nil {
		t.Fatal(err)
	}
	if code, out, errs := rotaInWith(t, c.Deps, dir, "worker", "dispatch", "w1", "--body-file", brief, "--relay", "--pr", "9", "--review-through", "2026-10-08T10:00:30Z"); code != 0 {
		t.Fatalf("targeted review relay: %d %s %s", code, out, errs)
	}
	plain := filepath.Join(t.TempDir(), "plain.md")
	if err := os.WriteFile(plain, []byte("keep going"), 0o644); err != nil {
		t.Fatal(err)
	}
	if code, out, errs := rotaInWith(t, c.Deps, dir, "worker", "dispatch", "w1", "--body-file", plain, "--relay"); code != 0 {
		t.Fatalf("default relay: %d %s %s", code, out, errs)
	}
	reg := worker.LoadRegistryTolerant(dir)
	older, newer := reg.QueuedPR("9"), reg.QueuedPR("10")
	if older.ReviewSeen == "" || newer.ReviewSeen != "" {
		t.Fatal("review cursor must change only on the explicit target")
	}
	if len(older.Relays) != 1 || len(newer.Relays) != 1 {
		t.Fatalf("default relay must still reach the newest queued PR: older relays=%d, newer relays=%d", len(older.Relays), len(newer.Relays))
	}
	prs := reg.PRs()
	if prs[0].Issue != "577" || prs[1].Issue != "578" {
		t.Fatalf("cursor update changed review-list order: %+v", prs)
	}
}

// A relay without --review-through leaves the cursor alone, whatever its text.
func TestWorkerDispatchRelayWithoutFlagLeavesTheCursor(t *testing.T) {
	f := &reviewForge{comments: []string{"please rename x"}}
	c, dir, brief := relaySlot(t, f)
	if code, _, errOut := rotaInWith(t, c.Deps, dir, "worker", "dispatch", "w1", "--body-file", brief, "--relay"); code != 0 {
		t.Fatalf("relay: %d %s", code, errOut)
	}
	handBack(t, dir)
	if got := watchForge(context.Background(), c, dir, &watchWarned{})[roundwatch.ReviewKey("w1")]; got == "" {
		t.Fatal("a plain relay consumed the review input")
	}
}

func TestWorkerDispatchReviewThroughNeedsRelayAndATime(t *testing.T) {
	c, dir, brief := relaySlot(t, &reviewForge{})
	if code, _, _ := rotaInWith(t, c.Deps, dir, "worker", "dispatch", "w1", "--body-file", brief, "--review-through", "2026-10-08T10:00:30Z"); code != 2 {
		t.Errorf("without --relay: %d, want 2", code)
	}
	if code, _, _ := rotaInWith(t, c.Deps, dir, "worker", "dispatch", "w1", "--body-file", brief, "--relay", "--review-through", "yesterday"); code != 2 {
		t.Errorf("bad time: %d, want 2", code)
	}
}

// Input the forge dates nothing for cannot be shown to predate the read, so it
// stays pending after --review-through.
func TestWorkerDispatchReviewThroughLeavesUndatedInputPending(t *testing.T) {
	f := &reviewForge{comments: []string{"please rename x"}, undated: true}
	c, dir, brief := relaySlot(t, f)
	key := roundwatch.ReviewKey("w1")
	if code, _, errOut := rotaInWith(t, c.Deps, dir, "worker", "dispatch", "w1", "--body-file", brief, "--relay", "--review-through", "2026-10-08T10:00:30Z"); code != 0 {
		t.Fatalf("relay: %d %s", code, errOut)
	}
	handBack(t, dir)
	if got := watchForge(context.Background(), c, dir, &watchWarned{})[key]; got != "1 from rev "+prURL+" (batch 0001-01-01T00:00:00Z#n1)" {
		t.Fatalf("undated input consumed: %q", got)
	}
	if got := worker.LoadRegistryTolerant(dir).Slot("w1").ReviewSeen(); got != "" {
		t.Errorf("cursor moved to %q", got)
	}
}

func TestWorkerDispatchReviewThroughRefusesTheFutureAndAMissingPR(t *testing.T) {
	c, dir, brief := relaySlot(t, &reviewForge{})
	if code, _, _ := rotaInWith(t, c.Deps, dir, "worker", "dispatch", "w1", "--body-file", brief, "--relay", "--review-through", "2999-01-01T00:00:00Z"); code != 2 {
		t.Errorf("future time: %d, want 2", code)
	}
	if err := worker.Update(dir, func(d *worker.Doc) { d.Slot("w1").SetPR("") }); err != nil {
		t.Fatal(err)
	}
	if code, _, _ := rotaInWith(t, c.Deps, dir, "worker", "dispatch", "w1", "--body-file", brief, "--relay", "--review-through", "2026-10-08T10:00:30Z"); code != 3 {
		t.Errorf("no PR: %d, want 3", code)
	}
}

// --review-through bounds consumption, not the relay text: a signed REVIEW
// brief, a plain note and a REVIEW for another PR consume the same batch.
func TestWorkerDispatchReviewThroughIgnoresTheRelayText(t *testing.T) {
	bodies := map[string]string{
		"signed REVIEW": "--- ORCHESTRATOR (round 3) ---\nREVIEW " + prURL + " (1 items)\nItem 1: please rename x\n--- ROTA-SIG abc123 ---\n",
		"gap note":      "no review here, just a note\n",
		"other PR":      "REVIEW https://github.com/o/r/pull/10 (1 items)\nItem 1: other\n",
	}
	for name, body := range bodies {
		t.Run(name, func(t *testing.T) {
			f := &reviewForge{comments: []string{"please rename x"}} // dated 10:00:00
			c, dir, _ := relaySlot(t, f)
			h := &cliHost{inSession: true}
			useHost(c.Deps, h)
			brief := filepath.Join(t.TempDir(), "relay.md")
			if err := os.WriteFile(brief, []byte(body), 0o644); err != nil {
				t.Fatal(err)
			}
			if code, _, errOut := rotaInWith(t, c.Deps, dir, "worker", "dispatch", "w1", "--body-file", brief, "--relay", "--review-through", "2026-10-08T10:00:30Z"); code != 0 {
				t.Fatalf("relay: %d %s", code, errOut)
			}
			if len(h.calls) != 1 || !strings.HasPrefix(h.calls[0], "send:") || !strings.Contains(h.calls[0], harness.EscapeRelayBody(body)) {
				t.Fatalf("slot did not receive relay body %q: %q", body, h.calls)
			}
			handBack(t, dir)
			if got, ok := watchForge(context.Background(), c, dir, &watchWarned{})[roundwatch.ReviewKey("w1")]; ok {
				t.Errorf("batch still pending: %q", got)
			}
			if got := worker.LoadRegistryTolerant(dir).Slot("w1").ReviewSeen(); got == "" {
				t.Error("cursor not moved")
			}
		})
	}
}

// A forge failure while consuming does not undo the relay: it is sent, the
// verb exits 0, warns that the input stays pending, and the cursor stays put.
func TestWorkerDispatchReviewThroughForgeFailureWarnsAndExits0(t *testing.T) {
	f := &reviewForge{comments: []string{"please rename x"}, failReads: true}
	c, dir, brief := relaySlot(t, f)
	code, _, errOut := rotaInWith(t, c.Deps, dir, "worker", "dispatch", "w1", "--body-file", brief, "--relay", "--review-through", "2026-10-08T10:00:30Z")
	if code != 0 {
		t.Fatalf("relay: %d %s", code, errOut)
	}
	if !strings.Contains(errOut, "review input stays pending") {
		t.Errorf("no warning: %q", errOut)
	}
	if got := worker.LoadRegistryTolerant(dir).Slot("w1").ReviewSeen(); got != "" {
		t.Errorf("cursor moved to %q", got)
	}
}

// In an umbrella the store is keyed "<repo>:<branch>": the relay, bounce and
// train readers must read the list the gate reads, not the plain-branch one.
func TestBranchVerdictsReadsTheSubRepoKey(t *testing.T) {
	dir := workerProject(t, ghCfg)
	c := &Ctx{Repo: "sub", Deps: testDeps()}
	rec := verdict.NewRecord(verdict.ReviewSpec, verdict.Fail, "abcdef1234", verdict.Body{Summary: "bad"}, testNow)
	if _, err := verdict.AddBranch(dir, verdict.BranchKey("sub", "nia/577-x"), rec); err != nil {
		t.Fatal(err)
	}
	list := branchVerdicts(c, dir, "nia/577-x")
	if v := failVerdict(list); v == nil {
		t.Fatal("relay missed the umbrella-keyed FAIL")
	}
	if got := branchVerdicts(&Ctx{Deps: testDeps()}, dir, "nia/577-x"); len(got) != 0 {
		t.Fatalf("plain key must not see the sub-repo record: %v", got)
	}
}

// cappedRelay is slot nia done on PR 9 with its bounces at the default cap.
func cappedRelay(t *testing.T, f *reviewForge) (*Deps, string) {
	t.Helper()
	dir := workerProject(t, ghCfg)
	doneSlot(t, dir)
	for i := 0; i < 3; i++ {
		if _, err := recordBounceVia(worker.Env{Config: worker.NoConfig}, dir, "577", "", ""); err != nil {
			t.Fatal(err)
		}
	}
	return useReviewForge(f), dir
}

func TestReviewRelayAtCapFailedEscalationKeepsItsClass(t *testing.T) {
	deps, dir := cappedRelay(t, &reviewForge{comments: []string{"fix it"}, failPosts: true})
	deps.RecordMistakes = true
	code, out, errOut := rotaInWith(t, deps, dir, "round", "review-relay", "nia", "--json")
	if code != ExitUnavailable || !strings.Contains(errOut, "delivery") {
		t.Fatalf("%d, want %d: %s %s", code, ExitUnavailable, out, errOut)
	}
	if b, err := os.ReadFile(filepath.Join(dir, ".rota", "bugreports.jsonl")); err == nil {
		t.Fatalf("recorded a rota mistake: %s", b)
	}
}

func TestReviewRelayAtCapEscalatesOnce(t *testing.T) {
	f := &reviewForge{comments: []string{"fix it"}}
	deps, dir := cappedRelay(t, f)
	for pass, want := range []string{"escalated on the PR", "still open"} {
		code, out, errOut := rotaInWith(t, deps, dir, "round", "review-relay", "nia", "--json")
		d := data(t, out)
		if code != ExitRefused || d["blockedBy"] != "maxBounces" || d["escalated"] != (pass == 0) || !strings.Contains(errOut, want) {
			t.Fatalf("pass %d: %d %v %s", pass, code, d, errOut)
		}
	}
	if len(f.posted) != 1 {
		t.Fatalf("posted %d escalations", len(f.posted))
	}
}

func TestReviewRelayAtCapSeesAnotherSlotsEscalation(t *testing.T) {
	f := &reviewForge{comments: []string{"fix it"}}
	deps, dir := cappedRelay(t, f)
	deps.RecordMistakes = true
	other := escEntry("e1", "pr", 9, "pending", "")
	other["slot"] = "ben"
	seedEscalations(t, dir, other)
	code, out, errOut := rotaInWith(t, deps, dir, "round", "review-relay", "nia", "--json")
	d := data(t, out)
	if code != ExitRefused || d["blockedBy"] != "maxBounces" || !strings.Contains(errOut, "still open") || len(f.posted) != 0 {
		t.Fatalf("%d %v %s posted=%d", code, d, errOut, len(f.posted))
	}
}

// A slot whose branch heads an open PR the registry never recorded: the
// relay looks the PR up by branch, records it and carries the review marker (#5370).
func TestWorkerDispatchReviewThroughRecordsAnUnrecordedPR(t *testing.T) {
	f := &reviewForge{comments: []string{"please rename x"}}
	c, dir, brief := relaySlot(t, f)
	branch := worker.LoadRegistryTolerant(dir).Slot("w1").Branch()
	f.openPRs = `[{"number":9,"title":"t","body":"","headRefName":"` + branch + `","baseRefName":"main","url":"` + prURL + `","updatedAt":"2026-10-08T10:00:00Z","isCrossRepository":false}]`
	if err := worker.Update(dir, func(d *worker.Doc) { d.Slot("w1").SetPR("") }); err != nil {
		t.Fatal(err)
	}
	if code, _, errOut := rotaInWith(t, c.Deps, dir, "worker", "dispatch", "w1", "--body-file", brief, "--relay", "--review-through", "2026-10-08T10:00:30Z"); code != 0 {
		t.Fatalf("relay: %d %s", code, errOut)
	}
	s := worker.LoadRegistryTolerant(dir).Slot("w1")
	if s.PR() != prURL {
		t.Errorf("PR not recorded: %q", s.PR())
	}
	if s.ReviewSeen() == "" {
		t.Error("review marker not set")
	}
}

// With no open PR for the branch the refusal stays (exit 3) and nothing is recorded.
func TestWorkerDispatchReviewThroughNoOpenPRStillRefuses(t *testing.T) {
	c, dir, brief := relaySlot(t, &reviewForge{})
	if err := worker.Update(dir, func(d *worker.Doc) { d.Slot("w1").SetPR("") }); err != nil {
		t.Fatal(err)
	}
	code, _, errOut := rotaInWith(t, c.Deps, dir, "worker", "dispatch", "w1", "--body-file", brief, "--relay", "--review-through", "2026-10-08T10:00:30Z")
	if code != 3 || !strings.Contains(errOut, "has no PR whose review input") {
		t.Errorf("%d %s", code, errOut)
	}
	if got := worker.LoadRegistryTolerant(dir).Slot("w1").PR(); got != "" {
		t.Errorf("PR recorded: %q", got)
	}
}
