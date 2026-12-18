package worker

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/l4ci/rota/internal/git"
	"github.com/l4ci/rota/internal/gittest"
	"github.com/l4ci/rota/internal/ledger"
	"github.com/l4ci/rota/internal/stamp"
)

func TestSmallSince(t *testing.T) {
	at := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	var entries []ledger.Entry
	for _, tier := range []string{"small", "small", "small", "small", "docs", "full", "small"} {
		entries = append(entries, ledger.Entry{TS: at, Kind: ledger.KindGate, Detail: ledger.GateDetailAt("pass", tier, nil, "")})
	}
	entries = append(entries, ledger.Entry{TS: at, Kind: ledger.KindGate, Detail: ledger.GateDetailAt("fresh", "small", nil, "")})
	if got := smallSince(entries, baseAnchor{start: 2}); got != 3 {
		t.Fatalf("count=%d, want 3", got)
	}
	if got := smallSince(entries, baseAnchor{}); got != 5 {
		t.Fatalf("unanchored count=%d, want 5", got)
	}
}

func TestBaseAnchor(t *testing.T) {
	root := gittest.NewRepo(t, "main")
	e := Env{Git: git.Exec, Config: NoConfig}.WithDefaults()
	at := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	parent := gittest.Run(t, root, "rev-parse", "HEAD")
	gittest.Run(t, root, "commit", "--allow-empty", "-qm", "oldest small")
	first := gittest.Run(t, root, "rev-parse", "HEAD")
	gittest.Run(t, root, "commit", "--allow-empty", "-qm", "next small")
	next := gittest.Run(t, root, "rev-parse", "HEAD")
	rows := []ledger.Entry{{TS: at.Add(time.Minute), Kind: ledger.KindGate, Detail: ledger.GateDetailAt("pass", "small", nil, "head", first)}, {TS: at.Add(2 * time.Minute), Kind: ledger.KindGate, Detail: ledger.GateDetailAt("pass", "small", nil, "head", next)}}
	a, err := e.baseAnchor(bg, root, "main", rows)
	if err != nil || !a.At.IsZero() || a.SHA != parent {
		t.Fatalf("no-record anchor=%+v err=%v, want parent %s", a, err, parent)
	}
	rec := VerifiedBase{Base: "main", Commit: first, Tree: gittest.Run(t, root, "rev-parse", "HEAD^{tree}"), By: VerifiedByGate, At: stamp.Format(at), Commands: []string{"true"}}
	if err := RecordVerifiedBase(bg, git.Exec, root, rec); err != nil {
		t.Fatal(err)
	}
	a, err = e.baseAnchor(bg, root, "main", rows)
	if err != nil || !a.At.Equal(at) || a.SHA != first {
		t.Fatalf("record anchor=%+v err=%v", a, err)
	}
	rows = append(rows, ledger.Entry{TS: at.Add(3 * time.Minute), Kind: ledger.KindBaseCheck, Detail: ledger.BaseCheckDetail("main", "flake", next, nil)}, ledger.Entry{TS: at.Add(4 * time.Minute), Kind: ledger.KindBaseCheck, Detail: ledger.BaseCheckDetail("main", "red", "red", nil)})
	a, err = e.baseAnchor(bg, root, "main", rows)
	if err != nil || !a.At.Equal(at.Add(3*time.Minute)) || a.SHA != next || smallSince(rows, a) != 0 {
		t.Fatalf("flake anchor=%+v err=%v", a, err)
	}
	gittest.Run(t, root, "commit", "--allow-empty", "-qm", "newer full landing")
	newest := gittest.Run(t, root, "rev-parse", "HEAD")
	// A backwards wall clock cannot make an older base-check override this commit.
	rec.At = stamp.Format(at.Add(-time.Minute))
	rec.Commit = newest
	if err := RecordVerifiedBase(bg, git.Exec, root, rec); err != nil {
		t.Fatal(err)
	}
	a, err = e.baseAnchor(bg, root, "main", rows)
	if err != nil || a.SHA != newest || !a.At.Equal(at.Add(-time.Minute)) || smallSince(rows, a) != 0 {
		t.Fatalf("newer unlogged record=%+v count=%d err=%v", a, smallSince(rows, a), err)
	}
	gittest.Run(t, root, "commit", "--allow-empty", "-qm", "small after full")
	later := gittest.Run(t, root, "rev-parse", "HEAD")
	rows = append(rows, ledger.Entry{TS: at, Kind: ledger.KindGate, Detail: ledger.GateDetailAt("pass", "full", nil, "", newest)}, ledger.Entry{TS: at, Kind: ledger.KindGate, Detail: ledger.GateDetailAt("pass", "small", nil, "", later)}, ledger.Entry{TS: at, Kind: ledger.KindGate, Detail: ledger.GateDetailAt("pass", "docs", nil, "", later)})
	a, err = e.baseAnchor(bg, root, "main", rows)
	if err != nil || a.SHA != newest || smallSince(rows, a) != 1 {
		t.Fatalf("logged full anchor=%+v count=%d err=%v", a, smallSince(rows, a), err)
	}
}

func TestBaseCheckCancellationWritesNothing(t *testing.T) {
	w := newWorld(t, "")
	w.setConfig(`{"test":{"full":["check"]}}`)
	ctx, cancel := context.WithCancel(bg)
	defer cancel()
	e := w.env(false)
	e.Shell = func(context.Context, string, string) (string, int) { cancel(); return "cancelled", 127 }
	sha := gittest.Run(t, w.dir, "rev-parse", "main")
	res, err := e.BaseCheck(ctx, w.dir, BaseCheckOpts{Base: "main", BaseSHA: sha})
	if !errors.Is(err, context.Canceled) || res.Verdict != "" {
		t.Fatalf("cancelled=%+v %v", res, err)
	}
	if _, match, _, err := MatchVerifiedBase(bg, git.Exec, w.dir, "main", []string{"check"}); err != nil || match {
		t.Fatalf("cancel wrote anchor: %v %v", match, err)
	}
	rows, err := ledger.Load(w.dir)
	if err != nil || len(rows) != 0 {
		t.Fatalf("cancel wrote ledger: %v %v", rows, err)
	}
}

func TestBaseCheckSameSecondAnchorEvidence(t *testing.T) {
	root := gittest.NewRepo(t, "main")
	sha := gittest.Run(t, root, "rev-parse", "HEAD")
	gittest.Run(t, root, "commit", "--allow-empty", "-qm", "later small landing")
	landed := gittest.Run(t, root, "rev-parse", "HEAD")
	at := time.Date(2026, 1, 1, 0, 0, 0, 100000000, time.UTC)
	for _, row := range []ledger.Entry{
		{TS: at, Kind: ledger.KindBaseCheck, Detail: ledger.BaseCheckDetail("main", "green", sha, nil)},
		{TS: at.Add(100 * time.Millisecond), Kind: ledger.KindGate, Detail: ledger.GateDetailAt("pass", "small", nil, "head", landed)},
	} {
		if err := ledger.Append(root, row); err != nil {
			t.Fatal(err)
		}
	}
	rows, err := ledger.Load(root)
	if err != nil {
		t.Fatal(err)
	}
	e := Env{Git: git.Exec, Config: NoConfig}.WithDefaults()
	a, err := e.baseAnchor(bg, root, "main", rows)
	if err != nil {
		t.Fatal(err)
	}
	got := smallSince(rows, a)
	t.Logf("serialized anchor=%s landing=%s count=%d", rows[0].TS.Format(time.RFC3339Nano), rows[1].TS.Format(time.RFC3339Nano), got)
	if got != 1 {
		t.Fatalf("a small landing 100ms after the green anchor counts %d; want 1", got)
	}
}

func TestBaseAnchorUnloggedVerifiedCommit(t *testing.T) {
	root := gittest.NewRepo(t, "main")
	e := Env{Git: git.Exec, Config: NoConfig}.WithDefaults()
	initial := gittest.Run(t, root, "rev-parse", "HEAD")
	gittest.Run(t, root, "commit", "--allow-empty", "-qm", "verified outside ledger")
	verified := gittest.Run(t, root, "rev-parse", "HEAD")
	gittest.Run(t, root, "commit", "--allow-empty", "-qm", "subsequent small")
	landed := gittest.Run(t, root, "rev-parse", "HEAD")
	rec := VerifiedBase{Base: "main", Commit: verified, Tree: gittest.Run(t, root, "rev-parse", "HEAD^{tree}"), By: VerifiedByGate, At: "2026-01-01T00:00:00Z", Commands: []string{"true"}}
	if err := RecordVerifiedBase(bg, git.Exec, root, rec); err != nil {
		t.Fatal(err)
	}
	var rows []ledger.Entry
	for _, sha := range []string{initial, "", landed} {
		rows = append(rows, ledger.Entry{Kind: ledger.KindGate, Detail: ledger.GateDetailAt("pass", "small", nil, "", sha)})
	}
	a, err := e.baseAnchor(bg, root, "main", rows)
	if err != nil || a.SHA != verified || smallSince(rows, a) != 2 {
		t.Fatalf("unlogged anchor=%+v count=%d err=%v; want later landing and conservative legacy row", a, smallSince(rows, a), err)
	}
}

func TestBaseAnchorShortMergeCommitAliases(t *testing.T) {
	root := gittest.NewRepo(t, "main")
	first := gittest.Run(t, root, "rev-parse", "HEAD")
	gittest.Run(t, root, "commit", "--allow-empty", "-qm", "full verified train tip")
	tip := gittest.Run(t, root, "rev-parse", "HEAD")
	rec := VerifiedBase{Base: "main", Commit: tip, Tree: gittest.Run(t, root, "rev-parse", "HEAD^{tree}"), By: VerifiedByTrain, At: "2026-01-01T00:00:00Z", Commands: []string{"true"}}
	if err := RecordVerifiedBase(bg, git.Exec, root, rec); err != nil {
		t.Fatal(err)
	}
	rows := []ledger.Entry{{Kind: ledger.KindGate, Detail: ledger.GateDetailAt("pass", "small", nil, "", first[:7])}, {Kind: ledger.KindGate, Detail: ledger.GateDetailAt("pass", "small", nil, "", tip[:7])}}
	e := Env{Config: NoConfig, Git: git.Exec}.WithDefaults()
	a, err := e.baseAnchor(bg, root, "main", rows)
	if err != nil || smallSince(rows, a) != 0 {
		t.Fatalf("short merge aliases count=%d, want 0; anchor=%+v err=%v", smallSince(rows, a), a, err)
	}
	gittest.Run(t, root, "commit", "--allow-empty", "-qm", "unlogged verified commit")
	rec.Commit = gittest.Run(t, root, "rev-parse", "--short", "HEAD")
	if err := RecordVerifiedBase(bg, git.Exec, root, rec); err != nil {
		t.Fatal(err)
	}
	a, err = e.baseAnchor(bg, root, "main", rows)
	if err != nil || smallSince(rows, a) != 0 {
		t.Fatalf("unlogged short anchor count=%d, want 0; anchor=%+v err=%v", smallSince(rows, a), a, err)
	}
}
