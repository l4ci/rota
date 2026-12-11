package cli

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/l4ci/rota/internal/backlog"
	"github.com/l4ci/rota/internal/backlog/trackertest"
	"github.com/l4ci/rota/internal/tracker"
)

func TestItemCompleteKeepsChangedAfterDecisionFailure(t *testing.T) {
	root := gistProject(t)
	// A directory at the milestone path makes the later decision read fail.
	path := filepath.Join(root, ".rota", "milestones", "M01.md")
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(path, 0o755); err != nil {
		t.Fatal(err)
	}
	code, env, stderr := rotaRun(t, "--json", "-C", root, "item", "complete", "B02", "--commit", "abc", "--no-proof", "--gist", "use X")
	if code != ExitUnavailable || !strings.Contains(stderr, "is a directory") {
		t.Fatalf("exit = %d, stderr = %s, want milestone read failure (5)", code, stderr)
	}
	closed, err := os.ReadFile(filepath.Join(root, ".rota", "BACKLOG.md"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(closed), "~~**[B02]") {
		t.Fatalf("item did not close: %s", closed)
	}
	d := issueData(t, env)
	if issueGet(d, "id") != "B02" || issueGet(d, "changed") != true {
		t.Fatalf("completed write missing from envelope: %v", env)
	}
	if issueGet(d, "decisionLog") != nil {
		t.Fatalf("failed decision reported as logged: %v", env)
	}
}

func TestMilestonePutKeepsChangedAfterSyncFailure(t *testing.T) {
	root := trackerProject(t, issuesConfig)
	fake := msFixture()
	deps := withTracker(t, fake)
	const redraft = "New milestone goal."
	deps.NewTracker = func(context.Context, string, any) (backlog.Tracker, error) {
		if strings.Contains(issueByNumber(fake, 3).Body, redraft) {
			return nil, &tracker.Error{Kind: tracker.KindUnavailable, Message: "tracker offline after put"}
		}
		return fake, nil
	}
	body := strings.Replace(msTrackerBody, "Share it.", redraft, 1)
	code, env, stderr := rotaRunWith(t, deps, "--json", "-C", root, "milestone", "put", "M02", "--body-file", bodyFile(t, body))
	if code != ExitUnavailable || !strings.Contains(stderr, "tracker offline after put") {
		t.Fatalf("exit = %d, stderr = %s, want sync failure (5)", code, stderr)
	}
	if !strings.Contains(issueByNumber(fake, 3).Body, redraft) {
		t.Fatal("milestone body was not saved")
	}
	d := issueData(t, env)
	if issueGet(d, "id") != "M02" || issueGet(d, "changed") != true {
		t.Fatalf("completed write missing from envelope: %v", env)
	}
}

// statusReadFailure makes tracker reads unavailable once the status is saved.
type statusReadFailure struct{ *trackertest.MS }

func (f statusReadFailure) List(ctx context.Context, filter tracker.ListFilter) ([]tracker.Issue, error) {
	if strings.Contains(issueByNumber(f.MS, 3).Body, "status: active") {
		return nil, &tracker.Error{Kind: tracker.KindUnavailable, Message: "tracker offline after status"}
	}
	return f.MS.List(ctx, filter)
}

func TestMilestoneStatusKeepsChangedAfterIndexFailure(t *testing.T) {
	root := trackerProject(t, issuesConfig)
	fake := msFixture()
	deps := withTracker(t, statusReadFailure{fake})
	code, env, stderr := rotaRunWith(t, deps, "--json", "-C", root, "milestone", "status", "M02", "--to", "active")
	if code != ExitUnavailable || !strings.Contains(stderr, "tracker offline after status") {
		t.Fatalf("exit = %d, stderr = %s, want index failure (5)", code, stderr)
	}
	if !strings.Contains(issueByNumber(fake, 3).Body, "status: active") {
		t.Fatal("milestone status was not saved")
	}
	d := issueData(t, env)
	if issueGet(d, "id") != "M02" || issueGet(d, "status") != "active" || issueGet(d, "changed") != true {
		t.Fatalf("completed write missing from envelope: %v", env)
	}
}
