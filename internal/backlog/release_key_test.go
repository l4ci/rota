package backlog

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/l4ci/rota/internal/backlog/trackertest"
	"github.com/l4ci/rota/internal/repos"
	"github.com/l4ci/rota/internal/tracker"
)

// AC-5: a key-based tracker's issue is queued by its key, with no
// issue number to print.
func TestReviewQueueKeyIssue(t *testing.T) {
	b, f := rrBackend(t, rrSeed{Cfg: `{}`})
	f.Fake.Issues = append(f.Fake.Issues, tracker.Issue{Key: "PROJ-123", Title: "Widen the seam", State: "open", Labels: []string{"needs-review"}})
	rows, err := b.ReviewQueue()
	if err != nil || len(rows) != 1 {
		t.Fatalf("queue: %v %v", rows, err)
	}
	if r := rows[0]; r.ID != "PROJ-123" || r.Number != 0 {
		t.Errorf("row: %+v", r)
	}
}

// AC-4: a key tracker's item is its bare key; `{ID}` in the body reads PROJ-1,
// never a letter-prefixed FPROJ-1.
func TestCreateKeyItemIsTheBareKey(t *testing.T) {
	b, tr := newIssues(t, `{}`)
	tr.KeyPrefix = "PROJ"
	res, err := b.Create(CreateInput{Kind: "features", Title: "F", Tag: "Major", Body: []byte("\nSee {ID}\n"), HasBody: true})
	if err != nil {
		t.Fatal(err)
	}
	if res.ID != "PROJ-1" || res.Type != "F" {
		t.Fatalf("result %+v", res)
	}
	if got := tr.Issues[0].Body; !strings.Contains(got, "See PROJ-1") || strings.Contains(got, "FPROJ") {
		t.Errorf("body %q", got)
	}
}

// Review-queue links and sort order work on keys: a PR closing PROJ-2 is
// listed under PROJ-2 only, and numbered issues sort before keys.
func TestReviewQueueKeyLinksAndOrder(t *testing.T) {
	b, f := rrBackend(t, rrSeed{Cfg: `{}`})
	f.Fake.Issues = append(f.Fake.Issues,
		tracker.Issue{Key: "PROJ-2", Title: "b", State: "open", Labels: []string{"needs-review"}},
		tracker.Issue{Key: tracker.NumKey(9), Title: "n", State: "open", Labels: []string{"needs-review"}},
		tracker.Issue{Key: "PROJ-1", Title: "a", State: "open", Labels: []string{"needs-review"}})
	rows, err := b.ReviewQueue()
	if err != nil || len(rows) != 3 {
		t.Fatalf("queue: %v %v", rows, err)
	}
	var ids []string
	for _, r := range rows {
		ids = append(ids, r.ID)
	}
	if strings.Join(ids, ",") != "9,PROJ-1,PROJ-2" {
		t.Errorf("order %v", ids)
	}
}

// keyTracker is a key-based tracker: no PRs, and a PR closes the issues its
// branch and title name.
type keyTracker struct{ *trackertest.MS }

func (keyTracker) ClosedKeys(c tracker.ClosingSource) []tracker.IssueKey { return tracker.NamedKeys(c) }

// On a key source the PRs come from the sub-repo's forge. A merge leaves an
// open item open, labels it on a milestone base, and reports whole keys.
func TestUmbrellaMergePRKeySource(t *testing.T) {
	b, f := rrBackend(t, rrSeed{Cfg: `{}`})
	f.Fake.Issues = append(f.Fake.Issues,
		tracker.Issue{Key: "PROJ-1", Title: "a", State: "open"},
		tracker.Issue{Key: "PROJ-2", Title: "b", State: "closed", StateReason: "completed"},
		tracker.Issue{Key: tracker.NumKey(9), Title: "another source's 9", State: "open"})
	f.PRs = []tracker.PR{{Number: 5, Branch: "x/PROJ-1-a", Title: "PROJ-2 b", Body: "Closes #9", Base: "milestone/M07"}}
	if _, err := f.Fake.AddComment(context.Background(), "PROJ-1", "<!-- rota:proof -->\n## Proof\n- unit · PASS · ok"); err != nil {
		t.Fatal(err)
	}
	var dirs []string
	u := &Umbrella{Cfg: b.Cfg, CountProof: func(string) int { return 1 }, Scope: "app", Repos: []repos.Repo{{Name: "app", Path: "/umb/app"}},
		NewTracker: func(string) (Tracker, error) { return keyTracker{f.MS}, nil },
		NewForge:   func(dir string) (PRForge, error) { dirs = append(dirs, dir); return f, nil }}
	res, err := u.MergePRGated(5, nil, nil, stubLander)
	if err != nil || res.SHA != rrSHA || len(res.Failed) != 0 {
		t.Fatalf("merge: %+v %v", res, err)
	}
	if !slices.Equal(dirs, []string{"/umb/app"}) {
		t.Errorf("forge built for %v", dirs)
	}
	if len(res.ToClose) != 1 || res.ToClose[0].ID != "app:PROJ-1" || len(res.Closed) != 1 || res.Closed[0].Ref() != "app:PROJ-2" {
		t.Errorf("result %+v", res)
	}
	if is := f.Fake.Issues[0]; is.State != "open" || !slices.Contains(is.Labels, "on-milestone/M07") {
		t.Errorf("PROJ-1 %+v", is)
	}
}
