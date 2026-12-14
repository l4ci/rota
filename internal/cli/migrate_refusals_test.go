package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/l4ci/rota/internal/migrate"
)

func TestMigrateIssuesSourceUserErrors(t *testing.T) {
	for _, rel := range []string{"bugs/B01.md", "plans"} {
		for _, apply := range []bool{false, true} {
			for _, jsonMode := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s/apply=%v/json=%v", rel, apply, jsonMode), func(t *testing.T) {
					root := issuesRepo(t, "https://github.com/o/r.git")
					path := filepath.Join(root, ".rota", rel)
					if strings.HasSuffix(rel, ".md") {
						if err := os.MkdirAll(path, 0o755); err != nil {
							t.Fatal(err)
						}
					} else {
						write(t, path, "not a directory")
					}
					d := testDeps()
					d.RecordMistakes = true
					built := false
					d.MigrateTracker = func(context.Context, string, any) (migrate.Tracker, error) {
						built = true
						return nil, fmt.Errorf("tracker must not be constructed")
					}
					before := migrationRefusalTree(t, root)
					o := trRunWith(t, d, root, "", migrationRefusalArgs("issues", apply, jsonMode)...)
					checkMigrationUserError(t, o, path, "permissions or contents", jsonMode)
					if built {
						t.Error("source refusal constructed the tracker")
					}
					if !reflect.DeepEqual(before, migrationRefusalTree(t, root)) {
						t.Error("source refusal changed local state (including progress, backlog or bugreport log)")
					}
				})
			}
		}
	}
}

func migrationRefusalArgs(verb string, apply, jsonMode bool) []string {
	args := []string{"migrate", verb}
	if apply {
		args = append(args, "--apply")
	}
	if jsonMode {
		args = append(args, "--json")
	}
	return args
}

func checkMigrationUserError(t *testing.T, o trOut, path, hint string, jsonMode bool) {
	t.Helper()
	if o.code != ExitUnavailable {
		t.Errorf("exit %d, want 5: %s %s", o.code, o.stdout, o.stderr)
	}
	diagnostic := o.stderr
	if jsonMode {
		var env map[string]any
		if err := json.Unmarshal([]byte(o.stdout), &env); err != nil {
			t.Fatal(err)
		}
		if get(env, "error", "code") != "unavailable" {
			t.Errorf("error code = %v", get(env, "error", "code"))
		}
		diagnostic = fmt.Sprint(get(env, "error", "message"), " ", get(env, "error", "hint"))
	}
	if !strings.Contains(diagnostic, path) || !strings.Contains(diagnostic, hint) || !strings.Contains(diagnostic, "permissions or contents") {
		t.Errorf("diagnosis must name %s and fix %q: %s", path, hint, diagnostic)
	}
	if strings.Contains(o.stdout+o.stderr, "bug in rota") || strings.Contains(o.stdout+o.stderr, "please report") {
		t.Errorf("user error claimed a rota bug: %s %s", o.stdout, o.stderr)
	}
}

func migrationRefusalTree(t *testing.T, root string) map[string]string {
	t.Helper()
	tree := map[string]string{}
	err := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			tree[path] = "directory"
			return nil
		}
		b, err := os.ReadFile(path)
		tree[path] = "file:" + string(b)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return tree
}
