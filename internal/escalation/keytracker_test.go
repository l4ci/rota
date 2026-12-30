package escalation

import (
	"context"
	"testing"

	"github.com/l4ci/rota/internal/connections"
	"github.com/l4ci/rota/internal/tracker"
	"github.com/l4ci/rota/internal/tracker/jiratest"
)

// jiraForge puts escalations on a real Jira adapter's issue threads.
type jiraForge struct {
	stubForge
	jira *tracker.Jira
}

func (f *jiraForge) Comments(ctx context.Context, key tracker.IssueKey) ([]tracker.Comment, error) {
	return f.jira.Comments(ctx, key)
}

func (f *jiraForge) AddComment(ctx context.Context, key tracker.IssueKey, body string) (string, error) {
	return f.jira.AddComment(ctx, key, body)
}

// What rota itself writes on a key tracker's thread after a question must
// leave the question open for the person's reply.
func TestCheckSkipsRotasOwnCommentsOnAKeyTracker(t *testing.T) {
	ctx := context.Background()
	for name, post := range map[string]func(*tracker.Jira, tracker.IssueKey) error{
		"claim": func(j *tracker.Jira, key tracker.IssueKey) error { return j.PutClaim(ctx, key, "nia@4") },
		"close after merge": func(j *tracker.Jira, key tracker.IssueKey) error {
			return j.CloseAfterMerge(ctx, key, "https://example.test/pr/9")
		},
	} {
		t.Run(name, func(t *testing.T) {
			s := jiratest.New(t, jiratest.Options{})
			j, err := tracker.NewJira(connections.Connection{Name: "work", Kind: connections.KindJira, Site: s.URL, User: "me@example.com", Deployment: connections.DeploymentCloud}, "tok", s.Project(), "")
			if err != nil {
				t.Fatal(err)
			}
			key, err := j.Create(ctx, "Widen", "", nil, "")
			if err != nil {
				t.Fatal(err)
			}
			root, env := t.TempDir(), deliveryEnv(&jiraForge{jira: j})
			if _, err := Send(ctx, env, root, SendOpts{Key: key, Title: "Pick", Body: "Which one?"}); err != nil {
				t.Fatal(err)
			}
			if err := post(j, key); err != nil {
				t.Fatal(err)
			}
			if _, err := Check(ctx, env, root, nil); err != nil {
				t.Fatal(err)
			}
			if e := Load(root)[0]; !IsOpen(e) {
				t.Fatalf("rota's own comment answered the question: %+v", e.Answer)
			}
			if _, err := j.AddComment(ctx, key, "the second one"); err != nil {
				t.Fatal(err)
			}
			if _, err := Check(ctx, env, root, nil); err != nil {
				t.Fatal(err)
			}
			if e := Load(root)[0]; e.Answer == nil || e.Answer.Body != "the second one" {
				t.Fatalf("the reply was not read: %+v", e)
			}
		})
	}
}
