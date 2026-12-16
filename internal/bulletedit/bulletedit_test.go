package bulletedit

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/l4ci/rota/internal/bulletfmt"
)

var (
	errNone = errors.New("no match")
	errMany = errors.New("many match")
)

// fake is a store adapter over one in-memory topic. other lists titles a
// sibling file of the same namespace holds.
type fake struct {
	lines   []string
	other   []string
	skip    func(int) bool
	changes []Change
}

func (f *fake) Lines() []string { return f.lines }
func (f *fake) Skip(i int) bool { return f.skip != nil && f.skip(i) }
func (f *fake) Where() string   { return "in fake" }
func (f *fake) Refuse(r Refusal, frag string) error {
	if r == ManyMatch {
		return errMany
	}
	return errNone
}
func (f *fake) Find(title string) (string, bool, error) {
	if stored, ok := bulletfmt.FindTitle(strings.Join(f.lines, "\n"), title); ok {
		return stored, true, nil
	}
	for _, o := range f.other {
		if strings.EqualFold(o, title) {
			return o, true, nil
		}
	}
	return "", false, nil
}
func (f *fake) CheckFree(title string, self int) error {
	if _, ok, _ := f.Find(title); ok {
		return bulletfmt.ErrExists
	}
	return nil
}
func (f *fake) Commit(c Change) error { f.changes = append(f.changes, c); return nil }

const topic = "- **Alpha** — first\n- **Beta** — second\n  continued"

func TestReplaceTable(t *testing.T) {
	for _, tc := range []struct {
		name, old, new string
		other          []string
		skip           func(int) bool
		changed        bool
		err            error
		old2new        [2]string // retitle recorded in the change
		wantText       string
	}{
		{name: "retitle", old: "**Alpha**", new: "**Gamma**", changed: true, old2new: [2]string{"Alpha", "Gamma"},
			wantText: "- **Gamma** — first\n- **Beta** — second\n  continued"},
		{name: "body only", old: "first", new: "1st", changed: true, old2new: [2]string{"Alpha", "Alpha"},
			wantText: "- **Alpha** — 1st\n- **Beta** — second\n  continued"},
		{name: "case change in place", old: "**Alpha**", new: "**ALPHA**", changed: true, old2new: [2]string{"Alpha", "ALPHA"},
			wantText: "- **ALPHA** — first\n- **Beta** — second\n  continued"},
		{name: "title taken here", old: "**Alpha**", new: "**beta**", err: bulletfmt.ErrExists},
		{name: "title taken in the namespace", old: "**Alpha**", new: "**Delta**", other: []string{"delta"}, err: bulletfmt.ErrExists},
		{name: "no match", old: "absent", new: "x", err: errNone},
		{name: "several match", old: "—", new: "-", err: errMany},
		{name: "old equals new selects nothing", old: "absent", new: "absent"},
		{name: "marker refused", old: "- **Alpha**", new: "**Alpha**", err: bulletfmt.ErrInvalid},
		{name: "sub-index line is no bullet", old: "first", new: "1st", skip: func(i int) bool { return i == 0 }, err: errNone},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := &fake{lines: strings.Split(topic, "\n"), other: tc.other, skip: tc.skip}
			changed, err := Replace(f, tc.old, tc.new, func(title string) string { return "replace " + title })
			if !errors.Is(err, tc.err) {
				t.Fatalf("err = %v, want %v", err, tc.err)
			}
			if changed != tc.changed {
				t.Fatalf("changed = %v, want %v", changed, tc.changed)
			}
			if !changed {
				if len(f.changes) != 0 {
					t.Fatalf("committed %+v", f.changes)
				}
				return
			}
			c := f.changes[0]
			if got := strings.Join(c.Lines, "\n"); got != tc.wantText {
				t.Errorf("text = %q, want %q", got, tc.wantText)
			}
			if [2]string{c.OldTitle, c.NewTitle} != tc.old2new {
				t.Errorf("retitle = %q -> %q", c.OldTitle, c.NewTitle)
			}
		})
	}
}

func TestRemoveAndHitResolveByTitle(t *testing.T) {
	for _, tc := range []struct {
		title  string
		stored string
		err    error
	}{
		{"beta", "Beta", nil},
		{" ALPHA ", "Alpha", nil},
		{"gone", "", bulletfmt.ErrNotFound},
	} {
		t.Run(tc.title, func(t *testing.T) {
			f := &fake{lines: strings.Split(topic, "\n")}
			got, err := Remove(f, tc.title, "rm")
			if !errors.Is(err, tc.err) || got != tc.stored {
				t.Fatalf("Remove = %q, %v", got, err)
			}
			var recorded string
			h, herr := Hit(&fake{lines: strings.Split(topic, "\n")}, tc.title, func(s string) error { recorded = s; return nil })
			if !errors.Is(herr, tc.err) || h != tc.stored || recorded != tc.stored {
				t.Fatalf("Hit = %q (%q), %v", h, recorded, herr)
			}
			if tc.err == nil {
				c := f.changes[0]
				if c.Kind != KindRemove || c.Title != tc.stored || strings.Contains(strings.Join(c.Lines, "\n"), "**"+tc.stored+"**") {
					t.Fatalf("change = %+v", c)
				}
			}
		})
	}
}

func TestAddSkipsATitleTheNamespaceHolds(t *testing.T) {
	for _, tc := range []struct {
		title   string
		other   []string
		changed bool
		stored  string
	}{
		{"New", nil, true, ""},
		{"alpha", nil, false, "Alpha"},
		{"Elsewhere", []string{"elsewhere"}, false, "elsewhere"},
	} {
		t.Run(tc.title, func(t *testing.T) {
			f := &fake{lines: strings.Split(topic, "\n"), other: tc.other}
			res, err := Add(f, tc.title, fmt.Sprintf("- **%s** — x", tc.title), "add")
			if err != nil || res.Changed != tc.changed || res.Stored != tc.stored {
				t.Fatalf("Add = %+v, %v", res, err)
			}
			if (len(f.changes) == 1) != tc.changed {
				t.Fatalf("commits = %d", len(f.changes))
			}
		})
	}
}

func TestHitCasesOnFake(t *testing.T) {
	var lines []string
	for _, title := range HitBullets {
		lines = append(lines, "- **"+title+"** — body")
	}
	for _, tc := range HitCases {
		t.Run(tc.Name, func(t *testing.T) {
			var recorded string
			got, err := Hit(&fake{lines: lines}, tc.Typed, func(s string) error { recorded = s; return nil })
			if !errors.Is(err, tc.Err) || got != tc.Stored || recorded != tc.Stored {
				t.Fatalf("Hit = %q (%q), %v; want %q, %v", got, recorded, err, tc.Stored, tc.Err)
			}
		})
	}
}

func TestAddCasesOnFake(t *testing.T) {
	var lines []string
	for _, title := range HitBullets {
		lines = append(lines, "- **"+title+"** — body")
	}
	for _, tc := range AddCases {
		t.Run(tc.Name, func(t *testing.T) {
			f := &fake{lines: lines}
			res, err := Add(f, tc.Typed, "- **"+tc.Typed+"** — x", "add")
			if err != nil || res.Changed || res.Stored != tc.Stored || len(f.changes) != 0 {
				t.Fatalf("Add = %+v, %v; want stored %q, no change", res, err, tc.Stored)
			}
		})
	}
}
