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
