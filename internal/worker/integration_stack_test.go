package worker

import (
	"context"
	"github.com/l4ci/rota/internal/git"
	"github.com/l4ci/rota/internal/landing"
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/l4ci/rota/internal/gittest"
)

const intBranchB = "integration/r55-b"

func TestIntegrationForItemNormalizesIDs(t *testing.T) {
	root := ledgerProject(t, "")
	if err := RecordIntegration(root, landing.Integration{Branch: intBranch, Items: []string{"b07"}}); err != nil {
		t.Fatal(err)
	}
	reg, err := LoadRegistry(root)
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"b07", "B07", "#B07", " B07 "} {
		if got, ok := reg.IntegrationForItem(id); !ok || got.Branch != intBranch {
			t.Errorf("integration for %q = %+v, %v; want %s", id, got, ok, intBranch)
		}
	}
}

func TestRestackReportsRegistryFailureInsideLock(t *testing.T) {
	defer func() {
		if p := recover(); p != nil {
			t.Fatalf("unreadable registry must report a pending retarget instead of panicking: %v", p)
		}
	}()
	root := ledgerProject(t, "")
	dep := landing.Integration{Name: "b", Branch: intBranchB, Onto: intBranch}
	if err := RecordIntegration(root, dep); err != nil {
		t.Fatal(err)
	}
	e := Env{Git: func(ctx context.Context, dir string, args ...string) (git.Result, error) {
		// The process boundary acquiring the integration lock races with a damaged registry.
		if err := os.WriteFile(RegistryPath(root), []byte(`{"integrations":`), 0o644); err != nil {
			t.Fatal(err)
		}
		return git.Exec(ctx, dir, args...)
	}}
	notes := e.restackDependents(bg, root, landing.Integration{Branch: intBranch})
	if len(notes) != 1 || !strings.Contains(notes[0], "STACK-RETARGET "+intBranchB+" pending") || !strings.Contains(notes[0], RegistryPath(root)) {
		t.Fatalf("failed registry reload must leave a pending retarget note: %q", notes)
	}
}

// stackedWorld is integration a (member #7, PR #9 to main) and integration b
// (member #8) stacked on it with `--onto a`, its PR #10 recorded.
func stackedWorld(t *testing.T) *world {
	t.Helper()
	w := integrationWorld(t)
	integrationPRFor(t, w, []string{"7"})
	res, err := w.train(TrainOpts{Targets: []string{"8"}, Integration: "b", Onto: "a"})
	if err != nil || res.Verdict != landing.GatePass {
		t.Fatalf("stacked train: %+v %v", res, err)
	}
	if err := UpdateIntegration(w.dir, intBranchB, func(it *landing.Integration) { it.PR = "https://github.com/o/r/pull/10" }); err != nil {
		t.Fatal(err)
	}
	return w
}

// integrationPRFor is integrationPR for a train of just targets.
func integrationPRFor(t *testing.T, w *world, targets []string) {
	t.Helper()
	w.forge("head#7", "w1")
	w.forge("sha#7", w.forgeWord("sha"))
	if res, err := w.train(TrainOpts{Targets: targets, Integration: "a"}); err != nil || res.Verdict != landing.GatePass {
		t.Fatalf("integration train: %+v %v", res, err)
	}
	if err := UpdateIntegration(w.dir, intBranch, func(it *landing.Integration) { it.PR = "https://github.com/o/r/pull/9" }); err != nil {
		t.Fatal(err)
	}
	reg, _ := LoadRegistry(w.dir)
	rec, _ := reg.IntegrationByBranch(intBranch)
	w.forge("body#9", IntegrationPRBody(rec))
	w.pointPR9()
}

// pointPR10 makes PR #10 (branch b) the forge's primary PR, open on main.
func (w *world) pointPR10() string {
	tip := strings.TrimSpace(gittest.Run(w.t, w.origin, "rev-parse", intBranchB))
	for k, v := range map[string]string{"head": intBranchB, "sha": tip, "head#10": intBranchB, "sha#10": tip, "state": "OPEN", "base": "main"} {
		w.forge(k, v)
	}
	reg, _ := LoadRegistry(w.dir)
	rec, _ := reg.IntegrationByBranch(intBranchB)
	w.forge("body#10", IntegrationPRBody(rec))
	return tip
}

func (w *world) landPR10() (landing.GateResult, error) {
	return w.env(false).Gate(bg, w.dir, GateOpts{Slot: "10", Base: "main"})
}

func TestTrainOntoStacksOnOpenIntegration(t *testing.T) {
	w := stackedWorld(t)
	reg, _ := LoadRegistry(w.dir)
	a, _ := reg.IntegrationByBranch(intBranch)
	b, ok := reg.IntegrationByBranch(intBranchB)
	if !ok || b.Base != intBranch || b.Onto != intBranch || b.OntoBase != "main" {
		t.Fatalf("b must be based on a's branch: %+v (ok %v)", b, ok)
	}
	if err := exec.Command("git", "-C", w.origin, "merge-base", "--is-ancestor", a.Assembled, intBranchB).Run(); err != nil {
		t.Fatalf("b is not built on a's tip %s:\n%s", a.Assembled, w.remoteLog("--oneline", "--graph", intBranchB))
	}
	if w.onMain("work.txt") || w.onMain("work2.txt") {
		t.Fatal("a member reached main")
	}
	if got := IntegrationPRBody(b); !strings.Contains(got, "`"+intBranch+"`") {
		t.Errorf("the PR body names no base:\n%s", got)
	}
}

func TestTrainOntoSkipsPRMergedIntoPRBase(t *testing.T) {
	w := integrationWorld(t)
	integrationPRFor(t, w, []string{"7"})
	w.forge("state#8", "MERGED")
	w.forge("base#8", "main")
	gittest.Run(t, w.dir, "push", "-q", "origin", ":w2")
	res, err := w.train(TrainOpts{Targets: []string{"8"}, Integration: "b", Onto: "a"})
	if err != nil || res.Verdict != landing.GatePass || res.Changed || len(res.Landed) != 0 ||
		len(res.AlreadyMerged) != 1 || res.AlreadyMerged[0] != "8" {
		t.Fatalf("already-merged stacked member: %+v %v", res, err)
	}
	if !strings.Contains(strings.Join(res.Notes, "\n"), "ALREADY-MERGED 8") {
		t.Fatalf("missing already-merged report: %v", res.Notes)
	}
}

func TestTrainOntoRefusals(t *testing.T) {
	w := integrationWorld(t)
	for name, c := range map[string]struct {
		o    TrainOpts
		want string
	}{
		"without --integration": {TrainOpts{Targets: []string{"8"}, Onto: "a"}, "--onto needs --integration"},
		"onto itself":           {TrainOpts{Targets: []string{"8"}, Integration: "a", Onto: "a"}, "cannot stack on itself"},
		"onto an unknown one":   {TrainOpts{Targets: []string{"8"}, Integration: "b", Onto: "zz"}, "is not an open integration"},
		"a bad name":            {TrainOpts{Targets: []string{"8"}, Integration: "b", Onto: "a/b"}, "not a valid"},
	} {
		if _, err := w.train(c.o); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: err %v, want %q", name, err, c.want)
		}
	}
	integrationPRFor(t, w, []string{"7"})
	if err := UpdateIntegration(w.dir, intBranch, func(it *landing.Integration) { it.Landed = true }); err != nil {
		t.Fatal(err)
	}
	if _, err := w.train(TrainOpts{Targets: []string{"8"}, Integration: "b", Onto: "a"}); err == nil || !strings.Contains(err.Error(), "already landed") {
		t.Errorf("onto a landed integration: %v", err)
	}
}

func TestStackedLandingRetargetsAndSkipsVerify(t *testing.T) {
	w := stackedWorld(t)
	count := countingFull(t, w)
	if res, err := w.landPR9(); err != nil || res.Verdict != landing.GatePass {
		t.Fatalf("landing a: %+v %v", res, err)
	}
	before := intRuns(count)
	if !strings.Contains(w.logText(), "PRSetBase 10 main") {
		t.Fatalf("PR #10 was not retargeted to main:\n%s", w.logText())
	}
	reg, _ := LoadRegistry(w.dir)
	b, _ := reg.IntegrationByBranch(intBranchB)
	if b.Base != "main" || b.Onto != "" {
		t.Fatalf("b still stacked: %+v", b)
	}
	main := strings.TrimSpace(gittest.Run(t, w.origin, "rev-parse", "main"))
	if err := exec.Command("git", "-C", w.origin, "merge-base", "--is-ancestor", main, intBranchB).Run(); err != nil {
		t.Fatalf("main is not merged into b:\n%s", w.remoteLog("--oneline", "--graph", intBranchB))
	}
	w.pointPR10()
	res, err := w.landPR10()
	if err != nil || res.Verdict != landing.GatePass {
		t.Fatalf("landing b: %+v %v", res, err)
	}
	if intRuns(count) != before || !strings.Contains(strings.Join(res.Notes, "\n"), "INTEGRATION-VERIFIED") {
		t.Fatalf("the merge changed no tree, yet b verified again (%d -> %d): %v", before, intRuns(count), res.Notes)
	}
	gittest.Run(t, w.dir, "pull", "-q", "origin", "main")
	if !w.onMain("work.txt") || !w.onMain("work2.txt") {
		t.Fatal("a and b are not both on main")
	}
}

func TestStackedLandingReverifiesWhenMergeChangedTree(t *testing.T) {
	w := stackedWorld(t)
	count := countingFull(t, w)
	trainWrite(t, w, "later.txt", "later")
	gittest.Run(t, w.dir, "push", "-q", "origin", "main")
	if res, err := w.landPR9(); err != nil || res.Verdict != landing.GatePass {
		t.Fatalf("landing a: %+v %v", res, err)
	}
	before := intRuns(count)
	w.pointPR10()
	res, err := w.landPR10()
	if err != nil || res.Verdict != landing.GatePass {
		t.Fatalf("landing b: %+v %v", res, err)
	}
	if intRuns(count) <= before || !strings.Contains(strings.Join(res.Notes, "\n"), "INTEGRATION-REVERIFY") {
		t.Fatalf("main's change reached b's tree, yet it did not verify again (%d -> %d): %v", before, intRuns(count), res.Notes)
	}
}

func TestStackedRefusesWhileBaseIsOpen(t *testing.T) {
	w := stackedWorld(t)
	w.pointPR10()
	res, err := w.landPR10()
	if err != nil || res.Verdict != landing.GateStale || !strings.Contains(res.Err, intBranch) || !strings.Contains(res.Err, "has not landed") {
		t.Fatalf("b must wait for a: %+v %v", res, err)
	}
	if w.onMain("work2.txt") {
		t.Fatal("b landed on main")
	}
}

func TestStackedRefusesWhenBaseClosedUnlanded(t *testing.T) {
	w := stackedWorld(t)
	w.pointPR10()
	w.forge("state#9", "CLOSED")
	res, err := w.landPR10()
	if err != nil || res.Verdict != landing.GateStale || !strings.Contains(res.Err, intBranch) || !strings.Contains(res.Err, "closed without landing") {
		t.Fatalf("b must refuse and name a: %+v %v", res, err)
	}
	if w.onMain("work2.txt") {
		t.Fatal("b landed on main")
	}
}

func TestStackedRetargetRetriesAtLanding(t *testing.T) {
	for _, errorField := range []string{"setBaseErr", "setBodyErr"} {
		t.Run(errorField, func(t *testing.T) {
			w := stackedWorld(t)
			w.forge(errorField, "forge down")
			res, err := w.landPR9()
			if err != nil || res.Verdict != landing.GatePass || !strings.Contains(strings.Join(res.Notes, "\n"), "STACK-RETARGET "+intBranchB+" pending") {
				t.Fatalf("a landing must survive a retarget failure and say so: %+v %v", res, err)
			}
			regBefore, _ := LoadRegistry(w.dir)
			before, _ := regBefore.IntegrationByBranch(intBranchB)
			if before.Onto != intBranch {
				t.Fatalf("failed restack cleared the retry state: %+v", before)
			}
			w.forge(errorField, "")
			w.pointPR10()
			if res, err := w.landPR10(); err != nil || res.Verdict != landing.GatePass {
				t.Fatalf("landing b retries the retarget: %+v %v", res, err)
			}
			if !strings.Contains(w.logText(), "PRSetBase 10 main") {
				t.Fatalf("the retry never retargeted:\n%s", w.logText())
			}
			// The first attempt pushed the merge of main; the retry finds it already
			// there. It is still rota's merge, never a fix that needs a review.
			reg, _ := LoadRegistry(w.dir)
			b, _ := reg.IntegrationByBranch(intBranchB)
			tip := strings.TrimSpace(gittest.Run(t, w.origin, "rev-parse", intBranchB))
			if b.Onto != "" || b.Base != "main" || b.VerifiedTip != tip || !b.IsRotaMerge(tip) {
				t.Fatalf("record after the retry: %+v (tip %s)", b, tip)
			}
			if fixes, err := w.env(false).WithDefaults().FixCommits(w.dir, b, "", tip); err != nil || len(fixes) != 0 {
				t.Fatalf("the merge of main is reported as a fix: %v %v", fixes, err)
			}
			if body := w.forgeWord("body#10"); !strings.Contains(body, "on `main`") || strings.Contains(body, "on `"+intBranch+"`") {
				t.Fatalf("the PR body still names the branch under it:\n%s", body)
			}

		})
	}
}
