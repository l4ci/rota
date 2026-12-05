package tracker

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/l4ci/rota/internal/marker"
	"github.com/l4ci/rota/internal/tracker/jiratest"
)

// richADF holds nodes and marks the Markdown reading cannot write back.
const richADF = `{"type":"doc","version":1,"content":[` +
	`{"type":"mediaSingle","content":[{"type":"media","attrs":{"id":"m1","type":"file","collection":"c"}}]},` +
	`{"type":"paragraph","content":[{"type":"mention","attrs":{"id":"u1","text":"@Alice"}},` +
	`{"type":"text","text":" gone","marks":[{"type":"strike"}]},` +
	`{"type":"text","text":" both","marks":[{"type":"strong"},{"type":"em"}]}]},` +
	`{"type":"table","content":[{"type":"tableRow","content":[{"type":"tableCell","content":[` +
	`{"type":"paragraph","content":[{"type":"text","text":"cell"}]}]}]}]}]}`

// richIssue creates a Cloud issue with a fields block, then gives it a
// description as a person would write it in Jira.
func richIssue(t *testing.T, j *Jira, adf string) (IssueKey, string) {
	t.Helper()
	ctx := context.Background()
	k := mustCreate(t, j, "t", marker.FieldsBlock([]string{"Priority: P1"}), nil, "")
	in := map[string]any{"fields": map[string]any{"description": json.RawMessage(adf)}}
	if err := j.rest.Do(ctx, "PUT", "/issue/"+string(k), in, nil); err != nil {
		t.Fatal(err)
	}
	is, err := j.Get(ctx, k, false)
	if err != nil {
		t.Fatal(err)
	}
	text, _, ok := marker.SplitFields(is.Body)
	if !ok {
		t.Fatalf("no fields block in %q", is.Body)
	}
	return k, text
}

func editBodyTo(t *testing.T, j *Jira, k IssueKey, body string) string {
	t.Helper()
	ctx := context.Background()
	if err := j.Edit(ctx, k, IssueEdit{Body: &body}); err != nil {
		t.Fatal(err)
	}
	is, err := j.Get(ctx, k, false)
	if err != nil {
		t.Fatal(err)
	}
	return is.Body
}

func TestJiraFieldEditKeepsRichDescription(t *testing.T) {
	j, s := fakeJira(t, jiratest.Options{})
	k, text := richIssue(t, j, richADF)
	before := s.Description(string(k))

	changed := marker.JoinFields(text, marker.FieldsBlock([]string{"Priority: P2", "Related: ENG-9"}))
	if got := editBodyTo(t, j, k, changed); got != changed {
		t.Errorf("body = %q, want %q", got, changed)
	}
	if after := s.Description(string(k)); after != before {
		t.Errorf("fields edit rewrote the description:\n%s\nwant\n%s", after, before)
	}

	// dropping the block, with a trailing newline, is still a fields-only edit
	if got := editBodyTo(t, j, k, text+"\n"); got != text {
		t.Errorf("body = %q, want %q", got, text)
	}
	if after := s.Description(string(k)); after != before {
		t.Errorf("clearing the fields rewrote the description: %s", after)
	}
}

func TestJiraTextEditStillWritesDescription(t *testing.T) {
	j, s := fakeJira(t, jiratest.Options{})
	k, _ := richIssue(t, j, richADF)
	block := marker.FieldsBlock([]string{"Priority: P1"})

	changed := marker.JoinFields("new text", block)
	if got := editBodyTo(t, j, k, changed); got != changed {
		t.Errorf("body = %q, want %q", got, changed)
	}
	if d := s.Description(string(k)); !strings.Contains(d, "new text") || strings.Contains(d, "mediaSingle") {
		t.Errorf("description not replaced: %s", d)
	}

	if got := editBodyTo(t, j, k, block); got != block {
		t.Errorf("body = %q, want %q", got, block)
	}
	if d := s.Description(string(k)); d != "" {
		t.Errorf("description not cleared: %s", d)
	}
}

func TestJiraBodyEditWritesNothingWhenDescriptionUnreadable(t *testing.T) {
	j, s := fakeJira(t, jiratest.Options{})
	k, text := richIssue(t, j, richADF)
	before := s.Description(string(k))
	props, _ := s.Property(string(k), propFields)

	s.FailRequest("GET ", 400)
	body := marker.JoinFields(text, marker.FieldsBlock([]string{"Priority: P3"}))
	if err := j.Edit(context.Background(), k, IssueEdit{Body: &body}); err == nil {
		t.Fatal("Edit succeeded without reading the description")
	}
	after, _ := s.Property(string(k), propFields)
	if s.Description(string(k)) != before || string(after) != string(props) {
		t.Error("a failed read still wrote the issue")
	}
}
