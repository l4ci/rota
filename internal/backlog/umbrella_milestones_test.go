package backlog

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/l4ci/rota/internal/backlog/trackertest"
	"github.com/l4ci/rota/internal/jsonx"
	"github.com/l4ci/rota/internal/marker"
	"github.com/l4ci/rota/internal/repos"
	"github.com/l4ci/rota/internal/tracker"
)

// msUmbrella is an umbrella over two milestone-capable fake trackers; web is
// the home repo (first registered).
func msUmbrella(t *testing.T, web, api []tracker.Milestone) (*Umbrella, map[string]*trackertest.MS) {
	t.Helper()
	fakes := map[string]*trackertest.MS{
		"web": {Fake: &trackertest.Fake{}, Native: web},
		"api": {Fake: &trackertest.Fake{}, Native: api},
	}
	u := &Umbrella{Cfg: jsonx.NewObject(),
		Repos: []repos.Repo{{Name: "web", Rel: "web", Path: "/umb/web"}, {Name: "api", Rel: "api", Path: "/umb/api"}},
		NewTracker: func(dir string) (Tracker, error) {
			return fakes[strings.TrimPrefix(dir, "/umb/")], nil
		}}
	return u, fakes
}

func TestUmbrellaMilestoneAddMintsOverAllSubRepos(t *testing.T) {
	u, fakes := msUmbrella(t,
		[]tracker.Milestone{{Number: 1, Title: "M02 — a", State: "open"}},
		[]tracker.Milestone{{Number: 1, Title: "M04 — Legacy", State: "open"}})
	id, err := u.MilestoneAdd("", "Alpha", "First", nil, "delivery", "2026-10-02")
	if err != nil || id != "M05" {
		t.Fatalf("add = %q %v", id, err)
	}
	if got := fakes["web"].Native[len(fakes["web"].Native)-1].Title; got != "M05 — Alpha" {
		t.Errorf("home native = %q", got)
	}
	if len(fakes["api"].Native) != 1 {
		t.Errorf("api milestones must be untouched: %v", fakes["api"].Native)
	}
	if len(fakes["web"].Issues) != 1 || fakes["web"].Issues[0].Title != "M05 — Alpha" {
		t.Errorf("tracking issue must be on the home repo: %+v", fakes["web"].Issues)
	}
}

func TestUmbrellaMilestoneAddForwardsKind(t *testing.T) {
	u, fakes := msUmbrella(t, nil, nil)
	if _, err := u.MilestoneAdd("", "Fog", "Unsliced.", nil, "decision", "2026-10-02"); err != nil {
		t.Fatal(err)
	}
	issues := fakes["web"].Issues
	if len(issues) != 1 || !strings.Contains(issues[0].Body, "kind: decision") || !strings.Contains(issues[0].Body, "## Not yet specified") {
		t.Errorf("tracking body lacks the decision kind: %+v", issues)
	}
}

func TestUmbrellaMilestoneAddRejectsUnknownKind(t *testing.T) {
	u, fakes := msUmbrella(t, nil, nil)
	if _, err := u.MilestoneAdd("", "Odd", "s", nil, "bogus", "2026-10-02"); err == nil {
		t.Error("unknown kind accepted")
	}
	if len(fakes["web"].Issues) != 0 {
		t.Errorf("nothing may be created: %+v", fakes["web"].Issues)
	}
}

func TestUmbrellaMilestoneStatusSyncsEverySubRepo(t *testing.T) {
	u, fakes := msUmbrella(t, nil, nil)
	if _, err := u.MilestoneAdd("", "Alpha", "First", nil, "delivery", "2026-10-02"); err != nil {
		t.Fatal(err)
	}
	if _, err := fakes["api"].CreateMilestone(nil, "M01 — Alpha", ""); err != nil {
		t.Fatal(err)
	}
	status := func() string {
		rows, err := u.MilestoneList()
		if err != nil || len(rows) != 1 {
			t.Fatalf("list = %v %v", rows, err)
		}
		return rows[0].Status
	}
	if changed, err := u.MilestoneStatus("M01", "shipped"); err != nil || !changed {
		t.Fatalf("ship = %v %v", changed, err)
	}
	for name, f := range fakes {
		if f.Native[len(f.Native)-1].State != "closed" {
			t.Errorf("%s native not closed: %+v", name, f.Native)
		}
	}
	if s := status(); s != "shipped" {
		t.Errorf("all closed = %q, want shipped", s)
	}
	// One sub-repo reopens its native milestone: shipped drops to active.
	open := "open"
	if err := fakes["api"].EditMilestone(nil, 1, tracker.MilestoneEdit{State: &open}); err != nil {
		t.Fatal(err)
	}
	if s := status(); s != "active" {
		t.Errorf("one open = %q, want active", s)
	}
	if _, err := u.MilestoneStatus("M01", "planned"); err != nil {
		t.Fatal(err)
	}
	for name, f := range fakes {
		if f.Native[len(f.Native)-1].State != "open" {
			t.Errorf("%s native not reopened: %+v", name, f.Native)
		}
	}
}

func TestUmbrellaMilestoneListReadyFollowsAggregatedStatus(t *testing.T) {
	u, fakes := msUmbrella(t, nil, nil)
	if _, err := u.MilestoneAdd("", "One", "s", nil, "delivery", "2026-10-02"); err != nil {
		t.Fatal(err)
	}
	if _, err := u.MilestoneAdd("", "Two", "s", []string{"M01"}, "delivery", "2026-10-02"); err != nil {
		t.Fatal(err)
	}
	fakes["api"].CreateMilestone(nil, "M01 — One", "")
	if _, err := u.MilestoneStatus("M01", "shipped"); err != nil {
		t.Fatal(err)
	}
	open := "open"
	fakes["api"].EditMilestone(nil, 1, tracker.MilestoneEdit{State: &open})
	rows, err := u.MilestoneList()
	if err != nil {
		t.Fatal(err)
	}
	if rows[0].Status != "active" || rows[1].Ready {
		t.Errorf("M01 still open in api: rows = %+v", rows)
	}
}

// A native milestone written on any sub-repo counts as a change, also when the
// home sub-repo had nothing to write.
func TestUmbrellaMilestoneStatusChangedWhenOnlySubRepoWritten(t *testing.T) {
	u, fakes := msUmbrella(t, nil, nil)
	if _, err := u.MilestoneAdd("", "Alpha", "First", nil, "delivery", "2026-10-02"); err != nil {
		t.Fatal(err)
	}
	if _, err := u.MilestoneStatus("M01", "planned"); err != nil {
		t.Fatal(err)
	}
	if _, err := fakes["api"].CreateMilestone(nil, "M01 — Alpha", ""); err != nil {
		t.Fatal(err)
	}
	closed := "closed"
	if err := fakes["api"].EditMilestone(nil, 1, tracker.MilestoneEdit{State: &closed}); err != nil {
		t.Fatal(err)
	}
	if changed, err := u.MilestoneStatus("M01", "planned"); err != nil || !changed {
		t.Fatalf("home unchanged, api reopened = %v %v; want true", changed, err)
	}
	if fakes["api"].Native[0].State != "open" {
		t.Fatalf("api native not reopened: %+v", fakes["api"].Native)
	}
	if changed, err := u.MilestoneStatus("M01", "planned"); err != nil || changed {
		t.Fatalf("nothing to write = %v %v; want false", changed, err)
	}
}

// failingMS is a milestone tracker whose native edit or list can be made to fail.
type failingMS struct {
	*trackertest.MS
	failEdit, failList *bool
}

func (f failingMS) EditMilestone(ctx context.Context, n int, e tracker.MilestoneEdit) error {
	if *f.failEdit {
		return errors.New("edit refused")
	}
	return f.MS.EditMilestone(ctx, n, e)
}

func (f failingMS) Milestones(ctx context.Context, state string) ([]tracker.Milestone, error) {
	if *f.failList {
		return nil, errors.New("list refused")
	}
	return f.MS.Milestones(ctx, state)
}

// An error after the home sub-repo wrote keeps changed true.
func TestUmbrellaMilestoneStatusKeepsChangedOnLaterError(t *testing.T) {
	for _, c := range []struct {
		name               string
		failEdit, failList bool
	}{{"sub-repo edit", true, false}, {"sub-repo list", false, true}} {
		t.Run(c.name, func(t *testing.T) {
			u, fakes := msUmbrella(t, nil, []tracker.Milestone{{Number: 1, Title: "M01 — Alpha", State: "open"}})
			var failEdit, failList bool
			u.NewTracker = func(dir string) (Tracker, error) {
				if name := strings.TrimPrefix(dir, "/umb/"); name != "api" {
					return fakes[name], nil
				}
				return failingMS{fakes["api"], &failEdit, &failList}, nil
			}
			if _, err := u.MilestoneAdd("M01", "Alpha", "First", nil, "delivery", "2026-10-02"); err != nil {
				t.Fatal(err)
			}
			failEdit, failList = c.failEdit, c.failList
			changed, err := u.MilestoneStatus("M01", "shipped")
			if err == nil || !changed {
				t.Errorf("changed = %v, err = %v; want true and an error", changed, err)
			}
		})
	}
}

// The closing summary lists the closed items of every sub-repo, whichever path
// ships the milestone; another repo's item carries its qualified ID, since a
// bare #N on the home tracker names a home issue.
func TestUmbrellaShippedSummaryCoversEverySubRepo(t *testing.T) {
	for name, ship := range map[string]func(*Umbrella) error{
		"status":  func(u *Umbrella) error { _, err := u.MilestoneStatus("M01", "shipped"); return err },
		"release": func(u *Umbrella) error { _, err := u.milestoneShipped("M01"); return err },
	} {
		t.Run(name, func(t *testing.T) {
			u, fakes := msUmbrella(t, nil, nil)
			if _, err := u.MilestoneAdd("", "Alpha", "First", nil, "delivery", "2026-10-02"); err != nil {
				t.Fatal(err)
			}
			if _, err := fakes["api"].CreateMilestone(nil, "M01 — Alpha", ""); err != nil {
				t.Fatal(err)
			}
			closed := func(n int, title, milestone string) tracker.Issue {
				return tracker.Issue{Key: tracker.NumKey(n), Title: title, State: "closed", Milestone: milestone}
			}
			fakes["web"].Issues = append(fakes["web"].Issues, closed(7, "Web done", "M01 — Alpha"))
			fakes["api"].Issues = append(fakes["api"].Issues, closed(5, "Api done", "M01 — Alpha"), closed(6, "Api other", ""))
			u.CwdRepo = "web"
			if err := ship(u); err != nil {
				t.Fatal(err)
			}
			comments := fakes["web"].Issues[0].Comments
			if len(comments) != 1 || !strings.Contains(comments[0].Body, "### Closed items\n\n- #7: Web done\n- api:5: Api done\n\n") {
				t.Fatalf("closing comments: %+v", comments)
			}
			if !marker.Has(comments[0].Body) {
				t.Errorf("closing summary carries no rota marker, so it reads as a human's answer:\n%s", comments[0].Body)
			}
		})
	}
}
