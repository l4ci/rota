package tracker

import (
	"context"
	"reflect"
	"testing"

	"github.com/l4ci/rota/internal/config"
	"github.com/l4ci/rota/internal/connections"
	"github.com/l4ci/rota/internal/tracker/itsaplantest"
	"github.com/l4ci/rota/internal/tracker/jiratest"
	"github.com/l4ci/rota/internal/tracker/lineartest"
)

type scopeFixture struct {
	owner, scoped IssueTracker
	key           IssueKey
	comment       string
}

func scopeFixtures() map[string]func(*testing.T) scopeFixture {
	ctx := context.Background()
	finish := func(t *testing.T, owner, scoped IssueTracker) scopeFixture {
		t.Helper()
		key, err := owner.Create(ctx, "original", "original body", nil, "")
		if err != nil {
			t.Fatal(err)
		}
		id, err := owner.AddComment(ctx, key, "original comment")
		if err != nil {
			t.Fatal(err)
		}
		return scopeFixture{owner, scoped, key, id}
	}
	jira := func(version int) func(*testing.T) scopeFixture {
		return func(t *testing.T) scopeFixture {
			s := jiratest.New(t, jiratest.Options{Project: "ENG", Version: version})
			c := connections.Connection{Name: "work", Kind: connections.KindJira, Site: s.URL, User: "me@example.com", Deployment: connections.DeploymentCloud}
			if version == 2 {
				c.Deployment = connections.DeploymentDataCenter
				c.User = ""
			}
			mk := func(project string) *Jira {
				j, err := NewJira(c, "tok", project, config.Label(nil, "notPlanned"))
				if err != nil {
					t.Fatal(err)
				}
				return j
			}
			return finish(t, mk("ENG"), mk("OTHER"))
		}
	}
	return map[string]func(*testing.T) scopeFixture{
		"Jira":   jira(3),
		"JiraV2": jira(2),
		"Linear": func(t *testing.T) scopeFixture {
			s := lineartest.New(t, lineartest.Options{Team: "ENG"})
			c := connections.Connection{Name: "work", Kind: connections.KindLinear, Site: s.URL}
			return finish(t, NewLinear(c, linearKey, "ENG"), NewLinear(c, linearKey, "OTHER"))
		},
		"Itsaplan": func(t *testing.T) scopeFixture {
			s := itsaplantest.New(t, itsaplantest.Options{Project: "ENG"})
			c := connections.Connection{Name: "work", Kind: connections.KindItsaplan, Site: s.URL}
			return finish(t, NewItsaplan(c, s.Key(), "ENG"), NewItsaplan(c, s.Key(), "OTHER"))
		},
	}
}

func scopeContractProjectKeys(t *testing.T) {
	ctx := context.Background()
	title := "changed"
	calls := map[string]func(IssueTracker, IssueKey, string) error{
		"Get":  func(tr IssueTracker, k IssueKey, _ string) error { _, e := tr.Get(ctx, k, true); return e },
		"Edit": func(tr IssueTracker, k IssueKey, _ string) error { return tr.Edit(ctx, k, IssueEdit{Title: &title}) },
		"Close": func(tr IssueTracker, k IssueKey, _ string) error {
			return tr.Close(ctx, k, CloseCompleted, "closing comment")
		},
		"Comments":      func(tr IssueTracker, k IssueKey, _ string) error { _, e := tr.Comments(ctx, k); return e },
		"AddComment":    func(tr IssueTracker, k IssueKey, _ string) error { _, e := tr.AddComment(ctx, k, "added"); return e },
		"EditComment":   func(tr IssueTracker, k IssueKey, id string) error { return tr.EditComment(ctx, k, id, "edited") },
		"DeleteComment": func(tr IssueTracker, k IssueKey, id string) error { return tr.DeleteComment(ctx, k, id) },
	}
	for name, mk := range scopeFixtures() {
		for op, call := range calls {
			t.Run(name+"/"+op, func(t *testing.T) {
				f := mk(t)
				before, err := f.owner.Get(ctx, f.key, true)
				if err != nil {
					t.Fatal(err)
				}
				err = call(f.scoped, f.key, f.comment)
				if !IsKind(err, KindNotFound) {
					t.Errorf("foreign key: got %v, want KindNotFound", err)
				}
				if name == "Itsaplan" {
					if err == nil || err.Error() != `not an issue of It's a Plan project OTHER: "ENG-1"` {
						t.Errorf("foreign key error = %v, want preserved It's a Plan message", err)
					}
				}
				after, err := f.owner.Get(ctx, f.key, true)
				if err != nil {
					t.Fatal(err)
				}
				if !reflect.DeepEqual(before, after) {
					t.Errorf("foreign issue changed: before=%+v after=%+v", before, after)
				}
				if err := call(f.owner, f.key, f.comment); err != nil {
					t.Fatalf("own key: %v", err)
				}
			})
		}
	}
}

func scopeContractCommentOwnership(t *testing.T) {
	ctx := context.Background()
	for name, mk := range scopeFixtures() {
		for _, op := range []string{"EditComment", "DeleteComment"} {
			t.Run(name+"/"+op, func(t *testing.T) {
				f := mk(t)
				other, err := f.owner.Create(ctx, "other issue", "other body", nil, "")
				if err != nil {
					t.Fatal(err)
				}
				before, err := f.owner.Get(ctx, f.key, true)
				if err != nil {
					t.Fatal(err)
				}
				otherBefore, err := f.owner.Get(ctx, other, true)
				if err != nil {
					t.Fatal(err)
				}
				call := func(key IssueKey) error {
					if op == "EditComment" {
						return f.owner.EditComment(ctx, key, f.comment, "changed")
					}
					return f.owner.DeleteComment(ctx, key, f.comment)
				}
				if err := call(other); !IsKind(err, KindNotFound) {
					t.Errorf("wrong issue: got %v, want KindNotFound", err)
				}
				after, err := f.owner.Get(ctx, f.key, true)
				if err != nil {
					t.Fatal(err)
				}
				otherAfter, err := f.owner.Get(ctx, other, true)
				if err != nil {
					t.Fatal(err)
				}
				if !reflect.DeepEqual(before, after) || !reflect.DeepEqual(otherBefore, otherAfter) {
					t.Errorf("wrong-issue comment write changed state: before=%+v after=%+v otherBefore=%+v otherAfter=%+v", before, after, otherBefore, otherAfter)
				}
				if err := call(f.key); err != nil {
					t.Fatalf("own comment: %v", err)
				}
				comments, err := f.owner.Comments(ctx, f.key)
				if err != nil {
					t.Fatal(err)
				}
				if op == "EditComment" {
					if len(comments) != 1 || comments[0].Body != "changed" {
						t.Fatalf("own comment edit: %+v", comments)
					}
				} else if len(comments) != 0 {
					t.Fatalf("own comment delete: %+v", comments)
				}
			})
		}
	}
}

func TestScopeContract(t *testing.T) {
	t.Run("ProjectKeys", scopeContractProjectKeys)
	t.Run("CommentOwnership", scopeContractCommentOwnership)
}
