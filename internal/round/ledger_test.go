package round

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/l4ci/rota/internal/git"
	"github.com/l4ci/rota/internal/harness"
	"github.com/l4ci/rota/internal/host"
	"github.com/l4ci/rota/internal/jsonx"
	"github.com/l4ci/rota/internal/ledger"
	"github.com/l4ci/rota/internal/rotastatetest"
	"github.com/l4ci/rota/internal/worker"
)

func ledgerKinds(t *testing.T, root string) []ledger.Entry {
	t.Helper()
	es, err := ledger.Load(root)
	if err != nil {
		t.Fatal(err)
	}
	return es
}

func lastOf(es []ledger.Entry, kind string) *ledger.Entry {
	for i := len(es) - 1; i >= 0; i-- {
		if es[i].Kind == kind {
			return &es[i]
		}
	}
	return nil
}

func TestAssignAppendsLedger(t *testing.T) {
	f := newAssignFixture(t)
	if _, err := f.assign("12", "ben", nil); err != nil {
		t.Fatal(err)
	}
	e := lastOf(ledgerKinds(t, f.root), ledger.KindAssign)
	if e == nil {
		t.Fatal("no assign entry in ledger.jsonl")
	}
	if e.Issue != "12" || e.Slot != "ben" || e.Harness != harness.Claude || e.Round != 1 || e.TS.IsZero() {
		t.Errorf("entry = %+v", e)
	}
	if _, ok := e.Headroom(); ok {
		t.Error("no meter configured: headroom must be absent, not 0")
	}
	// A repeated assign resumes the same item and is not a second assignment.
	if _, err := f.assign("12", "ben", nil); err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, x := range ledgerKinds(t, f.root) {
		if x.Kind == ledger.KindAssign {
			n++
		}
	}
	if n != 1 {
		t.Errorf("%d assign entries after a resume, want 1", n)
	}
}

// A failed dispatch wrote no row, so the resume that delivers the brief still
// owes it, with the account and headroom the first call would have recorded.
func TestAssignResumedAfterDispatchFailureAppendsItsRowOnce(t *testing.T) {
	f := newAssignFixture(t)
	fail := true
	f.wire(func(w *worker.Env) {
		w.NewHost = func(host.Kind) host.Host {
			if fail {
				return &failingHost{hostFake: f.host}
			}
			return f.host
		}
	})
	login := t.TempDir() // the resume checks the login of the account the slot is on
	if err := os.WriteFile(filepath.Join(login, ".credentials.json"), []byte(`{"claudeAiOauth":{"accessToken":"t"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	f.pool(t, strings.Replace(poolCfg, "/nowhere", login, 1), map[string]float64{"a": 10, "c1": 90, "c2": 90})
	if _, err := f.assign("12", "ben", nil); err == nil {
		t.Fatal("dispatch failure must surface")
	}
	if rows := assignRows(t, f.root); len(rows) != 0 {
		t.Fatalf("an undelivered assign wrote %+v", rows)
	}
	fail = false
	for range 2 { // the resume, then a repeat of the delivered assignment
		if _, err := f.assign("12", "ben", nil); err != nil {
			t.Fatal(err)
		}
		rows := assignRows(t, f.root)
		if len(rows) != 1 {
			t.Fatalf("%d assign rows after the resume, want 1", len(rows))
		}
		if e := rows[0]; e.Issue != "12" || e.Slot != "ben" || e.Account != "a" {
			t.Errorf("entry = %+v", e)
		}
		if h, ok := rows[0].Headroom(); !ok || h != 90 {
			t.Errorf("headroom = %v %v, want 90", h, ok)
		}
	}
}

func assignRows(t *testing.T, root string) (rows []ledger.Entry) {
	t.Helper()
	for _, e := range ledgerKinds(t, root) {
		if e.Kind == ledger.KindAssign {
			rows = append(rows, e)
		}
	}
	return rows
}

func TestAssignRefusedAppendsNothing(t *testing.T) {
	f := newAssignFixture(t)
	if _, err := f.assign("14", "ben", nil); err == nil {
		t.Fatal("not-ready item was assigned")
	}
	if ledger.Exists(f.root) {
		t.Error("a refused assign wrote the ledger")
	}
}

func TestReportAppendsLedger(t *testing.T) {
	f := soloAssign(t)
	if _, err := f.assign("12", "ben", nil); err != nil {
		t.Fatal(err)
	}
	url := "https://github.com/o/r/pull/9"
	if _, err := f.env.ReportSlot(bg, f.root, ReportOpts{Slot: "ben", State: "done", PR: url}); err != nil {
		t.Fatal(err)
	}
	e := lastOf(ledgerKinds(t, f.root), ledger.KindDone)
	if e == nil || e.Slot != "ben" || e.Issue != "12" || e.PR != url || e.Round != 1 {
		t.Fatalf("done entry = %+v", e)
	}
	// Re-reporting the same state is not a second event; idle is no event.
	f.env.ReportSlot(bg, f.root, ReportOpts{Slot: "ben", State: "done", PR: url})
	f.env.ReportSlot(bg, f.root, ReportOpts{Slot: "ben", State: "idle"})
	n := 0
	for _, x := range ledgerKinds(t, f.root) {
		if x.Kind == ledger.KindDone {
			n++
		}
	}
	if n != 1 {
		t.Errorf("%d done entries, want 1", n)
	}
	if _, err := f.env.ReportSlot(bg, f.root, ReportOpts{Slot: "ben", State: "blocked"}); err != nil {
		t.Fatal(err)
	}
	if lastOf(ledgerKinds(t, f.root), ledger.KindBlocked) == nil {
		t.Error("no blocked entry")
	}
}

func TestTransferAppendsLedger(t *testing.T) {
	f := newMoveFx(t)
	if _, err := f.transfer("12", "dana", nil); err != nil {
		t.Fatal(err)
	}
	e := lastOf(ledgerKinds(t, f.root), ledger.KindTransfer)
	if e == nil || e.Issue != "12" || e.Slot != "dana" || e.TransferFrom() != "ben" {
		t.Fatalf("transfer entry = %+v", e)
	}
}

func TestPickAppendsLedger(t *testing.T) {
	f := newPickFx(t)
	f.bothHavePRs(t)
	if _, err := f.pick("#7", "cleaner diff"); err != nil {
		t.Fatal(err)
	}
	e := lastOf(ledgerKinds(t, f.root), ledger.KindPick)
	if e == nil || e.Issue != "12" || e.Slot != "ben" || e.PR != "#7" || detailJSON(t, e.Detail) != detailJSON(t, ledger.PickDetail("dana")) {
		t.Fatalf("pick entry = %+v", e)
	}
}

func TestWindDownAppendsParkLedger(t *testing.T) {
	f := newAssignFixture(t)
	if _, err := f.assign("12", "ben", nil); err != nil {
		t.Fatal(err)
	}
	f.verifyWith(t, `["true"]`)
	if _, err := f.windDown(nil); err != nil {
		t.Fatal(err)
	}
	var parks []ledger.Entry
	for _, x := range ledgerKinds(t, f.root) {
		if x.Kind == ledger.KindPark {
			parks = append(parks, x)
		}
	}
	if len(parks) != 1 || parks[0].Slot != "ben" || parks[0].Issue != "12" || parks[0].Round != 1 {
		t.Fatalf("park entries = %+v", parks)
	}
}

func TestBounceAppendsLedger(t *testing.T) {
	f := newAssignFixture(t)
	if _, err := recordBounceVia(worker.Env{Config: diskConfig}, f.root, "12", "", "abc"); err != nil {
		t.Fatal(err)
	}
	if _, err := recordBounceVia(worker.Env{Config: diskConfig}, f.root, "12", "", "abc"); err != nil { // same head: not counted
		t.Fatal(err)
	}
	var n int
	for _, x := range ledgerKinds(t, f.root) {
		if x.Kind == ledger.KindBounce && x.Issue == "12" {
			n++
		}
	}
	if n != 1 {
		t.Errorf("%d bounce entries, want 1", n)
	}
}

type ctxKey struct{}

// A solo done reads the account's headroom through the Env's Accounts and the
// caller's context, not a private fetcher: a test injects the meter, and a
// cancelled command cancels the fetch.
func TestReportHeadroomUsesInjectedAccountsAndContext(t *testing.T) {
	f := soloAssign(t)
	if _, err := f.assign("12", "ben", nil); err != nil {
		t.Fatal(err)
	}
	f.config(t, `{"round":{"accounts":[{"name":"work","configDir":"/w"}]}}`)
	if _, err := worker.UpdateSlot(f.root, "ben", func(s *worker.Slot) { s.SetAccountFor("", "work", "/w") }); err != nil {
		t.Fatal(err)
	}
	var seen any
	f.env.Worker = f.env.Worker.WithAccounts(&worker.Accounts{Env: worker.Env{Config: diskConfig}, Read: func(ctx context.Context, _ harness.QuotaReporter, _ harness.QuotaRequest, _ harness.QuotaOptions) harness.QuotaSnapshot {
		seen = ctx.Value(ctxKey{})
		return fiveHourOf(25, nil)
	}})
	ctx := context.WithValue(bg, ctxKey{}, "caller")
	if _, err := f.env.ReportSlot(ctx, f.root, ReportOpts{Slot: "ben", State: "done", PR: "https://github.com/o/r/pull/9"}); err != nil {
		t.Fatal(err)
	}
	if seen != "caller" {
		t.Errorf("the meter fetch did not get the caller's context: %v", seen)
	}
	e := lastOf(ledgerKinds(t, f.root), ledger.KindDone)
	if h, ok := e.Headroom(); e == nil || !ok || h != 75 {
		t.Fatalf("done entry = %+v headroom %v %v, want 75", e, h, ok)
	}
}

// `round report --state limited` is a limit event: it writes a limited entry.
func TestReportLimitedAppendsLedger(t *testing.T) {
	f := soloAssign(t)
	if _, err := f.assign("12", "ben", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := f.env.ReportSlot(bg, f.root, ReportOpts{Slot: "ben", State: "limited"}); err != nil {
		t.Fatal(err)
	}
	e := lastOf(ledgerKinds(t, f.root), ledger.KindLimited)
	if e == nil || e.Slot != "ben" || e.Issue != "12" || e.Harness != harness.Claude {
		t.Fatalf("limited entry = %+v", e)
	}
}

// The slot state is written, but the ledger row is not: report exits non-zero
// and says which half landed (#579).
func TestReportFailsWhenTheLedgerRowIsNotWritten(t *testing.T) {
	f := soloAssign(t)
	if _, err := f.assign("12", "ben", nil); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(ledger.Path(f.root)); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(ledger.Path(f.root), 0o755); err != nil { // a directory cannot be appended to
		t.Fatal(err)
	}
	_, err := f.env.ReportSlot(bg, f.root, ReportOpts{Slot: "ben", State: "done", PR: "https://github.com/o/r/pull/9"})
	if err == nil || !strings.Contains(err.Error(), "ledger row was not written") {
		t.Fatalf("want a ledger failure, got %v", err)
	}
}

func blockLedger(t *testing.T, root string) {
	t.Helper()
	_ = os.Remove(ledger.Path(root))
	if err := os.MkdirAll(ledger.Path(root), 0o755); err != nil { // a directory cannot be appended to
		t.Fatal(err)
	}
}

func TestAssignAndTransferFailWhenTheLedgerRowIsNotWritten(t *testing.T) {
	t.Run("assign", func(t *testing.T) {
		f := soloAssign(t)
		blockLedger(t, f.root)
		_, err := f.assign("12", "ben", nil)
		if err == nil || !strings.Contains(err.Error(), "is assigned to ben, but the round ledger row was not written") {
			t.Fatalf("want a ledger failure naming the landed half, got %v", err)
		}
		if err := os.Remove(ledger.Path(f.root)); err != nil {
			t.Fatal(err)
		}
		if _, err := f.assign("12", "ben", nil); err != nil {
			t.Fatal(err)
		}
		if rows := assignRows(t, f.root); len(rows) != 1 {
			t.Errorf("%d assign rows after the retry, want the one still owed", len(rows))
		}
	})
	t.Run("transfer", func(t *testing.T) {
		f := newMoveFx(t)
		blockLedger(t, f.root)
		res, err := f.transfer("12", "dana", nil)
		if err == nil || !strings.Contains(err.Error(), "is transferred to dana, but the round ledger row was not written") {
			t.Fatalf("want a ledger failure naming the landed half, got %v", err)
		}
		if !res.Changed {
			t.Error("the transfer landed; Changed must say so")
		}
	})
}

// ReportSlot reads every event kind's slot state and ledger row from the one
// table in worker.Events: a kind that maps nowhere fails here.
func TestReportEventFollowsTheEventTable(t *testing.T) {
	for _, spec := range worker.Events {
		t.Run(spec.Kind, func(t *testing.T) {
			f := soloAssign(t)
			if _, err := f.assign("12", "ben", nil); err != nil {
				t.Fatal(err)
			}
			before := len(ledgerKinds(t, f.root))
			res, err := f.env.ReportSlot(bg, f.root, ReportOpts{Slot: "ben", Event: spec.Kind, Body: "b"})
			if err != nil {
				t.Fatal(err)
			}
			if spec.State != "" && res.State != spec.State {
				t.Errorf("state = %q, want %q", res.State, spec.State)
			}
			if spec.State == "" && res.State != res.Previous {
				t.Errorf("state moved %q -> %q on a kind with no state", res.Previous, res.State)
			}
			rows := ledgerKinds(t, f.root)[before:]
			if spec.Ledger == "" {
				if len(rows) != 0 {
					t.Errorf("wrote ledger rows %+v, want none", rows)
				}
				return
			}
			if len(rows) != 1 || rows[0].Kind != spec.Ledger {
				t.Errorf("ledger rows = %+v, want one %q", rows, spec.Ledger)
			}
		})
	}
}

// #2638: an explicit done report on a codex slot that still carries a legacy
// Claude account records the slot's codex home account.
func TestReportRecordsTheCodexAccount(t *testing.T) {
	f := soloAssign(t)
	if _, err := f.assign("12", "ben", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := worker.UpdateSlot(f.root, "ben", func(s *worker.Slot) {
		s.Dispatch(s.Handle(), s.Task(), harness.Codex, "2026-11-04T10:00:00Z")
		s.SetAccountFor(harness.Claude, "personal", "")
		s.SetAccountFor(harness.Codex, "cx-home", "")
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.env.ReportSlot(bg, f.root, ReportOpts{Slot: "ben", State: "done", PR: "https://github.com/o/r/pull/9"}); err != nil {
		t.Fatal(err)
	}
	if e := lastOf(ledgerKinds(t, f.root), ledger.KindDone); e == nil || e.Account != "cx-home" || e.Harness != harness.Codex {
		t.Fatalf("done entry = %+v, want the codex home account cx-home", e)
	}
}

func parkEntry(t *testing.T, f *assignFixture) ledger.Entry {
	t.Helper()
	for _, x := range ledgerKinds(t, f.root) {
		if x.Kind == ledger.KindPark {
			return x
		}
	}
	t.Fatal("no park entry")
	return ledger.Entry{}
}

// A park row names the session the slot's harness reported, and says
// unavailable (never drops the keys) when the git common dir cannot be read.
func TestWindDownParkRowCarriesTheSessionOrSaysUnavailable(t *testing.T) {
	f := newAssignFixture(t)
	if _, err := f.assign("12", "ben", nil); err != nil {
		t.Fatal(err)
	}
	cd, err := rotastatetest.CommonDir(f.root)
	if err != nil {
		t.Fatal(err)
	}
	if err := ledger.RecordSession(cd, ledger.Session{Slot: "ben", ID: "sid-4", Transcript: filepath.Join(t.TempDir(), "gone.jsonl"), UpdatedAt: time.Now().Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	f.verifyWith(t, `["true"]`)
	if _, err := f.windDown(nil); err != nil {
		t.Fatal(err)
	}
	if p := parkEntry(t, f); !strings.Contains(detailJSON(t, p.Detail), `"sid-4"`) || !strings.Contains(detailJSON(t, p.Detail), ledger.Unavailable) {
		t.Errorf("park detail %v", p.Detail)
	}
}

func TestWindDownParkRowSaysUnavailableWhenTheCommonDirIsUnreadable(t *testing.T) {
	// A wind-down reads the git common dir in several places (the lease
	// finding, the park row). A readable session is seeded so a park row that
	// reads it differs from one that could not, and each read is failed in turn
	// (failAt) until one changes the row: that is the park row's own lookup.
	run := func(failAt int) (calls int, p ledger.Entry, ok bool) {
		f := newAssignFixture(t)
		if _, err := f.assign("12", "ben", nil); err != nil {
			t.Fatal(err)
		}
		cd, err := rotastatetest.CommonDir(f.root)
		if err != nil {
			t.Fatal(err)
		}
		tr := filepath.Join(t.TempDir(), "sid-4.jsonl")
		os.WriteFile(tr, []byte(`{"type":"assistant","message":{"id":"m1","usage":{"input_tokens":3,"output_tokens":4}}}`+"\n"), 0o644)
		if err := ledger.RecordSession(cd, ledger.Session{Slot: "ben", ID: "sid-4", Transcript: tr, UpdatedAt: time.Now().Add(time.Hour)}); err != nil {
			t.Fatal(err)
		}
		f.verifyWith(t, `["true"]`)
		f.env.Git = func(ctx context.Context, dir string, args ...string) (git.Result, error) {
			if slices.Contains(args, "--git-common-dir") {
				calls++
				if calls == failAt {
					return git.Result{ExitCode: 128}, nil
				}
			}
			return git.Exec(ctx, dir, args...)
		}
		if _, err := f.windDown(nil); err != nil {
			return calls, ledger.Entry{}, false // failing this read broke the wind-down itself
		}
		return calls, parkEntry(t, f), true
	}
	n, base, ok := run(0)
	if !ok || !strings.Contains(detailJSON(t, base.Detail), `"sid-4"`) {
		t.Fatalf("with a readable common dir the park row names the session: %v", base.Detail)
	}
	var hit *ledger.Entry
	for i := 1; i <= n && hit == nil; i++ {
		if _, p, ok := run(i); ok && !strings.Contains(detailJSON(t, p.Detail), `"sid-4"`) {
			hit = &p
		}
	}
	if hit == nil {
		t.Fatalf("no unreadable common dir read changed the park row; the park row's own lookup is not covered (%d reads)", n)
	}
	want := ledger.ParkDetail(nil)
	ledger.SetUnavailable(want)
	if detailJSON(t, hit.Detail) != detailJSON(t, want) {
		t.Errorf("not every session key says unavailable (%v)", hit.Detail)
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
