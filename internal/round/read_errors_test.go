package round

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/l4ci/rota/internal/backlog"
	"github.com/l4ci/rota/internal/git"
	"github.com/l4ci/rota/internal/roundcfg"
	"github.com/l4ci/rota/internal/worker"
)

// A read that fails must show in what it feeds, not read as empty data (#5612).

// A brief whose issue text cannot be read says so, in place of the sections.
func TestBriefSectionsSayWhenTheIssueIsUnreadable(t *testing.T) {
	be := &fakeRemote{detailErr: errors.New("forge offline")}
	for name, got := range map[string]string{
		"out of scope": outOfScope(be, "#9"),
		"touches":      touches(be, "#9"),
		"acceptance":   sectionText(be, "#9", "Acceptance"),
	} {
		if !strings.Contains(got, "unreadable") || !strings.Contains(got, "forge offline") {
			t.Errorf("%s = %q, want a note that the issue was unreadable", name, got)
		}
	}
}

// A deferred finding whose body cannot be read is held, not released.
func TestDeferredHoldFailsClosedOnUnreadableBody(t *testing.T) {
	be := &fakeRemote{detailErr: errors.New("forge offline")}
	it := backlog.Item{ID: "9"}
	it.Fields.Related = "PR #7"
	got := holds{}.of(be, it, map[int]bool{7: true})
	if len(got) != 1 || got[0].OK || !strings.Contains(strings.Join(got[0].Detail, " "), "forge offline") {
		t.Fatalf("holds = %+v, want one failing hold naming the read error", got)
	}
}

// An unreadable comment thread is a read error, not a missing finding.
func TestAcceptResearchReportsUnreadableComments(t *testing.T) {
	f := newMoveFx(t)
	f.researchDone(t, true, false)
	f.be.commentsErr = errors.New("forge offline")
	_, err := f.accept("12", func(in *AcceptInput) { in.Gist = "g" })
	var blocked *BlockedError
	if err == nil || errors.As(err, &blocked) || !strings.Contains(err.Error(), "forge offline") || f.be.items["12"].Closed {
		t.Fatalf("err = %v, want the read error and no close", err)
	}
}

// A for-each-ref failure is a warning, not an empty list of branches.
func TestUnregisteredBranchesWarnWhenRefsUnreadable(t *testing.T) {
	root, e, _ := unregFixture(t, "codex/612-thing")
	run := e.Git
	e.Git = func(ctx context.Context, dir string, args ...string) (git.Result, error) {
		if len(args) > 0 && args[0] == "for-each-ref" {
			return git.Result{}, errors.New("refs unreadable")
		}
		return run(ctx, dir, args...)
	}
	out, err := e.Reconcile(bg, root, false)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.Join(out.Report.Warnings, "\n"), "refs unreadable") {
		t.Fatalf("warnings = %v, want the for-each-ref failure", out.Report.Warnings)
	}
}

// A PRView failure on a queued record is a warning, as a PRState one is.
func TestQueuedFindingsWarnWhenPRViewFails(t *testing.T) {
	forge := (&fakeRemote{states: map[int]string{7: "open"}, prViewErr: errors.New("offline")}).asForge()
	_, got, notes := queuedFindings(bg, forge, true, []worker.QueuedPR{{Issue: "7", PR: "7", Branch: "kit/7-work", From: "kit"}}, map[string]bool{})
	if len(got) != 0 || len(notes) != 1 || !strings.Contains(notes[0].message, "PR #7 view: offline") {
		t.Fatalf("findings %+v notes %v", got, notes)
	}
}

// Assess reads an item's comments once, not once per use.
func TestAssessReadsCommentsOnce(t *testing.T) {
	be := &fakeRemote{comments: map[string][]string{}}
	be.add("3", "T", "M01", false, "## Acceptance\n- [ ] ok\n\n## Files\n- docs/x.md\n")
	if _, err := AssessScoped(be, "3", nil, nil, nil, false, "", false); err != nil {
		t.Fatal(err)
	}
	if be.commentsCalls != 1 {
		t.Errorf("Comments calls = %d, want 1", be.commentsCalls)
	}
}

// An item whose body cannot be read is not assessed from empty text.
func TestAssessRefusesUnreadableBody(t *testing.T) {
	be := &fakeRemote{comments: map[string][]string{}, detailErr: errors.New("forge offline")}
	be.add("3", "T", "M01", false, "## Acceptance\n- [ ] ok\n")
	if _, err := AssessScoped(be, "3", nil, nil, nil, false, "", false); err == nil || !strings.Contains(err.Error(), "forge offline") {
		t.Fatalf("err = %v, want the read error", err)
	}
}

// One item whose comments cannot be read is not ready, names the error, and
// leaves the rest of the slate intact; assign still refuses it outright.
func TestCandidatesKeepTheSlateWhenOneItemIsUnreadable(t *testing.T) {
	f := openPRFixture(t)
	f.be.commentsErrFor = map[string]error{"13": errors.New("forge offline")}
	cands, err := f.env.Candidates(bg, f.root, f.be, CandidateOpts{Scope: roundcfg.ScopeMilestone})
	if err != nil {
		t.Fatalf("one unreadable item must not blank the slate: %v", err)
	}
	seen := map[string]Candidate{}
	for _, c := range cands {
		seen[c.ID] = c
	}
	if len(seen) < 2 || seen["12"].ID == "" || !seen["12"].Ready() {
		t.Fatalf("other candidates must stay: %+v", seen)
	}
	bad := seen["13"]
	if bad.Ready() || !strings.Contains(fmt.Sprint(bad.Checks), "forge offline") {
		t.Fatalf("13 = %+v, want not ready naming the read error", bad.Checks)
	}
}
