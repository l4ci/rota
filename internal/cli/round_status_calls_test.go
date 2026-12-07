package cli

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/l4ci/rota/internal/proc"
	"github.com/l4ci/rota/internal/tracker"
)

// TestRoundStatusReadsTheForgeOnce pins the gh calls of one `round status` on
// a repo with seven open issues: no identical call is made twice, an issue the
// list returned is not viewed again, a label-filtered open list is answered
// from the open list, and the total stays small. The same cache serves every
// verb, so candidates and start get the same saving.
func TestRoundStatusReadsTheForgeOnce(t *testing.T) {
	root := gitRepo(t)
	if err := os.WriteFile(filepath.Join(root, ".rota", "config.json"),
		[]byte(`{"forge": {"provider": "github"}, "issues": {"source": "github"}}`), 0o666); err != nil {
		t.Fatal(err)
	}
	var issues []string
	for n := 1; n <= 7; n++ {
		issues = append(issues, fmt.Sprintf(`{"number":%d,"title":"item %d","body":"body","labels":[],"state":"OPEN"}`, n, n))
	}
	list := "[" + strings.Join(issues, ",") + "]"

	var mu sync.Mutex
	var calls []string
	deps := testDeps()
	deps.TrackerOptions = []tracker.Option{tracker.WithExec(func(_ context.Context, cmd proc.Cmd) (proc.Result, error) {
		mu.Lock()
		calls = append(calls, cmd.Name+" "+strings.Join(cmd.Args, " "))
		mu.Unlock()
		switch {
		case len(cmd.Args) > 1 && cmd.Args[0] == "issue" && cmd.Args[1] == "list" && !strings.Contains(strings.Join(cmd.Args, " "), "--label"):
			return proc.Result{Stdout: list}, nil
		case len(cmd.Args) > 1 && cmd.Args[0] == "issue" && cmd.Args[1] == "view":
			return proc.Result{Stdout: issues[0]}, nil
		}
		return proc.Result{Stdout: "[]"}, nil
	}, func(n string) (string, error) { return "/fake/" + n, nil })}

	if code, out, errOut := rotaInWith(t, deps, root, "--json", "round", "status"); code != 0 {
		t.Fatalf("status exit %d: %s %s", code, out, errOut)
	}
	seen := map[string]bool{}
	for _, c := range calls {
		if seen[c] {
			t.Errorf("call made twice: %s", c)
		}
		seen[c] = true
		if strings.Contains(c, "issue list --state open") && strings.Contains(c, "--label") {
			t.Errorf("a label-filtered open list went to the forge: %s", c)
		}
		if strings.Contains(c, " issue view ") {
			t.Errorf("a listed issue was viewed again: %s", c)
		}
	}
	if len(calls) > 11 { // 10 plus the one tracker milestone list the milestone scope reads (#4861)
		t.Errorf("%d forge calls, want at most 11:\n%s", len(calls), strings.Join(calls, "\n"))
	}
}
