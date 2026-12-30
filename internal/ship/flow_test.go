package ship

import (
	"context"
	"errors"
	"github.com/l4ci/rota/internal/exitcode"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/l4ci/rota/internal/backlog"
	"github.com/l4ci/rota/internal/blockedby"
	"github.com/l4ci/rota/internal/git"
	"github.com/l4ci/rota/internal/land"
	"github.com/l4ci/rota/internal/proof"
	"github.com/l4ci/rota/internal/status"
	"github.com/l4ci/rota/internal/tracker"
	"github.com/l4ci/rota/internal/verdict"
	"github.com/l4ci/rota/internal/worker"
)

func TestBody(t *testing.T) {
	corpus := "- **[F01]** Add thing. GH: #7\n"
	g := &fakeGit{out: map[string]string{
		"log --no-merges --format=%s main..feat": "Add thing [F01]\n\nTidy",
		"log --no-merges --format=%B main..feat": "Add thing [F01]\n\nTidy",
	}}
	got, err := Body(g, "main", "feat", func() (TitleOf, error) { return CorpusTitles(corpus), nil }, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"## Summary\n\n- Add thing [F01]\n- Tidy\n", "## Items resolved\n\n- [F01]", "Closes #7\n"} {
		if !strings.Contains(got, want) {
			t.Errorf("body lacks %q:\n%s", want, got)
		}
	}
}

func TestBodyEvidence(t *testing.T) {
	g := &fakeGit{out: map[string]string{
		"log --no-merges --format=%s main..feat": "Add thing [F01]",
		"log --no-merges --format=%B main..feat": "Add thing [F01]\n\nRefs [F02]",
	}}
	proofs := func(id string) ([]proof.Row, error) {
		if id == "F01" {
			return []proof.Row{{Check: "unit | tests", Result: "PASS", Evidence: "go test ok"}}, nil
		}
		return nil, nil
	}
	got, err := Body(g, "main", "feat", func() (TitleOf, error) { return CorpusTitles(""), nil }, proofs)
	if err != nil {
		t.Fatal(err)
	}
	want := "## Evidence\n\n**[F01]**\n\n| Check | Result | Evidence |\n| --- | --- | --- |\n| unit \\| tests | PASS | go test ok |\n"
	if !strings.Contains(got, want) || strings.Contains(got, "[F02]**") {
		t.Errorf("body:\n%s", got)
	}
	none, _ := Body(g, "main", "feat", func() (TitleOf, error) { return CorpusTitles(""), nil }, func(string) ([]proof.Row, error) { return nil, nil })
	if strings.Contains(none, "## Evidence") {
		t.Errorf("empty evidence section:\n%s", none)
	}
}

func TestBodyNoCommits(t *testing.T) {
	g := &fakeGit{out: map[string]string{
		"log --no-merges --format=%s main..feat": "",
		"log --no-merges --format=%B main..feat": "",
	}}
	_, err := Body(g, "main", "feat", func() (TitleOf, error) { t.Error("corpus read"); return CorpusTitles(""), nil }, nil)
	var nc *NoCommitsError
	if !errors.As(err, &nc) || nc.Branch != "feat" {
		t.Fatalf("err = %v", err)
	}
}

type fakeForge struct {
	needsBase bool
	spec      tracker.PRSpec
	url       string
	err       error
	open      []tracker.PR
	created   int
}

func (f *fakeForge) Provider() string  { return "github" }
func (f *fakeForge) PRNeedsBase() bool { return f.needsBase }
func (f *fakeForge) OpenPRs(context.Context) ([]tracker.PR, error) {
	return f.open, nil
}
func (f *fakeForge) PRCreate(_ context.Context, s tracker.PRSpec) (string, error) {
	f.spec = s
	f.created++
	return f.url, f.err
}

func prPorts(g Git, f Forge) PRPorts {
	return PRPorts{
		Git: g, Forge: f,
		Closes:  func([]string, tracker.ClosingSource) (string, []string, error) { return "Closes #4", nil, nil },
		Verdict: func(string) error { return nil },
		Base:    func() (string, error) { return "main", nil },
	}
}

func TestOpenPR(t *testing.T) {
	g := &fakeGit{out: map[string]string{"worktree list --porcelain": "", "push --porcelain -u origin feat": ""}}
	f := &fakeForge{needsBase: true, url: "https://example.test/pull/12"}
	pr, err := OpenPR(context.Background(), prPorts(g, f), PRRequest{Branch: "feat", Title: "T", Body: "B", Items: []string{"F01"}})
	if err != nil {
		t.Fatal(err)
	}
	if pr.Number != 12 || pr.Provider != "github" || pr.URL != f.url {
		t.Errorf("pr = %+v", pr)
	}
	if f.spec.Body != "B\n\nCloses #4" || f.spec.Base != "main" || f.spec.Head != "feat" {
		t.Errorf("spec = %+v", f.spec)
	}
}

// The branch's open PR is pushed to and returned, and what it closes is read from
// its own text. A fork's PR from the same branch name is not the branch's PR.
func TestOpenPRReusesTheOpenPR(t *testing.T) {
	own := tracker.PR{Number: 3, Title: "PROJ-1 old", Branch: "feat", URL: "https://example.test/pull/3", SameRepository: true}
	fork := own
	fork.SameRepository = false
	for _, tc := range []struct {
		name, push        string
		open              tracker.PR
		existing, changed bool
	}{
		{"new commits", "To o\n \tfeat:feat\ta..b\nDone", own, true, true},
		{"up to date", "To o\n=\tfeat:feat\t[up to date]\nDone", own, true, false},
		{"fork PR", "To o\n \tfeat:feat\ta..b\nDone", fork, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := &fakeGit{out: map[string]string{"push --porcelain -u origin feat": tc.push}}
			f := &fakeForge{needsBase: true, url: "https://example.test/pull/12", open: []tracker.PR{tc.open}}
			p := prPorts(g, f)
			p.Closes = func(ids []string, src tracker.ClosingSource) (string, []string, error) {
				if strings.Contains(src.Title, "PROJ-1") {
					return "", nil, nil
				}
				return "", ids, nil
			}
			pr, err := OpenPR(context.Background(), p, PRRequest{Branch: "feat", Title: "New", Items: []string{"PROJ-1"}})
			if err != nil {
				t.Fatal(err)
			}
			if pr.Existing != tc.existing || pr.Changed != tc.changed || (f.created == 0) != tc.existing || (len(pr.Unlinked) == 0) != tc.existing {
				t.Errorf("pr = %+v, created %d", pr, f.created)
			}
			if tc.existing && (pr.URL != own.URL || pr.Number != 3) {
				t.Errorf("pr = %+v, want the open one", pr)
			}
			if len(g.calls) != 1 {
				t.Errorf("git calls %q, want one push", g.calls)
			}
		})
	}
}

// OpenPR reads the number through tracker's one PR-URL grammar: a query
// string does not change it, and a URL with no PR number leaves 0.
func TestOpenPRNumberFromURL(t *testing.T) {
	for url, want := range map[string]int{
		"https://github.com/o/r/pull/12?x=7": 12,
		"https://github.com/o/r/pull/12/":    12,
		"https://example.test/not-a-pr":      0,
		"":                                   0,
	} {
		g := &fakeGit{out: map[string]string{"worktree list --porcelain": "", "push --porcelain -u origin feat": ""}}
		pr, err := OpenPR(context.Background(), prPorts(g, &fakeForge{url: url}), PRRequest{Branch: "feat", Title: "T"})
		if err != nil {
			t.Fatal(err)
		}
		if pr.Number != want {
			t.Errorf("url %q: Number = %d, want %d", url, pr.Number, want)
		}
	}
}

// A blocked branch or a bad item stops OpenPR before anything is pushed.
func TestOpenPRStopsBeforePush(t *testing.T) {
	boom := errors.New("boom")
	for name, edit := range map[string]func(*PRPorts){
		"closes": func(p *PRPorts) {
			p.Closes = func([]string, tracker.ClosingSource) (string, []string, error) { return "", nil, boom }
		},
		"verdict": func(p *PRPorts) { p.Verdict = func(string) error { return boom } },
		"base":    func(p *PRPorts) { p.Base = func() (string, error) { return "", boom } },
	} {
		g := &fakeGit{out: map[string]string{"worktree list --porcelain": "", "push --porcelain -u origin feat": ""}}
		p := prPorts(g, &fakeForge{needsBase: true})
		edit(&p)
		if _, err := OpenPR(context.Background(), p, PRRequest{Branch: "feat"}); !errors.Is(err, boom) {
			t.Errorf("%s: err = %v", name, err)
		}
		if len(g.calls) != 0 {
			t.Errorf("%s: git ran: %v", name, g.calls)
		}
	}
}

func TestOpenPRPushFails(t *testing.T) {
	g := &fakeGit{out: map[string]string{"worktree list --porcelain": ""}, fail: map[string]bool{"push --porcelain -u origin feat": true}}
	_, err := OpenPR(context.Background(), prPorts(g, &fakeForge{}), PRRequest{Branch: "feat"})
	var ge *GitError
	if !errors.As(err, &ge) || !strings.Contains(ge.Msg, "git push -u origin feat failed: fatal: boom") {
		t.Fatalf("err = %v", err)
	}
}

func mergePorts(g Git) MergePorts {
	return MergePorts{Git: g, Verdict: func(string, string) error { return nil }, Approve: func(string) (*exitcode.Refusal, error) { return nil, nil }}
}

func mergeGit() *fakeGit {
	return &fakeGit{out: map[string]string{
		"worktree list --porcelain":           "",
		"checkout -q main":                    "",
		"rev-parse --verify -q feat^{commit}": "cafe123",
		"merge --no-ff -m msg cafe123":        "",
		"branch -d feat":                      "",
		"log -1 --format=%h":                  "abc1234",
	}}
}

func TestMergeBranchRefusals(t *testing.T) {
	var ref *Refusal
	if _, err := MergeBranch(mergePorts(mergeGit()), "main", "main", "msg"); !errors.As(err, &ref) || ref.By != "base branch" {
		t.Errorf("base: %v", err)
	}
}

// A failed merge is worded by land.Failure.Refusal: a conflict is a typed
// refusal naming the branch and paths, anything else a GitError carrying git's
// output.
func TestMergeBranchWordsFailuresThroughLand(t *testing.T) {
	g := mergeGit()
	g.fail = map[string]bool{"merge --no-ff -m msg cafe123": true}
	g.out["merge --abort"] = ""
	cg := &conflictGit{fakeGit: g}
	var ref *Refusal
	_, err := MergeBranch(mergePorts(cg), "feat", "main", "msg")
	if !errors.As(err, &ref) || ref.By != blockedby.Conflict {
		t.Fatalf("conflict: %v", err)
	}
	if want, _ := land.Classify(&land.ConflictError{Paths: []string{"x.go"}}).Refusal(mergeWords("feat")); ref.Msg != want {
		t.Errorf("conflict msg %q, want %q", ref.Msg, want)
	}
	if !strings.Contains(ref.Msg, "feat") || !strings.Contains(ref.Msg, "x.go") || !contains(cg.calls, "merge --abort") {
		t.Errorf("conflict msg %q, calls %v", ref.Msg, cg.calls)
	}

	mg := &mergeFailGit{fakeGit: mergeGit()}
	mg.fail = map[string]bool{"merge --no-ff -m msg cafe123": true}
	mg.out["merge --abort"] = ""
	var ge *GitError
	_, err = MergeBranch(mergePorts(mg), "feat", "main", "msg")
	if !errors.As(err, &ge) {
		t.Fatalf("merge failure: %v", err)
	}
	if !strings.Contains(ge.Msg, "feat") || !strings.Contains(ge.Msg, "exit 1") || !strings.Contains(ge.Msg, "Committer identity unknown") {
		t.Errorf("merge failure msg %q", ge.Msg)
	}
}

type mergeFailGit struct{ *fakeGit }

func (c *mergeFailGit) Run(args ...string) (r git.Result, err error) {
	r, err = c.fakeGit.Run(args...)
	if strings.HasPrefix(strings.Join(args, " "), "merge --no-ff") {
		r.ExitCode, r.Stderr = 1, "Committer identity unknown"
	}
	return r, err
}

type conflictGit struct{ *fakeGit }

func (c *conflictGit) Run(args ...string) (r git.Result, err error) {
	r, err = c.fakeGit.Run(args...)
	if strings.HasPrefix(strings.Join(args, " "), "diff --name-only -z --no-relative --diff-filter=U") {
		return git.Result{Stdout: "x.go\x00"}, nil
	}
	if strings.HasPrefix(strings.Join(args, " "), "merge --no-ff") {
		r.Stdout = "CONFLICT (content): Merge conflict in x\nAutomatic merge failed"
	}
	return r, err
}

func contains(l []string, s string) bool {
	for _, x := range l {
		if x == s {
			return true
		}
	}
	return false
}

type fakeMerger struct {
	res backlog.MergeResult
	err error
}

func (f fakeMerger) MergePRGated(int, []string, backlog.MergeApprover, backlog.Lander) (backlog.MergeResult, error) {
	return f.res, f.err
}

func TestMergePR(t *testing.T) {
	m, err := MergePR(fakeMerger{res: backlog.MergeResult{SHA: "0123456789", Closed: []backlog.ItemRef{{ID: "F01", Type: ""}}}}, 3, nil, nil)
	if err != nil || m.SHA != "0123456" || len(m.Closed) != 1 {
		t.Fatalf("%+v %v", m, err)
	}
	failed := []backlog.ItemFailure{{ID: "F03", Err: errors.New("boom")}}
	m, err = MergePR(fakeMerger{res: backlog.MergeResult{SHA: "0123456789", Failed: failed}}, 3, nil, nil)
	if err != nil || m.SHA != "0123456" || len(m.Failed) != 1 || m.Failed[0].ID != "F03" {
		t.Fatalf("failed close: %+v %v", m, err)
	}
	var un *UnprovenError
	_, err = MergePR(fakeMerger{res: backlog.MergeResult{Unproven: []backlog.ItemRef{{ID: "F02"}}}}, 3, nil, nil)
	if !errors.As(err, &un) || len(un.IDs) != 1 || un.IDs[0] != "F02" {
		t.Errorf("unproven: %v", err)
	}
	var rf *land.MergeRefusedError
	_, err = MergePR(fakeMerger{err: &land.MergeRefusedError{PR: 3, Err: errors.New("no")}}, 3, nil, nil)
	if !errors.As(err, &rf) {
		t.Errorf("refused: %v", err)
	}
	ref := &exitcode.Refusal{Err: &exitcode.Error{Exit: exitcode.ExitRefused, Message: "gate"}}
	var gr *GateRefusedError
	_, err = MergePR(fakeMerger{res: backlog.MergeResult{Refusal: ref}}, 3, nil, nil)
	if !errors.As(err, &gr) || gr.Ref != ref {
		t.Errorf("gate refusal: %v", err)
	}
	other := errors.New("other")
	if _, err = MergePR(fakeMerger{err: other}, 3, nil, nil); !errors.Is(err, other) {
		t.Errorf("passthrough: %v", err)
	}
}

func TestVerdictCheck(t *testing.T) {
	rec := verdict.Record{Kind: verdict.ReviewSpec, Verdict: verdict.Fail, Sha: "abc1234"}
	store := verdict.Store{Branches: map[string][]verdict.Record{"feat": {rec}}}
	g := &fakeGit{out: map[string]string{"rev-parse --short feat": "abc1234"}}
	err := verdict.Check{Git: g, Store: store}.Block("feat")
	var vb *verdict.BlockedError
	if !errors.As(err, &vb) || vb.Stale {
		t.Fatalf("err = %v", err)
	}
	g.out["rev-parse --short feat"] = "def5678"
	if err = (verdict.Check{Git: g, Store: store}).Block("feat"); !errors.As(err, &vb) || !vb.Stale {
		t.Errorf("stale: %v", err)
	}
	if err = (verdict.Check{Git: g, Store: store}).Block("other"); err != nil {
		t.Errorf("unrecorded branch blocked: %v", err)
	}
}

// worktreeProject is a primary checkout with a .rota/ and a feat worktree.
func worktreeProject(t *testing.T) (root string, g *fakeGit) {
	t.Helper()
	root = t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, ".rota"), 0o755); err != nil {
		t.Fatal(err)
	}
	list := "worktree " + root + "\nbranch refs/heads/main\n\nworktree /wt/feat\nbranch refs/heads/feat\n"
	g = &fakeGit{out: map[string]string{"worktree list --porcelain": list, "worktree remove /wt/feat": "", "-C /wt/feat status --porcelain --untracked-files=all --ignored -z": ""}}
	return root, g
}

func TestClearWorktree(t *testing.T) {
	removed := func(g *fakeGit) bool { return contains(g.calls, "worktree remove /wt/feat") }

	root, g := worktreeProject(t)
	at := Checkout{Cwd: root, Dir: root, Repo: "app"}
	if _, err := status.Add(root, time.Now(), "feat", "app", []string{"B1"}, "/wt/feat", false); err != nil {
		t.Fatal(err)
	}
	if err := ClearWorktree(g, "feat", at); err != nil || !removed(g) {
		t.Errorf("registered worktree: err %v calls %v", err, g.calls)
	}

	// Lock sidecars hold no content, also in a project below the top.
	statusCall := "-C /wt/feat status --porcelain --untracked-files=all --ignored -z"
	_, g = worktreeProject(t)
	g.out[statusCall] = "!! .rota/BACKLOG.md.lock\x00!! packages/app/.rota/bugs/B01.md.lock\x00"
	if err := ClearWorktree(g, "feat", at); err != nil || !removed(g) {
		t.Errorf("lock sidecars: err %v calls %v", err, g.calls)
	}

	// No worktree for the branch: nothing is removed.
	_, g = worktreeProject(t)
	if err := ClearWorktree(g, "nope", at); err != nil || len(g.calls) != 1 {
		t.Errorf("err %v calls %v", err, g.calls)
	}

	refused := func(name string, g *fakeGit, at Checkout, want string) {
		t.Helper()
		var refusal *Refusal
		if err := ClearWorktree(g, "feat", at); !errors.As(err, &refusal) || !strings.Contains(refusal.Msg, want) || removed(g) {
			t.Errorf("%s: err %v calls %v", name, err, g.calls)
		}
	}

	// Any other lock file is the user's.
	_, g = worktreeProject(t)
	g.out[statusCall] = "!! yarn.lock\x00"
	refused("user lock file", g, at, "ignored files")

	// Unregistered worktree, or one registered for another repo, is refused.
	root, g = worktreeProject(t)
	at = Checkout{Cwd: root, Dir: root, Repo: "app"}
	refused("untracked", g, at, "not registered")
	if _, err := status.Add(root, time.Now(), "feat", "other", []string{"B1"}, "/wt/feat", false); err != nil {
		t.Fatal(err)
	}
	refused("other repo", g, at, "not registered")

	// A round slot's worktree is refused even when status tracks it.
	if _, err := status.Add(root, time.Now(), "feat", "app", []string{"B1"}, "/wt/feat", false); err != nil {
		t.Fatal(err)
	}
	if err := worker.Update(root, func(d *worker.Doc) { d.AppendSlot(worker.NewSlot("kit", "feat", "/wt/feat", "main", "")) }); err != nil {
		t.Fatal(err)
	}
	refused("round slot", g, at, "round slot kit")

	// The caller's own working directory is never removed.
	root, g = worktreeProject(t)
	refused("cwd inside", g, Checkout{Cwd: "/wt/feat/sub", Dir: root, Repo: "app"}, "current directory")
}

type fakeBackend struct {
	backlog.Backend
	items map[string]*backlog.Item
}

func (f fakeBackend) Get(ref string) (*backlog.Item, error) {
	if it, ok := f.items[ref]; ok {
		return it, nil
	}
	return nil, backlog.ErrNotFound
}

func TestClosesLines(t *testing.T) {
	b := fakeBackend{items: map[string]*backlog.Item{
		"F01":     {ID: "F01", Number: 4},
		"F02":     {ID: "F02", Number: 9},
		"api:F03": {ID: "api:F03", Number: 11},
		"web:F04": {ID: "web:F04", Number: 12},
	}}
	got, _, err := ClosesLines(b, "", []string{"F01", "F02"}, tracker.ClosingSource{})
	if err != nil || got != "Closes #4\nCloses #9" {
		t.Fatalf("%q %v", got, err)
	}
	// In an umbrella an item qualified with another sub-repo is unknown.
	if got, _, err = ClosesLines(b, "api", []string{"api:F03"}, tracker.ClosingSource{}); err != nil || got != "Closes #11" {
		t.Errorf("%q %v", got, err)
	}
	var ui *UnknownItemError
	if _, _, err = ClosesLines(b, "api", []string{"web:F04"}, tracker.ClosingSource{}); !errors.As(err, &ui) || ui.Ref != "web:F04" {
		t.Errorf("cross-repo: %v", err)
	}
	if _, _, err = ClosesLines(b, "", []string{"F99"}, tracker.ClosingSource{}); !errors.As(err, &ui) {
		t.Errorf("missing: %v", err)
	}
}

type fakeReopener struct {
	state   string
	changed map[string]bool
	opened  []string
}

func (f *fakeReopener) State() string { return f.state }
func (f *fakeReopener) Reopen(id string) (bool, error) {
	f.opened = append(f.opened, id)
	return f.changed[id], nil
}

// Restore decides through the port alone: it reopens every id and words each
// no-op with the backend's own state, never naming a backlog file itself.
func TestRestore(t *testing.T) {
	var warn strings.Builder
	r := &fakeReopener{state: "open on the tracker", changed: map[string]bool{"B02": true}}
	if err := Restore(r, []string{"B01", "B02"}, &warn); err != nil {
		t.Fatal(err)
	}
	if len(r.opened) != 2 {
		t.Errorf("opened %v", r.opened)
	}
	if want := "noop: [B01] already open on the tracker\n"; warn.String() != want {
		t.Errorf("warn %q", warn.String())
	}
}

// A refused Approve comes back from MergeBranch as a refusal, and nothing runs.
func TestMergeBranchApproveRefusalIsTyped(t *testing.T) {
	g := mergeGit()
	p := mergePorts(g)
	want := &exitcode.Refusal{Err: &exitcode.Error{Exit: exitcode.ExitRefused, Message: "gate"}, Data: "envelope"}
	p.Approve = func(string) (*exitcode.Refusal, error) { return want, nil }
	_, err := MergeBranch(p, "feat", "main", "msg")
	var gr *GateRefusedError
	if !errors.As(err, &gr) || gr.Ref != want {
		t.Errorf("err = %v, want *GateRefusedError carrying the refusal", err)
	}
}

func TestExpiredReportDoesNotMaskLocalFail(t *testing.T) {
	store := verdict.Store{Branches: map[string][]verdict.Record{"feat": {
		{Kind: verdict.ReviewSpec, Verdict: verdict.Fail, Sha: "1111111"},
		{Kind: verdict.ReviewQuality, Verdict: verdict.Pass, Combined: verdict.Pass, Sha: "1111111", FromReport: true},
	}}}
	err := (verdict.Check{Store: store}).BlockAt("feat", "2222222")
	var blocked *verdict.BlockedError
	if !errors.As(err, &blocked) || !blocked.Stale || blocked.Record.Kind != verdict.ReviewSpec {
		t.Fatalf("expired cached PASS masked local stale FAIL: %v", err)
	}
}

// A configured remote is where the branch is pushed; origin is the default.
func TestOpenPRPushesToTheConfiguredRemote(t *testing.T) {
	g := &fakeGit{out: map[string]string{"worktree list --porcelain": "", "push --porcelain -u mirror feat": ""}}
	f := &fakeForge{needsBase: true, url: "https://example.test/pull/12"}
	p := prPorts(g, f)
	p.Remote = "mirror"
	if _, err := OpenPR(context.Background(), p, PRRequest{Branch: "feat", Title: "T", Body: "B", Items: []string{"F01"}}); err != nil {
		t.Fatal(err)
	}
}

// fakeOwners is ClearWorktree's ownership source with no disk behind it.
type fakeOwners struct {
	slots  []worker.Holder
	cycles []Cycle
}

func (f fakeOwners) Roots(primary string, at Checkout) []string { return []string{"/proj"} }
func (f fakeOwners) Slots(string) ([]worker.Holder, error)      { return f.slots, nil }
func (f fakeOwners) Cycles(string) []Cycle                      { return f.cycles }
func (f fakeOwners) Repo(string) string                         { return "app" }

func TestClearWorktreeInjectedOwners(t *testing.T) {
	list := "worktree /proj\nbranch refs/heads/main\n\nworktree /wt/feat\nbranch refs/heads/feat\n"
	newGit := func() *fakeGit {
		return &fakeGit{out: map[string]string{"worktree list --porcelain": list, "worktree remove /wt/feat": "", "-C /wt/feat status --porcelain --untracked-files=all --ignored -z": ""}}
	}
	cycle := Cycle{Branch: "feat", Repo: "app", Worktree: "/wt/feat"}
	for _, c := range []struct {
		name string
		own  fakeOwners
		want string // "" removes
	}{
		{"registered cycle", fakeOwners{cycles: []Cycle{cycle}}, ""},
		{"unregistered", fakeOwners{}, "not registered"},
		{"other repo", fakeOwners{cycles: []Cycle{{Branch: "feat", Repo: "other", Worktree: "/wt/feat"}}}, "not registered"},
		{"round slot", fakeOwners{cycles: []Cycle{cycle}, slots: []worker.Holder{{Name: "kit", Worktree: "/wt/feat"}}}, "round slot kit"},
	} {
		g := newGit()
		err := ClearWorktree(g, "feat", Checkout{Cwd: "/elsewhere", Dir: "/proj", Owners: c.own})
		removed := contains(g.calls, "worktree remove /wt/feat")
		var refusal *Refusal
		switch {
		case c.want == "" && (err != nil || !removed):
			t.Errorf("%s: err %v calls %v", c.name, err, g.calls)
		case c.want != "" && (!errors.As(err, &refusal) || !strings.Contains(refusal.Msg, c.want) || removed):
			t.Errorf("%s: err %v calls %v", c.name, err, g.calls)
		}
	}
}

// A `Refs #n` line marks a slice that must not close #n, so --items does not
// add `Closes #n` over it; other numbers and plain mentions still get theirs.
func TestOpenPRRefsLineKeepsIssueOpen(t *testing.T) {
	for _, tc := range []struct{ name, body, want string }{
		{"all referenced", "Refs #4\nRefs #9", "Refs #4\nRefs #9"},
		{"list marker, case and trailing text", "- refs: #4 (slice 1 of 3)\r\nmore", "- refs: #4 (slice 1 of 3)\r\nmore\n\nCloses #9"},
		{"refs one of two", "Refs #4", "Refs #4\n\nCloses #9"},
		{"refs list", "Refs #4, #9", "Refs #4, #9"},
		{"longer number", "Refs #40", "Refs #40\n\nCloses #4\nCloses #9"},
		{"mid-line mention", "This Refs #4 in passing.", "This Refs #4 in passing.\n\nCloses #4\nCloses #9"},
		{"no mention", "B", "B\n\nCloses #4\nCloses #9"},
	} {
		g := &fakeGit{out: map[string]string{"worktree list --porcelain": "", "push --porcelain -u origin feat": ""}}
		f := &fakeForge{url: "https://example.test/pull/12"}
		p := prPorts(g, f)
		p.Closes = func([]string, tracker.ClosingSource) (string, []string, error) {
			return "Closes #4\nCloses #9", nil, nil
		}
		if _, err := OpenPR(context.Background(), p, PRRequest{Branch: "feat", Title: "T", Body: tc.body, Items: []string{"F01", "F02"}}); err != nil {
			t.Fatal(err)
		}
		if f.spec.Body != tc.want {
			t.Errorf("%s: body = %q, want %q", tc.name, f.spec.Body, tc.want)
		}
	}
}
