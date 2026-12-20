package cli

import (
	"context"
	"fmt"
	"github.com/l4ci/rota/internal/landing"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/l4ci/rota/internal/backlog"
	"github.com/l4ci/rota/internal/git"
	"github.com/l4ci/rota/internal/gittest"
	"github.com/l4ci/rota/internal/postgate"
	"github.com/l4ci/rota/internal/proc"
	"github.com/l4ci/rota/internal/tracker"
	"github.com/l4ci/rota/internal/worker"
)

type reportTrainRunner struct {
	postgate.Runner
	cancel context.CancelFunc
}

func (r reportTrainRunner) Train(context.Context, string, postgate.TrainOpts) (postgate.TrainResult, error) {
	r.cancel()
	return postgate.TrainResult{Verdict: landing.GateCancelled, SHA: "abcdef0", Members: []landing.TrainMember{{Target: "kit", Branch: "nia/7-report", PR: "https://github.com/fake/repo/pull/20", Landed: true, MergeCommit: "abcdef0"}}}, nil
}

type reportBook struct {
	postgate.Book
	cleared []string
}

func (*reportBook) Targets(string, []string) (map[string]postgate.GateTarget, error) {
	return map[string]postgate.GateTarget{"kit": {Name: "kit", Issue: "7"}}, nil
}
func (*reportBook) Remote(context.Context, string) (string, bool) { return "origin", true }
func (b *reportBook) ClearItemStart(_, issue string) error {
	b.cleared = append(b.cleared, "start:"+issue)
	return nil
}
func (b *reportBook) ClearBestOf(_, issue string) error {
	b.cleared = append(b.cleared, "bestof:"+issue)
	return nil
}
func (b *reportBook) ClearBounces(_, issue string) error {
	b.cleared = append(b.cleared, "bounces:"+issue)
	return nil
}
func (b *reportBook) ReleaseSlice(_, issue, slot string) error {
	b.cleared = append(b.cleared, "release:"+issue+"@"+slot)
	return nil
}

func reportTransportFixture(t *testing.T, observe func(context.Context)) (*Ctx, map[string]string) {
	t.Helper()
	dir := verdictRepo(t)
	write(t, filepath.Join(dir, ".rota", "config.json"), `{"issues":{"source":"github"},"forge":{"provider":"github"}}`)
	gittest.Run(t, dir, "branch", "-m", "nia/7-report")
	gittest.Run(t, dir, "commit", "-q", "--allow-empty", "-m", "Closes #8")
	posts := map[string]string{}
	d := testDeps()
	d.Getwd = func() (string, error) { return dir, nil }
	runGit := d.Git
	d.Git = func(ctx context.Context, dir string, args ...string) (git.Result, error) {
		observe(ctx)
		return runGit(ctx, dir, args...)
	}
	newTracker := d.NewTracker
	d.NewTracker = func(ctx context.Context, root string, cfg any) (backlog.Tracker, error) {
		observe(ctx)
		return newTracker(ctx, root, cfg)
	}
	d.TrackerOptions = []tracker.Option{tracker.WithExec(func(ctx context.Context, cmd proc.Cmd) (proc.Result, error) {
		observe(ctx)
		if err := ctx.Err(); err != nil {
			return proc.Result{}, err
		}
		call := strings.Join(cmd.Args, " ")
		switch {
		case strings.HasPrefix(call, "pr view 20 "):
			return proc.Result{Stdout: `{"headRefName":"nia/7-report","body":"Closes #7"}`}, nil
		case strings.HasPrefix(call, "api user"):
			return proc.Result{Stdout: `{"login":"rota-user"}`}, nil
		case strings.Contains(call, "-X POST"):
			for _, arg := range cmd.Args {
				if body, ok := strings.CutPrefix(arg, "body="); ok {
					posts[cmd.Args[3]] = body
				}
			}
			return proc.Result{Stdout: `{"id":1}`}, nil
		case strings.Contains(call, "/comments"):
			return proc.Result{Stdout: `[]`}, nil
		default:
			t.Fatalf("unexpected forge call: %s", call)
			return proc.Result{}, nil
		}
	}, func(name string) (string, error) { return "/fake/" + name, nil })}
	return &Ctx{Deps: d}, posts
}

func TestCancelledTrainDeliversProductionReports(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	c, posts := reportTransportFixture(t, func(context.Context) {})
	c.ctx = ctx
	dir, _ := c.Deps.Getwd()
	book := &reportBook{}
	e := postgate.Env{Runner: reportTrainRunner{cancel: cancel}, Book: book, Git: c.Deps.Git, Report: gateReportTransport(c)}
	run := e.Run(ctx, dir, postgate.Request{Train: &postgate.TrainOpts{Targets: []string{"kit"}}}).Train
	t.Logf("delivered reports: PR=%t item7=%t item8=%t", posts["repos/{owner}/{repo}/issues/20/comments"] != "", posts["repos/{owner}/{repo}/issues/7/comments"] != "", posts["repos/{owner}/{repo}/issues/8/comments"] != "")
	if run.Err != nil || len(run.Warnings) != 0 || run.Result.Verdict != landing.GateCancelled {
		t.Fatalf("cancelled train: %+v", run)
	}
	for _, target := range []string{"20"} {
		if body := posts["repos/{owner}/{repo}/issues/"+target+"/comments"]; !strings.Contains(body, "Outcome: **pass**") || !strings.Contains(body, "sha=abcdef0") {
			t.Errorf("target %s missing landed-member report: %q", target, body)
		}
	}
	if len(posts) != 1 {
		t.Fatalf("PR report leaked to items: %v", posts)
	}
	if got := strings.Join(book.cleared, ","); got != "start:7,bestof:7,bounces:7,release:7@kit" {
		t.Errorf("bookkeeping = %s", got)
	}
	if c.Context() != ctx || ctx.Err() != context.Canceled {
		t.Fatal("reporting replaced the shared invocation context")
	}
}

func TestGateReportTransportPreservesSuppliedContext(t *testing.T) {
	type contextKey struct{}
	for _, state := range []string{"live", "cancelled", "deadline exceeded"} {
		t.Run(state, func(t *testing.T) {
			// The supplied deadline must win over the forge's two-minute cap.
			deadline := time.Now().Add(time.Minute)
			if state == "deadline exceeded" {
				deadline = time.Now().Add(-time.Hour)
			}
			ctx, cancel := context.WithDeadline(context.WithValue(context.Background(), contextKey{}, "report"), deadline)
			defer cancel()
			if state == "cancelled" {
				cancel()
			}
			seen := 0
			c, posts := reportTransportFixture(t, func(got context.Context) {
				seen++
				gotDeadline, ok := got.Deadline()
				if got.Value(contextKey{}) != "report" || !ok || !gotDeadline.Equal(deadline) || got.Err() != ctx.Err() {
					t.Errorf("external adapter lost supplied context: value=%v deadline=%v err=%v", got.Value(contextKey{}), gotDeadline, got.Err())
				}
			})
			invocation, cancelInvocation := context.WithCancel(context.Background())
			cancelInvocation()
			c.ctx = invocation
			dir, _ := c.Deps.Getwd()
			err := gateReportTransport(c)(ctx, dir, postgate.Report{Gate: landing.GateResult{Branch: "nia/7-report", PR: "https://github.com/fake/repo/pull/20", Issue: "7"}, Ref: "nia/7-report", Body: "<!-- rota:report gate sha=abcdef0 -->\nreport\n"})
			if seen == 0 {
				t.Fatal("no external adapter exercised")
			}
			if state == "live" {
				if err != nil || len(posts) != 1 {
					t.Fatalf("live report: err=%v posts=%v", err, posts)
				}
			} else if err == nil || !strings.Contains(err.Error(), ctx.Err().Error()) || len(posts) != 0 {
				t.Fatalf("stopped report: err=%v posts=%v", err, posts)
			}
			if c.Context() != invocation || invocation.Err() != context.Canceled {
				t.Fatal("reporting replaced the shared invocation context")
			}
		})
	}
}

// Exercise the verb's shared runGate path: a refusal returns before post-gate
// bookkeeping, but still needs the same durable report as a successful merge.
func TestGateReportFileOutcomes(t *testing.T) {
	for _, tc := range []struct {
		name, checks, verdict string
		checkOnly             bool
		code                  int
	}{
		{name: "merged", checks: `["test -f feature.txt"]`, verdict: landing.GatePass},
		{name: "refused", checks: `[]`, verdict: landing.GateNoVerify, code: 4},
		{name: "check only", checks: `["test -f feature.txt"]`, verdict: landing.GateFresh, checkOnly: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := workerProject(t, fmt.Sprintf(`{"ship":{"review":"none"},"test":{"full":%s}}`, tc.checks))
			write(t, filepath.Join(dir, ".rota", "BACKLOG.md"), "# TODO\n\n## Tasks\n\n- **[T01] [Minor] Report target.** Evidence\n\n## Completed\n")
			const original = "## Problem\n\nThe gate report must be durable.\n"
			write(t, filepath.Join(dir, ".rota", "tasks", "T01.md"), original)
			if code, _, errs := rotaIn(t, dir, "worker", "pool", "init", "--slots", "1", "--base", "main"); code != 0 {
				t.Fatalf("pool: %d %s", code, errs)
			}
			if _, err := worker.UpdateSlot(dir, "w1", func(s *worker.Slot) { s.SetTask("T01") }); err != nil {
				t.Fatal(err)
			}
			wt := filepath.Join(dir, ".worktrees", "w1")
			write(t, filepath.Join(wt, "feature.txt"), "feature\n")
			gittest.Run(t, wt, "add", "feature.txt")
			gittest.Run(t, wt, "commit", "-q", "-m", "Implement [T01]")
			head := gittest.Run(t, wt, "rev-parse", "--short", "HEAD")
			args := []string{"worker", "gate", "w1", "--base", "main", "--no-assign-check", "--json"}
			if tc.checkOnly {
				args = append(args, "--check-only")
			}
			code, out, errs := rotaIn(t, dir, args...)
			d := data(t, out)
			if code != tc.code || d["verdict"] != tc.verdict {
				t.Fatalf("gate: %d %s %s", code, out, errs)
			}
			text := readTask(t, dir, "T01")
			if tc.checkOnly {
				if text != original {
					t.Fatalf("check-only wrote a report:\n%s", text)
				}
				return
			}
			sha, _ := d["sha"].(string)
			if sha == "" {
				sha = strings.TrimSpace(string(head))
			}
			marker := "<!-- rota:report gate sha=" + sha + " -->"
			t.Logf("gate %s report blocks=%d", tc.verdict, strings.Count(text, marker))
			if strings.Count(text, marker) != 1 || !strings.Contains(text, "## Reports\n") || !strings.Contains(text, "Outcome: **"+tc.verdict+"**") {
				t.Fatalf("gate did not leave one marked outcome report:\n%s", text)
			}
			if tc.verdict == landing.GatePass {
				if !strings.Contains(text, "`test -f feature.txt`") {
					t.Fatalf("merge report omitted the check that ran:\n%s", text)
				}
				if _, err := os.Stat(filepath.Join(dir, "feature.txt")); err != nil {
					t.Fatal("gate reported pass without merging the feature")
				}
			} else if !strings.Contains(text, "### Refusal\n") || !strings.Contains(text, "test.full is empty") {
				t.Fatalf("refusal report omitted the reason:\n%s", text)
			}
		})
	}
}
