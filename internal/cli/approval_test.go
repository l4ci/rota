package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/l4ci/rota/internal/gittest"
	"github.com/l4ci/rota/internal/proc"
	"github.com/l4ci/rota/internal/tracker"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

// seedEscalations writes the escalations list into .rota/workers.json, keeping
// whatever else the registry holds.
func seedEscalations(t *testing.T, root string, list ...map[string]any) {
	t.Helper()
	doc := registryDoc(t, root)
	doc["escalations"] = list
	b, _ := json.Marshal(doc)
	write(t, filepath.Join(root, ".rota", "workers.json"), string(b))
}

// escEntry is a merge approval request, under the title --escalate gives it.
func escEntry(id, kind string, n int, status, answer string) map[string]any {
	title := fmt.Sprintf("Merge approval: PR #%d", n)
	if kind == "issue" {
		title = fmt.Sprintf("Merge approval: w1 (w1/%d-x)", n)
	}
	e := map[string]any{"id": id, "kind": kind, "number": n, "title": title, "commentId": "1",
		"sentAt": "2026-10-03T09:00:00Z", "notified": false, "status": status}
	if status == "answered" {
		e["answer"] = map[string]any{"commentId": "2", "author": "maint", "body": answer, "seenAt": "2026-10-03T09:30:00Z"}
	}
	return e
}

func posts(f *fakeThread) int {
	n := 0
	for _, c := range f.calls {
		if strings.Contains(c, "-X POST") {
			n++
		}
	}
	return n
}

const prAllCfg = `{"forge": {"provider": "github"}, "issues": {"source": "github"}}`

// prMergeProject is an issue-mode project with ship.mergeApproval set, a fake
// forge for the PRs and a fake comment thread for the escalations.
func prMergeProject(t *testing.T, ship map[string]any) (string, *Deps, *a8Forge, *fakeThread) {
	t.Helper()
	f := a8Fixture()
	root, _ := a8Project(t, f)
	write(t, filepath.Join(root, ".rota", "config.json"), gateConfig(t, prAllCfg, "auto", ship))
	th := &fakeThread{}
	deps := useThread(t, th)
	deps.NewTracker = withTracker(t, f).NewTracker
	clock := time.Date(2026, 10, 3, 10, 0, 0, 0, time.UTC)
	useEscalation(deps, &escHost{}, "", &clock)
	return root, deps, f, th
}

// a8RunWith is a8Run with the given deps.
func a8RunWith(t *testing.T, deps *Deps, root string, args ...string) (int, map[string]any, string) {
	t.Helper()
	o := trRunWith(t, deps, root, "", append([]string{"--json"}, args...)...)
	env := envelope(t, o.stdout)
	data, _ := env["data"].(map[string]any)
	msg := ""
	if e, ok := env["error"].(map[string]any); ok {
		msg, _ = e["message"].(string)
	}
	return o.code, data, msg
}

func TestApprovalFlagsMutuallyExclusive(t *testing.T) {
	root, deps, f, th := prMergeProject(t, map[string]any{"mergeApproval": "all"})
	for _, args := range [][]string{
		{"--approval", "e1", "--escalate"},
		{"--approval", "e1", "--confirm", "--confirm-note", "yes"},
		{"--escalate", "--confirm", "--confirm-note", "yes"},
	} {
		code, _, msg := a8RunWith(t, deps, root, append([]string{"ship", "pr-merge", "10"}, args...)...)
		if code != 2 || !strings.Contains(msg, "mutually exclusive") || len(f.merged) != 0 || posts(th) != 0 || gateAudit(t, root) != nil {
			t.Errorf("%v: %d %s", args, code, msg)
		}
	}
	// the same on worker gate, before any other work
	if code, _, _ := rotaInWith(t, deps, t.TempDir(), "worker", "gate", "w1", "--base", "main", "--approval", "e1", "--escalate"); code != 2 {
		t.Errorf("worker gate: exit %d", code)
	}
}

func TestPRMergeApproval(t *testing.T) {
	root, deps, f, _ := prMergeProject(t, map[string]any{"mergeApproval": "all"})
	late := escEntry("e3", "pr", 10, "pending", "")
	late["deadline"] = "2026-10-03T09:59:00Z"
	seedEscalations(t, root,
		escEntry("e1", "pr", 10, "answered", "Approve.\nthanks"),
		escEntry("e2", "pr", 10, "pending", ""),
		late,
		escEntry("e4", "pr", 10, "answered", "no, hold it"),
		escEntry("e5", "pr", 11, "answered", "yes"),
		escEntry("e6", "issue", 10, "answered", "yes"),
	)
	refuse := func(id string, wantCode int) map[string]any {
		t.Helper()
		code, d, msg := a8RunWith(t, deps, root, "ship", "pr-merge", "10", "--approval", id)
		if code != wantCode || len(f.merged) != 0 || gateAudit(t, root) != nil {
			t.Fatalf("%s: %d %s merged %v audit %v", id, code, msg, f.merged, gateAudit(t, root))
		}
		return d
	}
	refuse("e9", 3)
	refuse("e5", 2)
	refuse("e6", 2)
	if d := refuse("e2", 4); d["blockedBy"] != "approval pending" || d["escalation"] != "e2" || d["status"] != "pending" || d["changed"] != false || d["pr"] != float64(10) {
		t.Errorf("pending: %v", d)
	}
	if d := refuse("e3", 4); d["blockedBy"] != "approval pending" || d["status"] != "timed-out" {
		t.Errorf("timed out: %v", d)
	}
	if d := refuse("e4", 4); d["blockedBy"] != "approval declined" || d["escalation"] != "e4" || d["answer"] != "no, hold it" || d["changed"] != false {
		t.Errorf("declined: %v", d)
	}
	code, _, msg := a8RunWith(t, deps, root, "ship", "pr-merge", "10", "--approval", "e1")
	if code != 0 || !reflect.DeepEqual(f.merged, []int{10}) {
		t.Fatalf("approved: %d %s merged %v", code, msg, f.merged)
	}
	a := gateAudit(t, root)
	if len(a) != 1 || a[0]["note"] != "Approve.\nthanks" || a[0]["escalation"] != "e1" || a[0]["gate"] != "merge-approval" || a[0]["verb"] != "ship pr-merge" || a[0]["target"] != "PR 10" {
		t.Fatalf("audit %v", a)
	}
}

func TestPRMergeEscalate(t *testing.T) {
	root, deps, f, th := prMergeProject(t, map[string]any{"mergeApproval": "all"})
	code, d, _ := a8RunWith(t, deps, root, "ship", "pr-merge", "10", "--escalate")
	e, _ := d["escalation"].(map[string]any)
	if code != 4 || d["blockedBy"] != "manual gate" || d["pr"] != float64(10) || e["id"] != "e1" || e["kind"] != "pr" || e["number"] != float64(10) || e["status"] != "pending" {
		t.Fatalf("first: %d %v", code, d)
	}
	if posts(th) != 1 || len(f.merged) != 0 {
		t.Fatalf("posts %d merged %v", posts(th), f.merged)
	}
	body := th.comments[0]["body"].(string)
	if !strings.Contains(body, "Merge approval: PR #10") || !strings.Contains(body, "`all`") ||
		!strings.Contains(body, "Reply `approve`, `approved`, `yes`, `lgtm` or `ship it` to merge. Any other reply holds the merge.") {
		t.Errorf("body: %s", body)
	}
	// a re-gate reuses the pending escalation and posts nothing
	code, d, _ = a8RunWith(t, deps, root, "ship", "pr-merge", "10", "--escalate")
	if e, _ := d["escalation"].(map[string]any); code != 4 || e["id"] != "e1" || posts(th) != 1 {
		t.Fatalf("second: %d %v posts %d", code, d, posts(th))
	}
	if gateAudit(t, root) != nil {
		t.Error("a refusal audited")
	}
}

// Another question on the PR is not the approval request: --escalate neither
// hands it out nor posts beside it, and its "yes" never merges.
func TestPRMergeOtherQuestionIsNotTheApproval(t *testing.T) {
	root, deps, f, th := prMergeProject(t, map[string]any{"mergeApproval": "all"})
	other := func(status string) {
		e := escEntry("e1", "pr", 10, status, "yes")
		e["title"] = "Drop the old flag?"
		seedEscalations(t, root, e)
	}
	refuse := func(status string) {
		t.Helper()
		code, _, msg := a8RunWith(t, deps, root, "ship", "pr-merge", "10", "--approval", "e1")
		if code != 2 || !strings.Contains(msg, "Drop the old flag?") || len(f.merged) != 0 || gateAudit(t, root) != nil {
			t.Errorf("%s question as approval: exit %d %q merged %v audit %v", status, code, msg, f.merged, gateAudit(t, root))
		}
	}
	other("pending")
	o := trRunWith(t, deps, root, "", "--json", "ship", "pr-merge", "10", "--escalate")
	d, _ := envelope(t, o.stdout)["data"].(map[string]any)
	if o.code != 4 || d["blockedBy"] != "manual gate" || d["escalation"] != nil || posts(th) != 0 ||
		!strings.Contains(o.stderr, "e1") || !strings.Contains(o.stderr, "Drop the old flag?") {
		t.Errorf("escalate beside another question: exit %d %v posts %d stderr %s", o.code, d, posts(th), o.stderr)
	}
	refuse("pending")
	other("answered")
	refuse("answered")
	// once the question is answered, --escalate asks for the merge itself
	code, d, _ := a8RunWith(t, deps, root, "ship", "pr-merge", "10", "--escalate")
	if e, _ := d["escalation"].(map[string]any); code != 4 || e["id"] != "e2" || e["title"] != "Merge approval: PR #10" || posts(th) != 1 {
		t.Errorf("escalate after the answer: %d %v posts %d", code, d, posts(th))
	}
}

func TestPRMergeEscalatePathsAndSendFailure(t *testing.T) {
	root, deps, f, th := prMergeProject(t, map[string]any{"mergeApproval": "paths", "mergeApprovalPaths": []any{"*.md"}})
	f.files = map[int][]string{10: {"src/a.go"}, 11: {"README.md"}}
	// not covered: both flags are accepted and do nothing
	if code, _, msg := a8RunWith(t, deps, root, "ship", "pr-merge", "10", "--approval", "e99"); code != 0 {
		t.Fatalf("approval, not covered: %d %s", code, msg)
	}
	if code, _, _ := a8RunWith(t, deps, root, "ship", "pr-merge", "12", "--escalate"); code != 0 || posts(th) != 0 || gateAudit(t, root) != nil {
		t.Fatalf("escalate, not covered: posts %d", posts(th))
	}
	code, d, _ := a8RunWith(t, deps, root, "ship", "pr-merge", "11", "--escalate")
	if code != 4 || posts(th) != 1 || d["escalation"] == nil {
		t.Fatalf("covered: %d %v", code, d)
	}
	if body := th.comments[0]["body"].(string); !strings.Contains(body, "`paths`") || !strings.Contains(body, "- README.md") {
		t.Errorf("body: %s", body)
	}
	// a send failure is a warning; the refusal stands without an escalation
	root2, deps2, _, th2 := prMergeProject(t, map[string]any{"mergeApproval": "all"})
	th2.notFound = true
	o := trRunWith(t, deps2, root2, "", "--json", "ship", "pr-merge", "10", "--escalate")
	env := envelope(t, o.stdout)
	d2, _ := env["data"].(map[string]any)
	if o.code != 4 || d2["blockedBy"] != "manual gate" || d2["escalation"] != nil || !strings.Contains(o.stderr, "approval request not sent") {
		t.Fatalf("send failure: %+v", o)
	}
}

// renameForge is a8Forge with PRFiles answered by the real GitHub adapter, over
// a gh that renames secret/key.go to public/key.go.
type renameForge struct {
	*a8Forge
	gh tracker.Adapter
}

func (f renameForge) PRFiles(ctx context.Context, pr int) ([]string, error) {
	return f.gh.PRFiles(ctx, pr)
}

func TestPRMergeApprovalRenameOutOfCoveredPath(t *testing.T) {
	root, deps, f, th := prMergeProject(t, map[string]any{"mergeApproval": "paths", "mergeApprovalPaths": []any{"secret/**"}})
	gh, err := tracker.New(context.Background(), tracker.Settings{Provider: "github"}, "", root,
		tracker.WithExec(func(_ context.Context, cmd proc.Cmd) (proc.Result, error) {
			if cmd.Args[0] == "api" {
				return proc.Result{Stdout: `[{"filename":"public/key.go","previous_filename":"secret/key.go"}]`}, nil
			}
			return proc.Result{Stdout: "public/key.go\n"}, nil
		}, func(string) (string, error) { return "/fake", nil }))
	if err != nil {
		t.Fatal(err)
	}
	deps.NewTracker = withTracker(t, renameForge{f, gh}).NewTracker
	code, d, msg := a8RunWith(t, deps, root, "ship", "pr-merge", "10", "--escalate")
	if code != 4 || len(f.merged) != 0 || posts(th) != 1 {
		t.Fatalf("exit %d %v %s merged %v posts %d", code, d, msg, f.merged, posts(th))
	}
	if body := th.comments[0]["body"].(string); !strings.Contains(body, "- secret/key.go") {
		t.Errorf("body: %s", body)
	}
}

func TestWorkerGateApprovalOnIssueThread(t *testing.T) {
	dir := workerProject(t, gateConfig(t, `{"test":{"full":["test -f feature.txt"]},"forge":{"provider":"github"},"issues":{"source":"github"}}`, "auto", map[string]any{"mergeApproval": "all"}))
	rotaInWith(t, testDeps(), dir, "worker", "pool", "init", "--slots", "1", "--base", "main")
	wt := filepath.Join(dir, ".worktrees", "w1")
	write(t, filepath.Join(wt, "feature.txt"), "f")
	gittest.Run(t, wt, "add", "feature.txt")
	gittest.Run(t, wt, "commit", "-q", "-m", "feature")
	th := &fakeThread{}
	// Gate outcome reports share this thread; count approval requests by their
	// marker rather than counting every POST on the issue.
	approvalPosts := func() int {
		n := 0
		for _, comment := range th.comments {
			if strings.Contains(comment["body"].(string), "<!-- rota:escalation ") {
				n++
			}
		}
		return n
	}
	deps := useThread(t, th)
	clock := time.Date(2026, 10, 3, 10, 0, 0, 0, time.UTC)
	useEscalation(deps, &escHost{}, "", &clock)
	merged := func() bool { _, err := os.Stat(filepath.Join(dir, "feature.txt")); return err == nil }
	run := func(args ...string) (int, map[string]any, string) {
		code, out, errOut := rotaInWith(t, deps, dir, append([]string{"--json", "worker", "gate", "w1", "--base", "main"}, args...)...)
		return code, data(t, out), errOut
	}

	// no PR and no issue number: no thread, exit 2
	if code, _, msg := run("--escalate"); code != 2 || !strings.Contains(msg, "approval thread") || approvalPosts() != 0 {
		t.Fatalf("no thread: %d %s", code, msg)
	}
	if code, _, _ := run("--approval", "e1"); code != 2 {
		t.Fatalf("no thread, approval: %d", code)
	}

	// give the slot an issue
	doc := registryDoc(t, dir)
	doc["slots"].([]any)[0].(map[string]any)["task"] = "7"
	b, _ := json.Marshal(doc)
	write(t, filepath.Join(dir, ".rota", "workers.json"), string(b))

	code, d, _ := run("--escalate")
	e, _ := d["escalation"].(map[string]any)
	if code != 4 || d["verdict"] != "approval-required" || d["blockedBy"] != "manual gate" || e["id"] != "e1" || e["kind"] != "issue" || e["number"] != float64(7) || e["slot"] != "w1" {
		t.Fatalf("escalate: %d %v", code, d)
	}
	if approvalPosts() != 1 || !slices.ContainsFunc(th.calls, func(call string) bool {
		return strings.Contains(call, "issues/7/comments") && strings.Contains(call, "<!-- rota:escalation ")
	}) || !strings.Contains(th.comments[0]["body"].(string), "Merge approval: w1 (") {
		t.Fatalf("post: %v", th.calls)
	}
	if code, d, _ := run("--escalate"); code != 4 || approvalPosts() != 1 || d["escalation"].(map[string]any)["id"] != "e1" {
		t.Fatalf("re-gate: %d %v posts %d", code, d, approvalPosts())
	}
	// pending: exit 4 in the worker gate shape
	code, d, _ = run("--approval", "e1")
	if code != 4 || d["verdict"] != "approval-required" || d["blockedBy"] != "approval pending" || d["escalation"] != "e1" || d["status"] != "pending" || d["slot"] != "w1" || merged() {
		t.Fatalf("pending: %d %v", code, d)
	}
	// declined
	doc = registryDoc(t, dir)
	esc := doc["escalations"].([]any)[0].(map[string]any)
	esc["status"], esc["answer"] = "answered", map[string]any{"commentId": "2", "author": "maint", "body": "not yet", "seenAt": "2026-10-03T10:01:00Z"}
	b, _ = json.Marshal(doc)
	write(t, filepath.Join(dir, ".rota", "workers.json"), string(b))
	code, d, _ = run("--approval", "e1")
	if code != 4 || d["blockedBy"] != "approval declined" || d["answer"] != "not yet" || merged() {
		t.Fatalf("declined: %d %v", code, d)
	}
	// approved
	esc["answer"].(map[string]any)["body"] = "LGTM, ship"
	b, _ = json.Marshal(doc)
	write(t, filepath.Join(dir, ".rota", "workers.json"), string(b))
	if code, d, msg := run("--approval", "e1"); code != 0 || !merged() {
		t.Fatalf("approved: %d %v %s", code, d, msg)
	}
	a := gateAudit(t, dir)
	if len(a) != 1 || a[0]["note"] != "LGTM, ship" || a[0]["escalation"] != "e1" || a[0]["verb"] != "worker gate" {
		t.Fatalf("audit %v", a)
	}
}
