package cli

import (
	"context"
	"io"
	"path/filepath"
	"strings"
	"testing"

	"github.com/l4ci/rota/internal/gittest"
	"github.com/l4ci/rota/internal/ledger"
	"github.com/l4ci/rota/internal/verdict"
	"github.com/l4ci/rota/internal/worker"
)

func TestVerdictAddConcernsHoldAndRelease(t *testing.T) {
	t.Setenv("ROTA_SLOT", "")
	dir := verdictRepo(t)
	code, out, errs := rotaIn(t, dir, "verdict", "add", "--kind", "review-combined", "--verdict", "CONCERNS", "--hold")
	supported := 0
	if code == 0 && strings.Contains(out, "hold") {
		supported = 1
	}
	t.Logf("AC-1: verdict and hold supported in one add: %d/1", supported)
	if code != 0 || !strings.Contains(out, "hold") {
		t.Fatalf("hold: %d %s %s", code, out, errs)
	}
	list := verdict.Load(dir).Branch("", "feat/x")
	if len(list) != 2 || !verdict.BlockingGate(list, "", false).Blocked {
		t.Fatalf("combined hold not stored atomically with both axes: %+v", list)
	}
	code, out, errs = rotaIn(t, dir, "verdict", "add", "--release-hold")
	if code != 0 || verdict.BlockingGate(verdict.Load(dir).Branch("", "feat/x"), "", false).Blocked {
		t.Fatalf("release: %d %s %s", code, out, errs)
	}
	if len(verdict.Load(dir).Branch("", "feat/x")) != 2 {
		t.Fatal("release recorded a new verdict")
	}
}

func TestVerdictHoldRequiresConcernsAndOrchestrator(t *testing.T) {
	t.Setenv("ROTA_SLOT", "")
	dir := verdictRepo(t)
	for _, args := range [][]string{
		{"--kind", "review-spec", "--verdict", "PASS", "--hold"},
		{"--kind", "review-spec", "--verdict", "FAIL", "--hold"},
		{"--release-hold", "--kind", "review-spec"},
	} {
		code, out, errs := rotaIn(t, dir, append([]string{"verdict", "add"}, args...)...)
		if code != ExitUsage {
			t.Fatalf("%v: %d %s %s", args, code, out, errs)
		}
	}
	t.Setenv("ROTA_SLOT", "nia")
	for _, args := range [][]string{{"--kind", "review-spec", "--verdict", "CONCERNS", "--hold"}, {"--release-hold"}} {
		code, out, errs := rotaIn(t, dir, append([]string{"verdict", "add"}, args...)...)
		if code != ExitRefused {
			t.Fatalf("worker %v: %d %s %s", args, code, out, errs)
		}
	}
}

func TestRoundStatusShowsVerdictHolds(t *testing.T) {
	root, deps := roundFixture(t, nil)
	head := gittest.Run(t, root, "rev-parse", "HEAD")
	if _, err := verdict.AddBranch(root, "dana/58-x", verdict.Record{Kind: verdict.ReviewSpec, Verdict: verdict.Concerns, Sha: head, Hold: true}); err != nil {
		t.Fatal(err)
	}
	code, out, errs := rotaInWith(t, deps, root, "round", "status")
	if code != 0 || !strings.Contains(out, "CONCERNS hold") || !strings.Contains(out, "dana/58-x") {
		t.Fatalf("status: %d %s %s", code, out, errs)
	}
	_, out, _ = rotaInWith(t, deps, root, "--json", "round", "status")
	if rows, ok := data(t, out)["verdictHolds"].([]any); !ok || len(rows) != 1 {
		t.Fatalf("JSON holds: %s", out)
	}
}

func TestHeldConcernsRelayWritesNoBounce(t *testing.T) {
	deps := testDeps()
	dir := workerProject(t, `{}`)
	if code, out, errs := rotaInWith(t, deps, dir, "worker", "pool", "init", "--slots", "1", "--base", "main"); code != 0 {
		t.Fatalf("init: %d %s %s", code, out, errs)
	}
	h := &cliHost{inSession: true}
	useHost(deps, h)
	brief := filepath.Join(t.TempDir(), "relay.md")
	write(t, brief, "Fix the minor wording finding from the held CONCERNS review.\n")
	if code, out, errs := rotaInWith(t, deps, dir, "worker", "dispatch", "w1", "--body-file", brief, "--task", "T1", "--round", "2"); code != 0 {
		t.Fatalf("dispatch: %d %s %s", code, out, errs)
	}
	s := worker.LoadRegistryTolerant(dir).Slot("w1")
	if _, err := verdict.AddBranch(dir, s.Branch(), verdict.Record{Kind: verdict.ReviewSpec, Verdict: verdict.Concerns, Sha: "aaaaaaa", Hold: true}); err != nil {
		t.Fatal(err)
	}
	if code, out, errs := rotaInWith(t, deps, dir, "worker", "dispatch", "w1", "--relay", "--body-file", brief); code != 0 {
		t.Fatalf("relay: %d %s %s", code, out, errs)
	}
	if !strings.Contains(strings.Join(h.calls, "\n"), "Fix the minor wording") {
		t.Fatal("findings not relayed")
	}
	entries, err := ledger.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	if n := worker.LoadRegistryTolerant(dir).Bounces("T1"); n != 0 {
		t.Fatalf("uncounted relay counted %d bounces", n)
	}
	for _, entry := range entries {
		if entry.Kind == "bounce" {
			t.Fatalf("uncounted relay wrote bounce: %+v", entry)
		}
	}
	if _, held := verdict.Held(verdict.Load(dir).Branch("", s.Branch())); !held {
		t.Fatal("relay dropped hold")
	}
}

func TestAutopilotNamesConcernsHoldAndRelease(t *testing.T) {
	const branch = "ben/5949-x"
	dir := nudgeProject(t, []string{branch}, nil)
	addRegistryRows(t, dir, map[string][]map[string]any{"slots": {{"name": "ben", "state": "done", "branch": branch, "task": "5949"}}})
	write(t, filepath.Join(dir, ".rota", "config.json"), `{"ship":{"review":"light"}}`)
	head := gittest.Run(t, dir, "rev-parse", branch)
	r := verdict.Record{Kind: verdict.ReviewSpec, Verdict: verdict.Concerns, Sha: head, Hold: true}
	if _, err := verdict.AddBranch(dir, branch, r); err != nil {
		t.Fatal(err)
	}
	c := &Ctx{Deps: testDeps(), ctx: context.Background(), Stderr: io.Discard}
	why, now, _ := (&tickWorld{c: c, root: dir}).ReviewReadiness("ben", "main")
	if !strings.Contains(why, "CONCERNS hold") || now {
		t.Fatalf("autopilot did not wait for hold: %q gateNow=%v", why, now)
	}
	if _, err := verdict.ReleaseHold(dir, branch); err != nil {
		t.Fatal(err)
	}
	if why := reviewVerdictsMissing(c, dir, "ben", "main"); why != "" {
		t.Fatalf("released CONCERNS must be ready: %s", why)
	}
}
