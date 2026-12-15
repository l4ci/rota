package backlog

import (
	"strings"
	"testing"
)

func TestIssueDisplayTitlesAgree(t *testing.T) {
	for _, tc := range []struct {
		raw, display, bullet string
	}{
		{"  Fix **login**\nflow.  ", "Fix login flow", "Fix login flow."},
		{" ** \n ", "(untitled)", "(untitled)."},
		{"Wait...", "Wait", "Wait..."},
		{"Why?", "Why?", "Why?"},
	} {
		t.Run(tc.raw, func(t *testing.T) {
			b, f := rrOne(t)
			f.Fake.Issues[0].Title = tc.raw
			item, err := b.Get("1")
			if err != nil {
				t.Fatal(err)
			}
			status, err := b.Status("1")
			if err != nil {
				t.Fatal(err)
			}
			queue, err := b.ReviewQueue()
			if err != nil || len(queue) == 0 {
				t.Fatalf("queue = %v, err = %v", queue, err)
			}
			for surface, got := range map[string]string{"item": item.Title, "status": status.Title, "queue": queue[0].Title} {
				if got != tc.display {
					t.Errorf("%s title = %q, want %q", surface, got, tc.display)
				}
			}
			if !strings.Contains(item.Line, tc.bullet+"**") {
				t.Errorf("bullet lost punctuation or title: %q, want %q", item.Line, tc.bullet)
			}
		})
	}
}
