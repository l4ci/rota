package worker

import (
	"context"
	"errors"
	"fmt"
	"github.com/l4ci/rota/internal/exitcode"
	"github.com/l4ci/rota/internal/git"
	"github.com/l4ci/rota/internal/gittest"
	"github.com/l4ci/rota/internal/landing"
	"github.com/l4ci/rota/internal/postgate"
	"github.com/l4ci/rota/internal/tracker"
	"github.com/l4ci/rota/internal/verdict"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// trainWorld is a gate checkout on main with local branches b1..bN, each adding
// its own file, and a slot per branch: no PRs, so the train merges locally.
func trainWorld(t *testing.T, verify string, branches ...string) *world {
	t.Helper()
	w := newWorld(t, "")
	var slots []string
	for _, b := range branches {
		gittest.Run(t, w.dir, "checkout", "-q", "-b", b, "main")
		trainWrite(t, w, b+".txt", b)
		gittest.Run(t, w.dir, "checkout", "-q", "main")
		slots = append(slots, fmt.Sprintf(`{"name":"%s","branch":"%s"}`, b, b))
	}
	os.WriteFile(filepath.Join(w.dir, ".rota", "workers.json"), []byte(`{"slots":[`+strings.Join(slots, ",")+`]}`), 0o644)
	w.setConfig(fmt.Sprintf(`{"test":{"full":[%q]}}`, verify))
	return w
}

// trainWrite commits file=body on the checked-out branch.
func trainWrite(t *testing.T, w *world, file, body string) {
	t.Helper()
	os.WriteFile(filepath.Join(w.dir, file), []byte(body+"\n"), 0o644)
	gittest.Run(t, w.dir, "add", file)
	gittest.Run(t, w.dir, "commit", "-q", "-m", "add "+file)
}

func (w *world) onMain(file string) bool {
	_, err := os.Stat(filepath.Join(w.dir, file))
	return err == nil
}

func (w *world) train(o TrainOpts) (landing.TrainResult, error) {
	o.Base = "main"
	return w.env(false).Train(bg, w.dir, o)
}

func TestTrainLandsAll(t *testing.T) {
	w := trainWorld(t, "test -f b1.txt && test -f b2.txt && test -f b3.txt", "b1", "b2", "b3")
	var reports []postgate.Report
	e := w.env(false).Landing(nil)
	e.Report = func(_ context.Context, _ string, r postgate.Report) error {
		reports = append(reports, r)
		return nil
	}
	run := e.Run(bg, w.dir, postgate.Request{Train: &postgate.TrainOpts{Base: "main", Targets: []string{"b1", "b2", "b3"}}}).Train
	res, err := run.Result, run.Err
	if err != nil || res.Verdict != landing.GatePass || strings.Join(res.Landed, ",") != "b1,b2,b3" || !res.Changed {
		t.Fatalf("%+v %v", res, err)
	}
	if len(res.Verified) != 1 {
		t.Errorf("verified once, got %v", res.Verified)
	}
	if len(reports) != 3 {
		t.Fatalf("got %d reports, want one per landed member", len(reports))
	}
	correct := 0
	for i, ref := range []string{"HEAD~2", "HEAD~1", "HEAD"} {
		want := gittest.Run(t, w.dir, "rev-parse", "--short=7", ref)
		report := reports[i]
		if report.Gate.Branch == res.Members[i].Branch && report.Gate.SHA == want && report.Gate.MergeCommit == want && strings.Contains(report.Body, "Merge commit: `"+want+"`") && strings.Contains(report.Body, "<!-- rota:report gate sha="+want+" -->") {
			correct++
		} else {
			t.Errorf("member %s report must name landed %s: %+v", res.Members[i].Target, want, report)
		}
	}
	t.Logf("AC-2: members=%d reports=%d correct landed commits=%d/%d", len(res.Members), len(reports), correct, len(reports))
	// Members 2 and 3 are behind the base once the first lands, and the landing
	// gates run no verify of their own: they are LandVerified, not --no-verify.
	for _, n := range res.Notes {
		if strings.HasPrefix(n, "NO-VERIFY") || strings.HasPrefix(n, "STALE-MERGE") {
			t.Errorf("a train's landing gate must stay quiet, noted %q", n)
		}
	}
	for _, f := range []string{"b1.txt", "b2.txt", "b3.txt"} {
		if !w.onMain(f) {
			t.Errorf("%s is not on main", f)
		}
	}
	if out := gittest.Run(t, w.dir, "worktree", "list"); strings.Count(out, "\n") != 0 {
		t.Errorf("scratch worktree left behind:\n%s", out)
	}
}

func TestTrainSkipsMissingReview(t *testing.T) {
	for _, stale := range []bool{false, true} {
		t.Run(fmt.Sprintf("stale=%t", stale), func(t *testing.T) {
			w, e := sectionTrainWorld(t, []string{completePRSections, completePRSections})
			w.setConfig(`{"ship":{"review":"light"},"test":{"full":["test -f work.txt && test ! -f work2.txt"]}}`)
			w.record("w1", gittest.Run(t, w.worker, "rev-parse", "w1"), verdict.ReviewQuality)
			if stale {
				w.record("w2", gittest.Run(t, w.worker, "rev-parse", "main"), verdict.ReviewQuality)
			}
			res, err := e.Train(bg, w.dir, TrainOpts{Base: "main", Targets: []string{"w2", "w1"}, Order: []string{"8", "7"}, CheckReviews: true})
			t.Logf("AC-1: excluded=%d landed=%d verified=%d", len(res.Culprits), len(res.Landed), len(res.Verified))
			if err != nil || res.Verdict != landing.GatePass || !res.Changed || !slices.Equal(res.Landed, []string{"w1"}) || len(res.Members) != 1 || len(res.Culprits) != 1 || len(res.Verified) != 1 || w.onMain("work2.txt") || !w.onMain("work.txt") {
				t.Fatalf("a missing or stale review must exclude only its PR: %+v %v", res, err)
			}
			c := res.Culprits[0]
			if c.Target != "w2" || c.PR != "https://github.com/o/r/pull/8" || c.BlockedBy != landing.GateReviewMissing || !strings.Contains(c.Gate.Err, "review-quality verdict") || !strings.Contains(strings.Join(res.Notes, "\n"), "TRAIN-SKIP w2") {
				t.Fatalf("excluded member must carry its missing-review reason: %+v", res)
			}
		})
	}
}

func TestTrainAllMembersExcluded(t *testing.T) {
	for _, sectionMissing := range []bool{false, true} {
		t.Run(fmt.Sprintf("sectionMissing=%t", sectionMissing), func(t *testing.T) {
			body := completePRSections
			want := landing.GateReviewMissing
			if sectionMissing {
				body, want = "", landing.GateAssumptionsMissing
			}
			w, e := sectionTrainWorld(t, []string{body, completePRSections})
			w.setConfig(`{"ship":{"review":"light"},"test":{"full":["false"]}}`)
			w.record("w2", gittest.Run(t, w.worker, "rev-parse", "main"), verdict.ReviewQuality)
			res, err := e.Train(bg, w.dir, TrainOpts{Base: "main", Targets: []string{"w1", "w2"}, CheckReviews: true})
			t.Logf("AC-2: excluded=%d landed=%d verified=%d refused=%t", len(res.Culprits), len(res.Landed), len(res.Verified), res.Refused(err))
			if err != nil || !res.Refused(err) || res.Verdict != want || res.Changed || len(res.Members) != 0 || len(res.Landed) != 0 || len(res.Verified) != 0 || len(res.Culprits) != 2 {
				t.Fatalf("all exclusions must refuse, naming every member without verifying or landing: %+v %v", res, err)
			}
			for i, reason := range []string{want, landing.GateReviewMissing} {
				c := res.Culprits[i]
				if c.Target != fmt.Sprintf("w%d", i+1) || c.BlockedBy != reason || !strings.Contains(strings.Join(res.Notes, "\n"), "TRAIN-SKIP "+c.Target) {
					t.Errorf("excluded member %d: %+v", i, c)
				}
			}
		})
	}
}

func TestTrainBisectsToTheCulprit(t *testing.T) {
	w := trainWorld(t, "test ! -f b2.txt", "b1", "b2", "b3", "b4")
	res, err := w.train(TrainOpts{Targets: []string{"b1", "b2", "b3", "b4"}})
	if err != nil || res.Verdict != landing.GateVerifyFailed || res.Culprit != "b2" || res.Changed || len(res.Landed) != 0 {
		t.Fatalf("%+v %v", res, err)
	}
	if !strings.Contains(res.Err, "the first 1 member(s) pass") {
		t.Errorf("message: %s", res.Err)
	}
	if w.onMain("b1.txt") {
		t.Error("nothing lands on a red train")
	}
	if !res.Members[1].Culprit || res.Members[0].Culprit {
		t.Errorf("members: %+v", res.Members)
	}
}

// The pair search names exactly the two members that break the tree together,
// whichever earlier member the partner is (#3095).
func TestTrainInteractionPair(t *testing.T) {
	for _, pair := range [][2]string{{"b1", "b3"}, {"b2", "b3"}} {
		t.Run(pair[0]+"+"+pair[1], func(t *testing.T) {
			w := trainWorld(t, fmt.Sprintf("! (test -f %s.txt && test -f %s.txt)", pair[0], pair[1]), "b1", "b2", "b3")
			res, err := w.train(TrainOpts{Targets: []string{"b1", "b2", "b3"}})
			want := pair[0] + "," + pair[1]
			if err != nil || res.Verdict != landing.GateInteraction || res.Culprit != "" || strings.Join(res.Interaction, ",") != want {
				t.Fatalf("want the interaction of exactly %s: %+v %v", want, res, err)
			}
			if !strings.Contains(res.Err, "TRAIN-INTERACTION "+pair[0]+", "+pair[1]) {
				t.Errorf("message: %s", res.Err)
			}
		})
	}
}

// Three members that only fail all together name every member up to the red.
func TestTrainInteractionOfThree(t *testing.T) {
	w := trainWorld(t, "! (test -f b1.txt && test -f b2.txt && test -f b3.txt)", "b1", "b2", "b3")
	res, err := w.train(TrainOpts{Targets: []string{"b1", "b2", "b3"}})
	if err != nil || res.Verdict != landing.GateInteraction || strings.Join(res.Interaction, ",") != "b1,b2,b3" {
		t.Fatalf("%+v %v", res, err)
	}
}

// --land-green still lands the verified prefix before the member the bisect
// named when the red is an interaction (#3095 AC-1).
func TestTrainInteractionLandGreen(t *testing.T) {
	w := trainWorld(t, "! (test -f b2.txt && test -f b3.txt)", "b1", "b2", "b3")
	res, err := w.train(TrainOpts{Targets: []string{"b1", "b2", "b3"}, LandGreen: true})
	if err != nil || res.Verdict != landing.GateInteraction || strings.Join(res.Landed, ",") != "b1,b2" || strings.Join(res.Interaction, ",") != "b2,b3" {
		t.Fatalf("%+v %v", res, err)
	}
	if !w.onMain("b2.txt") || w.onMain("b3.txt") {
		t.Error("main holds the verified prefix only")
	}
}

func TestTrainLandGreen(t *testing.T) {
	w := trainWorld(t, "test ! -f b3.txt", "b1", "b2", "b3")
	res, err := w.train(TrainOpts{Targets: []string{"b1", "b2", "b3"}, LandGreen: true})
	if err != nil || res.Verdict != landing.GateVerifyFailed || res.Culprit != "b3" || strings.Join(res.Landed, ",") != "b1,b2" || !res.Changed {
		t.Fatalf("%+v %v", res, err)
	}
	if !w.onMain("b1.txt") || !w.onMain("b2.txt") || w.onMain("b3.txt") {
		t.Error("main should hold the verified prefix only")
	}
}

func TestTrainConflict(t *testing.T) {
	w := trainWorld(t, "true", "b1", "b2")
	for _, b := range []string{"b1", "b2"} { // both rewrite the same new file differently
		gittest.Run(t, w.dir, "checkout", "-q", b)
		trainWrite(t, w, "clash.txt", b)
		gittest.Run(t, w.dir, "checkout", "-q", "main")
	}
	// An order the caller chose is not retried: the conflict names the member.
	res, err := w.train(TrainOpts{Targets: []string{"b1", "b2"}, Order: []string{"b1", "b2"}})
	if err != nil || res.Verdict != landing.GateMergeFailed || res.Culprit != "b2" || w.onMain("b1.txt") {
		t.Fatalf("%+v %v", res, err)
	}
}

func TestTrainRefusesBeforeMerging(t *testing.T) {
	w := trainWorld(t, "true", "b1", "b2")
	trainWrite(t, w, "b2.txt", "main") // b2 and main both add b2.txt: the branch is stale on a conflict
	res, err := w.train(TrainOpts{Targets: []string{"b1", "b2"}})
	if err != nil || res.Verdict != landing.GateStale || res.Culprit != "b2" || w.onMain("b1.txt") {
		t.Fatalf("%+v %v", res, err)
	}
}

func TestTrainAlreadyMergedPRTargets(t *testing.T) {
	w := newWorld(t, "") // neither PR is recorded in the pool
	gittest.Run(t, w.dir, "fetch", "-q", "origin", "w1")
	gittest.Run(t, w.dir, "merge", "-q", "--no-ff", "FETCH_HEAD", "-m", "already landed")
	trainWrite(t, w, "later.txt", "base moved again")
	gittest.Run(t, w.dir, "push", "-q", "origin", "main", ":w1")
	w.forge("state", "MERGED")
	w.forge("head#8", "deleted-branch")
	w.setPRBody("")
	w.setConfig(`{"test":{"full":["false"]}}`) // no verification is needed
	res, err := w.env(false).Train(bg, w.dir, TrainOpts{Targets: []string{"7", "8"}, Base: "main"})
	if err != nil || res.Verdict != landing.GatePass || res.Changed || len(res.Landed) != 0 || len(res.Verified) != 0 {
		t.Fatalf("already-merged train: %+v, %v", res, err)
	}
	text := strings.Join(res.Notes, "\n") + res.Err + res.Hint
	for _, pr := range []string{"7", "8"} {
		if !strings.Contains(text, "ALREADY-MERGED "+pr) {
			t.Errorf("missing already-merged report for %s: %s", pr, text)
		}
	}
	if strings.Contains(text, "STALE") || strings.Contains(text, "tell slot") || strings.Contains(text, "bounce") {
		t.Errorf("already-merged train suggests a bounce: %s", text)
	}
}

type alreadyMergedForge struct {
	Forge
	Issues
}

func (f alreadyMergedForge) PRView(ctx context.Context, pr int) (tracker.PRInfo, error) {
	info, err := f.Forge.PRView(ctx, pr)
	if pr == 7 {
		info.State = "MERGED"
	}
	return info, err
}

func TestTrainSkipsMergedPRAndLandsOpenPR(t *testing.T) {
	w := slicePRTrain(t)
	gittest.Run(t, w.dir, "fetch", "-q", "origin", "w1")
	gittest.Run(t, w.dir, "merge", "-q", "--no-ff", "FETCH_HEAD", "-m", "already landed")
	gittest.Run(t, w.dir, "push", "-q", "origin", "main", ":w1")
	// The fake's merge endpoint uses the primary head; #7 is read-only here.
	w.forge("head#7", "w1")
	w.forge("sha#7", w.forgeWord("sha"))
	w.forge("head", "w2")
	w.forge("sha", w.forgeWord("sha#8"))
	e := w.env(false)
	forge := e.Forge
	e.Forge = func(p, d string, s tracker.Settings) (Forge, error) {
		f, err := forge(p, d, s)
		return alreadyMergedForge{Forge: f, Issues: f.(Issues)}, err
	}
	res, err := e.Train(bg, w.dir, TrainOpts{Targets: []string{"7", "8"}, Base: "main", Order: []string{"8", "7"}, FinalSlice: []string{"8"}})
	if err != nil || res.Verdict != landing.GatePass || !slices.Equal(res.Landed, []string{"8"}) || !res.Changed || !w.onMain("work2.txt") {
		t.Fatalf("mixed merged/open train: %+v, %v", res, err)
	}
	if !strings.Contains(strings.Join(res.Notes, "\n"), "ALREADY-MERGED 7") {
		t.Errorf("merged member not reported: %v", res.Notes)
	}
}

func TestTrainPlanAlreadyMergedPRTarget(t *testing.T) {
	w := newWorld(t, ghURL)
	w.forge("state", "MERGED")
	res, err := w.env(false).Train(bg, w.dir, TrainOpts{Targets: []string{"7"}, Base: "main", Plan: true})
	if err != nil || res.Verdict != landing.GatePlan || res.Plan == nil || len(res.Plan.Landable) != 0 || res.Changed {
		t.Fatalf("already-merged preview: %+v, %v", res, err)
	}
}

func TestTrainSharedFileCleanMerge(t *testing.T) {
	// b2 edits the top of a file main edits at the bottom: both sides changed it,
	// the merge is clean, so the train lands it after verifying the merged tree.
	w := trainWorld(t, "true", "b1", "b2")
	lines := "a\n" + strings.Repeat("-\n", 19) + "z\n"
	trainWrite(t, w, "shared.txt", strings.TrimSuffix(lines, "\n"))
	gittest.Run(t, w.dir, "checkout", "-q", "b2")
	gittest.Run(t, w.dir, "merge", "-q", "main", "-m", "sync")
	trainWrite(t, w, "shared.txt", strings.TrimSuffix("A\n"+lines[2:], "\n"))
	gittest.Run(t, w.dir, "checkout", "-q", "main")
	trainWrite(t, w, "shared.txt", strings.TrimSuffix(lines[:len(lines)-2]+"Z\n", "\n"))
	res, err := w.train(TrainOpts{Targets: []string{"b1", "b2"}})
	if err != nil || res.Verdict != landing.GatePass || strings.Join(res.Landed, ",") != "b1,b2" || !w.onMain("b2.txt") {
		t.Fatalf("%+v %v", res, err)
	}
}

func TestTrainBaseMoved(t *testing.T) {
	// the base moves while the train verifies: the verified tree is not what would land
	cmd := fmt.Sprintf("git -C %s commit -q --allow-empty -m moved", "WDIR")
	w := trainWorld(t, "true", "b1", "b2")
	w.setConfig(fmt.Sprintf(`{"test":{"full":[%q]}}`, strings.Replace(cmd, "WDIR", w.dir, 1)))
	res, err := w.train(TrainOpts{Targets: []string{"b1", "b2"}})
	if err != nil || res.Verdict != landing.GateBaseMoved || len(res.Landed) != 0 || w.onMain("b1.txt") {
		t.Fatalf("%+v %v", res, err)
	}
}

func TestTrainApprovalFailsBeforeVerify(t *testing.T) {
	w := trainWorld(t, "touch ran-verify", "b1", "b2")
	want := fmt.Errorf("needs a human")
	var files []string
	res, err := w.train(TrainOpts{Targets: []string{"b1", "b2"}, Approve: func(_ func() (landing.ApprovalThread, error), f func() ([]string, error)) (*exitcode.Refusal, error) {
		files, _ = f()
		return nil, want
	}})
	if err != want || res.Verdict != landing.GateApprovalRequired || strings.Join(files, ",") != "b1.txt,b2.txt" {
		t.Fatalf("%+v %v files=%v", res, err, files)
	}
	if w.onMain("b1.txt") {
		t.Error("an unapproved train merges nothing")
	}
}

func TestTrainUsage(t *testing.T) {
	w := trainWorld(t, "true", "b1")
	if _, err := w.train(TrainOpts{}); err == nil {
		t.Error("an empty train is refused")
	}
	if _, err := w.train(TrainOpts{Targets: []string{"b1", "b1"}}); err == nil {
		t.Error("a repeated member is refused")
	}
}

// hook installs a git hook in the gate checkout.
func (w *world) hook(t *testing.T, name, body string) {
	t.Helper()
	p := filepath.Join(w.dir, ".git", "hooks", name)
	if err := os.WriteFile(p, []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
}

func TestTrainSecondLandingFails(t *testing.T) {
	w := trainWorld(t, "true", "b1", "b2", "b3")
	// hooks are shared with the train's scratch worktree: act in the checkout only
	w.hook(t, "pre-merge-commit", `[ "$(git rev-parse --show-toplevel)" = `+w.dir+` ] && [ -f b2.txt ] && [ ! -f b3.txt ] && exit 1; exit 0`)
	res, err := w.train(TrainOpts{Targets: []string{"b1", "b2", "b3"}})
	if err != nil || res.Verdict != landing.GateMergeFailed || res.Culprit != "b2" || strings.Join(res.Landed, ",") != "b1" || !res.Changed {
		t.Fatalf("%+v %v", res, err)
	}
	if !strings.Contains(res.Hint, "landed 1 of 3") {
		t.Errorf("hint: %s", res.Hint)
	}
	if !res.Members[0].Landed || res.Members[1].Landed || res.Members[2].Landed || !w.onMain("b1.txt") || w.onMain("b3.txt") {
		t.Errorf("members: %+v", res.Members)
	}
}

func TestTrainForeignCommitBetweenLandings(t *testing.T) {
	w := trainWorld(t, "true", "b1", "b2", "b3")
	// a foreign commit lands on main right after the first landing
	w.hook(t, "post-merge", `[ "$(git rev-parse --show-toplevel)" = `+w.dir+` ] && [ ! -f foreign.txt ] && { echo x > foreign.txt && git add foreign.txt && git commit -q -m foreign; }; exit 0`)
	res, err := w.train(TrainOpts{Targets: []string{"b1", "b2", "b3"}})
	if err != nil || res.Verdict != landing.GateBaseMoved || strings.Join(res.Landed, ",") != "b1" || res.Culprit != "b2" {
		t.Fatalf("%+v %v", res, err)
	}
	if !strings.Contains(res.Hint, "landed 1 of 3") || w.onMain("b2.txt") {
		t.Errorf("hint %q, b2 on main %v", res.Hint, w.onMain("b2.txt"))
	}
}

func TestTrainRedBase(t *testing.T) {
	// the base itself fails verification: no member is to blame
	w := trainWorld(t, "false", "b1", "b2")
	res, err := w.train(TrainOpts{Targets: []string{"b1", "b2"}})
	if err != nil || res.Verdict != landing.GateVerifyFailed || res.Culprit != "" || !strings.Contains(res.Err, "fails verification on its own") {
		t.Fatalf("%+v %v", res, err)
	}
}

func TestTrainRefusesMixedMembers(t *testing.T) {
	w := trainWorld(t, "true", "b1", "b2")
	os.WriteFile(filepath.Join(w.dir, ".rota", "workers.json"), []byte(`{"slots":[{"name":"b1","branch":"b1"},{"name":"b2","branch":"b2","pr":"https://example.test/o/r/pull/7"}]}`), 0o644)
	if _, err := w.train(TrainOpts{Targets: []string{"b1", "b2"}}); err == nil || !strings.Contains(err.Error(), "all PRs or all slots") {
		t.Fatalf("a mixed train is refused: %v", err)
	}
}

func TestTrainExternalPRTargets(t *testing.T) {
	for _, c := range []struct {
		name    string
		targets []string
		plan    bool
	}{
		{"numbers", []string{"7", "8"}, true},
		{"hashes", []string{"#7", "#8"}, true},
		{"URLs", []string{ghURL, "https://github.com/o/r/pull/8"}, true},
		{"land", []string{"7"}, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			w := slicePRTrain(t)
			// Neither PR belongs to a slot or the review queue.
			if err := os.WriteFile(RegistryPath(w.dir), []byte(`{"slots":[]}`), 0o644); err != nil {
				t.Fatal(err)
			}
			w.setConfig(`{"ship":{"review":"light"},"test":{"full":["true"]}}`)
			w.record("w1", w.forgeWord("sha"), verdict.ReviewQuality)
			w.record("w2", w.forgeWord("sha#8"), verdict.ReviewQuality)
			for _, target := range c.targets {
				res, err := w.env(false).Gate(bg, w.dir, GateOpts{Slot: target, Base: "main", CheckOnly: true, CheckReviews: true})
				if err != nil || res.Verdict != landing.GateFresh {
					t.Fatalf("gate check %s: %+v %v", target, res, err)
				}
			}
			res, err := w.train(TrainOpts{Targets: c.targets, Plan: c.plan, CheckReviews: true})
			if err != nil || len(res.Members) != len(c.targets) {
				t.Fatalf("train of gate-accepted external PRs: %+v %v", res, err)
			}
			if c.plan {
				if res.Verdict != landing.GatePlan || res.Plan == nil || !slices.Equal(res.Plan.Landable, c.targets) || res.Changed {
					t.Fatalf("external PR plan: %+v", res)
				}
			} else if res.Verdict != landing.GatePass || !slices.Equal(res.Landed, c.targets) || !w.onMain("work.txt") || len(res.Verified) != 1 {
				t.Fatalf("external PR landing: %+v", res)
			}
		})
	}
}

func TestTrainExternalPRUsage(t *testing.T) {
	for _, c := range []struct {
		name    string
		targets []string
		message string
	}{
		{"number and hash repeat", []string{"7", "#7"}, "already in the train"},
		{"hash and URL repeat", []string{"#7", ghURL}, "already in the train"},
		{"PR then local slot", []string{"7", "w1"}, "all PRs or all slots"},
		{"local slot then PR", []string{"w1", "7"}, "all PRs or all slots"},
	} {
		t.Run(c.name, func(t *testing.T) {
			w := newWorld(t, "")
			_, err := w.train(TrainOpts{Targets: c.targets, Plan: true})
			var we *exitcode.Error
			if !errors.As(err, &we) || we.Exit != exitcode.ExitUsage || !strings.Contains(err.Error(), c.message) {
				t.Fatalf("targets %v: got %v, want usage refusal containing %q", c.targets, err, c.message)
			}
		})
	}
}

func TestTrainReportsFailedRecovery(t *testing.T) {
	w := trainWorld(t, "true", "b1")
	e := w.env(false)
	e.Git = func(ctx context.Context, dir string, args ...string) (git.Result, error) {
		if len(args) > 1 && args[0] == "merge" {
			if args[1] == "--no-ff" {
				return git.Result{ExitCode: 1, Stdout: "CONFLICT in work.txt"}, nil
			}
			if args[1] == "--abort" {
				return git.Result{ExitCode: 128, Stderr: "index.lock exists"}, nil
			}
		}
		return git.Exec(ctx, dir, args...)
	}
	res, err := e.Train(bg, w.dir, TrainOpts{Targets: []string{"b1"}, Base: "main"})
	if err != nil || res.Verdict != landing.GateMergeFailed || res.Changed {
		t.Fatalf("%+v %v", res, err)
	}
	for _, want := range []string{"CONFLICT", "index.lock exists", "git merge --abort", "git status"} {
		if !strings.Contains(res.Err, want) {
			t.Errorf("result missing %q: %s", want, res.Err)
		}
	}
}

// e2eWorld is trainWorld with a test.e2e tier next to test.full.
func e2eWorld(t *testing.T, full, e2e string, branches ...string) *world {
	t.Helper()
	w := trainWorld(t, full, branches...)
	w.setConfig(fmt.Sprintf(`{"test":{"full":[%q],"e2e":[%q]}}`, full, e2e))
	return w
}

func TestTrainRunsE2EAfterFull(t *testing.T) {
	w := e2eWorld(t, "true", "test -f b1.txt && test -f b2.txt", "b1", "b2")
	res, err := w.train(TrainOpts{Targets: []string{"b1", "b2"}})
	if err != nil || res.Verdict != landing.GatePass || strings.Join(res.Landed, ",") != "b1,b2" {
		t.Fatalf("%+v %v", res, err)
	}
	if len(res.Verified) != 1 || len(res.E2EVerified) != 1 {
		t.Errorf("full %v, e2e %v", res.Verified, res.E2EVerified)
	}
}

func TestTrainBisectsE2E(t *testing.T) {
	w := e2eWorld(t, "true", "test ! -f b2.txt", "b1", "b2", "b3")
	res, err := w.train(TrainOpts{Targets: []string{"b1", "b2", "b3"}})
	if err != nil || res.Verdict != landing.GateVerifyFailed || res.Culprit != "b2" || len(res.Landed) != 0 {
		t.Fatalf("%+v %v", res, err)
	}
	if !strings.Contains(res.Err, "test.e2e") || !strings.Contains(res.Err, "the first 1 member(s) pass") {
		t.Errorf("message: %s", res.Err)
	}
	if w.onMain("b1.txt") {
		t.Error("nothing lands on a red e2e")
	}
}

func TestTrainE2ELandGreen(t *testing.T) {
	w := e2eWorld(t, "true", "test ! -f b3.txt", "b1", "b2", "b3")
	res, err := w.train(TrainOpts{Targets: []string{"b1", "b2", "b3"}, LandGreen: true})
	if err != nil || res.Culprit != "b3" || strings.Join(res.Landed, ",") != "b1,b2" {
		t.Fatalf("%+v %v", res, err)
	}
	notes := strings.Join(res.Notes, "\n")
	if !strings.Contains(notes, "e2e FAILED: test ! -f b3.txt") || strings.Contains(notes, "NO-E2E") {
		t.Errorf("a red e2e is not a skipped one; notes:\n%s", notes)
	}
}

func TestTrainSkipsE2EWhenFullFails(t *testing.T) {
	w := e2eWorld(t, "test ! -f b2.txt", "exit 1", "b1", "b2")
	res, _ := w.train(TrainOpts{Targets: []string{"b1", "b2"}})
	if res.Culprit != "b2" || strings.Contains(res.Err, "test.e2e") || len(res.E2EVerified) != 0 {
		t.Fatalf("e2e must not run on a red full: %+v", res)
	}
}

// In local mode a verify run that cannot start is an error, not a verdict:
// nothing about the train is wrong. TMPDIR turns read-only once the scratch
// tree exists, so the verify log cannot be created.
func TestTrainLocalVerifyErrorIsError(t *testing.T) {
	w := trainWorld(t, "true", "b1")
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)
	t.Cleanup(func() { os.Chmod(tmp, 0o700) })
	e := w.env(false)
	e.Git = func(ctx context.Context, dir string, args ...string) (git.Result, error) {
		r, err := git.Exec(ctx, dir, args...)
		if len(args) > 1 && args[0] == "worktree" && args[1] == "add" {
			os.Chmod(tmp, 0o500)
		}
		return r, err
	}
	res, err := e.Train(bg, w.dir, TrainOpts{Base: "main", Targets: []string{"b1"}})
	if err == nil || res.Verdict == landing.GateCheckBroke {
		t.Fatalf("want an error, got %+v %v", res, err)
	}
	if w.onMain("b1.txt") {
		t.Error("b1 landed")
	}
}

func TestTrainApprovalRefusalIsTyped(t *testing.T) {
	w := trainWorld(t, "true", "b1", "b2")
	want := &exitcode.Refusal{Err: &exitcode.Error{Exit: exitcode.ExitRefused, Message: "gate"}, Data: BlockData{BlockedBy: "manual gate"}}
	res, err := w.train(TrainOpts{Targets: []string{"b1", "b2"}, Approve: func(func() (landing.ApprovalThread, error), func() ([]string, error)) (*exitcode.Refusal, error) {
		return want, nil
	}})
	if res.Verdict != landing.GateApprovalRequired {
		t.Fatalf("verdict %q", res.Verdict)
	}
	if res.Refusal != want || err != want.Err || !res.Refused(err) {
		t.Errorf("refusal = %+v, err %v, refused %v", res.Refusal, err, res.Refused(err))
	}
}

// A train and a gate started together queue on the repo's land lock: their
// verifies never overlap (the train's scratch worktree is never visible to the
// gate's verify) and neither lands inside the other's verify-to-land window, so
// the train never reports base-moved (#427).
func TestTrainAndGateSerialize(t *testing.T) {
	log := filepath.Join(t.TempDir(), "verify.log")
	verify := fmt.Sprintf(`echo start >> %[1]s; n=$(git worktree list | wc -l); echo "worktrees $n" >> %[1]s; sleep 1; echo end >> %[1]s`, log)
	w := trainWorld(t, verify, "b1", "b2", "b3")
	var tres landing.TrainResult
	var gres landing.GateResult
	var terr, gerr error
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		tres, terr = w.train(TrainOpts{Targets: []string{"b1", "b2"}})
	}()
	go func() {
		defer wg.Done()
		gres, gerr = w.env(false).Gate(bg, w.dir, GateOpts{Slot: "b3", Base: "main"})
	}()
	wg.Wait()
	if terr != nil || tres.Verdict != landing.GatePass {
		t.Errorf("train: %+v %v", tres, terr)
	}
	if gerr != nil || gres.Verdict != landing.GatePass {
		t.Errorf("gate: %+v %v", gres, gerr)
	}
	data, _ := os.ReadFile(log)
	var seq []string
	for _, l := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		if !strings.HasPrefix(l, "worktrees") {
			seq = append(seq, l)
		}
	}
	if got := strings.Join(seq, ","); got != "start,end,start,end" {
		t.Errorf("verifies overlapped: %s\n%s", got, data)
	}
	for _, f := range []string{"b1.txt", "b2.txt", "b3.txt"} {
		if !w.onMain(f) {
			t.Errorf("%s is not on main", f)
		}
	}
}

// countingVerify is a test.full command that appends a line to a counter file
// outside the repo each time it runs, then applies cond.
func countingVerify(t *testing.T, cond string) (cmd, counter string) {
	t.Helper()
	counter = filepath.Join(t.TempDir(), "runs")
	return fmt.Sprintf("echo x >> %s; %s", counter, cond), counter
}

func runs(t *testing.T, counter string) int {
	t.Helper()
	b, _ := os.ReadFile(counter)
	return strings.Count(string(b), "x")
}

func TestTrainCachesPassingVerdicts(t *testing.T) {
	cmd, counter := countingVerify(t, "true")
	w := trainWorld(t, cmd, "b1", "b2")
	targets := []string{"b1", "b2"}
	// a red train lands nothing, so base and heads stay put for the re-run
	w.setConfig(fmt.Sprintf(`{"test":{"full":[%q]}}`, cmd+"; test ! -f b2.txt"))
	res, err := w.train(TrainOpts{Targets: targets})
	if err != nil || res.Verdict != landing.GateVerifyFailed || res.Culprit != "b2" || len(res.CacheHits) != 0 {
		t.Fatalf("%+v %v", res, err)
	}
	first := runs(t, counter)
	res, err = w.train(TrainOpts{Targets: targets})
	if err != nil || res.Verdict != landing.GateVerifyFailed || res.Culprit != "b2" {
		t.Fatalf("re-run: %+v %v", res, err)
	}
	// the red full tree, its re-run and b2's alone-run run again; only the green prefix hits
	if got := runs(t, counter); got != first+3 {
		t.Errorf("a red re-verifies, a pass is reused: %d runs, then %d", first, got)
	}
	if len(res.CacheHits) != 1 || !strings.Contains(res.CacheHits[0], "first 1 member") {
		t.Errorf("hits: %v", res.CacheHits)
	}
}

func TestTrainNotesFlakyCulpritAsTransient(t *testing.T) {
	seen := filepath.Join(t.TempDir(), "seen")
	// b2 fails the first three times it is verified in a tree (the train, its
	// re-run and its alone-run, so it is blamed), then passes: a flaky test
	cmd := fmt.Sprintf("test ! -f b2.txt || [ $(cat %[1]s 2>/dev/null | wc -c) -ge 3 ] || { printf x >> %[1]s; exit 1; }", seen)
	w := trainWorld(t, cmd, "b1", "b2", "b3")
	res, err := w.train(TrainOpts{Targets: []string{"b1", "b2"}})
	if err != nil || res.Verdict != landing.GateVerifyFailed || res.Culprit != "b2" {
		t.Fatalf("first train: %+v %v", res, err)
	}
	res, err = w.train(TrainOpts{Targets: []string{"b2", "b3"}}) // different key, contains b2
	if err != nil || res.Verdict != landing.GatePass || res.Culprit != "" {
		t.Fatalf("second train: %+v %v", res, err)
	}
	if strings.Join(res.Transient, ",") != "b2" {
		t.Errorf("b2 should be noted transient: %+v", res)
	}
	if !w.onMain("b2.txt") || !w.onMain("b3.txt") {
		t.Error("the second train should land")
	}
	if c := loadTrainCache(w.dir); len(c.f.Culprits) != 0 {
		t.Errorf("the culprit record should be cleared: %+v", c.f.Culprits)
	}
}

// An empty test.full verified nothing, so a train carrying an earlier named
// culprit must not forgive it: no TRANSIENT note, and the culprit record stays.
func TestTrainNoVerifyDoesNotForgiveCulprit(t *testing.T) {
	seen := filepath.Join(t.TempDir(), "seen")
	cmd := fmt.Sprintf("test ! -f b2.txt || [ $(cat %[1]s 2>/dev/null | wc -c) -ge 3 ] || { printf x >> %[1]s; exit 1; }", seen)
	w := trainWorld(t, cmd, "b1", "b2", "b3")
	res, err := w.train(TrainOpts{Targets: []string{"b1", "b2"}})
	if err != nil || res.Verdict != landing.GateVerifyFailed || res.Culprit != "b2" {
		t.Fatalf("first train: %+v %v", res, err)
	}
	w.setConfig(`{"test":{"full":[]}}`)
	res, err = w.train(TrainOpts{Targets: []string{"b2", "b3"}, NoVerify: true})
	if err != nil || res.Verdict != landing.GatePass {
		t.Fatalf("no-verify train: %+v %v", res, err)
	}
	if len(res.Transient) != 0 || strings.Contains(strings.Join(res.Notes, "\n"), "TRANSIENT") {
		t.Errorf("an unverified train must not forgive a culprit: %+v", res)
	}
	if c := loadTrainCache(w.dir); len(c.f.Culprits) == 0 {
		t.Error("the culprit record must survive an unverified train")
	}
}

func TestTrainVerdictRefusal(t *testing.T) {
	w := trainWorld(t, "touch ran-verify", "b1", "b2")
	if _, err := verdict.AddBranch(w.dir, "b2", verdict.Record{Kind: verdict.ReviewSpec, Verdict: verdict.Fail, Sha: "abc1234"}); err != nil {
		t.Fatal(err)
	}
	res, err := w.train(TrainOpts{Targets: []string{"b1", "b2"}})
	var vb *verdict.BlockedError
	if !errors.As(err, &vb) || res.Verdict != landing.GateVerdictBlocked || res.Culprit != "b2" {
		t.Fatalf("%+v %v", res, err)
	}
	if w.onMain("b1.txt") || w.onMain("b2.txt") {
		t.Error("a train with a FAIL-verdict member merged something")
	}
}

// An empty test.full lands nothing: the train is refused before the scratch
// merge unless --no-verify says so.
func TestTrainRefusesEmptyTestFull(t *testing.T) {
	w := trainWorld(t, "true", "b1", "b2")
	w.setConfig(`{"test":{"full":[]}}`)
	res, err := w.train(TrainOpts{Targets: []string{"b1", "b2"}})
	if err != nil || res.Verdict != landing.GateNoVerify || res.Changed || len(res.Landed) != 0 || w.onMain("b1.txt") {
		t.Fatalf("%+v %v", res, err)
	}
	if !strings.Contains(res.Err, "test.full") || !strings.Contains(res.Hint, "rota config set test.full") || !strings.Contains(res.Hint, "--no-verify") {
		t.Errorf("refusal must name the key and the way out: %q / %q", res.Err, res.Hint)
	}
	res, err = w.train(TrainOpts{Targets: []string{"b1", "b2"}, NoVerify: true})
	if err != nil || res.Verdict != landing.GatePass || strings.Join(res.Landed, ",") != "b1,b2" {
		t.Fatalf("--no-verify: %+v %v", res, err)
	}
	if !strings.Contains(strings.Join(res.Notes, "\n"), "NO-VERIFY") {
		t.Errorf("result must say NO-VERIFY: %v", res.Notes)
	}
}

// A train cancelled mid-merge still deletes its scratch worktree: cleanup runs
// on a context cut loose from the cancelled one.
func TestTrainCancelledLeavesNoScratchTree(t *testing.T) {
	w := trainWorld(t, "true", "b1", "b2")
	env := w.env(false)
	real := env.WithDefaults().Git
	ctx, cancel := context.WithCancel(bg)
	defer cancel()
	env.Git = func(c context.Context, dir string, args ...string) (git.Result, error) {
		if strings.Contains(dir, "rota-train-") && len(args) > 0 && args[0] == "merge" {
			cancel()
		}
		return real(c, dir, args...)
	}
	res, err := env.Train(ctx, w.dir, TrainOpts{Base: "main", Targets: []string{"b1", "b2"}})
	if ctx.Err() == nil {
		t.Fatalf("the train never reached the scratch merge: %+v %v", res, err)
	}
	if res.Verdict == landing.GatePass {
		t.Fatalf("a cancelled train passed: %+v", res)
	}
	if extra := w.scratchTrees(); len(extra) != 0 {
		t.Errorf("scratch worktree left behind: %v", extra)
	}
}

// orderWorld adds a 20-line shared.txt to main and gives b1 a large edit at its
// top and b2 a one-line edit at its bottom (clean merge either way); b3 touches
// only its own file.
func orderWorld(t *testing.T) *world {
	t.Helper()
	w := trainWorld(t, "true", "b1", "b2", "b3")
	trainWrite(t, w, "shared.txt", strings.TrimSuffix(strings.Repeat("-\n", 20), "\n"))
	edit := func(b, body string) {
		gittest.Run(t, w.dir, "checkout", "-q", b)
		gittest.Run(t, w.dir, "merge", "-q", "main", "-m", "sync")
		trainWrite(t, w, "shared.txt", body)
		gittest.Run(t, w.dir, "checkout", "-q", "main")
	}
	edit("b1", strings.Repeat("A\n", 5)+strings.TrimSuffix(strings.Repeat("-\n", 15), "\n"))
	edit("b2", strings.TrimSuffix(strings.Repeat("-\n", 19)+"Z", "\n"))
	return w
}

func memberOrder(res landing.TrainResult) string {
	var ts []string
	for _, m := range res.Members {
		ts = append(ts, m.Target)
	}
	return strings.Join(ts, ",")
}

func TestTrainOrdersIsolatedFirstThenSmallestDiff(t *testing.T) {
	w := orderWorld(t)
	var said []string
	res, err := w.train(TrainOpts{Targets: []string{"b1", "b2", "b3"}, Say: func(s string) { said = append(said, s) }})
	if err != nil || res.Verdict != landing.GatePass || memberOrder(res) != "b3,b2,b1" || strings.Join(res.Landed, ",") != "b3,b2,b1" {
		t.Fatalf("%+v %v", res, err)
	}
	all := strings.Join(said, "\n")
	for _, want := range []string{"b3: no shared paths", "b2: shares 1 paths with b1", "b1: shares 1 paths with b2"} {
		if !strings.Contains(all, want) {
			t.Errorf("order report lacks %q:\n%s", want, all)
		}
	}
	if len(res.Order) != 3 {
		t.Errorf("result should carry the order lines: %v", res.Order)
	}
}

func TestTrainOrderFlagOverrides(t *testing.T) {
	w := orderWorld(t)
	res, err := w.train(TrainOpts{Targets: []string{"b1", "b2", "b3"}, Order: []string{"b1", "b3", "b2"}})
	if err != nil || res.Verdict != landing.GatePass || strings.Join(res.Landed, ",") != "b1,b3,b2" {
		t.Fatalf("%+v %v", res, err)
	}
}

func TestTrainOrderFlagMustNameEveryMemberOnce(t *testing.T) {
	w := orderWorld(t)
	for _, order := range [][]string{{"b1", "b2"}, {"b1", "b2", "b2"}, {"b1", "b2", "b3", "b3"}, {"b1", "b2", "b9"}} {
		_, err := w.train(TrainOpts{Targets: []string{"b1", "b2", "b3"}, Order: order})
		var ee *exitcode.Error
		if !errors.As(err, &ee) || ee.Exit != exitcode.ExitUsage {
			t.Errorf("--order %v should be a usage error, got %v", order, err)
		}
		if w.onMain("b1.txt") {
			t.Errorf("--order %v landed something", order)
		}
	}
}

func TestTrainSharedPathConflictStopsBeforeLanding(t *testing.T) {
	w := trainWorld(t, "true", "b1", "b2")
	for _, b := range []string{"b1", "b2"} {
		gittest.Run(t, w.dir, "checkout", "-q", b)
		trainWrite(t, w, "clash.txt", b)
		gittest.Run(t, w.dir, "checkout", "-q", "main")
	}
	res, err := w.train(TrainOpts{Targets: []string{"b1", "b2"}})
	if err != nil || res.Verdict != landing.GateOrder || res.Changed || w.onMain("b1.txt") || !strings.Contains(res.Err, "b1") || !strings.Contains(res.Err, "b2") {
		t.Fatalf("%+v %v", res, err)
	}
}

func prMembers() ([]landing.TrainMember, []trainFoot) {
	ms := []landing.TrainMember{
		{Target: "s9", Branch: "x/9", PR: "https://github.com/o/r/pull/9"},
		{Target: "s12", Branch: "x/12", PR: "https://github.com/o/r/pull/12"},
		{Target: "s15", Branch: "x/15", PR: "https://github.com/o/r/pull/15"},
		{Target: "s3", Branch: "x/3", PR: "https://github.com/o/r/pull/3"},
		{Target: "s7", Branch: "x/7", PR: "https://github.com/o/r/pull/7"},
	}
	foots := []trainFoot{
		{paths: []string{"a"}, lines: 10},      // #9 shares a with #12
		{paths: []string{"a"}, lines: 10},      // #12: same size as #9
		{paths: []string{"b"}, lines: 1},       // #15 isolated
		{paths: []string{"c"}, lines: 99},      // #3 isolated
		{paths: []string{"a", "z"}, lines: 40}, // #7 shares a with #9, #12
	}
	return ms, foots
}

func orderedLabels(ms []landing.TrainMember, perm []int) string {
	var ls []string
	for _, i := range perm {
		ls = append(ls, memberLabel(ms[i]))
	}
	return strings.Join(ls, ",")
}

func TestOrderTrainSortsByPRNumberThenDiffSize(t *testing.T) {
	ms, foots := prMembers()
	perm, lines, nIso, err := orderTrain(ms, foots, nil, nil)
	if err != nil || nIso != 2 {
		t.Fatalf("nIso=%d err=%v", nIso, err)
	}
	// isolated by PR number (#3, #15), then shared by size with the tie on #9/#12 broken by PR number.
	if got := orderedLabels(ms, perm); got != "#3,#15,#9,#12,#7" {
		t.Errorf("order = %s", got)
	}
	if lines[0] != "#9: shares 1 paths with #12, #7" {
		t.Errorf("report line: %q", lines[0])
	}
	if lines[3] != "#3: no shared paths" {
		t.Errorf("report line: %q", lines[3])
	}
}

func TestOrderTrainOverrideAcceptsPRTokens(t *testing.T) {
	ms, foots := prMembers()
	for _, tok := range [][]string{
		{"#7", "#3", "#15", "#12", "#9"},
		{"7", "3", "15", "12", "9"},
		{"s7", "s3", "s15", "s12", "s9"},
		{"x/7", "https://github.com/o/r/pull/3", "15", "#12", "s9"},
	} {
		perm, lines, nIso, err := orderTrain(ms, foots, nil, tok)
		if err != nil || nIso != 0 {
			t.Fatalf("%v: nIso=%d err=%v", tok, nIso, err)
		}
		if got := orderedLabels(ms, perm); got != "#7,#3,#15,#12,#9" {
			t.Errorf("%v: order = %s", tok, got)
		}
		if !strings.HasSuffix(lines[0], "(order given)") {
			t.Errorf("report line lacks the override mark: %q", lines[0])
		}
	}
}

func TestOrderTrainOverrideRejectsBadTokens(t *testing.T) {
	ms, foots := prMembers()
	for _, tok := range [][]string{
		{"#7", "#3", "#15", "#12", "#99"},
		{"#7", "#3", "#15", "#12", "#7"},
		{"#7", "7", "#15", "#12", "#9"},
		{"#7", "#3"},
	} {
		if _, _, _, err := orderTrain(ms, foots, nil, tok); err == nil {
			t.Errorf("--order %v should be rejected", tok)
		}
	}
}

// A PR a train lands leaves the review list, like one the gate merged (#1526).
func TestTrainDropsLandedQueuedPR(t *testing.T) {
	w := newWorld(t, "")
	w.setQueued()
	w.setPRBody("Closes #5\n")
	if n := len(LoadRegistryTolerant(w.dir).PRs()); n != 1 {
		t.Fatalf("setup: %d queued record(s)", n)
	}
	res, err := w.train(TrainOpts{Targets: []string{"#7"}})
	if err != nil || res.Verdict != landing.GatePass || len(res.Landed) != 1 {
		t.Fatalf("%+v %v", res, err)
	}
	if n := len(LoadRegistryTolerant(w.dir).PRs()); n != 0 {
		t.Errorf("a train-landed PR stays in review: %d record(s)", n)
	}
}

// slicePRTrain is two partial-slice PRs (#7 on w1 for issue #5, #8 on w2 for
// issue #6) the forge says close their issues, one slot per PR.
func slicePRTrain(t *testing.T) *world {
	t.Helper()
	w := newWorld(t, "")
	gittest.Run(t, w.worker, "checkout", "-q", "-b", "w2", "main")
	os.WriteFile(filepath.Join(w.worker, "work2.txt"), []byte("work2\n"), 0o644)
	gittest.Run(t, w.worker, "add", "work2.txt")
	gittest.Run(t, w.worker, "commit", "-q", "-m", "work2")
	gittest.Run(t, w.worker, "push", "-q", "origin", "w2")
	w.forge("head#8", "w2")
	w.forge("sha#8", gittest.Run(t, w.worker, "rev-parse", "HEAD"))
	pr := func(n int) string { return fmt.Sprintf("https://github.com/o/r/pull/%d", n) }
	os.WriteFile(filepath.Join(w.dir, ".rota", "workers.json"), []byte(fmt.Sprintf(
		`{"slots":[{"name":"w1","branch":"w1","task":"#5","pr":%q},{"name":"w2","branch":"w2","task":"#6","pr":%q}]}`, pr(7), pr(8))), 0o644)
	w.setPRBody("Refs #5 #6\n")
	w.forge("issueLabels", "in-progress,"+PartialSliceLabel)
	w.forge("closingRefs", "5,6")
	return w
}

// --final-slice exempts only the members it names, by the token the train was
// given: a slot name or a PR.
func TestTrainFinalSliceExemptsOnlyTheNamedMember(t *testing.T) {
	for _, c := range []struct {
		name    string
		targets []string
		final   []string
		culprit string
	}{
		{"none named", []string{"#7", "#8"}, nil, "#7"},
		{"first by PR", []string{"#7", "#8"}, []string{"#7"}, "#8"},
		{"second by PR", []string{"#7", "#8"}, []string{"#8"}, "#7"},
		{"first by slot", []string{"w1", "w2"}, []string{"w1"}, "w2"},
		{"second by slot", []string{"w1", "w2"}, []string{"w2"}, "w1"},
	} {
		t.Run(c.name, func(t *testing.T) {
			w := slicePRTrain(t)
			res, err := w.train(TrainOpts{Targets: c.targets, FinalSlice: c.final})
			if err != nil || res.Verdict != landing.GateNotClosing || res.Culprit != c.culprit || res.Changed {
				t.Fatalf("verdict %q culprit %q (want %q), changed %v: %v", res.Verdict, res.Culprit, c.culprit, res.Changed, err)
			}
		})
	}
}

// The refusal's hint names the word the train was given for the culprit, so
// copying `--final-slice <word>` into the re-run exempts that member.
func TestTrainFinalSliceHintExemptsTheCulpritWhenCopied(t *testing.T) {
	hintWord := regexp.MustCompile("--final-slice ([^` ]+)`")
	for _, targets := range [][]string{{"#7", "#8"}, {"w1", "w2"}} {
		t.Run(strings.Join(targets, ","), func(t *testing.T) {
			w := slicePRTrain(t)
			res, err := w.train(TrainOpts{Targets: targets})
			if err != nil || res.Verdict != landing.GateNotClosing || res.Culprit != targets[0] {
				t.Fatalf("verdict %q culprit %q: %v", res.Verdict, res.Culprit, err)
			}
			m := hintWord.FindStringSubmatch(res.Hint)
			if m == nil {
				t.Fatalf("no --final-slice word in hint %q", res.Hint)
			}
			w = slicePRTrain(t)
			res, err = w.train(TrainOpts{Targets: targets, FinalSlice: []string{m[1]}})
			if err != nil || res.Culprit == targets[0] {
				t.Fatalf("copied --final-slice %q did not exempt %s: culprit %q, hint %q: %v", m[1], targets[0], res.Culprit, res.Hint, err)
			}
		})
	}
}

// A forge that cannot report closing references makes the gate note
// CLOSING-REFS-UNKNOWN on every stage of the train; the train says it once.
func TestTrainNotesClosingRefsUnknownOnce(t *testing.T) {
	w := newWorld(t, "")
	w.setQueued()
	w.setPRBody("Refs #5\n")
	w.forge("issueLabels", "in-progress,"+PartialSliceLabel)
	res, err := w.train(TrainOpts{Targets: []string{"#7"}})
	if err != nil || res.Verdict != landing.GatePass {
		t.Fatalf("%+v %v", res, err)
	}
	if got := strings.Count(strings.Join(res.Notes, "\n"), "CLOSING-REFS-UNKNOWN"); got != 1 {
		t.Errorf("CLOSING-REFS-UNKNOWN notes = %d, want 1: %q", got, res.Notes)
	}
}

// planWorld is trainWorld whose verify fails if it ever runs: a plan runs no tests.
// b1 and b2 both write clash.txt (a real conflict); b3 touches only its own file.
func planWorld(t *testing.T) *world {
	t.Helper()
	w := trainWorld(t, "false", "b1", "b2", "b3")
	for _, b := range []string{"b1", "b2"} {
		gittest.Run(t, w.dir, "checkout", "-q", b)
		trainWrite(t, w, "clash.txt", b)
		gittest.Run(t, w.dir, "checkout", "-q", "main")
	}
	return w
}

func TestTrainPlanNamesLargestConflictFreeSubset(t *testing.T) {
	for _, c := range []struct {
		name   string
		shared string
	}{
		{"shared-file", "clash.txt"},
		{"file-directory", ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			var w *world
			if c.name == "file-directory" {
				w = trainWorld(t, "false", "b1", "b2", "b3")
				gittest.Run(t, w.dir, "checkout", "-q", "b1")
				trainWrite(t, w, "a", "file")
				gittest.Run(t, w.dir, "checkout", "-q", "b2")
				if err := os.Mkdir(filepath.Join(w.dir, "a"), 0o755); err != nil {
					t.Fatal(err)
				}
				trainWrite(t, w, "a/b", "child")
				gittest.Run(t, w.dir, "checkout", "-q", "main")
			} else {
				w = planWorld(t)
			}
			before := gittest.Run(t, w.dir, "show-ref")
			remoteBefore := gittest.Run(t, w.origin, "show-ref")
			e := w.env(false)
			e.Shell = func(_ context.Context, _, command string) (string, int) {
				t.Errorf("preview ran a verification command: %s", command)
				return "", 1
			}
			res, err := e.Train(bg, w.dir, TrainOpts{Base: "main", Targets: []string{"b1", "b2", "b3"}, Plan: true})
			if err != nil || res.Verdict != landing.GatePlan || res.Plan == nil || res.Changed || len(res.Landed) != 0 {
				t.Fatalf("%+v %v", res, err)
			}
			p := res.Plan
			if len(p.Conflicts) != 1 || p.Conflicts[0].A != "b1" || p.Conflicts[0].B != "b2" || strings.Join(p.Conflicts[0].Paths, ",") != c.shared {
				t.Errorf("conflicts: %+v", p.Conflicts)
			}
			if strings.Join(p.Landable, ",") != "b1,b3" {
				t.Errorf("landable: %v", p.Landable)
			}
			if len(p.Blocked) != 1 || p.Blocked[0].Target != "b2" || strings.Join(p.Blocked[0].By, ",") != "b1" {
				t.Errorf("blocked: %+v", p.Blocked)
			}
			if want := "rota worker train --base main --order b1,b3 b1 b3"; p.Command != want {
				t.Errorf("command %q, want %q", p.Command, want)
			}
			t.Logf("conflicts=%d landable=%s command=%s", len(p.Conflicts), strings.Join(p.Landable, ","), p.Command)
			if after := gittest.Run(t, w.dir, "show-ref"); after != before {
				t.Error("a plan must move no local refs")
			}
			if after := gittest.Run(t, w.origin, "show-ref"); after != remoteBefore {
				t.Error("a plan must move no remote refs")
			}
		})
	}
}

func TestTrainPlanTakesNoLandLock(t *testing.T) {
	w := planWorld(t)
	var res landing.TrainResult
	var perr error
	lockErr := w.env(false).WithDefaults().withLandLock(bg, w.dir, nil, func(bool) error { // would block a train that tried the lock
		ctx, cancel := context.WithTimeout(bg, 10*time.Second)
		defer cancel()
		res, perr = w.env(false).Train(ctx, w.dir, TrainOpts{Base: "main", Targets: []string{"b1", "b2", "b3"}, Plan: true})
		return nil
	})
	if lockErr != nil || perr != nil || res.Plan == nil {
		t.Fatalf("%+v %v %v", res, perr, lockErr)
	}
}

func TestTrainPlanWithoutConflictsLandsWholeTrain(t *testing.T) {
	w := orderWorld(t) // b1 and b2 share a path but merge cleanly
	res, err := w.train(TrainOpts{Targets: []string{"b1", "b2", "b3"}, Plan: true})
	if err != nil || res.Plan == nil {
		t.Fatalf("%+v %v", res, err)
	}
	p := res.Plan
	if len(p.Conflicts) != 0 || len(p.Blocked) != 0 || strings.Join(p.Landable, ",") != "b3,b2,b1" {
		t.Errorf("plan: %+v", p)
	}
}

func TestTrainPlanNoVerifyMirrorsRefusal(t *testing.T) {
	for _, c := range []struct {
		name     string
		config   string
		noVerify bool
		want     bool
	}{
		{"empty local", `{"test":{"full":[],"e2e":[]}}`, false, true},
		{"e2e only", `{"test":{"full":[],"e2e":["false"]}}`, false, false},
		{"full only", `{"test":{"full":["false"],"e2e":[]}}`, false, false},
		{"CI", `{"test":{"fullWhere":"ci","ciChecks":["test"],"full":[],"e2e":[]}}`, false, false},
		{"explicit override", `{"test":{"full":[],"e2e":[]}}`, true, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			w := trainWorld(t, "false", "b1")
			w.setConfig(c.config)
			res, err := w.train(TrainOpts{Targets: []string{"b1"}, Plan: true, NoVerify: c.noVerify})
			if err != nil || res.Verdict != landing.GatePlan || res.Plan == nil {
				t.Fatalf("%+v %v", res, err)
			}
			if res.Plan.NoVerify != c.want {
				t.Errorf("plan.noVerify = %v, want %v", res.Plan.NoVerify, c.want)
			}
			if got := strings.HasSuffix(res.Plan.Command, " --no-verify"); got != c.want {
				t.Errorf("command = %q, want --no-verify suffix: %v", res.Plan.Command, c.want)
			}
		})
	}
}

func TestTrainWithoutPlanStillStopsOnOrderConflict(t *testing.T) {
	w := planWorld(t)
	w.setConfig(`{"test":{"full":["true"]}}`)
	res, err := w.train(TrainOpts{Targets: []string{"b1", "b2", "b3"}})
	if err != nil || res.Verdict != landing.GateOrder || res.Plan != nil || res.Changed {
		t.Fatalf("%+v %v", res, err)
	}
}

func TestPairwiseMergeFailureIsCheckBroke(t *testing.T) {
	for _, c := range []struct {
		name     string
		plan     bool
		disjoint bool
	}{
		{"preview shared paths", true, false},
		{"preview disjoint paths", true, true},
		{"gate", false, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			var w *world
			if c.disjoint {
				w = trainWorld(t, "false", "b1", "b2")
			} else {
				w = planWorld(t)
			}
			if !c.plan {
				trainWrite(t, w, "main-only.txt", "main advanced")
			}
			e := w.env(false).WithDefaults()
			realGit := e.Git
			e.Git = func(ctx context.Context, dir string, args ...string) (git.Result, error) {
				if len(args) > 0 && args[0] == "merge-tree" {
					return git.Result{ExitCode: 128, Stdout: "injected failure"}, nil
				}
				return realGit(ctx, dir, args...)
			}
			before := gittest.Run(t, w.dir, "rev-parse", "main")
			var verdict, message string
			var changed bool
			var err error
			wantMessage := "git merge-tree main b1 exited 128: injected failure"
			if c.plan {
				res, runErr := e.Train(bg, w.dir, TrainOpts{Base: "main", Targets: []string{"b1", "b2"}, Plan: true})
				verdict, message, changed, err = res.Verdict, res.Err, res.Changed, runErr
				wantMessage = "git merge-tree of b1 and b2 exited 128"
			} else {
				res, runErr := e.Gate(bg, w.dir, GateOpts{Base: "main", Slot: "b1", CheckOnly: true})
				verdict, message, changed, err = res.Verdict, res.Err, res.Changed, runErr
			}
			if err != nil || verdict != landing.GateCheckBroke || changed || !strings.Contains(message, wantMessage) {
				t.Fatalf("verdict=%s changed=%v message=%q err=%v", verdict, changed, message, err)
			}
			if after := gittest.Run(t, w.dir, "rev-parse", "main"); after != before {
				t.Errorf("main moved: %s -> %s", before, after)
			}
		})
	}
}

// syncWorld is trainWorld with a milestone branch cut from main and checked
// out, then main moved on by one commit: the shape a milestone train meets
// when the project base advanced after the milestone was cut.
func syncWorld(t *testing.T, verify string, branches ...string) *world {
	t.Helper()
	w := trainWorld(t, verify, branches...)
	gittest.Run(t, w.dir, "branch", "milestone/M01", "main")
	trainWrite(t, w, "main2.txt", "main2")
	gittest.Run(t, w.dir, "checkout", "-q", "milestone/M01")
	return w
}

func (w *world) milestoneTrain(o TrainOpts) (landing.TrainResult, error) {
	o.Base, o.SyncBase = "milestone/M01", "main"
	return w.env(false).Train(bg, w.dir, o)
}

func TestTrainSyncsTheBaseIntoTheMilestone(t *testing.T) {
	w := syncWorld(t, "test -f main2.txt && test -f b1.txt", "b1")
	res, err := w.milestoneTrain(TrainOpts{Targets: []string{"b1"}})
	if err != nil || res.Verdict != landing.GatePass || strings.Join(res.Landed, ",") != "b1" {
		t.Fatalf("%+v %v", res, err)
	}
	for _, f := range []string{"main2.txt", "b1.txt"} {
		if !w.onMain(f) { // the checkout is on the milestone branch
			t.Errorf("%s is not on the milestone", f)
		}
	}
	if out := gittest.Run(t, w.dir, "log", "--merges", "--format=%s", "milestone/M01"); !strings.Contains(out, "sync main into milestone/M01") {
		t.Errorf("no sync merge on the milestone:\n%s", out)
	}
}

func TestTrainSyncRedLeavesTheMilestoneUnchanged(t *testing.T) {
	w := syncWorld(t, "false", "b1")
	before := gittest.Run(t, w.dir, "rev-parse", "milestone/M01")
	res, err := w.milestoneTrain(TrainOpts{Targets: []string{"b1"}})
	if err != nil || res.Verdict != landing.GateVerifyFailed {
		t.Fatalf("%+v %v", res, err)
	}
	if after := gittest.Run(t, w.dir, "rev-parse", "milestone/M01"); after != before {
		t.Errorf("milestone moved on a red train: %s -> %s", before, after)
	}
}

func TestTrainSyncConflictNamesMilestoneAndPaths(t *testing.T) {
	w := syncWorld(t, "true", "b1")
	trainWrite(t, w, "seed.txt", "milestone side")
	gittest.Run(t, w.dir, "checkout", "-q", "main")
	trainWrite(t, w, "seed.txt", "main side")
	gittest.Run(t, w.dir, "checkout", "-q", "milestone/M01")
	before := gittest.Run(t, w.dir, "rev-parse", "milestone/M01")
	res, err := w.milestoneTrain(TrainOpts{Targets: []string{"b1"}})
	if err != nil || res.Verdict != landing.GateMergeFailed {
		t.Fatalf("%+v %v", res, err)
	}
	if !strings.Contains(res.Err, "milestone/M01") || !strings.Contains(res.Err, "seed.txt") || !strings.Contains(res.Err, "main") {
		t.Errorf("error should name the milestone, the base and the conflicting path: %s", res.Err)
	}
	if after := gittest.Run(t, w.dir, "rev-parse", "milestone/M01"); after != before || w.onMain("b1.txt") {
		t.Errorf("a sync conflict must push nothing")
	}
}

// syncPRWorld is a queued PR train (#7 on w1) onto milestone/M01 on the bare
// origin, with origin/main moved on after the milestone was cut: the sync must
// fetch both, merge origin/main in the scratch tree and push to origin.
func syncPRWorld(t *testing.T, verify string) *world {
	t.Helper()
	w := newWorld(t, "")
	w.setQueued()
	w.setConfig(fmt.Sprintf(`{"test":{"full":[%q]}}`, verify))
	w.setPRBody("Closes #5\n")
	w.forge("base", "milestone/M01")
	gittest.Run(t, w.dir, "push", "-q", "origin", "main:refs/heads/milestone/M01")
	os.WriteFile(filepath.Join(w.worker, "main2.txt"), []byte("main2\n"), 0o644)
	gittest.Run(t, w.worker, "checkout", "-q", "-b", "advance", "origin/main")
	gittest.Run(t, w.worker, "add", "main2.txt")
	gittest.Run(t, w.worker, "commit", "-q", "-m", "main2")
	gittest.Run(t, w.worker, "push", "-q", "origin", "advance:main")
	gittest.Run(t, w.dir, "fetch", "-q", "origin")
	gittest.Run(t, w.dir, "checkout", "-q", "-b", "milestone/M01", "origin/milestone/M01")
	return w
}

func (w *world) originRev(ref string) string {
	return gittest.Run(w.t, w.origin, "rev-parse", ref)
}

func (w *world) originHas(ref, file string) bool {
	out := gittest.Run(w.t, w.origin, "ls-tree", "--name-only", ref)
	return slices.Contains(strings.Fields(out), file)
}

func TestTrainSyncPushesTheBaseIntoOriginMilestoneForPRs(t *testing.T) {
	w := syncPRWorld(t, "test -f main2.txt && test -f work.txt")
	res, err := w.milestoneTrain(TrainOpts{Targets: []string{"#7"}})
	if err != nil || res.Verdict != landing.GatePass || !res.Changed {
		t.Fatalf("%+v %v", res, err)
	}
	if !w.originHas("milestone/M01", "main2.txt") {
		t.Error("the sync merge never reached origin/milestone/M01")
	}
	if out := gittest.Run(t, w.origin, "log", "--merges", "--format=%s", "milestone/M01"); !strings.Contains(out, "sync main into milestone/M01") {
		t.Errorf("no sync merge on origin's milestone:\n%s", out)
	}
}

func TestTrainSyncRedPushesNothingToOriginForPRs(t *testing.T) {
	w := syncPRWorld(t, "false")
	before := w.originRev("milestone/M01")
	res, err := w.milestoneTrain(TrainOpts{Targets: []string{"#7"}})
	if err != nil || res.Verdict != landing.GateVerifyFailed {
		t.Fatalf("%+v %v", res, err)
	}
	if after := w.originRev("milestone/M01"); after != before {
		t.Errorf("origin milestone moved on a red train: %s -> %s", before, after)
	}
}

func TestTrainSyncPlanReadsOriginBase(t *testing.T) {
	w := syncPRWorld(t, "false")
	before := w.originRev("milestone/M01")
	res, err := w.milestoneTrain(TrainOpts{Targets: []string{"#7"}, Plan: true})
	if err != nil || res.Plan == nil || res.Changed {
		t.Fatalf("%+v %v", res, err)
	}
	if after := w.originRev("milestone/M01"); after != before {
		t.Errorf("a plan must push nothing: %s -> %s", before, after)
	}
}

// stopCountingVerify fails once b2 is merged and appends a line to a counter file
// per run, so a test can tell how many verifies a policy launched.
func stopCountingVerify(t *testing.T) (cmd, counter string) {
	t.Helper()
	counter = filepath.Join(t.TempDir(), "runs")
	return "echo run >> " + counter + "; test ! -f b2.txt", counter
}

func verifyRuns(t *testing.T, counter string) int {
	t.Helper()
	b, _ := os.ReadFile(counter)
	return strings.Count(string(b), "run")
}

func TestTrainOnFailStopEndsWithoutPrefixVerifies(t *testing.T) {
	cmd, counter := stopCountingVerify(t)
	w := trainWorld(t, cmd, "b1", "b2", "b3", "b4")
	res, err := w.train(TrainOpts{Targets: []string{"b1", "b2", "b3", "b4"}, OnFail: OnFailStop})
	if err != nil || res.Verdict != landing.GateVerifyFailed || res.Changed || len(res.Landed) != 0 {
		t.Fatalf("%+v %v", res, err)
	}
	if n := verifyRuns(t, counter); n != 1 {
		t.Errorf("stop runs the full tier once and no prefix verify, got %d runs", n)
	}
	if res.Culprit != "" || res.Members[1].Culprit {
		t.Errorf("stop attributes no culprit: %q %+v", res.Culprit, res.Members)
	}
	if w.onMain("b1.txt") {
		t.Error("nothing lands")
	}
	s := res.Stop
	if s == nil {
		t.Fatalf("no stop record: %+v", res)
	}
	if !strings.Contains(s.Command, "test ! -f b2.txt") || s.Scratch == "" || len(s.Members) != 4 {
		t.Errorf("stop record: %+v", s)
	}
	for _, m := range s.Members {
		if len(m.SHA) != 40 {
			t.Errorf("member %s SHA %q", m.Target, m.SHA)
		}
	}
	for _, want := range []string{"no culprit", "diagnosis skipped"} {
		if !strings.Contains(res.Err, want) {
			t.Errorf("message lacks %q: %s", want, res.Err)
		}
	}
}

func TestTrainOnFailBisectIsTheDefault(t *testing.T) {
	for _, onFail := range []string{"", OnFailBisect} {
		cmd, counter := stopCountingVerify(t)
		w := trainWorld(t, cmd, "b1", "b2", "b3", "b4")
		res, err := w.train(TrainOpts{Targets: []string{"b1", "b2", "b3", "b4"}, OnFail: onFail})
		if err != nil || res.Culprit != "b2" || res.Stop != nil {
			t.Fatalf("%q: %+v %v", onFail, res, err)
		}
		if n := verifyRuns(t, counter); n < 2 {
			t.Errorf("%q: bisect re-runs prefixes, got %d runs", onFail, n)
		}
	}
}

func TestTrainRejectsUnknownOnFail(t *testing.T) {
	w := trainWorld(t, "true", "b1")
	if _, err := w.train(TrainOpts{Targets: []string{"b1"}, OnFail: "retry"}); err == nil {
		t.Error("an unknown policy must be refused")
	}
}

// A go-test-shaped failure: stop names the failing test in the record and the
// text, blames no member in the train cache and ignores --land-green.
func TestTrainOnFailStopNamesTestsAndBlamesNobody(t *testing.T) {
	cmd := `test ! -f b2.txt || { printf -- '--- FAIL: TestWidget (0.00s)\nFAIL\n'; exit 1; }`
	w := trainWorld(t, cmd, "b1", "b2", "b3")
	res, err := w.train(TrainOpts{Targets: []string{"b1", "b2", "b3"}, OnFail: OnFailStop, LandGreen: true})
	if err != nil || res.Verdict != landing.GateVerifyFailed || res.Stop == nil {
		t.Fatalf("%+v %v", res, err)
	}
	if strings.Join(res.Stop.Tests, ",") != "TestWidget" {
		t.Errorf("stop tests: %v", res.Stop.Tests)
	}
	if len(res.Landed) != 0 || res.Changed || w.onMain("b1.txt") {
		t.Errorf("stop lands nothing, even under --land-green: %+v", res)
	}
	for _, want := range []string{"failed command: ", "failing tests: TestWidget", "scratch tree: " + res.Stop.Scratch, "base: " + res.Stop.Base} {
		if !strings.Contains(res.Err, want) {
			t.Errorf("text lacks %q:\n%s", want, res.Err)
		}
	}
	for _, m := range res.Stop.Members {
		if !strings.Contains(res.Err, "member "+m.Target+": "+m.SHA) {
			t.Errorf("text lacks member %s %s:\n%s", m.Target, m.SHA, res.Err)
		}
	}
	if c := loadTrainCache(w.dir); len(c.f.Culprits) != 0 {
		t.Errorf("no member may be blamed in the train cache: %+v", c.f.Culprits)
	}
}

// A failing train reports its phases as it goes, the time spent verifying
// versus diagnosing, the original failure apart from failures that only a
// diagnostic prefix run showed (#2753).
func TestTrainPhasesTimingAndFailureOrigin(t *testing.T) {
	// The full tree (b1..b4) fails TestA. The prefix b1+b2 fails TestA too, and
	// TestB as well: a failure the original run never showed.
	cmd := `if test -f b2.txt; then echo '--- FAIL: TestA (0.00s)'; test -f b3.txt || echo '--- FAIL: TestB (0.00s)'; echo FAIL; exit 1; fi`
	w := trainWorld(t, cmd, "b1", "b2", "b3", "b4")
	var said []string
	res, err := w.train(TrainOpts{Targets: []string{"b1", "b2", "b3", "b4"}, Say: func(l string) { said = append(said, l) }})
	if err != nil || res.Culprit != "b2" {
		t.Fatalf("%+v %v", res, err)
	}
	phases := []string{}
	for _, l := range said {
		if strings.HasPrefix(l, "PHASE ") {
			phases = append(phases, l)
		}
	}
	for _, want := range []string{"PHASE plan", "PHASE merge", "PHASE verify test.full: base + 4 member(s), tip ", "PHASE diagnose test.full: base + 2 member(s), tip "} {
		if !slices.ContainsFunc(phases, func(l string) bool { return strings.HasPrefix(l, want) }) {
			t.Errorf("no phase line starting %q in %q", want, phases)
		}
	}
	if slices.ContainsFunc(phases, func(l string) bool { return strings.HasPrefix(l, "PHASE land") }) {
		t.Errorf("nothing was verified, so no land phase: %q", phases)
	}
	if res.VerifyTime <= 0 || res.DiagnoseTime <= 0 {
		t.Errorf("timing: verify %v diagnose %v", res.VerifyTime, res.DiagnoseTime)
	}
	o := res.Original
	if o == nil || strings.Join(o.Tests, ",") != "TestA" || o.Members != 4 {
		t.Fatalf("original failure: %+v", o)
	}
	var only []string
	for _, d := range res.Diagnostic {
		only = append(only, d.OnlyInDiagnostic...)
	}
	if strings.Join(only, ",") != "TestB" {
		t.Fatalf("diagnostic-only failures: %+v", res.Diagnostic)
	}
	for _, want := range []string{"TestB", "diagnostic", "passing-alone"} {
		if !strings.Contains(res.Err, want) {
			t.Errorf("culprit text lacks %q:\n%s", want, res.Err)
		}
	}
}

// A prefix run that fails only on something the original run never showed does
// not reproduce the original failure, so bisection does not name its last
// member as the culprit (#2753 AC-4).
func TestTrainDiagnosticOnlyPrefixIsNotCulprit(t *testing.T) {
	// The full tree fails TestA, which b4 brings in. The prefix b1+b2 fails only
	// TestB, a failure the original run never showed.
	cmd := `if test -f b4.txt; then echo '--- FAIL: TestA (0.00s)'; echo FAIL; exit 1; fi; if test -f b2.txt && ! test -f b3.txt; then echo '--- FAIL: TestB (0.00s)'; echo FAIL; exit 1; fi`
	w := trainWorld(t, cmd, "b1", "b2", "b3", "b4")
	res, err := w.train(TrainOpts{Targets: []string{"b1", "b2", "b3", "b4"}})
	if err != nil {
		t.Fatal(err)
	}
	if res.Culprit != "b4" || res.Members[1].Culprit {
		t.Fatalf("culprit %q, members %+v: a diagnostic-only failure named the culprit", res.Culprit, res.Members)
	}
	var only []string
	for _, d := range res.Diagnostic {
		only = append(only, d.OnlyInDiagnostic...)
	}
	if strings.Join(only, ",") != "TestB" {
		t.Fatalf("diagnostic-only failures: %+v", res.Diagnostic)
	}
	if c, ok := loadTrainCache(w.dir).f.Culprits[res.Members[1].Branch]; ok {
		t.Errorf("b2 blamed in the train cache: %+v", c)
	}
}

// onlyIn compares commands when either run names no test (#2753).
func TestTrainFailureOnlyInCommand(t *testing.T) {
	orig := landing.TrainFailure{Command: "go test ./...", Tests: []string{"TestA"}}
	if got := (landing.TrainFailure{Command: "go vet ./..."}).OnlyIn(orig); strings.Join(got, ",") != "go vet ./..." {
		t.Errorf("different command, no tests: %q", got)
	}
	if got := (landing.TrainFailure{Command: "go test ./..."}).OnlyIn(orig); len(got) != 0 {
		t.Errorf("same command, no tests: %q", got)
	}
}

// A failed command that itself contains "; " stays one command (#5584).
func TestTrainFailureOnlyInKeepsCompoundCommand(t *testing.T) {
	orig := failureOf("test.full", VerifyResult{Failed: []string{"go test ./..."}}, 1, "abc")
	f := failureOf("test.full", VerifyResult{Failed: []string{"cd web; go test ./..."}}, 2, "def")
	if got := f.OnlyIn(orig); strings.Join(got, "|") != "cd web; go test ./..." {
		t.Errorf("compound command split into fragments: %q", got)
	}
}

// Under --land-green only a prefix that ran green lands: one that failed only
// on a diagnostic-only test was red, so it never lands (#2753).
func TestTrainLandGreenSkipsDiagnosticOnlyRedPrefix(t *testing.T) {
	// b3 brings in TestA, the original failure. The prefix b1+b2 fails only
	// TestB, which the original run never showed.
	cmd := `if test -f b3.txt; then echo '--- FAIL: TestA (0.00s)'; echo FAIL; exit 1; fi; if test -f b2.txt; then echo '--- FAIL: TestB (0.00s)'; echo FAIL; exit 1; fi`
	w := trainWorld(t, cmd, "b1", "b2", "b3", "b4")
	res, err := w.train(TrainOpts{Targets: []string{"b1", "b2", "b3", "b4"}, LandGreen: true})
	if err != nil {
		t.Fatal(err)
	}
	if res.Culprit != "b3" {
		t.Fatalf("culprit %q: %+v", res.Culprit, res.Members)
	}
	if len(res.Landed) > 1 {
		t.Fatalf("landed %q: the b1+b2 prefix ran red", res.Landed)
	}
}

// Two members that each pass alone but fail together are an interaction: no
// culprit, both named, nothing landed (#3095).
func TestTrainInteraction(t *testing.T) {
	w := trainWorld(t, "! (test -f b1.txt && test -f b2.txt)", "b1", "b2")
	res, err := w.train(TrainOpts{Targets: []string{"b1", "b2"}})
	if err != nil {
		t.Fatal(err)
	}
	if res.Verdict != landing.GateInteraction || res.Culprit != "" || strings.Join(res.Interaction, ",") != "b1,b2" {
		t.Fatalf("want an interaction of b1 and b2, got verdict %q culprit %q interaction %q", res.Verdict, res.Culprit, res.Interaction)
	}
	if !strings.HasPrefix(res.Err, "TRAIN-INTERACTION") || len(res.Landed) != 0 || res.Changed || w.onMain("b1.txt") {
		t.Fatalf("an interaction lands nothing: %+v", res)
	}
	for _, m := range res.Members {
		if m.Culprit {
			t.Errorf("no member is culprit: %+v", res.Members)
		}
	}
	if c := loadTrainCache(w.dir); len(c.f.Culprits) != 0 {
		t.Errorf("an interaction blames nobody in the train cache: %+v", c.f.Culprits)
	}
}

// A member that fails on the base alone stays the culprit (#3095 AC-2).
func TestTrainInteractionKeepsAloneCulprit(t *testing.T) {
	w := trainWorld(t, "test ! -f b2.txt", "b1", "b2")
	res, err := w.train(TrainOpts{Targets: []string{"b1", "b2"}})
	if err != nil || res.Verdict != landing.GateVerifyFailed || res.Culprit != "b2" || len(res.Interaction) != 0 || res.Unreproduced {
		t.Fatalf("b2 fails alone, so it is the culprit: %+v %v", res, err)
	}
}

// goFail prints a go-test-shaped failure of test in package pkg and exits 1.
func goFail(test, pkg string) string {
	return fmt.Sprintf(`{ printf -- '--- FAIL: %s (0.00s)\nFAIL\t%s\t0.01s\nFAIL\n'; exit 1; }`, test, pkg)
}

// An alone-run reruns only the failing tests through test.vacuousCommand when
// the output names them, and its time counts as diagnosis (#3095 AC-4).
func TestTrainAloneRunUsesVacuousTemplate(t *testing.T) {
	both := "test -f b1.txt && test -f b2.txt"
	log := filepath.Join(t.TempDir(), "alone")
	w := trainWorld(t, "", "b1", "b2")
	w.setConfig(fmt.Sprintf(`{"test":{"full":[%q],"vacuousCommand":%q}}`,
		"! ("+both+") || "+goFail("TestPair/sub", "ex.com/p"),
		"sleep 0.3; echo {packages} {tests} >> "+log+"; ! ("+both+")"))
	res, err := w.train(TrainOpts{Targets: []string{"b1", "b2"}})
	if err != nil || res.Verdict != landing.GateInteraction || strings.Join(res.Interaction, ",") != "b1,b2" {
		t.Fatalf("%+v %v", res, err)
	}
	b, _ := os.ReadFile(log)
	lines := strings.Split(strings.TrimSpace(string(b)), "\n")
	// the re-run of the red tree, then the two alone-runs
	if len(lines) != 3 || lines[0] != "ex.com/p ^(TestPair)$" {
		t.Fatalf("want three template runs selecting TestPair in ex.com/p, got %q", lines)
	}
	if res.DiagnoseTime < 900*time.Millisecond {
		t.Errorf("the re-run and the two alone-runs take 0.9s, diagnosis counted %v", res.DiagnoseTime)
	}
}

// Output that names no test reruns the failing command, not the template.
func TestTrainAloneRunFallsBackToCommand(t *testing.T) {
	log := filepath.Join(t.TempDir(), "alone")
	w := trainWorld(t, "", "b1", "b2")
	w.setConfig(fmt.Sprintf(`{"test":{"full":[%q],"vacuousCommand":%q}}`,
		"! (test -f b1.txt && test -f b2.txt)", "echo {tests} >> "+log+"; false"))
	res, err := w.train(TrainOpts{Targets: []string{"b1", "b2"}})
	if err != nil || res.Verdict != landing.GateInteraction {
		t.Fatalf("%+v %v", res, err)
	}
	if b, _ := os.ReadFile(log); len(b) != 0 {
		t.Errorf("the template ran though the output names no test: %q", b)
	}
}

// A failure the in-tree retry recovers stays a flake: no alone-run (#3095 AC-3).
func TestTrainFlakeSkipsAloneRun(t *testing.T) {
	dir := t.TempDir()
	seen, log := filepath.Join(dir, "seen"), filepath.Join(dir, "alone")
	w := trainWorld(t, "", "b1", "b2")
	w.setConfig(fmt.Sprintf(`{"test":{"full":[%q],"vacuousCommand":%q}}`,
		"test ! -f b2.txt || test -f "+seen+" || { touch "+seen+"; "+goFail("TestFlaky", "ex.com/p")+"; }",
		"echo {tests} >> "+log))
	res, err := w.train(TrainOpts{Targets: []string{"b1", "b2"}})
	if err != nil || res.Verdict != landing.GatePass || len(res.Flaky) != 1 {
		t.Fatalf("the retry recovers the flake and the train lands: %+v %v", res, err)
	}
	if b, _ := os.ReadFile(log); len(b) != 0 {
		t.Errorf("an alone-run started on a flake: %q", b)
	}
}

// A red train is re-run once on the same tree before any bisect: green on the
// re-run is a flake, so no prefix or alone run starts, nobody is blamed, the
// failure lands in the flake ledger and nothing lands (#3647).
func TestTrainRedRerunGreenSkipsBisect(t *testing.T) {
	n := filepath.Join(t.TempDir(), "n")
	// with b2 merged, the train and its in-tree retry fail; the re-run passes
	cmd := fmt.Sprintf("test ! -f b2.txt || [ $(cat %s 2>/dev/null | wc -c) -ge 2 ] || { printf x >> %s; %s; }",
		n, n, goFail("TestRare", "ex.com/p"))
	w := trainWorld(t, "", "b1", "b2", "b3")
	w.setConfig(fmt.Sprintf(`{"test":{"full":[%q],"vacuousCommand":%q}}`, cmd, ": {packages} {tests}; "+cmd))
	var said []string
	res, err := w.train(TrainOpts{Targets: []string{"b1", "b2", "b3"}, Say: func(s string) { said = append(said, s) }})
	if err != nil {
		t.Fatal(err)
	}
	if res.Verdict != landing.GateVerifyFailed || !res.Unreproduced || res.Culprit != "" || len(res.Landed) != 0 {
		t.Fatalf("want a flaky red with nobody blamed and nothing landed, got %+v", res)
	}
	for _, s := range said {
		if strings.Contains(s, "diagnose") || strings.Contains(s, "classify") {
			t.Errorf("a bisect step ran after a green re-run: %q", s)
		}
	}
	if len(res.Flaky) != 1 || !strings.Contains(strings.Join(res.Flaky[0].Tests, ","), "TestRare") {
		t.Errorf("want the flake recorded for TestRare, got %+v", res.Flaky)
	}
	if b, _ := os.ReadFile(filepath.Join(w.dir, ".rota", "flakes.jsonl")); !strings.Contains(string(b), "TestRare") {
		t.Errorf("flake ledger lacks the failure: %q", b)
	}
	if notes := strings.Join(res.Notes, "\n"); !strings.Contains(notes, "FLAKY") || !strings.Contains(notes, "TestRare") {
		t.Errorf("notes %q: want a FLAKY note naming the test", notes)
	}
	if !strings.HasPrefix(res.Err, "TRAIN-FAIL flaky") {
		t.Errorf("message: %s", res.Err)
	}
}

// A real red (red again on the re-run) is no flake: nothing reaches the flake
// ledger and the bisect names the culprit (#3647).
func TestTrainRedOnRerunWritesNoFlakeEntry(t *testing.T) {
	w := trainWorld(t, "test ! -f b2.txt", "b1", "b2")
	res, err := w.train(TrainOpts{Targets: []string{"b1", "b2"}})
	if err != nil || res.Verdict != landing.GateVerifyFailed || res.Culprit != "b2" || res.Unreproduced || len(res.Flaky) != 0 {
		t.Fatalf("want b2 named culprit, no flake: %+v %v", res, err)
	}
	if b, _ := os.ReadFile(filepath.Join(w.dir, ".rota", "flakes.jsonl")); len(b) != 0 {
		t.Errorf("a real red wrote a flake entry: %q", b)
	}
}

// A red that survives the in-tree retry but passes on the member alone and on
// a rerun of the red prefix does not reproduce: a flake. Nobody is blamed and
// the note names the tests (#3095).
func TestTrainUnreproducedRedBlamesNobody(t *testing.T) {
	n := filepath.Join(t.TempDir(), "n")
	// with b2 merged, the first three runs (the train, its in-tree retry and the re-run) fail
	cmd := fmt.Sprintf("test ! -f b2.txt || [ $(cat %s 2>/dev/null | wc -c) -ge 3 ] || { printf x >> %s; %s; }",
		n, n, goFail("TestRare", "ex.com/p"))
	w := trainWorld(t, "", "b1", "b2")
	w.setConfig(fmt.Sprintf(`{"test":{"full":[%q],"vacuousCommand":%q}}`, cmd, ": {packages} {tests}; "+cmd))
	res, err := w.train(TrainOpts{Targets: []string{"b1", "b2"}})
	if err != nil {
		t.Fatal(err)
	}
	if res.Verdict != landing.GateVerifyFailed || res.Culprit != "" || len(res.Interaction) != 0 || len(res.Landed) != 0 || !res.Unreproduced {
		t.Fatalf("want a red train with nobody blamed, got verdict %q culprit %q interaction %q landed %q unreproduced %v", res.Verdict, res.Culprit, res.Interaction, res.Landed, res.Unreproduced)
	}
	for _, m := range res.Members {
		if m.Culprit {
			t.Errorf("no member is culprit: %+v", res.Members)
		}
	}
	if c := loadTrainCache(w.dir); len(c.f.Culprits) != 0 {
		t.Errorf("an unreproduced red blames nobody in the train cache: %+v", c.f.Culprits)
	}
	if !strings.HasPrefix(res.Err, "TRAIN-FAIL unreproduced") {
		t.Errorf("message: %s", res.Err)
	}
	notes := strings.Join(res.Notes, "\n")
	if !strings.Contains(notes, "TestRare") || strings.Contains(notes, "TRAIN-UNCLASSIFIED") {
		t.Errorf("notes %q: want the failing test named, no UNCLASSIFIED", notes)
	}
}

// The bisect announces its cost before it starts (#3647 AC-3): the run count
// for the train's size and the last verify's duration as the unit.
func TestDiagnoseEstimateNamesRunsAndVerifyTime(t *testing.T) {
	got := diagnoseEstimate(5, 4*time.Minute)
	for _, want := range []string{"up to 7 run(s)", "4m0s", "--on-fail stop"} {
		if !strings.Contains(got, want) {
			t.Errorf("estimate %q lacks %q", got, want)
		}
	}
}

// #4248: a manual assign may park a train member's slot and give it new work
// while the train runs. The land step must still land the PR the train
// verified, never whatever branch the slot now holds.
func TestTrainLandsVerifiedPRAfterSlotMovedOn(t *testing.T) {
	w := newWorld(t, ghURL)
	w.setPRBody("Closes #5\n")
	regPath := filepath.Join(w.dir, ".rota", "workers.json")
	pre, err := os.ReadFile(regPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := Update(w.dir, func(d *Doc) {
		s := d.Slot("w1")
		s.SetPR("")
		s.SetBranch("w9/9-new")
		s.SetTask("#9")
		d.QueuePR(QueuedPR{Issue: "5", Branch: "w1", PR: ghURL, From: "w1"})
	}); err != nil {
		t.Fatal(err)
	}
	post, err := os.ReadFile(regPath)
	if err != nil {
		t.Fatal(err)
	}
	postPath := filepath.Join(filepath.Dir(regPath), "post-assign.json")
	if err := os.WriteFile(postPath, post, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(regPath, pre, 0o644); err != nil {
		t.Fatal(err)
	}
	// The verify step stands in for the assign that lands while the train runs.
	w.setConfig(fmt.Sprintf(`{"test":{"full":["cp %s %s"]}}`, postPath, regPath))
	res, err := w.train(TrainOpts{Targets: []string{"w1"}})
	if err != nil || res.Verdict != landing.GatePass || !res.Changed || !w.onMain("work.txt") {
		t.Fatalf("train after the slot moved on: %+v, %v", res, err)
	}
}

// A train resolves its approval thread from the first argument's check result,
// so a PR the member gate adopted by head is the thread, as for the gate. The
// check-only member gate still records nothing in the registry.
func TestTrainApprovalThreadIsTheAdoptedPR(t *testing.T) {
	w := newWorld(t, "")
	w.forge("listed", "1")
	var th landing.ApprovalThread
	stop := fmt.Errorf("stop after approval")
	_, err := w.train(TrainOpts{Targets: []string{"w1"}, Approve: func(thread func() (landing.ApprovalThread, error), _ func() ([]string, error)) (*exitcode.Refusal, error) {
		var terr error
		th, terr = thread()
		if terr != nil {
			t.Fatal(terr)
		}
		return nil, stop
	}})
	if err != stop {
		t.Fatalf("err %v", err)
	}
	if th.Kind != "pr" || th.Number != 7 || th.Title != "Merge approval: PR #7" {
		t.Errorf("thread %+v, want PR #7", th)
	}
	if got := LoadRegistryTolerant(w.dir).Slot("w1").PR(); got != "" {
		t.Errorf("a check-only member gate recorded the PR: %q", got)
	}
}

// The thread is the first argument's whatever --order says.
func TestTrainApprovalThreadIsTheFirstArgumentsWhateverTheOrder(t *testing.T) {
	w := trainWorld(t, "true", "b1", "b2")
	os.WriteFile(filepath.Join(w.dir, ".rota", "workers.json"), []byte(`{"slots":[{"name":"b1","branch":"b1","task":"11"},{"name":"b2","branch":"b2","task":"12"}]}`), 0o644)
	var th landing.ApprovalThread
	stop := fmt.Errorf("stop after approval")
	_, err := w.train(TrainOpts{Targets: []string{"b2", "b1"}, Order: []string{"b1", "b2"}, Approve: func(thread func() (landing.ApprovalThread, error), _ func() ([]string, error)) (*exitcode.Refusal, error) {
		th, _ = thread()
		return nil, stop
	}})
	if err != stop || th.Kind != "issue" || th.Number != 12 || th.Slot != "b2" {
		t.Fatalf("err %v thread %+v, want issue 12 of b2", err, th)
	}
}

// round.sharedPaths is exempt at the gate; the train must apply the same rule.
func sharedPathMembers() ([]landing.TrainMember, []trainFoot) {
	ms := []landing.TrainMember{
		{Target: "a", Branch: "x/1", PR: "https://github.com/o/r/pull/1"},
		{Target: "b", Branch: "x/2", PR: "https://github.com/o/r/pull/2"},
		{Target: "c", Branch: "x/3", PR: "https://github.com/o/r/pull/3"},
	}
	foots := []trainFoot{
		{paths: []string{"CHANGELOG.md"}, lines: 1},
		{paths: []string{"CHANGELOG.md", "x.go"}, lines: 5},
		{paths: []string{"x.go"}, lines: 5},
	}
	return ms, foots
}

func TestConflictPairSkipsSharedPaths(t *testing.T) {
	ms, foots := sharedPathMembers()
	if got := conflictPair(ms, foots, nil, 1); got != "#2 conflicts with #1" {
		t.Fatalf("unshared baseline: %q", got)
	}
	if got := conflictPair(ms, foots, []string{"CHANGELOG.md"}, 2); got != "#3 conflicts with #2" {
		t.Errorf("blame = %q", got)
	}
	ms, foots = ms[:2], foots[:2]
	foots[1] = trainFoot{paths: []string{"CHANGELOG.md", "x.go"}, lines: 5}
	foots = append(foots, trainFoot{paths: []string{"x.go"}, lines: 5})
	ms = append(ms, landing.TrainMember{Target: "c", Branch: "x/3", PR: "https://github.com/o/r/pull/3"})
	if got := conflictPair(ms, foots, []string{"CHANGELOG.md"}, 1); got != "#2 conflicts with the members before it" {
		t.Errorf("exempt-only overlap blamed: %q", got)
	}
}

func TestOrderTrainTreatsSharedPathOnlyMemberAsIsolated(t *testing.T) {
	ms, foots := sharedPathMembers()
	_, _, nIso, err := orderTrain(ms, foots, nil, nil)
	if err != nil || nIso != 0 {
		t.Fatalf("baseline nIso=%d err=%v", nIso, err)
	}
	perm, lines, nIso, err := orderTrain(ms, foots, []string{"CHANGELOG.md"}, nil)
	if err != nil || nIso != 1 {
		t.Fatalf("nIso=%d err=%v", nIso, err)
	}
	if lines[0] != "#1: no shared paths" || orderedLabels(ms, perm) != "#1,#2,#3" {
		t.Errorf("lines=%q order=%s", lines, orderedLabels(ms, perm))
	}
}
