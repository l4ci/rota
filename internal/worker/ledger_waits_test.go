package worker

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/l4ci/rota/internal/jsonx"
	"github.com/l4ci/rota/internal/landing"
	"github.com/l4ci/rota/internal/ledger"
	"github.com/l4ci/rota/internal/stamp"
	"github.com/l4ci/rota/internal/verdict"
	"time"
)

func gateRows(t *testing.T, root string) []ledger.Entry {
	t.Helper()
	es, err := ledger.Load(root)
	if err != nil {
		t.Fatal(err)
	}
	var out []ledger.Entry
	for _, e := range es {
		if e.Kind == ledger.KindGate {
			out = append(out, e)
		}
	}
	return out
}

func TestGateRowRecordsStartReadyAndLandLockWait(t *testing.T) {
	w := newWorld(t, ghURL)
	ledgerPath := ledger.Path(w.dir)
	if err := os.MkdirAll(filepath.Dir(ledgerPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := ledger.Append(w.dir, ledger.Entry{TS: ledgerNow, Kind: ledger.KindDone, Slot: "w1", PR: ghURL}); err != nil {
		t.Fatal(err)
	}
	env := w.env(false).WithDefaults()
	// A busy autopilot landing declines, then the retry lands.
	if err := env.withLandingRun(bg, w.dir, nil, false, func(bool) error {
		res, err := w.gate(false, GateOpts{NoWait: true, LandVerified: true})
		if err == nil && res.Verdict != "gate-running" {
			t.Errorf("busy gate verdict %q", res.Verdict)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if res, err := w.gate(false, GateOpts{LandVerified: true}); err != nil || !res.OK() {
		t.Fatalf("gate: %v %+v", err, res)
	}
	rows := gateRows(t, w.dir)
	if len(rows) != 1 {
		t.Fatalf("gate rows %+v", rows)
	}
	d := rows[0].Detail
	if jsonx.Str(d, "startedAt") == "" || jsonx.Str(d, "readyAt") != stamp.Format(ledgerNow) {
		t.Errorf("startedAt/readyAt: %s", detailJSON(t, d))
	}
	if got := detailJSON(t, d); !containsAll(got, `"waited"`, `"land-lock"`) {
		t.Errorf("waited: %s", got)
	}
}

func containsAll(s string, parts ...string) bool {
	for _, p := range parts {
		if !strings.Contains(s, p) {
			return false
		}
	}
	return true
}

func TestBounceFactsTakeTheWorstFindingAtHead(t *testing.T) {
	root := ledgerProject(t, "")
	for _, r := range []verdict.Record{
		{Kind: "review-spec", Verdict: "CONCERNS", Sha: "abc1234", Findings: []verdict.Finding{{Severity: "minor", Title: "a"}}},
		{Kind: "review-quality", Verdict: "FAIL", Sha: "abc1234", Findings: []verdict.Finding{{Severity: "blocker", Title: "b"}}},
	} {
		if _, err := verdict.AddBranch(root, "w1", r); err != nil {
			t.Fatal(err)
		}
	}
	env := Env{Config: diskConfig}
	got := env.BounceFacts(root, "", "w1", "abc1234", "")
	want := ledger.BounceFacts{Cause: ledger.CauseReviewVerdict, Severity: "blocker", Kind: "review-quality", Head: "abc1234"}
	if got != want {
		t.Errorf("facts %+v, want %+v", got, want)
	}
	if got := env.BounceFacts(root, "", "w1", "def5678", ""); got.Cause != ledger.CauseOrchestrator || got.Severity != "" || got.Kind != "" {
		t.Errorf("no verdict at head: %+v", got)
	}
}

// A train row carries one start, each PR's ready time and every wait reason.
func TestTrainRowRecordsLandingFacts(t *testing.T) {
	root := ledgerProject(t, `{"name":"b1","branch":"b1","pr":"#1"},{"name":"b2","branch":"b2","pr":"#2"}`)
	env := Env{Config: diskConfig, Now: func() time.Time { return ledgerNow }}
	env.Ledger().Note(root, ledger.Entry{Kind: ledger.KindDone, Slot: "b1", PR: "#1"})
	note := env.HoldNoter(root)
	note("b1", ledger.WaitCap)
	note("b1", ledger.WaitCap) // a retried tick adds nothing
	start := ledgerNow.Add(time.Hour)
	trainLedger(env, TrainOpts{LandStarted: start}, root, landing.TrainResult{Verdict: landing.GateVerifyFailed, Members: []landing.TrainMember{{Target: "b1", PR: "#1"}, {Target: "b2", PR: "#2"}}}, map[string]bool{})
	es, _ := ledger.Load(root)
	var holds int
	var train ledger.Entry
	for _, e := range es {
		switch e.Kind {
		case ledger.KindHold:
			holds++
		case ledger.KindTrain:
			train = e
		}
	}
	got := detailJSON(t, train.Detail)
	if holds != 1 || !containsAll(got, `"startedAt": "`+stamp.Format(start), `"readyAt": {"#1": "`+stamp.Format(ledgerNow), `"waited": ["cap"]`) || strings.Contains(got, `"#2"`) {
		t.Errorf("holds %d, train row %s", holds, got)
	}
}

// Env.Train stamps the landing start itself, on its own row and on each
// member's gate row.
func TestTrainRunRecordsLandingStart(t *testing.T) {
	w := trainWorld(t, "true", "b1", "b2")
	if err := os.MkdirAll(filepath.Dir(ledger.Path(w.dir)), 0o755); err != nil {
		t.Fatal(err)
	}
	if res, err := w.train(TrainOpts{Targets: []string{"b1", "b2"}}); err != nil || res.Verdict != landing.GatePass {
		t.Fatalf("%+v %v", res, err)
	}
	es, err := ledger.Load(w.dir)
	if err != nil {
		t.Fatal(err)
	}
	rows := map[string]int{}
	for _, e := range es {
		if _, ok := e.StartedAt(); ok {
			rows[e.Kind]++
		}
	}
	if rows[ledger.KindTrain] != 1 || rows[ledger.KindGate] != 2 {
		t.Errorf("rows with startedAt: %v", rows)
	}
}

func TestBusyTrainRecordsLandLockHolds(t *testing.T) {
	w := trainWorld(t, "true", "b1", "b2")
	os.WriteFile(filepath.Join(w.dir, ".rota", "workers.json"), []byte(`{"slots":[{"name":"b1","branch":"b1","pr":"#1"},{"name":"b2","branch":"b2","pr":"#2"}]}`), 0o644)
	if err := os.MkdirAll(filepath.Dir(ledger.Path(w.dir)), 0o755); err != nil {
		t.Fatal(err)
	}
	env := w.env(false).WithDefaults()
	if err := env.withLandingRun(bg, w.dir, nil, false, func(bool) error {
		_, err := w.train(TrainOpts{Targets: []string{"b1", "b2"}, NoWait: true})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	es, _ := ledger.Load(w.dir)
	var held []string
	for _, e := range es {
		if e.Kind == ledger.KindHold && e.HoldReason() == ledger.WaitLandLock {
			held = append(held, e.PR)
		}
	}
	if !slices.Equal(held, []string{"#1", "#2"}) {
		t.Errorf("land-lock holds %v", held)
	}
}

// In an umbrella the verdicts are keyed by sub-repo, as the gate reads them.
func TestBounceFactsReadTheSubRepoKey(t *testing.T) {
	root := ledgerProject(t, "")
	rec := verdict.Record{Kind: "review-spec", Verdict: "FAIL", Sha: "abc1234"}
	if _, err := verdict.AddBranch(root, verdict.BranchKey("api", "w1"), rec); err != nil {
		t.Fatal(err)
	}
	got := Env{Config: diskConfig}.BounceFacts(root, "api", "w1", "abc1234", "")
	if got.Cause != ledger.CauseReviewVerdict || got.Kind != "review-spec" {
		t.Errorf("facts %+v", got)
	}
}
