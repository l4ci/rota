package extknowledge

import (
	"context"
	"strings"
	"testing"

	"github.com/l4ci/rota/internal/gittest"
)

func TestKnowledgeFencesAcrossCountQueryAddAndSplit(t *testing.T) {
	for _, fence := range []string{"```", "~~~"} {
		t.Run(fence, func(t *testing.T) {
			f := newFixture(t, "")
			literal := fence + "md\n- **Example** — standalone <!-- 2026-01-01 seen:go@1.0 -->\n" + fence
			whole := "- **Real** — entry <!-- 2026-01-01 seen:go@1.0 -->\n  " + fence + "md\n- **Nested** — nested literal\n\n  " + fence + "\n  after"
			body := "# Go\n\n" + literal + "\n\n" + whole + "\n"
			gittest.Write(t, f.a, "topics/go.md", body)
			gittest.Run(t, f.a, "add", "topics/go.md")
			gittest.Run(t, f.a, "commit", "-qm", "fenced examples")
			gittest.Run(t, f.a, "push", "-q")
			c := f.clone()
			topics, err := c.Topics()
			if err != nil || len(topics) != 1 || topics[0].Bullets != 1 {
				t.Fatalf("topics = %+v, %v; want one Go bullet", topics, err)
			}
			res, err := c.QueryWith([]string{"Go"}, QueryOpts{Project: map[string]string{"go": "2.0"}})
			if err != nil || len(res.Recheck) != 1 || res.Recheck[0].Title != "Real" || !strings.Contains(res.Text, literal) {
				t.Fatalf("query = %+v, %v; literal example must stay unchanged", res, err)
			}
			matched, err := c.MatchWith([]string{"standalone"}, []string{"Go"}, nil)
			if err != nil || matched.N != 0 {
				t.Fatalf("matched fenced example = %+v, %v", matched, err)
			}
			matched, err = c.MatchWith([]string{"nested"}, []string{"Go"}, nil)
			if err != nil || matched.N != 1 || !strings.Contains(matched.Text, whole) {
				t.Fatalf("matched continuation = %+v, %v", matched, err)
			}
			wr, err := c.Add(context.Background(), AddIn{Topic: "Go", Title: "Example", Body: "added.", Date: "2026-01-02"})
			if err != nil || !wr.Changed {
				t.Fatalf("add = %+v, %v; literal title must be free", wr, err)
			}
			want := strings.Replace(body, whole, "- **Example** — added. <!-- 2026-01-02 -->\n"+whole, 1)
			if got := readIn(t, f, "topics/go.md"); got != want {
				t.Fatalf("add inserted inside a fence: got %q, want %q", got, want)
			}
			split, _, err := c.Split(context.Background(), SplitIn{Topic: "Go", Plan: &SplitPlan{Subtopics: []SplitSubtopic{{Name: "Details", Titles: []string{"Real"}}}}})
			if err != nil || split.Left != 1 || len(split.Subtopics) != 1 || split.Subtopics[0].Bullets != 1 {
				t.Fatalf("split = %+v, %v", split, err)
			}
			if got := readIn(t, f, "topics/go/details.md"); got != "# Go: Details\n\n"+whole+"\n" {
				t.Fatalf("split broke continuation fence: %q", got)
			}
			if got := readIn(t, f, "topics/go/README.md"); !strings.Contains(got, literal) || strings.Contains(got, "**Nested**") {
				t.Fatalf("split broke standalone fence: %q", got)
			}
		})
	}
}
