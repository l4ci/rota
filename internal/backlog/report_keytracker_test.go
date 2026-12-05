package backlog

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/l4ci/rota/internal/connections"
	"github.com/l4ci/rota/internal/tracker"
	"github.com/l4ci/rota/internal/tracker/itsaplantest"
	"github.com/l4ci/rota/internal/tracker/jiratest"
	"github.com/l4ci/rota/internal/tracker/lineartest"
)

// keyReportFx is one key-based tracker over its fake. foreign plants a comment
// by another account that shares the authenticated user's display name.
type keyReportFx struct {
	tr      Tracker
	foreign func(ref, body string)
}

var keyReportTrackers = map[string]func(*testing.T) keyReportFx{
	"jira cloud":       func(t *testing.T) keyReportFx { return jiraReportFx(t, 3, connections.DeploymentCloud) },
	"jira data center": func(t *testing.T) keyReportFx { return jiraReportFx(t, 2, connections.DeploymentDataCenter) },
	"linear": func(t *testing.T) keyReportFx {
		s := lineartest.New(t, lineartest.Options{})
		l := tracker.NewLinear(connections.Connection{Name: "lin", Kind: connections.KindLinear, Site: s.URL}, "lin_api_test", "ENG")
		return keyReportFx{l, func(ref, body string) { s.AddHumanComment(ref, body, "Me") }}
	},
	"itsaplan": func(t *testing.T) keyReportFx {
		s := itsaplantest.New(t, itsaplantest.Options{})
		it := tracker.NewItsaplan(connections.Connection{Name: "plan", Kind: connections.KindItsaplan, Site: s.URL}, s.Key(), "MKT")
		return keyReportFx{it, func(ref, body string) { s.AddHumanComment(ref, body, "user-2", "Rota") }}
	},
}

func jiraReportFx(t *testing.T, version int, deployment string) keyReportFx {
	s := jiratest.New(t, jiratest.Options{Version: version})
	j, err := tracker.NewJira(connections.Connection{Name: "work", Kind: connections.KindJira, Site: s.URL, User: "me@example.com", Deployment: deployment}, "tok", "PROJ", "")
	if err != nil {
		t.Fatal(err)
	}
	return keyReportFx{j, func(ref, body string) {
		var wire any = body
		if version == 3 {
			wire = map[string]any{"type": "doc", "version": 1, "content": []any{map[string]any{"type": "paragraph", "content": []any{map[string]any{"type": "text", "text": body}}}}}
		}
		raw, err := json.Marshal(wire)
		if err != nil {
			t.Fatal(err)
		}
		s.AddHumanComment(ref, raw, "Me Myself")
	}}
}

// Reports cross the backlog seam on every key-based tracker: the own report is
// recognised and edited in place, a namesake's marker comment is never touched.
func TestPostReportOnKeyTrackers(t *testing.T) {
	const key = "<!-- rota:report review-quality sha=abcdef1 -->"
	for name, newFx := range keyReportTrackers {
		t.Run(name, func(t *testing.T) {
			fx := newFx(t)
			b := &Issues{Cfg: mustDecode(t, `{}`), Tracker: fx.tr, CountProof: stubCountProof}
			id, err := fx.tr.Create(b.ctx(), "Feature", "body", nil, "")
			if err != nil {
				t.Fatal(err)
			}
			ref := string(id)
			fx.foreign(ref, key)
			comments := func() []tracker.Comment {
				cs, err := fx.tr.Comments(b.ctx(), id)
				if err != nil {
					t.Fatal(err)
				}
				return cs
			}
			planted := comments()
			if line, _, _ := strings.Cut(planted[0].Body, "\n"); len(planted) != 1 || line != key {
				t.Fatalf("the planted comment must carry the marker: %+v", planted)
			}
			var own string
			for _, body := range []string{key + "\nFAIL\n", key + "\nFAIL\n", key + "\nPASS\n"} {
				if err := PostReport(b, ref, body); err != nil {
					t.Fatalf("post %q: %v", body, err)
				}
				cs := comments()
				if len(cs) != 2 || cs[0].Body != planted[0].Body || strings.TrimSpace(cs[1].Body) != strings.TrimSpace(body) {
					t.Fatalf("after %q: %+v", body, cs)
				}
				if own == "" {
					own = cs[1].ID
				} else if cs[1].ID != own {
					t.Fatalf("own report replaced, not edited: %s then %s", own, cs[1].ID)
				}
			}
		})
	}
}
