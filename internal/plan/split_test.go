package plan

import (
	"strings"
	"testing"
)

func TestSplitTaskIgnoresFencedExamples(t *testing.T) {
	for _, fence := range exampleFences {
		if fence.close == "" {
			continue // a real task after an unclosed example is still literal
		}
		t.Run(fence.name, func(t *testing.T) {
			example := fence.open + exampleTasks + fence.close
			real := "- **T1** — Parse export records\n  - Serves: AC-2\n  - Verify: true\n"
			body := "## Tasks\n\n" + example + real + "\n## After\nUntouched.\n"
			task, err := TaskForSplit(body, "## Acceptance\n\n- [ ] AC-2: records parse\n", "T1")
			if err != nil {
				t.Fatalf("select real task after example: %v", err)
			}
			if task.Title != "Parse export records" || task.Criteria != "- [ ] AC-2: records parse\n" {
				t.Fatalf("selected example instead of real task: %+v", task)
			}
			delegated := task.Delegate(body, "42", "#42")
			if !strings.Contains(delegated, example) || !strings.HasSuffix(delegated, "## After\nUntouched.\n") || strings.Contains(delegated, real) {
				t.Fatalf("delegation rewrote neighboring content: %s", delegated)
			}
		})
	}
}

func TestSplitTaskRetainsCriterionDetails(t *testing.T) {
	body := "## Tasks\r\n\r\n- **T3** — Parse export records\r\n  - Serves: AC-3, AC-8\r\n  - Honors: D1\r\n  - Verify: true\r\n\r\n## After\r\nUntouched.\r\n"
	criteria := "## Acceptance\n\n- [x] AC-3: records parse\n  - Accepts CRLF input.\n\n- [ ] AC-8: malformed records fail\n\n## Out of scope\n\nPrinting."
	task, err := TaskForSplit(body, criteria, "T3")
	if err != nil {
		t.Fatal(err)
	}
	want := "- [ ] AC-3: records parse\n  - Accepts CRLF input.\n- [ ] AC-8: malformed records fail\n"
	if task.Criteria != want {
		t.Fatalf("criteria: %q, want %q", task.Criteria, want)
	}
	delegated := task.Delegate(body, "42", "#42")
	if !strings.HasSuffix(delegated, "## After\r\nUntouched.\r\n") || !strings.Contains(delegated, "Honors: D1") {
		t.Fatalf("delegation lost surrounding bytes or decision coverage: %q", delegated)
	}
}

func TestSplitTaskIgnoresPlaceholderServesAndHonors(t *testing.T) {
	stub := "_(AC-n of the item's acceptance criteria; several allowed: AC-1, AC-2)_"
	body := "## Tasks\n\n- **T1** — Parse export records\n  - Serves: " + stub + "\n  - Honors: _(D-n, e.g. D1)_\n  - Verify: true\n"
	criteria := "## Acceptance\n\n- [ ] AC-1: records parse\n- [ ] AC-2: malformed records fail\n"
	_, err := TaskForSplit(body, criteria, "T1")
	if err == nil || !strings.Contains(err.Error(), "needs Serves") {
		t.Fatalf("stub Serves must refuse like plan check's orphan, got %v", err)
	}
	if r := Check(body, []string{"AC-1", "AC-2"}, nil); len(r.Orphans) != 1 {
		t.Fatalf("plan check orphan expected: %+v", r)
	}
	real := strings.Replace(body, stub, "AC-2", 1)
	task, err := TaskForSplit(real, criteria, "T1")
	if err != nil {
		t.Fatal(err)
	}
	if got := task.Delegate(real, "42", "#42"); strings.Contains(got, "Honors") {
		t.Fatalf("placeholder Honors copied into delegation: %s", got)
	}
}

// The last criterion ends where the acceptance section does, also under a
// heading variant whose level another heading shares.
func TestSplitTaskReadsAcceptedHeading(t *testing.T) {
	body := "## Tasks\n\n- **T1** — Parse export records\n  - Serves: AC-1\n  - Verify: true\n"
	task, err := TaskForSplit(body, "### Acceptance criteria\n\n- [ ] AC-1: records parse\n\n### Notes\n\nProse.\n", "T1")
	if err != nil || task.Criteria != "- [ ] AC-1: records parse\n" {
		t.Fatalf("criteria %q, err %v", task.Criteria, err)
	}
}
