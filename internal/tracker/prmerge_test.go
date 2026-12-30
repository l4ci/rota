package tracker

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestGitLabLockedMRIsUnconfirmedThroughForge(t *testing.T) {
	s := &scripted{answer: func(string, []string) (string, string, int) {
		return `{"source_branch":"w1","sha":"aaaa","target_branch":"main","state":"locked"}`, "", 0
	}}
	var forge Forge = newAdapter(t, "gitlab", s)
	ctx := context.Background()
	info, err := forge.PRView(ctx, 7)
	if err != nil || info.State != "OPEN" {
		t.Errorf("PRView = %+v, %v; want OPEN", info, err)
	}
	state, err := forge.PRState(ctx, 7)
	if err != nil || state != "open" {
		t.Errorf("PRState = %q, %v; want open", state, err)
	}
	sha, err := forge.PRMerge(ctx, 7, MergeOpts{})
	var unconfirmed *UnconfirmedError
	if sha != "" || !errors.As(err, &unconfirmed) {
		t.Fatalf("PRMerge = %q, %v; want no commit and UnconfirmedError", sha, err)
	}
	if unconfirmed.PR != 7 || unconfirmed.SHA != "" || !strings.Contains(err.Error(), "locked") {
		t.Errorf("unconfirmed merge = %+v; want MR 7, no commit and locked state", unconfirmed)
	}
}

// The gate's merge safety rule lives here, once for both forges: a merge
// pinned to the verified head carries that sha in the forge's own flag, an
// unpinned one carries none, and neither forge is left to schedule an
// auto-merge that reports success and merges nothing.
func TestPRRequestMergePinsTheVerifiedHead(t *testing.T) {
	const sha = "0123456789abcdef0123456789abcdef01234567"
	cases := []struct {
		provider, bin, pinFlag string
		autoMergeOff           bool
	}{
		{"github", "gh", "--match-head-commit", false},
		{"gitlab", "glab", "--sha", true},
	}
	for _, c := range cases {
		for _, o := range []MergeOpts{{}, {HeadSHA: sha}, {HeadSHA: sha, DeleteBranch: true}, {DeleteBranch: true}} {
			s := &scripted{answer: func(string, []string) (string, string, int) { return "", "", 0 }}
			if err := newAdapter(t, c.provider, s).PRRequestMerge(context.Background(), 7, o); err != nil {
				t.Fatalf("%s %+v: %v", c.provider, o, err)
			}
			if len(s.calls) != 1 || !strings.HasPrefix(s.calls[0], c.bin+" ") {
				t.Fatalf("%s %+v: calls %q, want one %s call", c.provider, o, s.calls, c.bin)
			}
			call := s.calls[0]
			if got := strings.Contains(call, c.pinFlag+" "+sha); got != (o.HeadSHA != "") {
				t.Errorf("%s %+v: pin present = %v in %q", c.provider, o, got, call)
			}
			if got := strings.Contains(call, "--delete-branch") || strings.Contains(call, "--remove-source-branch"); got != o.DeleteBranch {
				t.Errorf("%s %+v: delete-branch present = %v in %q", c.provider, o, got, call)
			}
			if c.autoMergeOff && !strings.Contains(call, "--auto-merge=false") {
				t.Errorf("%s: auto-merge must be off in %q", c.provider, call)
			}
		}
	}
}

// A refusal (a head that moved past the pin, branch protection) comes back as
// an error carrying the forge's words, not as a merge.
func TestPRRequestMergeRefusalIsAnError(t *testing.T) {
	for _, p := range []string{"github", "gitlab"} {
		s := &scripted{answer: func(string, []string) (string, string, int) { return "", "head commit does not match", 1 }}
		err := newAdapter(t, p, s).PRRequestMerge(context.Background(), 7, MergeOpts{HeadSHA: "abc"})
		if err == nil || !strings.Contains(err.Error(), "head commit does not match") {
			t.Errorf("%s: %v", p, err)
		}
	}
}

// PRView hands the gate one shape for both forges: OPEN, MERGED or CLOSED, and
// the merge sha (a GitLab squash commit stands in for a missing merge commit).
func TestPRViewNormalizesBothForges(t *testing.T) {
	gh := func(state, merge string) string {
		return `{"headRefName":"w1","headRefOid":"aaaa","baseRefName":"main","state":"` + state + `","title":"the title","body":"the body","mergeCommit":` + merge + `}`
	}
	cases := []struct {
		name, provider, out string
		want                PRInfo
	}{
		{"github open", "github", gh("OPEN", "null"), PRInfo{"w1", "aaaa", "main", "OPEN", "", "the title", "the body"}},
		{"github merged", "github", gh("MERGED", `{"oid":"mmmm"}`), PRInfo{"w1", "aaaa", "main", "MERGED", "mmmm", "the title", "the body"}},
		{"gitlab open", "gitlab", `{"source_branch":"w1","sha":"aaaa","target_branch":"main","state":"opened","title":"the title","description":"the body"}`,
			PRInfo{"w1", "aaaa", "main", "OPEN", "", "the title", "the body"}},
		{"gitlab merge commit", "gitlab", `{"source_branch":"w1","sha":"aaaa","target_branch":"main","state":"merged","title":"the title","description":"the body","merge_commit_sha":"mmmm","squash_commit_sha":"ssss"}`,
			PRInfo{"w1", "aaaa", "main", "MERGED", "mmmm", "the title", "the body"}},
		{"gitlab squash", "gitlab", `{"source_branch":"w1","sha":"aaaa","target_branch":"main","state":"merged","title":"the title","description":"the body","merge_commit_sha":null,"squash_commit_sha":"ssss"}`,
			PRInfo{"w1", "aaaa", "main", "MERGED", "ssss", "the title", "the body"}},
		{"gitlab fast-forward has no merge commit", "gitlab", `{"source_branch":"w1","sha":"aaaa","target_branch":"main","state":"merged","title":"the title","description":"the body"}`,
			PRInfo{"w1", "aaaa", "main", "MERGED", "", "the title", "the body"}},
		{"gitlab closed", "gitlab", `{"source_branch":"w1","sha":"aaaa","target_branch":"main","state":"closed","title":"the title","description":"the body"}`,
			PRInfo{"w1", "aaaa", "main", "CLOSED", "", "the title", "the body"}},
	}
	for _, c := range cases {
		s := &scripted{answer: func(string, []string) (string, string, int) { return c.out, "", 0 }}
		got, err := newAdapter(t, c.provider, s).PRView(context.Background(), 7)
		if err != nil || got != c.want {
			t.Errorf("%s: %+v, %v; want %+v", c.name, got, err, c.want)
		}
	}
	for _, p := range []string{"github", "gitlab"} {
		s := &scripted{answer: func(string, []string) (string, string, int) { return `{}`, "", 0 }}
		if _, err := newAdapter(t, p, s).PRView(context.Background(), 7); !IsKind(err, KindFailed) {
			t.Errorf("%s: an empty PR must fail, got %v", p, err)
		}
	}
}

// ClosingRefs reads what GitHub says merging the PR closes through GraphQL, and
// fails on a PR the forge does not know.
func TestGitHubClosingRefs(t *testing.T) {
	s := &scripted{answer: func(string, []string) (string, string, int) {
		return `{"data":{"repository":{"pullRequest":{"closingIssuesReferences":{"nodes":[{"number":5},{"number":9}]}}}}}`, "", 0
	}}
	nums, known, err := newAdapter(t, "github", s).(interface {
		ClosingRefs(context.Context, int) ([]int, bool, error)
	}).ClosingRefs(context.Background(), 7)
	if err != nil || !known || len(nums) != 2 || nums[0] != 5 || nums[1] != 9 {
		t.Errorf("got %v %v %v", nums, known, err)
	}
	// "Fixes other/repo#45" is a closing reference too, but 45 is not an issue here
	s = &scripted{answer: func(_ string, args []string) (string, string, int) {
		if strings.Count(strings.Join(args, " "), "nameWithOwner") != 2 {
			return `{"data":{"repository":{"pullRequest":{"closingIssuesReferences":{"nodes":[{"number":12},{"number":45}]}}}}}`, "", 0
		}
		return `{"data":{"repository":{"nameWithOwner":"o/r","pullRequest":{"closingIssuesReferences":{"nodes":[{"number":12,"repository":{"nameWithOwner":"o/r"}},{"number":45,"repository":{"nameWithOwner":"other/repo"}}]}}}}}`, "", 0
	}}
	nums, known, err = newAdapter(t, "github", s).(Forge).ClosingRefs(context.Background(), 7)
	if err != nil || !known || !slices.Equal(nums, []int{12}) {
		t.Errorf("with a cross-repository reference: got %v %v %v, want [12]", nums, known, err)
	}
	s = &scripted{answer: func(string, []string) (string, string, int) {
		return `{"data":{"repository":{"pullRequest":null}}}`, "", 0
	}}
	if _, _, err := newAdapter(t, "github", s).(interface {
		ClosingRefs(context.Context, int) ([]int, bool, error)
	}).ClosingRefs(context.Background(), 7); !IsKind(err, KindFailed) {
		t.Errorf("an unknown PR must fail, got %v", err)
	}
}

// Every Forge adapter declares ClosingRefs and PRSetBody (#3778): GitLab reports
// closing refs as unknown, never as a missing method, and rewrites a MR
// description through glab.
func TestForgeDeclaresClosingRefsAndPRSetBody(t *testing.T) {
	type declared interface {
		ClosingRefs(ctx context.Context, pr int) ([]int, bool, error)
		PRSetBody(ctx context.Context, pr int, body string) error
	}
	for _, p := range []string{"github", "gitlab"} {
		s := &scripted{answer: func(string, []string) (string, string, int) {
			return `{"data":{"repository":{"pullRequest":{"closingIssuesReferences":{"nodes":[]}}}}}`, "", 0
		}}
		d, ok := newAdapter(t, p, s).(declared)
		if !ok {
			t.Fatalf("%s adapter does not declare ClosingRefs and PRSetBody", p)
		}
		if p != "gitlab" {
			continue
		}
		nums, known, err := d.ClosingRefs(context.Background(), 7)
		if err != nil || known || len(nums) != 0 {
			t.Errorf("gitlab ClosingRefs = %v %v %v, want none, unknown, no error", nums, known, err)
		}
	}
}

// Exercise both forge wire formats with caching enabled: a read made before
// the merge is fully visible must not be reused by its confirmation poll.
func TestPRMergeWaitsForStateAndSHA(t *testing.T) {
	for _, tc := range []struct{ name, provider, first, second string }{
		{"github state lags its commit", "github", `{"state":"OPEN","mergeCommit":{"oid":"merged-sha"}}`, `{"state":"MERGED","mergeCommit":{"oid":"merged-sha"}}`},
		{"gitlab locked with commit", "gitlab", `{"state":"locked","merge_commit_sha":"merged-sha"}`, `{"state":"merged","merge_commit_sha":"merged-sha"}`},
		{"gitlab commit lags state", "gitlab", `{"state":"merged","merge_commit_sha":null}`, `{"state":"merged","merge_commit_sha":"merged-sha"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reads := 0
			var elapsed time.Duration
			s := &scripted{answer: func(_ string, args []string) (string, string, int) {
				if args[1] == "merge" {
					return "", "", 0
				}
				reads++
				if reads == 1 {
					return tc.first, "", 0
				}
				return tc.second, "", 0
			}}
			a, err := New(context.Background(), Settings{Provider: tc.provider}, "", t.TempDir(),
				WithExec(s.exec, func(string) (string, error) { return "/fake", nil }), WithReadCache(NewReadCache()),
				func(c *CLI) { c.Sleep = func(d time.Duration) { elapsed += d } })
			if err != nil {
				t.Fatal(err)
			}
			sha, err := a.PRMerge(context.Background(), 7, MergeOpts{HeadSHA: "verified-head"})
			if err != nil || sha != "merged-sha" {
				t.Fatalf("sha=%q err=%v", sha, err)
			}
			if reads != 2 || elapsed != 2*time.Second {
				t.Errorf("reads=%d elapsed=%v, want 2/2s", reads, elapsed)
			}
		})
	}
}
