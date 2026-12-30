package cli

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
)

// On a key-based tracker --depends-on takes the project's own keys, the refs
// the round readiness check reads; another project's key is still refused.
func TestItemCreateDependsOnTrackerKey(t *testing.T) {
	f := newJiraFx(t, "dana")
	first := f.create(t, "Add the helper", "")
	create := func(args ...string) (int, string, string) {
		return rotaInWith(t, f.deps, f.root, append([]string{"--json", "item", "create"}, args...)...)
	}
	created := func(out string) string {
		t.Helper()
		is, err := f.it.Get(context.Background(), "PROJ-2", false)
		if err != nil {
			t.Fatalf("%v\n%s", err, out)
		}
		return is.Body
	}

	code, out, errOut := create("--kind", "tasks", "--title", "Move callers to the helper", "--depends-on", "proj-1")
	if code != 0 {
		t.Fatalf("create: %d %s %s", code, out, errOut)
	}
	if body := created(out); !strings.Contains(body, "## Depends on\n\n- "+first.String()) {
		t.Errorf("body = %q", body)
	}
	if code, out, _ := rotaInWith(t, f.deps, f.root, "--json", "round", "candidates"); code != 0 || !strings.Contains(out, "PROJ-1 is not done") {
		t.Errorf("readiness does not hold PROJ-2 on PROJ-1: %d %s", code, out)
	}

	batch := filepath.Join(t.TempDir(), "batch.json")
	write(t, batch, `[{"kind":"tasks","title":"Drop the old helper","dependsOn":"PROJ-2"}]`)
	if code, out, errOut := create("--batch-file", batch); code != 0 {
		t.Errorf("batch: %d %s %s", code, out, errOut)
	}

	code, out, errOut = create("--kind", "tasks", "--title", "Wait for another team", "--depends-on", "OTHER-3")
	if code != ExitUsage || !strings.Contains(errOut, "OTHER-3") {
		t.Errorf("another project's key: %d %s %s", code, out, errOut)
	}
}

// `item create` prints a bare number on GitHub and GitLab, so --depends-on takes
// it, and stores #N, the only number the round readiness check reads. The other
// backends have no bare-number ids, so there it stays a refusal.
func TestItemCreateDependsOnPrintedNumber(t *testing.T) {
	fake := issueFixture()
	root, deps := trackerProject(t, issuesConfig), withTracker(t, fake)
	create := func(args ...string) string {
		t.Helper()
		code, env, stderr := rotaRunWith(t, deps, append([]string{"--json", "-C", root, "item", "create"}, args...)...)
		if code != 0 {
			t.Fatalf("create %v: exit %d: %s", args, code, stderr)
		}
		id, _ := issueGet(issueData(t, env), "id").(string)
		return id
	}
	dependsOn := func(id string) {
		t.Helper()
		if body := fake.Issues[len(fake.Issues)-1].Body; !strings.HasSuffix(body, "## Depends on\n\n- #"+id) {
			t.Errorf("body = %q, want a dependency on #%s", body, id)
		}
	}

	first := create("--kind", "tasks", "--title", "Add the new helper")
	create("--kind", "tasks", "--title", "Move callers to the helper", "--depends-on", first)
	dependsOn(first)

	batch := filepath.Join(t.TempDir(), "batch.json")
	write(t, batch, `[{"kind":"tasks","title":"Drop the old helper","dependsOn":"`+first+`"}]`)
	create("--batch-file", batch)
	dependsOn(first)

	for name, cfg := range map[string]string{
		"file": "",
		"jira": `{"issues": {"source": "jira", "jira": {"project": "PROJ"}}}`,
	} {
		code, _, stderr := rotaRunWith(t, deps, "--json", "-C", trackerProject(t, cfg), "item", "create",
			"--kind", "tasks", "--title", "Wait for a number", "--depends-on", "7")
		if code != ExitUsage || !strings.Contains(stderr, "not an item reference") {
			t.Errorf("%s: exit %d: %s", name, code, stderr)
		}
	}
}
