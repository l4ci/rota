package tracker

import (
	"context"
	"slices"
	"testing"

	"github.com/l4ci/rota/internal/config"
	"github.com/l4ci/rota/internal/connections"
	"github.com/l4ci/rota/internal/tracker/itsaplantest"
	"github.com/l4ci/rota/internal/tracker/jiratest"
	"github.com/l4ci/rota/internal/tracker/lineartest"
)

// labelFixture is an adapter over its fake and whether its labels are free
// text, so an unknown label never fails.
type labelFixture struct {
	tracker  IssueTracker
	key      IssueKey
	freeText bool
}

func labelFixtures(t *testing.T) map[string]func(*testing.T) labelFixture {
	ctx := context.Background()
	finish := func(t *testing.T, tr IssueTracker, free bool) labelFixture {
		key, err := tr.Create(ctx, "label me", "original body\n\n"+fieldsBlock, []string{"kept"}, "")
		if err != nil {
			t.Fatal(err)
		}
		return labelFixture{tr, key, free}
	}
	fx := map[string]func(*testing.T) labelFixture{}
	fx["Linear"] = func(t *testing.T) labelFixture {
		s := lineartest.New(t, lineartest.Options{})
		return finish(t, NewLinear(connections.Connection{Name: "work", Kind: connections.KindLinear, Site: s.URL}, linearKey, "ENG"), false)
	}
	fx["Itsaplan"] = func(t *testing.T) labelFixture {
		s := itsaplantest.New(t, itsaplantest.Options{})
		return finish(t, NewItsaplan(connections.Connection{Name: "plan", Kind: connections.KindItsaplan, Site: s.URL}, s.Key(), "MKT"), false)
	}
	fx["Jira"] = func(t *testing.T) labelFixture {
		s := jiratest.New(t, jiratest.Options{Version: 3})
		c := connections.Connection{Name: "work", Kind: connections.KindJira, Site: s.URL, User: "me@example.com", Deployment: connections.DeploymentCloud}
		j, err := NewJira(c, "tok", s.Project(), config.Label(nil, "notPlanned"))
		if err != nil {
			t.Fatal(err)
		}
		return finish(t, j, true)
	}
	return fx
}

// The label policy (IssueTracker, AddLabels and IssueEdit.NoCreateLabels): with
// auto-create off, a label the tracker does not know fails with KindNotFound
// and is neither created nor added, through AddLabels and through Edit alike.
// A refused mixed edit must preserve the issue's title, body and stored fields.
// A free-text tracker has no unknown label and adds it. Run against every
// adapter fake.
func TestLabelContractAutoCreateOff(t *testing.T) {
	ctx := context.Background()
	for name, mk := range labelFixtures(t) {
		for _, via := range []string{"AddLabels", "Edit"} {
			t.Run(name+"/"+via, func(t *testing.T) {
				f := mk(t)
				before, err := f.tracker.Get(ctx, f.key, false)
				if err != nil {
					t.Fatal(err)
				}
				title, body := "changed title", "changed body\n\n<!-- rota:fields\nSince: def\n-->"
				if via == "AddLabels" {
					err = f.tracker.AddLabels(ctx, f.key, []string{"brand-new"}, false)
				} else {
					err = f.tracker.Edit(ctx, f.key, IssueEdit{Title: &title, Body: &body, AddLabels: []string{"brand-new"}, RemoveLabels: []string{"kept"}, NoCreateLabels: true})
				}
				is, gerr := f.tracker.Get(ctx, f.key, false)
				if gerr != nil {
					t.Fatal(gerr)
				}
				has := slices.Contains(is.Labels, "brand-new")
				if f.freeText {
					if err != nil || !has {
						t.Fatalf("free-text tracker: err=%v labels=%v, want the label added", err, is.Labels)
					}
					return
				}
				if !IsKind(err, KindNotFound) || has {
					t.Fatalf("err=%v labels=%v, want KindNotFound and no label", err, is.Labels)
				}
				if is.Title != before.Title || is.Body != before.Body || !slices.Equal(is.Labels, before.Labels) {
					t.Fatalf("refused edit changed issue: before=%+v after=%+v", before, is)
				}
			})
		}
	}
}

// With auto-create on (the default), both paths create the missing label.
func TestLabelContractAutoCreateOn(t *testing.T) {
	ctx := context.Background()
	for name, mk := range labelFixtures(t) {
		for _, via := range []string{"AddLabels", "Edit"} {
			t.Run(name+"/"+via, func(t *testing.T) {
				f := mk(t)
				var err error
				title, body := "changed title", "changed body\n\n<!-- rota:fields\nSince: def\n-->"
				if via == "AddLabels" {
					err = f.tracker.AddLabels(ctx, f.key, []string{"made"}, true)
				} else {
					err = f.tracker.Edit(ctx, f.key, IssueEdit{Title: &title, Body: &body, AddLabels: []string{"made"}})
				}
				if err != nil {
					t.Fatal(err)
				}
				is, err := f.tracker.Get(ctx, f.key, false)
				if err != nil {
					t.Fatal(err)
				}
				if !slices.Contains(is.Labels, "made") || !slices.Contains(is.Labels, "kept") {
					t.Fatalf("labels=%v, want made and kept", is.Labels)
				}
				if via == "Edit" && (is.Title != title || is.Body != body) {
					t.Fatalf("mixed edit: title=%q body=%q", is.Title, is.Body)
				}
			})
		}
	}
}

func TestLabelContractMixedEditExistingLabel(t *testing.T) {
	ctx := context.Background()
	for name, mk := range labelFixtures(t) {
		t.Run(name, func(t *testing.T) {
			f := mk(t)
			if err := f.tracker.EnsureLabels(ctx, []string{"existing"}, true); err != nil {
				t.Fatal(err)
			}
			title, body := "changed title", "changed body\n\n<!-- rota:fields\nSince: def\n-->"
			if err := f.tracker.Edit(ctx, f.key, IssueEdit{Title: &title, Body: &body, AddLabels: []string{"existing"}, NoCreateLabels: true}); err != nil {
				t.Fatal(err)
			}
			is, err := f.tracker.Get(ctx, f.key, false)
			if err != nil {
				t.Fatal(err)
			}
			if is.Title != title || is.Body != body || !slices.Contains(is.Labels, "existing") || !slices.Contains(is.Labels, "kept") {
				t.Fatalf("mixed existing-label edit: %+v", is)
			}
		})
	}
}
