package backlog

import (
	"errors"
	"strings"
	"testing"
)

// Create and SetField share one field-value normalizer: a value stores the
// same way through either entry point, on both backends.
func TestCreateFieldsNormalizeLikeSetField(t *testing.T) {
	for _, backend := range []string{"file", "issues"} {
		t.Run(backend, func(t *testing.T) {
			milestones := "M01"
			in := " M01 \n"
			if backend == "file" {
				milestones, in = "M01, M02", " M01 ,\nM02 "
			}
			for _, tc := range []struct {
				name, field, value, want string
			}{
				{"controls and format", "Related", "[B02]\x1b[31m\x00\u202e \x1b[0m [F01]", "[B02] [F01]"},
				{"newline fold", "Related", "[B01]\n- **[B99] x", "[B01] - **[B99] x"},
				{"milestone", "Milestone", in, milestones},
			} {
				t.Run(tc.name, func(t *testing.T) {
					var b Backend
					if backend == "file" {
						b, _ = proj(t, rotaFiles(nil))
					} else {
						is, tr := newIssues(t, `{}`)
						tr.Milestones = []string{"M01 — Title M01", "M02 — Title M02"}
						b = is
					}
					res, err := b.Create(CreateInput{
						Kind:   "tasks",
						Title:  "Fix\x1b[31m the\u202e login flow",
						Desc:   "see\x1b[0m\u200b this",
						Fields: []Field{{tc.field, tc.value}},
					})
					if err != nil {
						t.Fatal(err)
					}
					it, err := b.Get(res.ID)
					if err != nil {
						t.Fatal(err)
					}
					if got := it.Fields.Get(strings.ToLower(tc.field)); got != tc.want {
						t.Fatalf("field = %q, want %q", got, tc.want)
					}
					if it.Title != "Fix the login flow" {
						t.Fatalf("title = %q", it.Title)
					}
					md, err := b.Markdown(-1)
					if err != nil {
						t.Fatal(err)
					}
					for _, bad := range []string{"\x1b", "\u202e", "\u200b", "\x00"} {
						if strings.Contains(md, bad) {
							t.Fatalf("backlog still holds %q:\n%s", bad, md)
						}
					}
				})
			}
		})
	}
}

func TestCreateRefusesFieldEmptyAfterSanitizing(t *testing.T) {
	b, _ := proj(t, rotaFiles(nil))
	_, err := b.Create(CreateInput{Kind: "tasks", Title: "Fix the thing", Fields: []Field{{"Related", "\x1b[31m\u202e"}}})
	if !errors.Is(err, ErrInvalid) {
		t.Fatalf("err = %v, want ErrInvalid", err)
	}
}
