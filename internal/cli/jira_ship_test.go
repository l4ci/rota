package cli

import (
	"context"
	"strings"
	"testing"

	"github.com/l4ci/rota/internal/connections"
	"github.com/l4ci/rota/internal/tracker"
	"github.com/l4ci/rota/internal/tracker/jiratest"
)

// Jira closes by the key in the head branch or the PR title, so --items writes
// no numbered closing line and says when neither names a listed key (#4709).
func TestShipPRItemsOnAKeyBasedTracker(t *testing.T) {
	shipDeterministic(t)
	cfg := `{"forge":{"provider":"github"},"issues":{"source":"jira","connection":"work","jira":{"project":"PROJ"}}}`
	work := shipFixture(t, cfg)
	f := shipPRForge("https://github.com/fake/repo/pull/1")
	deps := useForge(t, f)
	s := jiratest.New(t, jiratest.Options{})
	deps.TrackerOptions = append(deps.TrackerOptions, tracker.WithConnections(func(_ context.Context, name string) (connections.Connection, string, error) {
		return connections.Connection{Name: name, Kind: connections.KindJira, Site: s.URL, User: "me@example.com", Deployment: connections.DeploymentCloud}, "tok", nil
	}))
	j, err := tracker.NewJira(connections.Connection{Name: "work", Kind: connections.KindJira, Site: s.URL, User: "me@example.com", Deployment: connections.DeploymentCloud}, "tok", "PROJ", "")
	if err != nil {
		t.Fatal(err)
	}
	for _, title := range []string{"Widen", "Narrow"} {
		if _, err := j.Create(context.Background(), title, "body", nil, ""); err != nil {
			t.Fatal(err)
		}
	}

	for _, tc := range []struct {
		name, branch, title, items string
		unlinked                   []string
	}{
		{"neither names it", "feat/plain", "T", "PROJ-1", []string{"PROJ-1"}},
		{"branch names it", "feat/PROJ-1-widen", "T", "PROJ-1", nil},
		{"title names one of two", "feat/two", "PROJ-2 narrow", "PROJ-1,PROJ-2", []string{"PROJ-1"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			shipBranchOf(t, work, tc.branch, [3]string{strings.ReplaceAll(tc.branch, "/", "-") + ".txt", "work", ""})
			before := len(f.calls)
			o := trRunWith(t, deps, work, "Summary line\n", "ship", "pr", tc.branch, "--title", tc.title, "--body-file", "-", "--items", tc.items)
			if o.code != 0 {
				t.Fatalf("%+v", o)
			}
			created := -1
			for i := before; i < len(f.calls); i++ {
				if strings.HasPrefix(f.calls[i], "gh pr create ") {
					created = i
				}
			}
			if created < 0 {
				t.Fatalf("no PR created: %v", f.calls[before:])
			}
			if f.stdins[created] != "Summary line" {
				t.Errorf("body %q, want it unchanged", f.stdins[created])
			}
			for _, key := range []string{"PROJ-1", "PROJ-2"} {
				warned := strings.Contains(o.stderr, "will not close "+key+":")
				want := strings.Contains(strings.Join(tc.unlinked, " "), key)
				if warned != want {
					t.Errorf("%s warned=%v want %v: %q", key, warned, want, o.stderr)
				}
			}
		})
	}
}
