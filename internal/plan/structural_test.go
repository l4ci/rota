package plan

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/l4ci/rota/internal/section"
)

const structuralHead = "## Tasks\n\n"
const exampleTasks = "- **T1** — example\n  - Serves: AC-1\n  - Honors: D1\n  - Files: docs/a.md, docs/b.md, docs/c.md\n  - Verify: true\n- T2 — another example\n"

// Every public reader gets the same examples, including misleading shorter,
// different-character and text-suffixed closers within an outer example.
var exampleFences = []struct{ name, open, close string }{
	{"backticks", "```markdown\n", "```\n"},
	{"tildes", "~~~markdown\n", "~~~\n"},
	{"longer close", "```markdown\n", "`````\n"},
	{"nested example", "````markdown\n```markdown\n~~~\n```` trailing text\n", "```\n`````\n"},
	{"indented under sub-bullet", "    ~~~markdown\n", "    ~~~~\n"},
	{"unterminated", "```markdown\n", ""},
}

func TestFencedPlanTaskIsLiteral(t *testing.T) {
	for _, f := range exampleFences {
		t.Run(f.name, func(t *testing.T) {
			body := structuralHead + f.open + exampleTasks + f.close
			want := Report{NoTasks: true, Uncovered: []string{"AC-1"}, UncoveredDecisions: []string{"D1"}}
			if got := Check(body, []string{"AC-1"}, []string{"D1"}); !reflect.DeepEqual(got, want) || got.Ok() {
				t.Errorf("Check = %+v, want %+v", got, want)
			}
			if got := CheckSize(body, Limits{MaxTasks: 1, MaxFilesPerTask: 2}); len(got) != 0 {
				t.Errorf("CheckSize = %v, want no warnings", got)
			}
			checkStructuralDocs(t, body, nil)
		})
	}
}

func TestFencedPlanSemanticsAreLiteral(t *testing.T) {
	for _, f := range exampleFences {
		t.Run(f.name, func(t *testing.T) {
			// The second real task precedes the example so unterminated fences
			// have the same expected result as closed ones.
			body := structuralHead + "* T1 — real\n  Serves: AC-1\n  * Honors: D1\n  * Files: src/a.go\n  * Verify: true\n" +
				"- **T2** — real\n  - Files: docs/real.md\n" + f.open +
				"- **T9** — example\n  - Serves: AC-2, AC-99\n  - Honors: D2, D99\n  - Verify: true\n  - Files:\n    - docs/example.md\n    - docs/another.md\n" + f.close
			want := Report{Uncovered: []string{"AC-2"}, Orphans: []string{"T2"}, NoVerify: []string{"T2"}, UncoveredDecisions: []string{"D2"}}
			if got := Check(body, []string{"AC-1", "AC-2"}, []string{"D1", "D2"}); !reflect.DeepEqual(got, want) {
				t.Errorf("Check = %+v, want %+v", got, want)
			}
			if got := CheckSize(body, Limits{MaxTasks: 2, MaxFilesPerTask: 1}); len(got) != 0 {
				t.Errorf("CheckSize = %v, want no warnings", got)
			}
			checkStructuralDocs(t, body, []string{"docs/real.md"})
		})
	}
}

func TestPlanReadersResumeAfterExample(t *testing.T) {
	// Fenced nested Verify/Files entries cannot satisfy their parent bullets.
	// Real nested entries after the closer still count, with blank skipping.
	tasks := "* T1 — real\r\n  Serves: AC-1\r\n  * Honors: D1\r\n  * Verify:\r\n    ```sh\r\n    * example command\r\n    ```\r\n\r\n    * true\r\n  * Files:\r\n    ~~~markdown\r\n    * docs/example.md\r\n    ~~~~\r\n\r\n    * `docs/real.md`\r\n" +
		"- **T2** — real\r\n  - Serves: AC-2\r\n  - Honors: D2\r\n  - Files: `docs/a.md`; `docs/b.md`\r\n  - Verify: true\r\n"
	body := "## Tasks\r\n" + tasks + "## After\r\nignored\r\n"
	if got := Check(body, []string{"AC-1", "AC-2"}, []string{"D1", "D2"}); !got.Ok() || got.NoTasks {
		t.Errorf("Check = %+v, want sound plan", got)
	}
	wantWarnings := []string{"T2 names 2 files (plan.maxFilesPerTask is 1): consider splitting it"}
	if got := CheckSize(body, Limits{MaxTasks: 2, MaxFilesPerTask: 1}); !reflect.DeepEqual(got, wantWarnings) {
		t.Errorf("CheckSize = %v, want %v", got, wantWarnings)
	}
	checkStructuralDocs(t, body, []string{"docs/real.md", "docs/a.md", "docs/b.md"})
	if got := section.Body(body, "Tasks"); got != "\n"+tasks {
		t.Errorf("raw Tasks body = %q, want %q", got, "\n"+tasks)
	}
}

func TestPlanFencedNestedEntriesDoNotVerify(t *testing.T) {
	body := structuralHead + "- T1 — real\n  - Serves: AC-1\n  - Verify:\n    ```sh\n    - true\n    ```\n"
	want := Report{NoVerify: []string{"T1"}}
	if got := Check(body, []string{"AC-1"}, nil); !reflect.DeepEqual(got, want) {
		t.Fatalf("Check = %+v, want %+v", got, want)
	}
}

func TestUnfencedPlanExamplesStillCount(t *testing.T) {
	body := structuralHead + exampleTasks
	want := Report{Orphans: []string{"T2"}, NoVerify: []string{"T2"}}
	if got := Check(body, []string{"AC-1"}, []string{"D1"}); !reflect.DeepEqual(got, want) {
		t.Errorf("Check = %+v, want %+v", got, want)
	}
	warnings := []string{
		"plan has 2 tasks (plan.maxTasks is 1): consider splitting it into dependent items",
		"T1 names 3 files (plan.maxFilesPerTask is 2): consider splitting it",
	}
	if got := CheckSize(body, Limits{MaxTasks: 1, MaxFilesPerTask: 2}); !reflect.DeepEqual(got, warnings) {
		t.Errorf("CheckSize = %v, want %v", got, warnings)
	}
	checkStructuralDocs(t, body, []string{"docs/a.md", "docs/b.md", "docs/c.md"})
}

// checkStructuralDocs uses a missing docs home to expose every interpreted
// path, and checks that validation leaves the saved Markdown byte-for-byte.
func checkStructuralDocs(t *testing.T, body string, want []string) {
	t.Helper()
	root := t.TempDir()
	dir := filepath.Join(root, ".rota", "plans")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "M01-B01.md")
	content := "---\nkey: M01-B01\n---\n" + body
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	ms, text, err := ValidateDocs(root, "M01-B01")
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, m := range ms {
		got = append(got, m.Path)
		if !strings.Contains(m.Issue, "expected doc home ") || m.TargetRepo != "" || m.Suggestion != "" {
			t.Errorf("unexpected mismatch: %+v", m)
		}
	}
	if !reflect.DeepEqual(got, want) || (text == "") != (len(want) == 0) {
		t.Errorf("ValidateDocs paths = %v, text = %q; want %v", got, text, want)
	}
	stored, err := os.ReadFile(path)
	if err != nil || string(stored) != content {
		t.Errorf("stored document changed: %q, %v", stored, err)
	}
}
