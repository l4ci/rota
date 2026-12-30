package cli

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"github.com/l4ci/rota/internal/gittest"
	"github.com/l4ci/rota/internal/tracker"
	"github.com/l4ci/rota/internal/verdict"
)

// A branch can have two open PRs (for example, against different bases). The
// report on the other PR must not clear the selected PR's blocking review.
func TestShipPRMergeUsesSelectedPRReport(t *testing.T) {
	backend := a8Fixture()
	backend.prs[0].SameRepository = true
	other := backend.prs[0]
	other.Number, other.Base = 20, "release"
	backend.prs = append([]tracker.PR{other}, backend.prs...)
	root, deps := a8Project(t, backend)
	head := "feedface00000000000000000000000000000001"
	fail := verdict.RenderReport(verdict.Record{Kind: verdict.ReviewSpec, Verdict: verdict.Fail, Sha: head, Summary: "selected PR failed"}, nil)
	pass := verdict.RenderReport(verdict.Record{Kind: verdict.ReviewSpec, Verdict: verdict.Pass, Sha: head}, nil)
	var reportPRs []int
	branchLookups := 0
	fake := &forge{answer: func(_ string, args []string) (string, string, int) {
		call := strings.Join(args, " ")
		switch {
		case strings.HasPrefix(call, "pr list "):
			branchLookups++
			return `[{"number":20,"headRefName":"feat/ten","isCrossRepository":false},{"number":10,"headRefName":"feat/ten","isCrossRepository":false}]`, "", 0
		case strings.HasPrefix(call, "pr view 10 "):
			return `{"headRefName":"feat/ten","headRefOid":"` + head + `","state":"OPEN"}`, "", 0
		case strings.Contains(call, "issues/10/comments"):
			reportPRs = append(reportPRs, 10)
			raw, _ := json.Marshal([]any{map[string]any{"id": 1, "body": fail, "user": map[string]string{"login": "reviewer"}}})
			return string(raw), "", 0
		case strings.Contains(call, "issues/20/comments"):
			reportPRs = append(reportPRs, 20)
			raw, _ := json.Marshal([]any{map[string]any{"id": 1, "body": pass, "user": map[string]string{"login": "reviewer"}}})
			return string(raw), "", 0
		case strings.HasPrefix(call, "api user"):
			return `{"login":"reviewer"}`, "", 0
		}
		return "[]", "", 0
	}}
	deps.TrackerOptions = useForge(t, fake).TrackerOptions
	out := trRunWith(t, deps, root, "", "ship", "pr-merge", "10", "--json")
	d := data(t, out.stdout)
	t.Logf("two open PRs: report PRs=%v; branch lookups=%d", reportPRs, branchLookups)
	if out.code != 4 || d["blockedBy"] != "verdict" || d["pr"] != float64(10) || len(backend.merged) != 0 {
		t.Fatalf("selected PR's FAIL must block: %+v data=%v report PRs=%v", out, d, reportPRs)
	}
	if branchLookups != 0 || len(reportPRs) != 1 || reportPRs[0] != 10 {
		t.Fatalf("approval must recover only selected PR without branch lookup: PRs=%v lookups=%d", reportPRs, branchLookups)
	}
}

// The first tracker read pins the old head. A later forge read would see the
// pushed head's PASS; approval must still reject the pinned head's FAIL.
func TestShipPRMergeKeepsPinnedVerdictHead(t *testing.T) {
	backend := a8Fixture()
	backend.prs[0].SameRepository = true
	root, deps := a8Project(t, backend)
	write(t, filepath.Join(root, ".rota", "config.json"), `{"forge":{"provider":"github"},"issues":{"source":"github"},"ship":{"mergeApproval":"all"}}`)
	pinned := "feedface00000000000000000000000000000001"
	moved := "abcdef1234567000000000000000000000000000"
	fail := verdict.RenderReport(verdict.Record{Kind: verdict.ReviewSpec, Verdict: verdict.Fail, Sha: pinned, Summary: "pinned head failed"}, nil)
	pass := verdict.RenderReport(verdict.Record{Kind: verdict.ReviewSpec, Verdict: verdict.Pass, Sha: moved}, nil)
	headReads := 0
	fake := &forge{answer: func(_ string, args []string) (string, string, int) {
		call := strings.Join(args, " ")
		switch {
		case strings.HasPrefix(call, "pr list "):
			return `[{"number":10,"headRefName":"feat/ten","isCrossRepository":false}]`, "", 0
		case strings.HasPrefix(call, "pr view 10 "):
			headReads++
			return `{"headRefName":"feat/ten","headRefOid":"` + moved + `","state":"OPEN"}`, "", 0
		case strings.Contains(call, "issues/10/comments"):
			raw, _ := json.Marshal([]any{
				map[string]any{"id": 1, "body": fail, "user": map[string]string{"login": "reviewer"}},
				map[string]any{"id": 2, "body": pass, "user": map[string]string{"login": "reviewer"}},
			})
			return string(raw), "", 0
		case strings.HasPrefix(call, "api user"):
			return `{"login":"reviewer"}`, "", 0
		}
		return "[]", "", 0
	}}
	deps.TrackerOptions = useForge(t, fake).TrackerOptions
	out := trRunWith(t, deps, root, "", "ship", "pr-merge", "10", "--confirm", "--confirm-note", "approved", "--json")
	d := data(t, out.stdout)
	t.Logf("head reads after pin=%d; merge calls=%d; approval audit rows=%d", headReads, len(backend.merged), len(gateAudit(t, root)))
	if out.code != 4 || d["blockedBy"] != "verdict" || d["sha"] != pinned || d["stale"] != false || len(backend.merged) != 0 || len(gateAudit(t, root)) != 0 {
		t.Fatalf("new head's PASS must not bypass pinned FAIL or write approval: %+v data=%v", out, d)
	}
	if headReads != 0 {
		t.Fatalf("verdict check re-read the head instead of using the pin: %d reads", headReads)
	}
}

func TestShipPRMergeForkDoesNotRecoverReports(t *testing.T) {
	backend := a8Fixture()
	// False covers both a confirmed fork and missing ownership metadata.
	backend.prs[0].SameRepository = false
	root, deps := a8Project(t, backend)
	fake := &forge{answer: func(_ string, args []string) (string, string, int) {
		t.Errorf("fork merge tried recovering reports: %v", args)
		return "[]", "", 0
	}}
	deps.TrackerOptions = useForge(t, fake).TrackerOptions
	code, _, msg := a8RunWith(t, deps, root, "ship", "pr-merge", "10", "--items", "F1")
	if code != 0 || len(backend.merged) != 1 {
		t.Fatalf("fork with explicit items: exit %d: %s; merged=%v", code, msg, backend.merged)
	}
}

func TestShipPRMergeRecoversUmbrellaPRVerdict(t *testing.T) {
	root := newRepo(t, t.TempDir(), "umbrella", "main")
	write(t, filepath.Join(root, ".rota", "config.json"), `{"forge":{"provider":"github"},"issues":{"source":"github","homeRepo":"web"}}`)
	write(t, filepath.Join(root, ".rota", "repos.json"), `{"repos":[{"name":"web","path":"web"}]}`)
	web := newRepo(t, root, "web", "main")
	backend := a8Fixture()
	backend.prs[0].SameRepository = true
	deps := withTracker(t, backend)
	head := "feedface00000000000000000000000000000001"
	report := verdict.RenderReport(verdict.Record{Kind: verdict.ReviewSpec, Verdict: verdict.Fail, Sha: head}, nil)
	fake := &forge{answer: func(_ string, args []string) (string, string, int) {
		call := strings.Join(args, " ")
		switch {
		case strings.Contains(call, "issues/10/comments"):
			raw, _ := json.Marshal([]any{map[string]any{"id": 1, "body": report, "user": map[string]string{"login": "reviewer"}}})
			return string(raw), "", 0
		case strings.HasPrefix(call, "api user"):
			return `{"login":"reviewer"}`, "", 0
		}
		t.Errorf("unexpected recovery read: %s", call)
		return "[]", "", 0
	}}
	deps.TrackerOptions = useForge(t, fake).TrackerOptions
	code, d, msg := a8RunWith(t, deps, root, "ship", "pr-merge", "10", "--repo", "web", "--items", "web:1")
	if code != 4 || d["blockedBy"] != "verdict" || len(backend.merged) != 0 {
		t.Fatalf("umbrella selected PR FAIL: exit %d data=%v %s", code, d, msg)
	}
	for _, dir := range fake.dirs {
		if dir != web {
			t.Errorf("recovery read %q, want sub-repository %q", dir, web)
		}
	}
	store := verdict.Load(root)
	if len(store.Branches["web:feat/ten"]) != 1 || len(store.Branches["feat/ten"]) != 0 {
		t.Fatalf("recovered into wrong repository key: %+v", store.Branches)
	}
}

// A GitLab fast-forward has no merge commit, so ship pr-merge confirms it on
// the remote that ship pr pushed to: git.remote, not origin.
func TestShipPRMergeConfirmsFastForwardOnGitRemote(t *testing.T) {
	const head = "feedface00000000000000000000000000000001"
	run := func(t *testing.T, remote string) (trOut, *forge) {
		root := newRepo(t, t.TempDir(), "proj", "main")
		write(t, filepath.Join(root, ".rota", "config.json"), `{"forge":{"provider":"gitlab"},"issues":{"source":"gitlab"},"git":{"remote":"`+remote+`"}}`)
		f := &forge{}
		f.answer = func(name string, args []string) (string, string, int) {
			call := name + " " + strings.Join(args, " ")
			switch {
			case strings.HasPrefix(call, "glab mr list"):
				return `[{"iid":34,"source_branch":"feat/x","target_branch":"main","source_project_id":1,"target_project_id":2}]`, "", 0
			case strings.HasPrefix(call, "glab api projects/:id/merge_requests/34"):
				return `{"source_branch":"feat/x","sha":"` + head + `","target_branch":"main","state":"opened"}`, "", 0
			case strings.HasPrefix(call, "glab mr merge 34"), call == "git fetch -q upstream",
				call == "git merge-base --is-ancestor "+head+" upstream/main":
				return "", "", 0
			case strings.HasPrefix(call, "glab mr view 34"):
				return `{"state":"merged","sha":"` + head + `","target_branch":"main","merge_commit_sha":null,"squash_commit_sha":null}`, "", 0
			}
			return "", "unexpected call: " + call, 1
		}
		return trRunWith(t, useForge(t, f), root, "", "ship", "pr-merge", "34", "--json"), f
	}
	t.Run("upstream", func(t *testing.T) {
		out, f := run(t, "upstream")
		if out.code != 0 || data(t, out.stdout)["sha"] != "feedfac" {
			t.Fatalf("landed merge not confirmed: %+v\ncalls: %q", out, f.calls)
		}
	})
	t.Run("invalid", func(t *testing.T) {
		out, f := run(t, "bad remote")
		if out.code != 4 || !strings.Contains(out.stderr, "git.remote") {
			t.Errorf("invalid git.remote: %+v, want exit 4 naming the key", out)
		}
		for _, call := range f.calls {
			if strings.HasPrefix(call, "glab mr merge") {
				t.Errorf("merged with an invalid git.remote: %q", call)
			}
		}
	})
}

func TestShipLandingRejectsConcernsHold(t *testing.T) {
	t.Setenv("ROTA_SLOT", "")
	t.Run("merge", func(t *testing.T) {
		root := shipFixture(t, "")
		shipBranchOf(t, root, "feat/held", [3]string{"held.txt", "add held work", ""})
		before := gittest.Run(t, root, "rev-parse", "main")
		head := gittest.Run(t, root, "rev-parse", "feat/held")
		if _, err := verdict.AddBranch(root, "feat/held", verdict.Record{Kind: verdict.ReviewSpec, Verdict: verdict.Concerns, Sha: head, Hold: true}); err != nil {
			t.Fatal(err)
		}
		got := trRun(t, root, "merge held", "ship", "merge", "feat/held", "--body-file", "-", "--confirm", "--confirm-note", "approved", "--json")
		if got.code != 4 || data(t, got.stdout)["blockedBy"] != "verdict" || !strings.Contains(got.stderr, "hold") || gittest.Run(t, root, "rev-parse", "main") != before {
			t.Fatalf("held merge: %+v", got)
		}
	})
	t.Run("pr-merge", func(t *testing.T) {
		f := a8Fixture()
		root, deps := a8Project(t, f)
		if _, err := verdict.AddBranch(root, f.prs[0].Branch, verdict.Record{Kind: verdict.ReviewSpec, Verdict: verdict.Concerns, Sha: "aaaaaaa", Hold: true}); err != nil {
			t.Fatal(err)
		}
		got := trRunWith(t, deps, root, "", "ship", "pr-merge", "10", "--json")
		if got.code != 4 || data(t, got.stdout)["blockedBy"] != "verdict" || !strings.Contains(got.stderr, "hold") || len(f.merged) != 0 {
			t.Fatalf("held PR merge: %+v merged=%v", got, f.merged)
		}
	})
}
