package worker

import (
	"context"
	"github.com/l4ci/rota/internal/git"
	"github.com/l4ci/rota/internal/landing"
	"github.com/l4ci/rota/internal/tracker"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/l4ci/rota/internal/gittest"
	"github.com/l4ci/rota/internal/verdict"
)

const intBranch = "integration/r55-a"

// integrationPR runs a green integration train of #7 and #8 and records PR
// #9 from the branch to main; the forge's primary PR is #9 from then on. It
// returns the pushed tip.
func integrationPR(t *testing.T, w *world) string {
	t.Helper()
	w.forge("head#7", "w1")
	w.forge("sha#7", w.forgeWord("sha"))
	if res, err := w.train(TrainOpts{Targets: []string{"7", "8"}, Integration: "a"}); err != nil || res.Verdict != landing.GatePass {
		t.Fatalf("integration train: %+v %v", res, err)
	}
	if err := UpdateIntegration(w.dir, intBranch, func(it *landing.Integration) { it.PR = "https://github.com/o/r/pull/9" }); err != nil {
		t.Fatal(err)
	}
	// PR #9 carries the body rota writes, with no test sections added to it.
	reg, err := LoadRegistry(w.dir)
	if err != nil {
		t.Fatal(err)
	}
	rec, _ := reg.IntegrationByBranch(intBranch)
	w.forge("body#9", IntegrationPRBody(rec))
	return w.pointPR9()
}

// pointPR9 points the forge's primary PR (#9) at the branch's current tip.
func (w *world) pointPR9() string {
	tip := strings.TrimSpace(gittest.Run(w.t, w.origin, "rev-parse", intBranch))
	w.forge("head", intBranch)
	w.forge("sha", tip)
	w.forge("head#9", intBranch)
	w.forge("sha#9", tip)
	return tip
}

// pushFix commits a fix on the integration branch from the worker clone.
func (w *world) pushFix(file string) string {
	w.t.Helper()
	gittest.Run(w.t, w.worker, "fetch", "-q", "origin", intBranch)
	gittest.Run(w.t, w.worker, "checkout", "-q", "-B", "fix", "FETCH_HEAD")
	if err := os.WriteFile(filepath.Join(w.worker, file), []byte("fix\n"), 0o644); err != nil {
		w.t.Fatal(err)
	}
	gittest.Run(w.t, w.worker, "add", file)
	gittest.Run(w.t, w.worker, "commit", "-q", "-m", "fix "+file)
	gittest.Run(w.t, w.worker, "push", "-q", "origin", "fix:"+intBranch)
	return strings.TrimSpace(gittest.Run(w.t, w.worker, "rev-parse", "HEAD"))
}

func (w *world) gateCheck(slot string) (landing.GateResult, error) {
	return w.env(false).Gate(bg, w.dir, GateOpts{Slot: slot, Base: "main", CheckOnly: true, CheckReviews: true})
}

func reviewWorld(t *testing.T) *world {
	w := integrationWorld(t)
	w.setConfig(`{"ship":{"review":"light"},"test":{"full":["true"]}}`)
	return w
}

func TestIntegrationTipCleanNeedsNoReview(t *testing.T) {
	w := reviewWorld(t)
	integrationPR(t, w)
	res, err := w.gateCheck("9")
	if err != nil || !res.OK() {
		t.Fatalf("a tip of rota's merges only needs no review: %+v %v", res, err)
	}
	if !strings.Contains(strings.Join(res.Notes, "\n"), "INTEGRATION-REVIEW "+intBranch+" — only rota's merges") {
		t.Errorf("notes: %v", res.Notes)
	}
}

func TestIntegrationTipNeedsFixReview(t *testing.T) {
	w := reviewWorld(t)
	integrationPR(t, w)
	fix := w.pushFix("fix.txt")
	w.pointPR9()
	res, err := w.gateCheck("9")
	if err != nil || res.Verdict != landing.GateReviewMissing || !strings.Contains(res.Err, "1 fix commit(s)") {
		t.Fatalf("an unreviewed fix must refuse: %+v %v", res, err)
	}
	// A review recorded at an older commit, before the fix, does not cover it.
	w.record(intBranch, w.forgeWord("sha#8"), verdict.ReviewQuality, verdict.ReviewSpec)
	if res, _ := w.gateCheck("9"); res.Verdict != landing.GateReviewMissing {
		t.Fatalf("a review before the fix covered it: %+v", res)
	}
	w.record(intBranch, fix, verdict.ReviewQuality, verdict.ReviewSpec)
	if res, err := w.gateCheck("9"); err != nil || !res.OK() {
		t.Fatalf("the reviewed fix still refuses: %+v %v", res, err)
	}
}

func TestIntegrationVerdictBeforeCleanMainMerge(t *testing.T) {
	w := reviewWorld(t)
	integrationPR(t, w)
	fix := w.pushFix("fix.txt")
	w.record(intBranch, fix, verdict.ReviewQuality, verdict.ReviewSpec)
	// main moves; the rerun merges it on top of the reviewed fix.
	trainWrite(t, w, "later.txt", "later")
	gittest.Run(t, w.dir, "push", "-q", "origin", "main")
	if res, err := w.train(TrainOpts{Targets: []string{"7", "8"}, Integration: "a"}); err != nil || res.Verdict != landing.GatePass {
		t.Fatalf("rerun: %+v %v", res, err)
	}
	w.pointPR9()
	if res, err := w.gateCheck("9"); err != nil || !res.OK() {
		t.Fatalf("a rota merge after the reviewed fix needs no new review: %+v %v", res, err)
	}
	// A fix after that merge does.
	w.pushFix("fix2.txt")
	w.pointPR9()
	if res, _ := w.gateCheck("9"); res.Verdict != landing.GateReviewMissing {
		t.Fatalf("a later fix slipped through: %+v", res)
	}
}

// countingFull is a test.full that counts its runs in a file.
func countingFull(t *testing.T, w *world) string {
	count := filepath.Join(t.TempDir(), "count")
	w.setConfig(`{"test":{"full":["echo x >> ` + count + `"]}}`)
	return count
}

func intRuns(count string) int {
	b, _ := os.ReadFile(count)
	return strings.Count(string(b), "x")
}

func (w *world) landPR9() (landing.GateResult, error) {
	return w.env(false).Gate(bg, w.dir, GateOpts{Slot: "9", Base: "main"})
}

func TestWorkerGateIntegrationSkipsVerify(t *testing.T) {
	w := integrationWorld(t)
	count := countingFull(t, w)
	integrationPR(t, w)
	before := intRuns(count)
	res, err := w.landPR9()
	if err != nil || res.Verdict != landing.GatePass {
		t.Fatalf("landing: %+v %v", res, err)
	}
	if intRuns(count) != before || !strings.Contains(strings.Join(res.Notes, "\n"), "INTEGRATION-VERIFIED") {
		t.Fatalf("a verified tip on an unmoved main verified again (%d -> %d): %v", before, intRuns(count), res.Notes)
	}
	gittest.Run(t, w.dir, "pull", "-q", "origin", "main")
	if !w.onMain("work.txt") || !w.onMain("work2.txt") {
		t.Fatal("the members are not on main")
	}
	if !slices.Equal(res.IntegrationMembers, []string{"5", "6"}) {
		t.Errorf("member issues: %v", res.IntegrationMembers)
	}
	reg, _ := LoadRegistry(w.dir)
	if rec, _ := reg.IntegrationByBranch(intBranch); !rec.Landed {
		t.Errorf("record not landed: %+v", rec)
	}
}

func TestWorkerGateIntegrationReverifiesAfterMainMoved(t *testing.T) {
	w := integrationWorld(t)
	count := countingFull(t, w)
	integrationPR(t, w)
	trainWrite(t, w, "later.txt", "later")
	gittest.Run(t, w.dir, "push", "-q", "origin", "main")
	before := intRuns(count)
	res, err := w.landPR9()
	if err != nil || res.Verdict != landing.GatePass {
		t.Fatalf("landing: %+v %v", res, err)
	}
	if intRuns(count) <= before || !strings.Contains(strings.Join(res.Notes, "\n"), "INTEGRATION-REVERIFY") {
		t.Fatalf("main moved but the tip was not verified again (%d -> %d): %v", before, intRuns(count), res.Notes)
	}
}

func TestWorkerGateIntegrationRefusesMovedMember(t *testing.T) {
	w := integrationWorld(t)
	integrationPR(t, w)
	gittest.Run(t, w.worker, "checkout", "-q", "w2")
	trainWrite2(t, w.worker, "more.txt")
	gittest.Run(t, w.worker, "push", "-q", "origin", "w2")
	res, err := w.landPR9()
	if err != nil || res.Verdict != landing.GateStale || !strings.Contains(res.Err, "member 8 moved") {
		t.Fatalf("a moved member must refuse the landing: %+v %v", res, err)
	}
	if w.onMain("work.txt") {
		t.Fatal("something landed")
	}
}

func TestTrainIntegrationRemergesMovedMember(t *testing.T) {
	w := integrationWorld(t)
	integrationPR(t, w)
	gittest.Run(t, w.worker, "checkout", "-q", "w2")
	head := trainWrite2(t, w.worker, "more.txt")
	gittest.Run(t, w.worker, "push", "-q", "origin", "w2")
	w.forge("sha#8", head)
	res, err := w.train(TrainOpts{Targets: []string{"7", "8"}, Integration: "a"})
	if err != nil || res.Verdict != landing.GatePass || len(res.Members) != 1 || res.Members[0].Target != "8" {
		t.Fatalf("the moved member merges again, alone: %+v %v", res, err)
	}
	reg, _ := LoadRegistry(w.dir)
	rec, _ := reg.IntegrationByBranch(intBranch)
	if m, _ := memberOf(rec, "8"); m.Head != head || len(rec.RotaMerges) != 3 {
		t.Fatalf("record after the re-merge: %+v", rec)
	}
	w.pointPR9()
	if res, err := w.landPR9(); err != nil || res.Verdict != landing.GatePass {
		t.Fatalf("landing after the re-merge: %+v %v", res, err)
	}
}

// trainWrite2 commits file in dir and returns the new head.
func trainWrite2(t *testing.T, dir, file string) string {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, file), []byte(file+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gittest.Run(t, dir, "add", file)
	gittest.Run(t, dir, "commit", "-q", "-m", "add "+file)
	return strings.TrimSpace(gittest.Run(t, dir, "rev-parse", "HEAD"))
}

// A fix that triggers a review lens is covered only with that lens recorded
// too, not by the core reviews alone.
func TestIntegrationFixReviewNeedsLens(t *testing.T) {
	w := integrationWorld(t)
	w.setConfig(`{"ship":{"review":"light"},"review":{"lenses":{"security":{"paths":["fix.txt"]}}},"test":{"full":["true"]}}`)
	integrationPR(t, w)
	fix := w.pushFix("fix.txt")
	w.pointPR9()
	w.record(intBranch, fix, verdict.ReviewQuality, verdict.ReviewSpec)
	if res, _ := w.gateCheck("9"); res.Verdict != landing.GateReviewMissing {
		t.Fatalf("the core reviews covered a lens-triggering fix: %+v", res)
	}
	w.record(intBranch, fix, verdict.LensKind("security"))
	if res, err := w.gateCheck("9"); err != nil || !res.OK() {
		t.Fatalf("the fix with its lens review still refuses: %+v %v", res, err)
	}
}

// A verify skipped for an integration tip binds the merge to that tip: a PR
// head pinned anywhere else is refused, since no verify saw it.
func TestWorkerGateIntegrationVerifiedTipBindsMerge(t *testing.T) {
	w := integrationWorld(t)
	integrationPR(t, w)
	res, err := w.env(false).Gate(bg, w.dir, GateOpts{Slot: "9", Base: "main", LandVerified: true, LandVerifiedTip: strings.Repeat("e", 40)})
	if err != nil || res.Verdict != landing.GateBaseMoved || res.Changed || w.onMain("work.txt") {
		t.Fatalf("a head other than the verified tip landed: %+v %v", res, err)
	}
}

// An external member PR whose branch names no issue still closes the issue
// its body names: the record, the Closes lines and the landed members carry it.
func TestIntegrationExternalMemberIssueFromBody(t *testing.T) {
	w := integrationWorld(t)
	if err := os.WriteFile(RegistryPath(w.dir), []byte(`{"round":55,"slots":[]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	w.forge("head#7", "w1")
	w.forge("sha#7", w.forgeWord("sha"))
	w.forge("body#7", "Closes #5\n"+completePRSections)
	w.forge("body#8", "Closes #6\n"+completePRSections)
	res, err := w.train(TrainOpts{Targets: []string{"7", "8"}, Integration: "a"})
	if err != nil || res.Verdict != landing.GatePass {
		t.Fatalf("integration train of external PRs: %+v %v", res, err)
	}
	reg, _ := LoadRegistry(w.dir)
	rec, _ := reg.IntegrationByBranch(intBranch)
	var issues []string
	for _, m := range rec.Members {
		issues = append(issues, strings.TrimPrefix(m.Issue, "#"))
	}
	if !slices.Equal(issues, []string{"5", "6"}) {
		t.Fatalf("member issues from the PR bodies: %v", issues)
	}
	body := IntegrationPRBody(rec)
	if !strings.Contains(body, "Closes #5") || !strings.Contains(body, "Closes #6") {
		t.Fatalf("closing lines: %s", body)
	}
}

// A forge merge whose local confirmation failed is recovered by the retry even
// when a member branch was deleted after the merge (auto-delete of heads).
func TestWorkerGateIntegrationRecoversMergeWithDeletedMemberBranch(t *testing.T) {
	w := integrationWorld(t)
	integrationPR(t, w)
	w.forge("state", "MERGED")
	w.forge("base", "main")
	gittest.Run(t, w.origin, "branch", "-D", "w2")
	res, err := w.landPR9()
	if err != nil || res.Verdict != landing.GateAlreadyMerged {
		t.Fatalf("a merged PR must recover, not refuse stale: %+v %v", res, err)
	}
	if !slices.Equal(res.IntegrationMembers, []string{"5", "6"}) {
		t.Errorf("member bookkeeping skipped: %v", res.IntegrationMembers)
	}
	reg, _ := LoadRegistry(w.dir)
	if rec, _ := reg.IntegrationByBranch(intBranch); !rec.Landed {
		t.Errorf("record not landed: %+v", rec)
	}
}

// Landed is persisted before the caller's cleanup: until the caller settles the
// record, the next gate of the PR replays the member bookkeeping.
func TestWorkerGateIntegrationReplaysUnsettledCleanup(t *testing.T) {
	w := integrationWorld(t)
	integrationPR(t, w)
	if res, err := w.landPR9(); err != nil || res.Verdict != landing.GatePass {
		t.Fatalf("landing: %+v %v", res, err)
	}
	res, err := w.landPR9()
	if err != nil || res.Verdict != landing.GateAlreadyMerged || !slices.Equal(res.IntegrationMembers, []string{"5", "6"}) {
		t.Fatalf("an unsettled landing must replay its members: %+v %v", res, err)
	}
	if err := SettleIntegration(w.dir, intBranch); err != nil {
		t.Fatal(err)
	}
	res, err = w.landPR9()
	if err != nil || len(res.IntegrationMembers) != 0 {
		t.Fatalf("a settled landing replays nothing: %+v %v", res, err)
	}
}

// fakeMergeSpy is mergeSpy keeping the fake forge's issue reads.
type fakeMergeSpy struct {
	*fakeForge
	merged *bool
}

func (s fakeMergeSpy) PRRequestMerge(ctx context.Context, pr int, o tracker.MergeOpts) error {
	err := s.fakeForge.PRRequestMerge(ctx, pr, o)
	*s.merged = err == nil
	return err
}

// merged-remotely put the integration PR on the base: the record is landed and
// the member issues are named, as on a pass (#4443).
func TestWorkerGateIntegrationMergedRemotelyLands(t *testing.T) {
	w := integrationWorld(t)
	integrationPR(t, w)
	merged := false
	e := w.env(false)
	forge := e.Forge
	e.Forge = func(provider, dir string, s tracker.Settings) (Forge, error) {
		f, err := forge(provider, dir, s)
		return fakeMergeSpy{f.(*fakeForge), &merged}, err
	}
	e.Git = func(ctx context.Context, dir string, args ...string) (git.Result, error) {
		if merged && len(args) > 0 && args[0] == "fetch" {
			return git.Result{ExitCode: 128, Stderr: "fatal: unable to access the remote\n"}, nil
		}
		return git.Exec(ctx, dir, args...)
	}
	res, err := e.Gate(bg, w.dir, GateOpts{Slot: "9", Base: "main"})
	if err != nil || res.Verdict != landing.GateMergedRemotely || !res.Changed {
		t.Fatalf("landing: %+v %v", res, err)
	}
	if !slices.Equal(res.IntegrationMembers, []string{"5", "6"}) {
		t.Errorf("member issues: %v", res.IntegrationMembers)
	}
	reg, _ := LoadRegistry(w.dir)
	if rec, _ := reg.IntegrationByBranch(intBranch); !rec.Landed {
		t.Errorf("record not landed: %+v", rec)
	}
}

// A refs renewal commit is rota's own: the review recorded at the fix before
// it stays the approval, and no review is asked for the renewal (#3686). The
// fix keeps the depth at light, so the exemption is what lets the gate pass.
func TestIntegrationRefsRenewalIsNotAFixCommit(t *testing.T) {
	w := reviewWorld(t)
	integrationPR(t, w)
	w.setConfig(`{"ship":{"review":"light"},"test":{"full":["true"],"refs":["mkdir -p refs && echo new > refs/a.png"],"refsPattern":"^refs/.*\\.png$"}}`)
	fix := w.pushFix("fix.txt")
	w.record(intBranch, fix, verdict.ReviewSpec, verdict.Look)
	if res, err := w.refs(); err != nil || res.Verdict != RefsRenewed {
		t.Fatalf("renew: %+v %v", res, err)
	}
	w.pointPR9()
	res, err := w.gateCheck("9")
	if err != nil || !res.OK() {
		t.Fatalf("a refs renewal commit after a reviewed fix must not need a review: %+v %v", res, err)
	}
	// A real fix after the renewal still does.
	w.pushFix("fix2.txt")
	w.pointPR9()
	if res, _ := w.gateCheck("9"); res.Verdict != landing.GateReviewMissing {
		t.Fatalf("a fix after the renewal slipped through: %+v", res)
	}
}

// The refusal for a real fix names each missing verdict kind, never an empty one.
func TestIntegrationReviewMissingNamesKinds(t *testing.T) {
	w := reviewWorld(t)
	integrationPR(t, w)
	w.pushFix("fix.txt")
	w.pointPR9()
	res, err := w.gateCheck("9")
	if err != nil || res.Verdict != landing.GateReviewMissing {
		t.Fatalf("an unreviewed fix must refuse: %+v %v", res, err)
	}
	if !strings.Contains(res.Err, "needs a recorded review-spec verdict") || strings.Contains(res.Err, "  ") {
		t.Errorf("the refusal must name the missing kinds without a blank one: %q", res.Err)
	}
}

// At depth none there is nothing to review: a fix commit neither refuses nor
// asks for a verdict.
func TestIntegrationDepthNoneFixAsksForNoVerdict(t *testing.T) {
	w := reviewWorld(t)
	integrationPR(t, w)
	w.pushFix("notes.md")
	w.pointPR9()
	res, err := w.gateCheck("9")
	if err != nil || strings.Contains(res.Err, "needs a recorded") {
		t.Fatalf("depth none must not ask for a verdict: %+v %v", res, err)
	}
}

// mergeCloseStub is a key tracker that closes nothing on a merge by itself: it
// keeps each issue's state and labels, and records who the gate closed.
type mergeCloseStub struct {
	issueStub
	issues map[tracker.IssueKey]*tracker.Issue
}

func (s *mergeCloseStub) Get(_ context.Context, k tracker.IssueKey, _ bool) (tracker.Issue, error) {
	is := *s.issues[k]
	is.Labels = slices.Clone(is.Labels)
	return is, nil
}

func (s *mergeCloseStub) AddLabels(_ context.Context, k tracker.IssueKey, add []string, _ bool) error {
	s.issues[k].Labels = append(s.issues[k].Labels, add...)
	return nil
}

func (s *mergeCloseStub) RemoveLabels(_ context.Context, k tracker.IssueKey, drop []string) error {
	s.issues[k].Labels = slices.DeleteFunc(s.issues[k].Labels, func(l string) bool { return slices.Contains(drop, l) })
	return nil
}

func (s *mergeCloseStub) Close(_ context.Context, k tracker.IssueKey, _, _ string) error {
	s.issues[k].State = "closed"
	return nil
}

func (s *mergeCloseStub) CloseAfterMerge(_ context.Context, k tracker.IssueKey, pr string) error {
	s.writes = append(s.writes, "merged "+k.String()+" "+pr)
	s.issues[k].State = "closed"
	return nil
}

// On a key tracker the body of the integration PR closes nothing, so the gate
// closes the issue of every member the landed branch holds, and only those.
func TestWorkerGateIntegrationClosesKeyMembers(t *testing.T) {
	const pr9 = "https://github.com/o/r/pull/9"
	for _, c := range []struct {
		name, base string
		labels     []string // extra labels of PROJ-2
		bundle     bool     // slot w1 also holds PROJ-4, and PROJ-5 whose slice its PR does not close
		stray      bool     // the record names a member the branch does not hold
		final      bool
		open       []tracker.IssueKey
	}{
		{name: "main", base: "main"},
		{name: "milestone base", base: "milestone/M01"},
		{name: "partial slice", base: "main", labels: []string{PartialSliceLabel}, open: []tracker.IssueKey{"PROJ-2"}},
		{name: "final slice", base: "main", labels: []string{PartialSliceLabel}, final: true},
		{name: "bundled slot", base: "main", bundle: true, final: true, open: []tracker.IssueKey{"PROJ-5"}},
		{name: "bundled slot, milestone base", base: "milestone/M01", bundle: true, open: []tracker.IssueKey{"PROJ-5"}},
		{name: "member not in the branch", base: "main", stray: true, open: []tracker.IssueKey{"PROJ-3"}},
		{name: "member not in the branch, milestone base", base: "milestone/M01", stray: true, open: []tracker.IssueKey{"PROJ-3"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			w := slicePRTrain(t)
			w.setConfig(`{"issues":{"source":"jira"},"test":{"full":["true"]}}`)
			members, bundle, title := []tracker.IssueKey{"PROJ-1", "PROJ-2"}, "", "PROJ-1 and PROJ-2"
			if c.bundle {
				members, bundle, title = append(members, "PROJ-4", "PROJ-5"), `,"bundle":["PROJ-4","PROJ-5"]`, title+" and PROJ-4"
			}
			if c.stray {
				members = append(members, "PROJ-3")
			}
			if err := os.WriteFile(RegistryPath(w.dir), []byte(`{"round":55,"slots":[`+
				`{"name":"w1","branch":"w1","task":"PROJ-1","pr":"https://github.com/o/r/pull/7"`+bundle+`},`+
				`{"name":"w2","branch":"w2","task":"PROJ-2","pr":"https://github.com/o/r/pull/8"}]}`), 0o644); err != nil {
				t.Fatal(err)
			}
			w.setPRBody("")
			w.forge("title", title)
			w.forge("head#7", "w1")
			w.forge("sha#7", w.forgeWord("sha"))
			if c.base != "main" {
				w.forge("base", c.base)
				gittest.Run(t, w.dir, "push", "-q", "origin", "main:refs/heads/"+c.base)
				gittest.Run(t, w.dir, "checkout", "-q", "-b", c.base)
			}
			stub := &mergeCloseStub{issueStub: issueStub{keyed: true}, issues: map[tracker.IssueKey]*tracker.Issue{}}
			for _, k := range []tracker.IssueKey{"PROJ-1", "PROJ-2", "PROJ-3", "PROJ-4", "PROJ-5"} {
				stub.issues[k] = &tracker.Issue{Key: k, State: "open", Labels: []string{"in-progress"}}
			}
			stub.issues["PROJ-5"].Labels = append(stub.issues["PROJ-5"].Labels, PartialSliceLabel)
			stub.issues["PROJ-2"].Labels = append(stub.issues["PROJ-2"].Labels, c.labels...)
			e := w.env(false)
			e.Issues = func(string, tracker.Settings) (Issues, error) { return stub, nil }
			if res, err := e.Train(bg, w.dir, TrainOpts{Targets: []string{"7", "8"}, Base: c.base, Integration: "a"}); err != nil || res.Verdict != landing.GatePass {
				t.Fatalf("integration train: %+v %v", res, err)
			}
			if err := UpdateIntegration(w.dir, intBranch, func(it *landing.Integration) {
				it.PR = pr9
				if c.stray {
					stray := strings.TrimSpace(gittest.Run(t, w.dir, "commit-tree", "-m", "stray", "HEAD^{tree}"))
					it.Members = append(it.Members, landing.IntegrationMember{Target: "10", Issue: "PROJ-3", Head: stray})
				}
			}); err != nil {
				t.Fatal(err)
			}
			reg, _ := LoadRegistry(w.dir)
			rec, _ := reg.IntegrationByBranch(intBranch)
			w.forge("body#9", IntegrationPRBody(rec))
			w.forge("title", "Integrate "+intBranch+": 7, 8")
			w.pointPR9()

			res, err := e.Gate(bg, w.dir, GateOpts{Slot: "9", Base: c.base, FinalSlice: c.final})
			if err != nil || res.Verdict != landing.GatePass {
				t.Fatalf("landing: %+v %v", res, err)
			}
			for _, k := range members {
				is, want := stub.issues[k], "closed"
				if slices.Contains(c.open, k) {
					want = "open"
				}
				if is.State != want || slices.Contains(is.Labels, "in-progress") != (want == "open") {
					t.Errorf("%s: state %s labels %v, want %s", k, is.State, is.Labels, want)
				}
				if c.base != "main" && slices.Contains(is.Labels, "on-milestone/M01") != (want == "closed") {
					t.Errorf("%s: milestone label: %v", k, is.Labels)
				}
				if c.base == "main" && slices.Contains(stub.writes, "merged "+k.String()+" "+pr9) != (want == "closed") {
					t.Errorf("%s: closes %v", k, stub.writes)
				}
			}
			if warned := strings.Contains(strings.Join(res.Warnings, "\n"), "PROJ-3"); warned != c.stray {
				t.Errorf("warnings: %v", res.Warnings)
			}
		})
	}
}

// The forge closes numbered issues by the body alone, so the body needs a line
// for every issue a bundled member PR closes, not only its lead.
func TestIntegrationPRBodyClosesBundledIssues(t *testing.T) {
	w := integrationWorld(t)
	if err := os.WriteFile(RegistryPath(w.dir), []byte(`{"round":55,"slots":[`+
		`{"name":"w1","branch":"w1","task":"#5","bundle":["#10"],"pr":"https://github.com/o/r/pull/7"},`+
		`{"name":"w2","branch":"w2","task":"#6","pr":"https://github.com/o/r/pull/8"}]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	w.setPRBody("Closes #5\nCloses #6\nCloses #10\n")
	integrationPR(t, w)
	reg, err := LoadRegistry(w.dir)
	if err != nil {
		t.Fatal(err)
	}
	rec, _ := reg.IntegrationByBranch(intBranch)
	if body := IntegrationPRBody(rec); !strings.HasSuffix(body, "\nCloses #5\nCloses #10\nCloses #6\n") {
		t.Errorf("body:\n%s", body)
	}
}

// A key in a closing keyword closes nothing, so the body says it plainly.
func TestIntegrationPRBodyNamesKeysPlainly(t *testing.T) {
	body := IntegrationPRBody(landing.Integration{Branch: intBranch, Base: "main", Members: []landing.IntegrationMember{{PR: "#7", Issue: "PROJ-1"}, {PR: "#8", Issue: "#6"}}})
	if !strings.Contains(body, "\nPROJ-1\n") || strings.Contains(body, "Closes #PROJ") || !strings.Contains(body, "Closes #6\n") {
		t.Errorf("body:\n%s", body)
	}
}
