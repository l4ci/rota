package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"path/filepath"
	"strings"
	"testing"

	"github.com/l4ci/rota/internal/design"
	"github.com/l4ci/rota/internal/gittest"
	"github.com/l4ci/rota/internal/proc"
	"github.com/l4ci/rota/internal/tracker"
)

// Separate invocations share a remote note and a Git common state directory,
// but keep their own real adapter caches. Prime a read before another writer
// changes the note, then mutate through that same Store.
func TestDesignDocumentMutationsRefreshAcrossWorktrees(t *testing.T) {
	root := trackerProject(t, issuesConfig)
	gittest.Init(t, root, "main")
	gittest.Run(t, root, "add", ".rota/config.json")
	gittest.Run(t, root, "commit", "-qm", "fixture")
	other := filepath.Join(t.TempDir(), "linked")
	gittest.Run(t, root, "worktree", "add", "-qb", "other", other)
	note := "<!-- rota:design -->\noriginal"
	execute := func(_ context.Context, cmd proc.Cmd) (proc.Result, error) {
		joined := strings.Join(cmd.Args, " ")
		switch {
		case len(cmd.Args) > 1 && cmd.Args[0] == "issue" && cmd.Args[1] == "view":
			return proc.Result{Stdout: `{"number":7,"title":"Export","state":"OPEN","labels":[{"name":"type:feature"}]}`}, nil
		case strings.Contains(joined, "-X DELETE"):
			note = ""
			return proc.Result{}, nil
		case strings.Contains(joined, "-X POST"), strings.Contains(joined, "-X PATCH"):
			for _, arg := range cmd.Args {
				if strings.HasPrefix(arg, "body=") {
					note = strings.TrimPrefix(arg, "body=")
				}
			}
			return proc.Result{Stdout: `{"id":1}`}, nil
		case len(cmd.Args) > 0 && cmd.Args[0] == "api" && strings.Contains(joined, "/comments"):
			comments := []map[string]any{}
			if note != "" {
				comments = append(comments, map[string]any{"id": 1, "body": note, "user": map[string]string{"login": "me"}})
			}
			out, err := json.Marshal(comments)
			return proc.Result{Stdout: string(out)}, err
		default:
			return proc.Result{}, fmt.Errorf("unexpected forge command: %v", cmd.Args)
		}
	}
	newStore := func(dir, id string) design.Store {
		d := testDeps()
		d.Getwd = func() (string, error) { return dir, nil }
		d.Getenv = func(string) string { return "" }
		d.TrackerOptions = []tracker.Option{tracker.WithExec(execute, func(n string) (string, error) { return "/fake/" + n, nil })}
		s, _, err := openDesign(&Ctx{Deps: d, Stderr: io.Discard}, id)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	a, b := newStore(root, "F7"), newStore(other, "#7")
	prime := func() {
		t.Helper()
		if _, err := a.Read("7"); err != nil {
			t.Fatal(err)
		}
	}
	prime()
	if _, err := b.Replace("#7", "remote"); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Update("F7", func(old string) (string, error) { return old + " amended", nil }); err != nil {
		t.Fatal(err)
	}
	if got, err := b.Read("7"); err != nil || got != "remote amended\n" {
		t.Fatalf("fresh callback: %q, %v", got, err)
	}
	prime()
	if _, err := b.Replace("7", "other"); err != nil {
		t.Fatal(err)
	}
	if changed, err := a.Replace("7", "remote amended"); err != nil || !changed {
		t.Fatalf("stale no-op: changed=%v err=%v", changed, err)
	}
	prime()
	if err := b.Remove("7"); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Replace("7", "must not recreate"); exitCodeOf(err) != 3 {
		t.Fatalf("replace missing: %v", err)
	}
	if err := a.Create("F7", "recreated"); err != nil {
		t.Fatal(err)
	}
	prime()
	if err := b.Remove("7"); err != nil {
		t.Fatal(err)
	}
	if err := a.Remove("7"); exitCodeOf(err) != 3 {
		t.Fatalf("remove missing: %v", err)
	}
}
