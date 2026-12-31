package worker

import (
	"bytes"
	"context"
	"github.com/l4ci/rota/internal/landing"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/l4ci/rota/internal/git"
	"github.com/l4ci/rota/internal/gittest"
	"github.com/l4ci/rota/internal/harness"
	"github.com/l4ci/rota/internal/jsonx"
	"github.com/l4ci/rota/internal/ledger"
	"github.com/l4ci/rota/internal/rotastatetest"
	"github.com/l4ci/rota/internal/roundlease"
)

// ledgerNow is the clock of the ledger tests: every row must carry it.
var ledgerNow = time.Date(2026, 10, 3, 9, 8, 7, 0, time.UTC)

func ledgerProject(t *testing.T, slots string) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	gittest.Init(t, dir, "main")
	if err := os.MkdirAll(filepath.Join(dir, ".rota"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".rota", "workers.json"), []byte(`{"slots":[`+slots+`]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

func fakeLeaseEnv(alive ...int) roundlease.Env {
	live := map[int]bool{}
	for _, p := range alive {
		live[p] = true
	}
	return roundlease.Env{
		Host:      "h",
		Alive:     func(p int) bool { return live[p] },
		StartTime: func(p int) (uint64, bool) { return uint64(p) * 10, live[p] },
		Now:       func() time.Time { return time.Date(2026, 10, 3, 0, 0, 0, 0, time.UTC) },
	}
}

func TestLedgerRoundIsTheHeldLease(t *testing.T) {
	dir, cd := t.TempDir(), t.TempDir()
	env := fakeLeaseEnv(100)
	le := Env{Config: diskConfig, Lease: func() roundlease.Env { return env }, Git: func(context.Context, string, ...string) (git.Result, error) {
		return git.Result{Stdout: cd}, nil
	}}
	if n := le.LedgerRound(dir); n != 0 {
		t.Errorf("no lease: round %d, want 0", n)
	}
	if _, _, _, err := env.Acquire(cd, dir, roundlease.Holder{PID: 100}, 7); err != nil {
		t.Fatal(err)
	}
	if n := le.LedgerRound(dir); n != 7 {
		t.Errorf("held lease: round %d, want 7", n)
	}
	// The holder is gone: a stale lease is nobody's round.
	env = fakeLeaseEnv()
	if n := le.LedgerRound(dir); n != 0 {
		t.Errorf("stale lease: round %d, want 0", n)
	}
	// A registry round without a lease no longer counts.
	if err := os.MkdirAll(filepath.Join(dir, ".rota"), 0o755); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(dir, ".rota", "workers.json"), []byte(`{"round":4,"slots":[]}`), 0o644)
	if n := le.LedgerRound(dir); n != 0 {
		t.Errorf("registry round leaked into the ledger: %d", n)
	}
}

func TestLedgerNoteFillsSlotFromRegistry(t *testing.T) {
	dir := ledgerProject(t, `{"name":"ben","task":"12","kind":"claude","account":"work"}`)
	env := Env{Config: diskConfig, Now: func() time.Time { return ledgerNow }}
	env.Ledger().Note(dir, ledger.Entry{Kind: ledger.KindBounce, Issue: "12", Detail: ledger.BounceDetail(1, ledger.BounceFacts{})})
	env.Ledger().Note(dir, ledger.Entry{Kind: ledger.KindGate, Issue: "12", Slot: "ben"})
	env.Ledger().Note(dir, ledger.Entry{Kind: ledger.KindBounce, Issue: "99"})
	es, err := ledger.Load(dir)
	if err != nil || len(es) != 3 {
		t.Fatalf("%v %+v", err, es)
	}
	for _, e := range es[:2] {
		if e.Slot != "ben" || e.Account != "work" || e.Harness != harness.Claude || !e.TS.Equal(ledgerNow) {
			t.Errorf("%s entry = %+v", e.Kind, e)
		}
	}
	if e := es[2]; e.Slot != "" || e.Account != "" {
		t.Errorf("an issue no slot holds got a slot: %+v", e)
	}
}

func TestLedgerNoteReportsAWriteFailure(t *testing.T) {
	dir := ledgerProject(t, "")
	// A directory where the file belongs makes every append fail.
	if err := os.Mkdir(ledger.Path(dir), 0o755); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	(Env{Config: diskConfig, Stderr: &out, Now: func() time.Time { return ledgerNow }}).Ledger().Note(dir, ledger.Entry{Kind: ledger.KindBounce, Issue: "12"}) // must not panic or fail the verb
	if !strings.Contains(out.String(), ledger.Path(dir)) || strings.Count(out.String(), "\n") != 1 {
		t.Errorf("stderr = %q, want one line naming %s", &out, ledger.Path(dir))
	}
}

func TestGateLedgerReportsUnreadableMergeHistory(t *testing.T) {
	root := ledgerProject(t, "")
	if err := os.Mkdir(ledger.Path(root), 0o755); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	gateLedger(Env{Config: diskConfig, Stderr: &out}, nil, root,
		GateTarget{Issue: "12", PR: "https://github.com/o/r/pull/9"}, landing.GateResult{AlreadyMerged: true})
	if !strings.Contains(out.String(), "merge history") || !strings.Contains(out.String(), ledger.Path(root)) || strings.Count(out.String(), "round ledger not written") != 1 {
		t.Fatalf("unreadable merge history was not reported: %s", &out)
	}
}

func TestLedgerSessionUnreadableHistoryDoesNotAttachOldSession(t *testing.T) {
	root, cd := ledgerProject(t, ""), t.TempDir()
	if err := os.Mkdir(ledger.Path(root), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := ledger.RecordSession(cd, ledger.Session{Slot: "ben", ID: "old-session", UpdatedAt: ledgerNow}); err != nil {
		t.Fatal(err)
	}
	detail := jsonx.NewObject()
	var warnings []string
	LedgerSessionAt(cd, nil, root, ledger.Entry{Issue: "12", Slot: "ben", Harness: "claude"}, detail,
		func(s string) { warnings = append(warnings, s) })
	if jsonx.Str(detail, "session") != ledger.Unavailable || len(warnings) != 1 || !strings.Contains(warnings[0], ledger.Path(root)) {
		t.Fatalf("unreadable assignment history must leave session unavailable and warn: detail=%s warnings=%q", detailJSON(t, detail), warnings)
	}
}

// A registry that does not parse resolves no slot, but the entry is still written.
func TestLedgerNoteSurvivesACorruptRegistry(t *testing.T) {
	dir := ledgerProject(t, "")
	if err := os.WriteFile(filepath.Join(dir, ".rota", "workers.json"), []byte(`{"slots":[`), 0o644); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	env := Env{Config: diskConfig, Stderr: &out, Now: func() time.Time { return ledgerNow }}
	env.Ledger().Note(dir, ledger.Entry{Kind: ledger.KindBounce, Issue: "12"})
	if err := env.Ledger().AppendErr(dir, ledger.Entry{Kind: ledger.KindGate, Issue: "12"}); err != nil {
		t.Fatal(err)
	}
	es, _ := ledger.Load(dir)
	if len(es) != 2 || es[0].Slot != "" || es[0].Issue != "12" || es[1].Slot != "" || es[1].Issue != "12" {
		t.Fatalf("entries %+v, want both written without a slot", es)
	}
}

func TestPaneDoneRecordsHeadroomOnce(t *testing.T) {
	dir := ledgerProject(t, `{"name":"ben","task":"12","kind":"claude","account":"work","state":"busy"}`)
	t.Setenv("ROTA_ACCOUNT_USAGE_DIR", "")
	if err := os.WriteFile(filepath.Join(dir, ".rota", "config.json"), []byte(`{"round":{"accounts":[{"name":"work","configDir":"/w"}]}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	acc := &Accounts{Env: Env{Config: diskConfig}, Read: readOf(claudeSnapshot(35, 10, nil))}
	row := PollRow{Name: "ben", State: StateDone, Evidence: "https://github.com/o/r/pull/9"}
	var dones []ledger.Entry
	for i := 0; i < 2; i++ { // the second pass sees the slot already done
		if err := UpdateSlots(dir, func(s *Slot) {
			prev := s.State()
			if _, err := recordRow(s, row, pollTarget{name: s.Name()}, time.Now(), LoadRegistryTolerant(dir)); err != nil {
				t.Fatal(err)
			}
			if d, ok := paneDone(prev, s, row); ok {
				dones = append(dones, d)
			}
		}); err != nil {
			t.Fatal(err)
		}
	}
	if len(dones) != 1 {
		t.Fatalf("%d done transitions, want 1", len(dones))
	}
	LedgerDone(Env{Config: diskConfig, Now: func() time.Time { return ledgerNow }}, context.Background(), acc, dir, dones[0])
	es, _ := ledger.Load(dir)
	if len(es) != 1 || es[0].Kind != ledger.KindDone || es[0].Slot != "ben" || es[0].Issue != "12" || es[0].PR != row.Evidence {
		t.Fatalf("entries %+v", es)
	}
	if h, ok := es[0].Headroom(); !ok || h != 65 {
		t.Errorf("headroom = %v %v, want 65", h, ok)
	}
}

// On a pane host the poll is what records done; it snapshots the account's
// headroom there, so the summary can tell what the slot consumed. A second
// poll of the same pane records nothing again.
func TestPollDoneOnAPaneHostRecordsHeadroom(t *testing.T) {
	dir, f := pollRegistry(t, "tmux")
	if err := os.WriteFile(filepath.Join(dir, ".rota", "config.json"), []byte(`{"round":{"accounts":[{"name":"work","configDir":"/w"}]}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := UpdateSlot(dir, "w1", func(s *Slot) { s.SetAccountFor("", "work", "/w") }); err != nil {
		t.Fatal(err)
	}
	f.panes["w1"] = []string{"x\n", "x\nROTA-DONE w1 https://github.com/o/r/pull/9\n"}
	f.panes["w2"] = []string{"a\n", "a\n"}
	e := envWith(f)
	e.Accounts = &Accounts{Env: Env{Config: diskConfig}, Read: readOf(claudeSnapshot(35, 10, nil))}
	for i := 0; i < 2; i++ {
		if _, err := e.Poll(bg, dir, PollOpts{Lines: 60}); err != nil {
			t.Fatal(err)
		}
	}
	es, _ := ledger.Load(dir)
	if len(es) != 1 || es[0].Kind != ledger.KindDone || es[0].Slot != "w1" || es[0].Account != "work" || es[0].PR != "https://github.com/o/r/pull/9" {
		t.Fatalf("entries %+v", es)
	}
	if h, ok := es[0].Headroom(); !ok || h != 65 {
		t.Errorf("headroom = %v %v, want 65", h, ok)
	}
}

// A best-of:2 pair holds one issue in two slots: a bounce names the slot that
// holds the bounced PR instead of landing on the first slot holding the issue.
func TestBounceEntryNamesTheSlotHoldingThePR(t *testing.T) {
	dir := ledgerProject(t, `{"name":"ben","task":"12","kind":"claude"},{"name":"dana","task":"12","kind":"claude"}`)
	if _, err := recordBounceVia(Env{Config: diskConfig}, dir, "12", "dana", "h1"); err != nil {
		t.Fatal(err)
	}
	es, _ := ledger.Load(dir)
	if len(es) != 1 || es[0].Kind != ledger.KindBounce || es[0].Slot != "dana" {
		t.Fatalf("bounce entries %+v, want one for slot dana", es)
	}
}

// A PR gated by number after its slot moved on resolves to no slot, so the
// caller records the bounce with a blank one (never the PR number). The summary
// folds it into the issue's own row instead of listing a pseudo-slot.
func TestBounceByPRNumberAfterTheSlotMovedOnMakesNoPseudoSlot(t *testing.T) {
	dir := ledgerProject(t, `{"name":"ben","task":"13","kind":"claude"}`)
	env := Env{Config: diskConfig, Now: func() time.Time { return ledgerNow }}
	env.Ledger().Note(dir, ledger.Entry{Kind: ledger.KindAssign, Issue: "12", Slot: "ben", PR: "847", Round: 0})
	if _, err := recordBounceVia(env, dir, "12", "", "h1"); err != nil {
		t.Fatal(err)
	}
	es, _ := ledger.Load(dir)
	s := ledger.Fold(es, nil, 0)
	if len(s.Issues) != 1 || s.Issues[0].Slot != "ben" || s.Issues[0].Bounces != 1 {
		t.Fatalf("issue rows %+v, want one row for ben with the bounce", s.Issues)
	}
	for _, tot := range s.Slots {
		if tot.Name == "847" {
			t.Fatalf("pseudo-slot 847 in slot totals %+v", s.Slots)
		}
	}
}

func TestTrainLedgerStampsTheVerdictOnTheCulpritOnly(t *testing.T) {
	dir := ledgerProject(t, `{"name":"b1","branch":"b1","pr":"https://github.com/o/r/pull/1"},{"name":"b2","branch":"b2","pr":"https://github.com/o/r/pull/2"},{"name":"b3","branch":"b3","pr":"https://github.com/o/r/pull/3"}`)
	res := landing.TrainResult{Verdict: landing.GateVerifyFailed, Culprit: "b2", Landed: []string{"b1"},
		Members: []landing.TrainMember{{Target: "b1"}, {Target: "b2", Culprit: true}, {Target: "b3"}}}
	trainLedger(Env{Config: diskConfig, Now: func() time.Time { return ledgerNow }}, TrainOpts{}, dir, res, map[string]bool{})
	verdicts := map[string]string{}
	es, _ := ledger.Load(dir)
	for _, e := range es {
		if e.Kind == ledger.KindGate {
			verdicts[e.Slot] = e.Verdict()
		}
	}
	if len(es) != 3 || verdicts["b2"] != landing.GateVerifyFailed || verdicts["b3"] != "" {
		t.Fatalf("entries %+v, want verify-failed on b2 only", es)
	}
}

func TestLedgerRoundSaysWhenTheLeaseCannotBeRead(t *testing.T) {
	dir, cd := t.TempDir(), t.TempDir()
	if err := os.MkdirAll(roundlease.Path(cd), 0o755); err != nil { // a directory where the lease belongs: unreadable
		t.Fatal(err)
	}
	var out bytes.Buffer
	n := (Env{Config: diskConfig, Stderr: &out, Git: func(context.Context, string, ...string) (git.Result, error) {
		return git.Result{Stdout: cd}, nil
	}}).LedgerRound(dir)
	if n != 0 || !strings.Contains(out.String(), "round lease") || strings.Count(out.String(), "\n") != 1 {
		t.Errorf("round %d, stderr %q, want 0 and one line naming the round lease", n, out.String())
	}
}

func TestLedgerRoundHonorsCancellation(t *testing.T) {
	root, common := t.TempDir(), t.TempDir()
	lease := fakeLeaseEnv(100)
	if _, _, _, err := lease.Acquire(common, root, roundlease.Holder{PID: 100}, 7); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	var out bytes.Buffer
	env := Env{Config: diskConfig, Ctx: ctx, Stderr: &out, Lease: func() roundlease.Env { return lease },
		Git: func(ctx context.Context, _ string, _ ...string) (git.Result, error) {
			return git.Result{Stdout: common}, ctx.Err()
		}}
	if n := env.LedgerRound(root); n != 0 || !strings.Contains(out.String(), "context canceled") {
		t.Fatalf("round %d, stderr %q; want round 0 with cancellation warning", n, out.String())
	}
}

// A verb that writes several entries reads the lease once.
func TestLedgerNotesOfOneVerbReadTheLeaseOnce(t *testing.T) {
	dir := ledgerProject(t, `{"name":"w1","branch":"w1","pr":"https://github.com/o/r/pull/1"}`)
	reads := 0
	env := fakeLeaseEnv(100)
	gateLedger(Env{Config: diskConfig, Lease: func() roundlease.Env { reads++; return env }, Now: func() time.Time { return ledgerNow }}, &landing.RoundMemo{}, dir, GateTarget{Name: "w1", Branch: "w1"}, landing.GateResult{Verdict: landing.GatePass})
	if reads != 1 {
		t.Errorf("gateLedger read the lease %d times, want 1", reads)
	}
}

// Gate and train rows take the env's clock: none reads the wall clock.
func TestGateAndTrainLedgerRowsTakeTheEnvClock(t *testing.T) {
	dir := ledgerProject(t, `{"name":"b1","branch":"b1","pr":"https://github.com/o/r/pull/1"},{"name":"b2","branch":"b2","pr":"https://github.com/o/r/pull/2"}`)
	env := Env{Config: diskConfig, Now: func() time.Time { return ledgerNow }}
	gateLedger(env, nil, dir, GateTarget{Name: "b1", Branch: "b1"}, landing.GateResult{Verdict: landing.GatePass})
	trainLedger(env, TrainOpts{}, dir, landing.TrainResult{Verdict: landing.GateVerifyFailed, Culprit: "b2", Members: []landing.TrainMember{{Target: "b2", Culprit: true}}}, map[string]bool{})
	es, _ := ledger.Load(dir)
	if len(es) != 4 { // gate, merge, train outcome, train gate
		t.Fatalf("entries %+v", es)
	}
	for _, e := range es {
		if !e.TS.Equal(ledgerNow) {
			t.Errorf("%s row ts = %v, want %v", e.Kind, e.TS, ledgerNow)
		}
	}
}

// #2638: a codex slot that still carries a legacy Claude account records its
// home account (or the default home's "") on every completion path, never the
// stale Claude name; a Claude slot keeps its own.
func TestLedgerCompletionRecordsTheHarnessAccount(t *testing.T) {
	cases := []struct{ slot, want string }{
		{`{"name":"ben","task":"12","kind":"codex","account":"personal","codexAccount":"codex","state":"busy"}`, "codex"},
		{`{"name":"ben","task":"12","kind":"codex","account":"personal","state":"busy"}`, ""},
		{`{"name":"ben","task":"12","kind":"claude","account":"work","codexAccount":"codex","state":"busy"}`, "work"},
	}
	for _, tc := range cases {
		dir := ledgerProject(t, tc.slot)
		env := Env{Config: diskConfig, Now: func() time.Time { return ledgerNow }}
		// The missing-field fallback.
		env.Ledger().Note(dir, ledger.Entry{Kind: ledger.KindDone, Issue: "12"})
		// Pane-observed completion.
		row := PollRow{Name: "ben", State: StateDone, Evidence: "https://github.com/o/r/pull/9"}
		if err := UpdateSlots(dir, func(s *Slot) {
			prev := s.State()
			if _, err := recordRow(s, row, pollTarget{name: s.Name()}, time.Now(), LoadRegistryTolerant(dir)); err != nil {
				t.Fatal(err)
			}
			if d, ok := paneDone(prev, s, row); ok {
				env.Ledger().Note(dir, d)
			}
		}); err != nil {
			t.Fatal(err)
		}
		es, err := ledger.Load(dir)
		if err != nil || len(es) != 2 {
			t.Fatalf("%s: %v %+v", tc.slot, err, es)
		}
		for _, e := range es {
			if e.Account != tc.want {
				t.Errorf("%s: %s entry account %q, want %q", tc.slot, e.Kind, e.Account, tc.want)
			}
		}
	}
}

// Outside a repository there is no lease to read: round 0, and no warning.
func TestLedgerNoteOutsideARepoIsRoundZeroAndQuiet(t *testing.T) {
	dir := t.TempDir()
	var out bytes.Buffer
	env := Env{Config: diskConfig, Stderr: &out, Now: func() time.Time { return ledgerNow }}
	env.Ledger().Note(dir, ledger.Entry{Kind: ledger.KindCreate, Issue: "5"})
	es, _ := ledger.Load(dir)
	if len(es) != 1 || es[0].Round != 0 || out.Len() != 0 {
		t.Fatalf("entries %+v stderr %q, want one round-0 entry and no warning", es, out.String())
	}
}

// An interaction stamps its verdict on the members it names, not on a
// bystander that did not land (#3095).
func TestTrainLedgerStampsTheInteractionOnItsMembersOnly(t *testing.T) {
	dir := ledgerProject(t, `{"name":"b1","branch":"b1","pr":"https://github.com/o/r/pull/1"},{"name":"b2","branch":"b2","pr":"https://github.com/o/r/pull/2"},{"name":"b3","branch":"b3","pr":"https://github.com/o/r/pull/3"}`)
	res := landing.TrainResult{Verdict: landing.GateInteraction, Interaction: []string{"b1", "b3"},
		Members: []landing.TrainMember{{Target: "b1"}, {Target: "b2"}, {Target: "b3"}}}
	trainLedger(Env{Config: diskConfig, Now: func() time.Time { return ledgerNow }}, TrainOpts{}, dir, res, map[string]bool{})
	verdicts := map[string]string{}
	es, _ := ledger.Load(dir)
	for _, e := range es {
		if e.Kind == ledger.KindGate {
			verdicts[e.Slot] = e.Verdict()
		}
	}
	if len(verdicts) != 3 || verdicts["b1"] != landing.GateInteraction || verdicts["b3"] != landing.GateInteraction || verdicts["b2"] != "" {
		t.Fatalf("verdicts %v, want interaction on b1 and b3 only", verdicts)
	}
}

// The done row names the session the slot's harness reported, with token
// totals; a transcript that is gone says unavailable, never 0.
func TestLedgerDoneRecordsTheReportedSession(t *testing.T) {
	dir := ledgerProject(t, `{"name":"ben","task":"12","kind":"claude","state":"busy"}`)
	cd, err := rotastatetest.CommonDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	tr := filepath.Join(t.TempDir(), "sid-9.jsonl")
	os.WriteFile(tr, []byte(`{"type":"assistant","message":{"id":"m1","usage":{"input_tokens":3,"output_tokens":4}}}`+"\n"), 0o644)
	if err := ledger.RecordSession(cd, ledger.Session{Slot: "ben", ID: "sid-9", Transcript: tr, UpdatedAt: ledgerNow}); err != nil {
		t.Fatal(err)
	}
	env := Env{Config: diskConfig, Now: func() time.Time { return ledgerNow }}
	LedgerDone(env, context.Background(), nil, dir, ledger.Entry{Issue: "12", Slot: "ben", Harness: "claude"})
	os.Remove(tr)
	LedgerDone(env, context.Background(), nil, dir, ledger.Entry{Issue: "12", Slot: "ben", Harness: "claude"})
	es, _ := ledger.Load(dir)
	if len(es) != 2 {
		t.Fatalf("entries %+v", es)
	}
	if !strings.Contains(detailJSON(t, es[0].Detail), `"sid-9"`) || !strings.Contains(detailJSON(t, es[0].Detail), tr) || strings.Contains(detailJSON(t, es[0].Detail), ledger.Unavailable) {
		t.Errorf("first row %v", es[0].Detail)
	}
	if !strings.Contains(detailJSON(t, es[1].Detail), `"sid-9"`) || !strings.Contains(detailJSON(t, es[1].Detail), ledger.Unavailable) {
		t.Errorf("row with the transcript gone %v", es[1].Detail)
	}
}

// round.copyTranscripts gates the copy at the call site: off writes nothing,
// on copies under <git-common-dir>/rota/transcripts.
func TestLedgerSessionAtCopiesOnlyUnderTheConfigKey(t *testing.T) {
	cd := t.TempDir()
	tr := filepath.Join(t.TempDir(), "sid-9.jsonl")
	body := `{"type":"assistant","message":{"id":"m1","usage":{"input_tokens":3,"output_tokens":4}}}` + "\n"
	os.WriteFile(tr, []byte(body), 0o644)
	if err := ledger.RecordSession(cd, ledger.Session{Slot: "ben", ID: "sid-9", Transcript: tr, UpdatedAt: ledgerNow}); err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	copyPath := filepath.Join(cd, "rota", "transcripts", "sid-9.jsonl")
	for _, c := range []struct {
		cfg  string
		want bool
	}{{`{}`, false}, {`{"round":{"copyTranscripts":false}}`, false}, {`{"round":{"copyTranscripts":true}}`, true}} {
		cfg, err := jsonx.Decode([]byte(c.cfg))
		if err != nil {
			t.Fatal(err)
		}
		d := jsonx.NewObject()
		LedgerSessionAt(cd, cfg, root, ledger.Entry{Issue: "12", Slot: "ben", Harness: "claude"}, d, nil)
		_, recorded := d.Get("transcriptCopy")
		_, statErr := os.Stat(copyPath)
		if recorded != c.want || (statErr == nil) != c.want {
			t.Errorf("config %s: copy recorded %v, on disk %v, want %v", c.cfg, recorded, statErr == nil, c.want)
		}
		os.RemoveAll(filepath.Join(cd, "rota", "transcripts"))
	}
}

// When the git common dir cannot be read the row says unavailable instead of
// dropping the session keys.
func TestLedgerSessionSaysUnavailableWhenTheCommonDirIsUnreadable(t *testing.T) {
	env := Env{Config: diskConfig, Git: func(context.Context, string, ...string) (git.Result, error) {
		return git.Result{ExitCode: 128}, nil
	}}
	d := jsonx.NewObject()
	LedgerSession(env, t.TempDir(), ledger.Entry{Issue: "12", Slot: "ben", Harness: "claude"}, d)
	want := jsonx.NewObject()
	ledger.SetUnavailable(want)
	if detailJSON(t, d) != detailJSON(t, want) {
		t.Errorf("not every session key says unavailable: %v", d)
	}
}

// detailJSON is the compact JSON of a ledger detail, for comparing a row's
// detail with one the ledger's own constructors build.
func detailJSON(t *testing.T, o *jsonx.Object) string {
	t.Helper()
	b, err := jsonx.MarshalCompact(o)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}
