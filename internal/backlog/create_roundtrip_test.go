package backlog

import (
	"errors"
	"strings"
	"testing"
)

// What File.Create writes, its own readers read back: a title with '*' and a
// description with line breaks stay one bullet the listings show.
func TestFileCreateRoundTrips(t *testing.T) {
	for _, tc := range []struct{ name, title, want string }{
		{"single star", "Fix glob *.go matching in scan", "Fix glob .go matching in scan"},
		{"double star", "Support **/*.go globs", "Support /.go globs"},
		{"star at the end", "Drop the trailing *", "Drop the trailing"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, _ := proj(t, rotaFiles(nil))
			res, err := f.Create(CreateInput{Kind: "tasks", Title: tc.title, Desc: "first\nsecond\n\nthird",
				Fields: []Field{{"Milestone", "M01"}}, Body: []byte("body\n"), HasBody: true})
			if err != nil {
				t.Fatal(err)
			}
			rows, err := f.Rows()
			if err != nil {
				t.Fatal(err)
			}
			var row *Row
			for i := range rows {
				if rows[i].ID == res.ID {
					row = &rows[i]
				}
			}
			if row == nil {
				t.Fatalf("Rows omits %s:\n%s", res.ID, read(t, f, ".rota/BACKLOG.md"))
			}
			items, err := f.List(false)
			if err != nil {
				t.Fatal(err)
			}
			if len(items) != len(rows) {
				t.Errorf("List has %d items, Rows %d", len(items), len(rows))
			}
			it, err := f.Get(res.ID)
			if err != nil {
				t.Fatal(err)
			}
			if row.Title != tc.want || it.Title != tc.want {
				t.Errorf("title: Rows %q, Get %q, want %q", row.Title, it.Title, tc.want)
			}
			if row.Fields != it.Fields || it.Fields.Milestone != "M01" || it.Fields.Detail == "" || it.Fields.Since == "" {
				t.Errorf("fields: Rows %+v, Get %+v", row.Fields, it.Fields)
			}
			if !strings.Contains(it.Line, "** first second third Detail: ") {
				t.Errorf("line = %q", it.Line)
			}

			// Closing moves the whole item: no line of it stays in the open section.
			if _, err := f.Complete(res.ID, CompleteInput{Commit: "abc1234", Date: "2026-01-02", Reason: "dropped"}); err != nil {
				t.Fatal(err)
			}
			open, _, _ := strings.Cut(read(t, f, ".rota/BACKLOG.md"), "## Completed")
			if strings.Contains(open, "second") {
				t.Errorf("left behind in the open section:\n%s", open)
			}
		})
	}
}

func TestFileCreateRefusesTitleOfStars(t *testing.T) {
	f, _ := proj(t, rotaFiles(nil))
	before := read(t, f, ".rota/counters.json")
	if _, err := f.Create(CreateInput{Kind: "tasks", Title: "** *"}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("err = %v, want ErrInvalid", err)
	}
	if read(t, f, ".rota/counters.json") != before {
		t.Error("a refused title burned an ID")
	}
}
