package backlog

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/l4ci/rota/internal/acceptance"
	"github.com/l4ci/rota/internal/backlog/trackertest"
	"github.com/l4ci/rota/internal/proof"
	"github.com/l4ci/rota/internal/tracker"
)

// snapshotTracker counts remote reads at the tracker boundary.
type snapshotTracker struct{ *rrFake }

func (f *snapshotTracker) AuthenticatedUser(context.Context) (string, error) {
	return "fake-user", f.rec("owner")
}

func (f *snapshotTracker) CanPush(_ context.Context, author string) (bool, error) {
	return author == "maintainer", f.rec("can_push", author)
}

func snapshotIssues(t *testing.T) (*Issues, *snapshotTracker) {
	t.Helper()
	mark := acceptance.RenderMarks([]acceptance.Mark{{ID: "AC-1", Date: "2026-12-11", Sha: "abc1234", Check: "tests", Text: "works"}})
	f := &snapshotTracker{&rrFake{
		MS: &trackertest.MS{Fake: &fakeTracker{Issues: []Issue{{
			Key: tracker.NumKey(1), Title: "Task", State: "open", Body: trustAC,
			Labels: []string{"type:task", "needs-review"},
			Comments: []tracker.Comment{
				{ID: "1", Author: "maintainer", Body: "<!-- rota:acceptance -->\n" + mark},
				proofNote("maintainer", "- 2026-12-11 · tests · PASS · abc1234 · ok\n"),
				{ID: "10", Author: "maintainer", Body: "<!-- rota:comment decision -->\nWorks"},
			},
		}}}},
		PRs: []tracker.PR{{Number: 12, Body: "Closes #1", Branch: "task"}},
	}}
	return &Issues{Cfg: mustDecode(t, `{}`), Tracker: f, CountProof: stubCountProof, LookupProof: proof.Lookup}, f
}

func snapshotReadCounts(f *snapshotTracker) (comments, owners, push int) {
	for _, call := range f.Calls {
		switch call.Method {
		case "comments":
			comments++
		case "owner":
			owners++
		case "can_push":
			push++
		}
	}
	return
}

func TestCompleteReadsOneTrustedSnapshot(t *testing.T) {
	b, f := snapshotIssues(t)
	ok, err := b.Complete("1", CompleteInput{Commit: "abc1234", Reason: "done"})
	if err != nil || !ok || f.Issues[0].State != "closed" {
		t.Fatalf("complete: changed %v, state %s, error %v", ok, f.Issues[0].State, err)
	}
	comments, owners, push := snapshotReadCounts(f)
	t.Logf("per item: comment fetches=%d, owner resolves=%d, push lookups=%d", comments, owners, push)
	if comments != 1 || owners != 1 || push != 1 {
		t.Fatalf("want one comment fetch, owner resolve and push lookup; got %d, %d, %d", comments, owners, push)
	}
}

func TestMergeKeepsPreMergeNoteSnapshot(t *testing.T) {
	b, f := snapshotIssues(t)
	lander := func(ctx context.Context, pt PRTracker, pr int, head string) (string, error) {
		sha, err := stubLander(ctx, pt, pr, head)
		// A note edit after landing cannot undo the merge. Bookkeeping must
		// use the gate already checked before the merge, even on a host that
		// leaves the issue open.
		f.Issues[0].Comments = nil
		return sha, err
	}
	res, err := b.MergePRGated(12, nil, nil, lander)
	comments, owners, push := snapshotReadCounts(f)
	t.Logf("per item: comment fetches=%d, owner resolves=%d, push lookups=%d", comments, owners, push)
	if err != nil || res.SHA != rrSHA || len(res.Failed) != 0 || len(res.Closed) != 1 || f.Issues[0].State != "closed" {
		t.Fatalf("merge: %+v, state %s, error %v", res, f.Issues[0].State, err)
	}
	if comments != 1 || owners != 1 || push != 1 {
		t.Fatalf("want one comment fetch, owner resolve and push lookup; got %d, %d, %d", comments, owners, push)
	}
}

func TestMergeReadsOneTrustedSnapshot(t *testing.T) {
	for _, hostCloses := range []bool{false, true} {
		name := "rota closes"
		if hostCloses {
			name = "host closes"
		}
		t.Run(name, func(t *testing.T) {
			b, f := snapshotIssues(t)
			f.HostCloses = hostCloses
			res, err := b.MergePRGated(12, nil, nil, stubLander)
			if err != nil || len(res.Closed) != 1 || len(res.Failed) != 0 || f.Issues[0].State != "closed" || len(f.Issues[0].Labels) != 1 {
				t.Fatalf("merge: %+v, issue %+v, error %v", res, f.Issues[0], err)
			}
			comments, owners, push := snapshotReadCounts(f)
			t.Logf("per item: comment fetches=%d, owner resolves=%d, push lookups=%d", comments, owners, push)
			if comments != 1 || owners != 1 || push != 1 {
				t.Fatalf("want one comment fetch, owner resolve and push lookup; got %d, %d, %d", comments, owners, push)
			}
		})
	}
}

func TestMergeGatesItemReopenedDuringLanding(t *testing.T) {
	b, f := snapshotIssues(t)
	f.Issues[0].State = "closed"
	f.Issues[0].Comments = nil
	lander := func(ctx context.Context, pt PRTracker, pr int, head string) (string, error) {
		sha, err := stubLander(ctx, pt, pr, head)
		f.Issues[0].State = "open"
		return sha, err
	}
	res, err := b.MergePRGated(12, nil, nil, lander)
	if err != nil || res.SHA != rrSHA || len(res.Failed) != 1 || len(res.Closed) != 0 || f.Issues[0].State != "open" {
		t.Fatalf("an item without a pre-merge gate must still be checked: %+v, error %v", res, err)
	}
}

func TestAcceptanceSnapshotNormalizesProof(t *testing.T) {
	b, f := snapshotIssues(t)
	for i := range f.Issues[0].Comments {
		c := &f.Issues[0].Comments[i]
		c.Body = strings.ReplaceAll(c.Body, "\n", "\r\n") + "\r\n\r\n"
	}
	b.LookupProof = func(text, sha, check string) (string, bool) {
		if strings.Contains(text, "\r") || strings.HasSuffix(text, "\n") {
			t.Fatalf("proof lookup received unnormalized text: %q", text)
		}
		return proof.Lookup(text, sha, check)
	}
	if err := b.CheckAcceptance("1", CompleteInput{Reason: "done"}); err != nil {
		t.Fatal(err)
	}
}

// tornAcceptance is one trusted author's acceptance note that says 2 parts but
// has only part 1, which marks AC-1 met. The same fixture shape is used by
// note_trust_test.go and internal/worker/gate_acceptance_test.go.
func tornAcceptance(author string) []tracker.Comment {
	return []tracker.Comment{{ID: "1", Author: author, Body: "<!-- rota:acceptance 1/2 -->\n- AC-1 · 2026-12-11 · abc1234 · tests · works\n"}}
}

func provenPass() tracker.Comment {
	return proofNote("maintainer", "- 2026-12-11 · tests · PASS · abc1234 · ok\n")
}

func TestUnmetAcceptanceRefusesIncompleteNote(t *testing.T) {
	cases := map[string][]tracker.Comment{
		"missing part":   append(tornAcceptance("maintainer"), provenPass()),
		"duplicate part": append([]tracker.Comment{{ID: "1", Author: "maintainer", Body: "<!-- rota:acceptance 1/2 -->\n- AC-1 · 2026-12-11 · abc1234 · tests · works\n"}, {ID: "2", Author: "maintainer", Body: "<!-- rota:acceptance 1/2 -->\nx\n"}}, provenPass()),
		"mixed authors":  append(append(tornAcceptance("maintainer"), tracker.Comment{ID: "2", Author: "fake-user", Body: "<!-- rota:acceptance 2/2 -->\n\n"}), provenPass()),
	}
	for name, comments := range cases {
		t.Run(name, func(t *testing.T) {
			_, _, err := UnmetAcceptance("1", trustAC, comments, proof.Lookup, nil, func(c tracker.Comment) (bool, error) { return c.Author == "maintainer", nil })
			var ref *RefusedError
			if !errors.As(err, &ref) || !strings.Contains(ref.Msg, "incomplete") {
				t.Fatalf("want incomplete-note refusal, got %v", err)
			}
		})
	}
}
