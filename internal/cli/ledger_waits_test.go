package cli

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/l4ci/rota/internal/gittest"
	"github.com/l4ci/rota/internal/jsonx"
	"github.com/l4ci/rota/internal/ledger"
	"github.com/l4ci/rota/internal/tracker"
	"github.com/l4ci/rota/internal/worker"
)

func kindRows(t *testing.T, dir, kind string) []ledger.Entry {
	t.Helper()
	es, err := ledger.Load(dir)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	var out []ledger.Entry
	for _, e := range es {
		if e.Kind == kind {
			out = append(out, e)
		}
	}
	return out
}

func TestRoundBounceRowRecordsCause(t *testing.T) {
	dir := workerProject(t, `{}`)
	if code, out, errOut := rotaInWith(t, testDeps(), dir, "round", "bounce", "31", "--head", "abc1234", "--force", "--json"); code != 0 {
		t.Fatalf("%d %s %s", code, out, errOut)
	}
	rows := kindRows(t, dir, ledger.KindBounce)
	if len(rows) != 1 {
		t.Fatalf("rows %+v", rows)
	}
	d := rows[0].Detail
	forced, _ := d.Get("forced")
	if jsonx.Str(d, "cause") != "orchestrator" || jsonx.Str(d, "head") != "abc1234" || forced != true {
		t.Errorf("detail %v %v %v", jsonx.Str(d, "cause"), jsonx.Str(d, "head"), forced)
	}
}

func TestReviewPrepareRecordsReviewStart(t *testing.T) {
	dir := workerProject(t, `{}`)
	gittest.Run(t, dir, "branch", "ben/7-x")
	if err := os.WriteFile(filepath.Join(dir, ".rota", "workers.json"), []byte(`{"slots":[{"name":"ben","branch":"ben/7-x","task":"7","state":"done","pr":"https://github.com/o/r/pull/9"}]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	sha := gittest.Run(t, dir, "rev-parse", "HEAD")
	deps := testDeps()
	temp := t.TempDir()
	deps.TempDir = func() string { return temp }
	o := trRunWith(t, deps, dir, "", "review", "prepare", sha, "--branch", "ben/7-x", "--json")
	if o.code != 0 {
		t.Fatalf("%d %s %s", o.code, o.stdout, o.stderr)
	}
	rows := kindRows(t, dir, "review")
	if len(rows) != 1 || rows[0].PR != "https://github.com/o/r/pull/9" || jsonx.Str(rows[0].Detail, "sha") != sha {
		t.Fatalf("review rows %+v", rows)
	}
}

func TestWorkerDoneRowRecordsUnrecordedPR(t *testing.T) {
	dir := doneProject(t, "")
	if err := os.WriteFile(filepath.Join(dir, ".rota", "config.json"), []byte(`{"forge":{"provider":"github"}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	deps := testDeps()
	deps.WorkerEnv = doneForgeEnv("https://github.com/o/r/pull/12")
	if code, out, stderr := rotaInWith(t, deps, dir, "worker", "done", "ben", "--json"); code != 0 {
		t.Fatalf("%d %s %s", code, out, stderr)
	}
	rows := kindRows(t, dir, ledger.KindDone)
	if len(rows) != 1 || rows[0].PR != "https://github.com/o/r/pull/12" {
		t.Fatalf("done rows %+v", rows)
	}
}

func doneForgeEnv(url string) func() worker.Env {
	return func() worker.Env {
		return worker.Env{Forge: func(string, string, tracker.Settings) (worker.Forge, error) {
			return unrecordedPRForge{url: url}, nil
		}}
	}
}

type unrecordedPRForge struct {
	worker.Forge
	url string
}

func (f unrecordedPRForge) OpenPRs(context.Context) ([]tracker.PR, error) {
	return []tracker.PR{{SameRepository: true, Branch: "feat/x", URL: f.url}}, nil
}

// The real tick world writes the hold rows its tick decides on.
func TestTickWorldHeldRecordsTheHold(t *testing.T) {
	dir := workerProject(t, `{}`)
	if err := os.WriteFile(filepath.Join(dir, ".rota", "workers.json"), []byte(`{"slots":[{"name":"ben","branch":"ben/7-x","task":"7","state":"done","pr":"#9"}]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	w := &tickWorld{c: &Ctx{Deps: testDeps(), ctx: context.Background()}, root: dir}
	w.Held("ben", ledger.WaitTrainFill)
	w.Held("ben", ledger.WaitTrainFill)
	rows := kindRows(t, dir, ledger.KindHold)
	if len(rows) != 1 || rows[0].PR != "#9" || rows[0].HoldReason() != ledger.WaitTrainFill {
		t.Fatalf("hold rows %+v", rows)
	}
}

func TestReviewPrepareRecordsAPositionalBranch(t *testing.T) {
	dir := workerProject(t, `{}`)
	gittest.Run(t, dir, "branch", "ben/7-x")
	if err := os.WriteFile(filepath.Join(dir, ".rota", "workers.json"), []byte(`{"slots":[{"name":"ben","branch":"ben/7-x","task":"7","state":"done","pr":"#9"}]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	deps := testDeps()
	temp := t.TempDir()
	deps.TempDir = func() string { return temp }
	if o := trRunWith(t, deps, dir, "", "review", "prepare", "ben/7-x", "--json"); o.code != 0 {
		t.Fatalf("%d %s %s", o.code, o.stdout, o.stderr)
	}
	if rows := kindRows(t, dir, "review"); len(rows) != 1 || rows[0].PR != "#9" {
		t.Fatalf("review rows %+v", rows)
	}
}
