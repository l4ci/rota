package cli

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/l4ci/rota/internal/backlog"
	"github.com/l4ci/rota/internal/backlog/trackertest"
	"github.com/l4ci/rota/internal/jsonx"
	"github.com/l4ci/rota/internal/tracker"
)

// planCheckRun sets item 7 up with a plan and, when design is not empty, a
// design note, then runs plan check on it. The fixture body of item 7 has no
// `## Acceptance` section.
func planCheckRun(t *testing.T, design, tasks string) (int, map[string]any, string) {
	t.Helper()
	root := trackerProject(t, issuesConfig)
	deps := withTracker(t, issueFixture())
	run := func(args ...string) {
		t.Helper()
		if code, env, stderr := issueRunWith(t, deps, root, args...); code != 0 {
			t.Fatalf("%v: %d %v %s", args, code, env, stderr)
		}
	}
	if design != "" {
		run("design", "add", "7", "--title", "Export design")
		run("design", "put", "7", "--body-file", bodyFile(t, design))
	}
	run("plan", "add", "#7", "--title", "Export plan")
	run("plan", "put", "#7", "--body-file", bodyFile(t, "## Goal\n\ng\n\n## Tasks\n\n"+tasks))
	code, env, stderr := issueRunWith(t, deps, root, "plan", "check", "#7")
	msg := stderr
	if e, ok := env["error"].(*jsonx.Object); ok {
		m, _ := e.Get("message")
		s, _ := m.(string)
		msg += s
	}
	return code, ddata(t, env), msg
}

const planCheckTask = "- **T1** — parse\n  - Serves: AC-1\n  - Verify: go test ./parse\n"

func TestPlanCheckOnlyNumbersTrustedDecisions(t *testing.T) {
	root := trackerProject(t, issuesConfig)
	fake := acceptFixture()
	fake.Issues[0].Body = "## Acceptance\n\n- [ ] AC-1: it parses\n"
	fake.Issues[0].Comments = []tracker.Comment{
		{ID: "11", Author: "writer", Body: "<!-- rota:comment decision -->\nFirst\x1b\a decision\nsecond line"},
		{ID: "12", Author: "stranger", Body: "<!-- rota:comment decision -->\nUNTRUSTED middle"},
		{ID: "13", Author: "writer", Body: "<!-- rota:comment decision -->\n" + strings.Repeat("界", 65)},
		{ID: "14", Author: "stranger", Body: "<!-- rota:comment decision -->\nUNTRUSTED last"},
	}
	deps := withTracker(t, writerFake{fake, map[string]bool{"writer": true}})
	for _, args := range [][]string{
		{"plan", "add", "#7", "--title", "Export"},
		{"plan", "put", "#7", "--body-file", bodyFile(t, "## Goal\n\ng\n\n## Tasks\n\n"+strings.Replace(planCheckTask, "  - Verify:", "  - Honors: D1, D2\n  - Verify:", 1))},
	} {
		if code, env, stderr := issueRunWith(t, deps, root, args...); code != 0 {
			t.Fatalf("%v: exit %d: %v %s", args, code, env, stderr)
		}
	}
	code, env, stderr := issueRunWith(t, deps, root, "plan", "check", "#7")
	d := ddata(t, env)
	want := []any{"D1: First decision", "D2: " + strings.Repeat("界", 60)}
	if code != 0 || !reflect.DeepEqual(d["decisions"], want) {
		t.Fatalf("exit %d, decisions %v, want %v: %s", code, d["decisions"], want, stderr)
	}
	out, err := json.Marshal(env)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(out)+stderr, "UNTRUSTED") {
		t.Fatalf("untrusted decision leaked: %s %s", out, stderr)
	}
	text := trRunWith(t, deps, root, "", "plan", "check", "#7")
	if text.code != 0 || strings.Contains(text.stdout+text.stderr, "UNTRUSTED") || !strings.Contains(text.stdout, "D2: "+strings.Repeat("界", 60)) {
		t.Fatalf("text output: %+v", text)
	}
}

type planDecisionTrust struct {
	*trackertest.Fake
	trust func(string) (bool, error)
}

func (f planDecisionTrust) CanPush(_ context.Context, author string) (bool, error) {
	return f.trust(author)
}

func TestPlanCheckDecisionTrustSources(t *testing.T) {
	for _, tc := range []struct {
		name, source string
		trust        func(string) (bool, error)
		keep         bool
	}{
		{name: "non-writer", source: "github", trust: func(string) (bool, error) { return false, nil }},
		{name: "lookup failure", source: "github", trust: func(string) (bool, error) { return false, errors.New("permission unavailable") }},
		{name: "GitLab without trust", source: "gitlab", keep: true},
		{name: "Jira without trust", source: "jira", keep: true},
		{name: "Linear without trust", source: "linear", keep: true},
		{name: "It's a Plan without trust", source: "itsaplan", keep: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := trackerProject(t, `{"issues":{"source":"`+tc.source+`"}}`)
			fake := acceptFixture()
			fake.Issues[0].Body = "## Acceptance\n\n- [ ] AC-1: it parses\n"
			fake.Issues[0].Comments = []tracker.Comment{{ID: "11", Author: "someone", Body: "<!-- rota:comment decision -->\nDecision text"}}
			if tc.name == "lookup failure" {
				fake.Issues[0].Comments = append(fake.Issues[0].Comments, tracker.Comment{ID: "12", Author: "other", Body: "<!-- rota:comment decision -->\nSecond"})
			}
			var tr backlog.Tracker = fake
			if tc.trust != nil {
				tr = planDecisionTrust{fake, tc.trust}
			}
			deps := withTracker(t, tr)
			tasks := planCheckTask
			if tc.keep {
				tasks = strings.Replace(tasks, "  - Verify:", "  - Honors: D1\n  - Verify:", 1)
			}
			for _, args := range [][]string{
				{"plan", "add", "#7", "--title", "Export"},
				{"plan", "put", "#7", "--body-file", bodyFile(t, "## Goal\n\ng\n\n## Tasks\n\n"+tasks)},
			} {
				if code, env, stderr := issueRunWith(t, deps, root, args...); code != 0 {
					t.Fatalf("%v: exit %d: %v %s", args, code, env, stderr)
				}
			}
			code, env, stderr := issueRunWith(t, deps, root, "plan", "check", "#7")
			d := ddata(t, env)
			if code != 0 {
				t.Fatalf("plan check: exit %d: %v %s", code, env, stderr)
			}
			if tc.keep {
				if !reflect.DeepEqual(d["decisions"], []any{"D1: Decision text"}) || !reflect.DeepEqual(d["warnings"], []any{"decision trust check skipped: this tracker cannot report who has write access"}) {
					t.Fatalf("unavailable trust: %v", d)
				}
				text := trRunWith(t, deps, root, "", "plan", "check", "#7")
				if text.code != 0 || !strings.Contains(text.stdout, "warn: decision trust check skipped:") {
					t.Fatalf("missing text disclosure: %+v", text)
				}
			} else {
				for _, key := range []string{"decisions", "unknownDecisions", "uncoveredDecisions"} {
					if _, present := d[key]; present {
						t.Fatalf("untrusted decision added %s: %v", key, d)
					}
				}
				warned, _ := d["warnings"].([]any)
				if tc.name == "lookup failure" {
					if len(warned) != 1 || strings.Contains(warned[0].(string), "\n") || !strings.Contains(warned[0].(string), "comment 11") || !strings.Contains(warned[0].(string), "comment 12") || !strings.Contains(warned[0].(string), "permission unavailable") {
						t.Fatalf("lookup failure not disclosed in data.warnings: %v", d["warnings"])
					}
					text := trRunWith(t, deps, root, "", "plan", "check", "#7")
					if text.code != 0 || !strings.Contains(text.stdout, "warn: decision author access could not be checked") || strings.Contains(text.stdout, "\ncomment 12") {
						t.Fatalf("missing text disclosure: %+v", text)
					}
				} else if len(warned) != 0 {
					t.Fatalf("unexpected warnings: %v", warned)
				}
			}
		})
	}
}

// Criteria in the design note do not count: no gate reads them, so plan check
// must not pass on them. The message names the verb that moves them.
func TestPlanCheckNoAcceptanceInBody(t *testing.T) {
	for name, design := range map[string]string{"no design": "", "design with ids": "## Acceptance\n\n- [ ] AC-1: it parses\n"} {
		for _, tasks := range []string{planCheckTask, ""} {
			code, d, msg := planCheckRun(t, design, tasks)
			if code != 1 || d["ok"] != false || !strings.Contains(msg, "issue body") || !strings.Contains(msg, "rota item section set") {
				t.Errorf("%s, tasks %q: exit %d data %v message %q", name, tasks, code, d, msg)
			}
		}
	}
}

func TestPlanCheckNamesTaskShape(t *testing.T) {
	code, _, msg := planCheckRun(t, "",
		"### T1: parse\n\nServes: AC-1\nVerify: go test ./parse\n")
	for _, want := range []string{"- **T1**", "Serves:", "Verify:"} {
		if code != 1 || !strings.Contains(msg, want) {
			t.Fatalf("heading tasks: exit %d, message %q lacks %q", code, msg, want)
		}
	}
	code, env, _ := issueRun(t, t.TempDir(), "plan", "check", "--help")
	help, _ := ddata(t, env)["details"].(string)
	if code != 0 || !strings.Contains(help, "- **T1**") || !strings.Contains(help, "Serves:") || !strings.Contains(help, "Verify:") {
		t.Fatalf("help: exit %d details %q", code, help)
	}
}
