package acceptance_test

import (
	"reflect"
	"strings"
	"testing"

	"github.com/l4ci/rota/internal/acceptance"
)

func TestFencedChecklistExampleIsLiteral(t *testing.T) {
	body := "## Acceptance\n\n- [ ] actual criterion\n\nExample output:\n\n```markdown\n- [ ] example only\n```\n"
	crits, dups := acceptance.Parse(body)
	want := []acceptance.Criterion{{Text: "actual criterion", Line: 3}}
	if !reflect.DeepEqual(crits, want) || len(dups) != 0 {
		t.Fatalf("Parse = %v, duplicates %v; want %v, no duplicates", crits, dups, want)
	}
	got, changed := acceptance.Number(body)
	wantBody := "## Acceptance\n\n- [ ] AC-1: actual criterion\n\nExample output:\n\n```markdown\n- [ ] example only\n```\n"
	if !changed || got != wantBody {
		t.Fatalf("Number = %q, changed %v; want %q", got, changed, wantBody)
	}
}

func TestFencedCriteriaShareOneInterpretation(t *testing.T) {
	for _, f := range []struct{ name, open, middle, close string }{
		{"backticks", "```markdown", "", "```"},
		{"tildes", "~~~markdown", "", "~~~"},
		{"longer close", "```markdown", "", "`````"},
		{"misleading closers", "````markdown", "```\n~~~\n```` trailing text\n", "`````"},
		{"indented CRLF", "   ~~~markdown\r", "", "   ~~~~\r"},
	} {
		for _, before := range []bool{true, false} {
			position := "after real criteria"
			if before {
				position = "before real criteria"
			}
			t.Run(f.name+"/"+position, func(t *testing.T) {
				literal := f.open + "\n- [ ] AC-4: duplicate example\r\n" + f.middle +
					"- [x] AC-99: maximum example\r\n## Example heading\n* [ ] unnumbered example\n" + f.close + "\n"
				real := "- [x] AC-4: kept  criterion\r\n  * [X] new  criterion\r\n- [ ]   \r\n"
				content, line := real+literal, 5
				if before {
					content, line = literal+real, 5+strings.Count(literal, "\n")
				}
				body := "Intro\n\n## Acceptance\r\n\n" + content + "\n## Notes\nuntouched\n- [ ] outside\n"
				want := []acceptance.Criterion{{ID: "AC-4", Text: "kept criterion", Line: line}, {Text: "new criterion", Line: line + 1}}
				crits, dups := acceptance.Parse(body)
				if !reflect.DeepEqual(crits, want) || len(dups) != 0 {
					t.Fatalf("Parse = %v, duplicates %v; want %v, no duplicates", crits, dups, want)
				}
				numbered, changed := acceptance.Number(body)
				wantBody := strings.Replace(body, "* [X] new  criterion", "* [X] AC-5: new  criterion", 1)
				if !changed || numbered != wantBody {
					t.Fatalf("Number = %q, changed %v; want %q", numbered, changed, wantBody)
				}
				if again, changed := acceptance.Number(numbered); changed || again != numbered {
					t.Fatalf("second Number changed literal content: %q, %v", again, changed)
				}
				want[1].ID = "AC-5"
				if ids := acceptance.IDs(body); !reflect.DeepEqual(ids, want) {
					t.Fatalf("IDs = %v; want %v", ids, want)
				}
				marks := []acceptance.Mark{
					{ID: "AC-4", Sha: "abc1234", Check: "tests", Text: "kept criterion"},
					{ID: "AC-5", Sha: "abc1234", Check: "tests", Text: "new criterion"},
				}
				covered := acceptance.Coverage(body, marks, func(_, _ string) (string, bool) { return "PASS", true })
				wantCoverage := []acceptance.Status{
					{ID: "AC-4", Text: "kept criterion", Proof: "abc1234:tests", Met: true},
					{ID: "AC-5", Text: "new criterion", Proof: "abc1234:tests", Met: true},
				}
				if !reflect.DeepEqual(covered, wantCoverage) {
					t.Fatalf("Coverage = %+v; want %+v", covered, wantCoverage)
				}
				appended, ok := acceptance.Append(numbered, "added criterion")
				wantAppend := strings.Replace(wantBody, "\n\n## Notes", "\n- [ ] AC-6: added criterion\n\n## Notes", 1)
				if !ok || appended != wantAppend {
					t.Fatalf("Append = %q, ok %v; want %q", appended, ok, wantAppend)
				}
			})
		}
	}
}

func TestOnlyFencedCriteriaNeedNoNumbers(t *testing.T) {
	for _, close := range []string{"```\n", ""} {
		body := "## Acceptance\n\n```markdown\n- [ ] AC-1: example\n- [ ] AC-1: duplicate example\n- [ ] unnumbered example\n" + close
		if crits, dups := acceptance.Parse(body); len(crits) != 0 || len(dups) != 0 {
			t.Errorf("Parse = %v, duplicates %v; want neither", crits, dups)
		}
		if got, changed := acceptance.Number(body); changed || got != body {
			t.Errorf("Number changed literal content: %q, %v", got, changed)
		}
		if got := acceptance.Coverage(body, nil, nil); len(got) != 0 {
			t.Errorf("Coverage requires examples: %+v", got)
		}
	}
}
