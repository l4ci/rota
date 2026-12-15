package backlog

import (
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/l4ci/rota/internal/tracker"
)

func TestSetFieldParity(t *testing.T) {
	for _, backend := range []string{"file", "issues"} {
		t.Run(backend, func(t *testing.T) {
			listWant, listChanged := "", false
			listErr, listUnknownErr, listClosedErr := error(ErrInvalid), error(ErrInvalid), error(ErrInvalid)
			listMissingErr, listUnavailableErr := error(ErrInvalid), error(ErrInvalid)
			if backend == "file" {
				listWant, listChanged, listErr = "M01, M02", true, nil
				listUnknownErr, listClosedErr = ErrNotFound, ErrClosed
				listMissingErr, listUnavailableErr = ErrNotFound, ErrNotFound
			}
			for _, tc := range []struct {
				name, target, field, value, want string
				changed                          bool
				err                              error
			}{
				{"newline injection", "open", "related", "[B01]\n- **[B99] injected.** x", "[B01] - **[B99] injected.** x", true, nil},
				{"mixed case", "open", "ReLaTeD", "[B02]", "[B02]", true, nil},
				{"whitespace", "open", "repos", " web\r\n\t api\u2028 cli ", "web api cli", true, nil},
				{"controls and format", "open", "related", "[B02]\x1b[31m\x00\u202e \x1b[0m [F01]", "[B02] [F01]", true, nil},
				{"subsystem", "open", "subsystem", " core ", "core", true, nil},
				{"same value", "open", "related", " [F01]\n", "[F01]", false, nil},
				{"clear", "open", "related", " \n\t", "", true, nil},
				{"clear absent", "open", "repos", "", "", false, nil},
				{"milestone set", "open", "Milestone", " M01\n", "M01", true, nil},
				{"milestone clear absent", "open", "milestone", "", "", false, nil},
				{"milestone list", "open", "milestone", " M01 ,\nM02 ", listWant, listChanged, listErr},
				{"milestone list missing", "open", "milestone", "M01, M99", "", false, listMissingErr},
				{"milestone list malformed", "open", "milestone", "M01, later", "", false, ErrInvalid},
				{"milestone list empty entry", "open", "milestone", "M01,,M02", "", false, ErrInvalid},
				{"milestone format", "open", "milestone", "later", "", false, ErrInvalid},
				{"milestone missing", "open", "milestone", "M99", "", false, ErrNotFound},
				{"unknown field", "open", "since", "x", "", false, ErrInvalid},
				{"unknown field and item", "unknown", "NoPe", "x", "", false, ErrInvalid},
				{"unknown field and closed", "closed", "NoPe", "x", "", false, ErrInvalid},
				{"milestone list and unknown", "unknown", "milestone", "M01, M02", "", false, listUnknownErr},
				{"milestone list and closed", "closed", "milestone", "M01, M02", "", false, listClosedErr},
				{"unknown item", "unknown", "related", "x", "", false, ErrNotFound},
				{"closed item", "closed", "related", "x", "", false, ErrClosed},
				{"unknown field without storage", "unavailable", "NoPe", "x", "", false, ErrInvalid},
				{"milestone list without storage", "unavailable", "milestone", "M01, M02", "", false, listUnavailableErr},
				{"milestone format without storage", "unavailable", "milestone", "later", "", false, ErrInvalid},
			} {
				t.Run(tc.name, func(t *testing.T) {
					var b Backend
					refs := map[string]string{"open": "B01", "closed": "B08", "unknown": "B99"}
					if backend == "file" {
						b, _ = proj(t, rotaFiles(nil))
					} else {
						is := open(1, "type:bug")
						is.Body = "<!-- rota:fields\nRelated: [F01]\n-->"
						issues, tr := newIssues(t, `{}`, is, Issue{Key: tracker.NumKey(8), State: "closed", Labels: []string{"type:bug"}})
						tr.Milestones = []string{"M01 — Title M01", "M02 — Title M02"}
						b = issues
						refs = map[string]string{"open": "1", "closed": "8", "unknown": "99"}
					}
					ref := refs[tc.target]
					var before []Item
					if tc.target == "unavailable" {
						ref = refs["open"]
						if backend == "file" {
							b, _ = proj(t, nil)
						} else {
							b = &Issues{}
						}
					} else {
						var err error
						before, err = b.List(true)
						if err != nil {
							t.Fatal(err)
						}
					}
					changed, err := b.SetField(ref, tc.field, tc.value)
					if !errors.Is(err, tc.err) || changed != tc.changed {
						t.Fatalf("changed=%v err=%v, want %v, %v", changed, err, tc.changed, tc.err)
					}
					if tc.target == "unavailable" {
						return
					}
					if !changed {
						after, err := b.List(true)
						if err != nil || !reflect.DeepEqual(after, before) {
							t.Fatalf("no-op or refusal changed backlog: err=%v\nbefore: %+v\nafter: %+v", err, before, after)
						}
					}
					if tc.err != nil {
						if errors.Is(tc.err, ErrClosed) {
							var refusal *RefusedError
							if !errors.As(err, &refusal) || refusal.BlockedBy != "closed item" {
								t.Fatalf("closed refusal: %v", err)
							}
						}
						return
					}
					it, err := b.Get(ref)
					if err != nil {
						t.Fatal(err)
					}
					if got := it.Fields.Get(strings.ToLower(tc.field)); got != tc.want {
						t.Fatalf("field=%q, want %q", got, tc.want)
					}
					if _, err := b.Get(refs["unknown"]); !errors.Is(err, ErrNotFound) {
						t.Fatalf("injected item lookup: %v", err)
					}
					if f, ok := b.(*File); ok && strings.Contains(read(t, f, ".rota/BACKLOG.md"), "\n- **[B99]") {
						t.Fatal("value forged a backlog bullet")
					}
					if changed, err := b.SetField(ref, tc.field, tc.value); changed || err != nil {
						t.Fatalf("repeat was not a no-op: changed=%v err=%v", changed, err)
					}
				})
			}
		})
	}
}
