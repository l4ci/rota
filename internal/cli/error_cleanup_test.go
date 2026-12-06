package cli

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/l4ci/rota/internal/backlog"
	"github.com/l4ci/rota/internal/backlog/trackertest"
	"github.com/l4ci/rota/internal/migrate"
	"github.com/l4ci/rota/internal/proc"
	"github.com/l4ci/rota/internal/tracker"
	"github.com/l4ci/rota/internal/worker"
)

// A multi-label change that stops part way names the labels already applied
// (#4694).
func TestIssuesLabelPartialFailureNamesApplied(t *testing.T) {
	origin := "https://github.com/o/r.git"
	root := issuesRepo(t, origin)
	deps := testDeps()
	deps.TrackerOptions = []tracker.Option{tracker.WithExec(func(_ context.Context, cmd proc.Cmd) (proc.Result, error) {
		line := strings.Join(cmd.Args, " ")
		switch {
		case strings.HasPrefix(line, "label list"):
			return proc.Result{Stdout: `[{"name": "first"}, {"name": "second"}]`}, nil
		case strings.Contains(line, "second"):
			return proc.Result{ExitCode: 1, Stderr: "boom"}, nil
		case strings.HasPrefix(line, "issue view"), strings.HasPrefix(line, "api repos/{owner}/{repo}/issues/3"):
			return proc.Result{Stdout: `{"labels": [{"name": "first"}]}`}, nil
		}
		return proc.Result{}, nil
	}, func(n string) (string, error) { return "/fake/" + n, nil }), tracker.WithGit(originGit(origin))}
	code, env, stderr := rotaRunWith(t, deps, "--json", "-C", root, "issues", "label", "3", "--add", "first", "--add", "second")
	msg, _ := get(env, "error", "message").(string)
	if code != ExitUnavailable || !strings.Contains(msg, "boom") || !strings.Contains(msg, "already applied: add first on #3") {
		t.Errorf("exit %d, message %q: %s", code, msg, stderr)
	}
}

// A canceled tracker call under an issues verb is an interrupt, not a rota
// mistake (#4694).
func TestIssuesInterrupted(t *testing.T) {
	canceled := &tracker.Error{Kind: tracker.KindInternal, Message: "gh interrupted", Cause: context.Canceled}
	if e := asError(issuesErr(canceled)); e.Exit != ExitInterrupted {
		t.Errorf("issues verbs: exit %d, want %d (%s)", e.Exit, ExitInterrupted, e.Message)
	}
	_, err := migrateIssuesFail(&migrate.Result{Total: 1}, canceled)
	if e := asError(err); e.Exit != ExitInterrupted || e.Message != "interrupted; 0 of 1 migrated" {
		t.Errorf("migrate issues: exit %d, %q", e.Exit, e.Message)
	}
}

// A relay whose body file is missing is the caller's path, as without --relay
// (#4694).
func TestWorkerRelayMissingBodyFile(t *testing.T) {
	dir := workerProject(t, `{}`)
	missing := filepath.Join(t.TempDir(), "missing")
	code, out, errOut := rotaIn(t, dir, "worker", "dispatch", "joy", "--relay", "--body-file", missing)
	if code != ExitResolution || !strings.Contains(errOut, "cannot read --body-file: no such file or directory: "+missing) || strings.Contains(errOut, "bug in rota") {
		t.Errorf("exit %d: %s %s", code, out, errOut)
	}
}

// A relay body file that exists but cannot be read reports the cause, not
// "not found" (#4904). A directory fails the same way for any user.
func TestWorkerRelayUnreadableBodyFile(t *testing.T) {
	dir := workerProject(t, `{}`)
	unreadable := t.TempDir()
	code, out, errOut := rotaIn(t, dir, "worker", "dispatch", "joy", "--relay", "--body-file", unreadable)
	if code != ExitResolution || strings.Contains(errOut, "not found") || !strings.Contains(errOut, "cannot read --body-file: ") || !strings.Contains(errOut, unreadable) {
		t.Errorf("exit %d: %s %s", code, out, errOut)
	}
}

// A recovery dispatch (a --task for the slot's own claimed task) reports the
// cause of an unreadable notes file too (#4904).
func TestWorkerRecoveryUnreadableBodyFile(t *testing.T) {
	dir := workerProject(t, `{}`)
	reg := `{"slots":[{"name":"joy","kind":"claude","task":"7","claimId":"c1"}]}`
	if err := os.WriteFile(filepath.Join(dir, ".rota", "workers.json"), []byte(reg), 0o644); err != nil {
		t.Fatal(err)
	}
	unreadable := t.TempDir()
	code, out, errOut := rotaIn(t, dir, "worker", "dispatch", "joy", "--task", "7", "--body-file", unreadable)
	if code != ExitResolution || strings.Contains(errOut, "not found") || !strings.Contains(errOut, "cannot read --body-file: ") || !strings.Contains(errOut, unreadable) {
		t.Errorf("exit %d: %s %s", code, out, errOut)
	}
}

// A batch failure whose own text is the message names the failed record once
// (#4694).
func TestItemCreateBatchNamesInvalidRecordOnce(t *testing.T) {
	ins := []backlog.CreateInput{{Kind: "tasks", Title: "First filed record"}, {Kind: "tasks", Title: "Second fails here"}}
	_, err := fileBatch(&failSecond{err: fmt.Errorf("%w: bad tag", backlog.ErrInvalid)}, ins)
	e := asError(err)
	if n := strings.Count(e.Message, "record 2"); e.Exit != ExitUsage || n != 1 || !strings.Contains(e.Message, "T01") || !strings.Contains(e.Message, "bad tag") {
		t.Errorf("exit %d, record named %d times: %q", e.Exit, n, e.Message)
	}
}

// Reopening by a letter reference restarts the clock kept under the canonical
// id (#4694).
func TestItemReopenByLetterClearsClock(t *testing.T) {
	root := trackerProject(t, issuesConfig)
	fx := issueFixture()
	deps := withTracker(t, &trackertest.Fake{Issues: fx.Issues})
	if err := worker.RecordItemStart(root, "9", time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)); err != nil {
		t.Fatal(err)
	}
	code, env, stderr := rotaRunWith(t, deps, "--json", "-C", root, "item", "reopen", "B9")
	if code != 0 {
		t.Fatalf("exit %d: %v %s", code, env, stderr)
	}
	reg, err := worker.LoadRegistry(root)
	if err != nil {
		t.Fatal(err)
	}
	if at, ok := reg.ItemStart("9"); ok {
		t.Errorf("item clock kept: %s", at)
	}
}
