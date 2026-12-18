package ship

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/l4ci/rota/internal/backlog"
	"github.com/l4ci/rota/internal/proc"
	"github.com/l4ci/rota/internal/tracker"
)

func TestShipWaitsForLaggingMergeSHA(t *testing.T) {
	reads := 0
	requested := false
	a, err := tracker.New(context.Background(), tracker.Settings{Provider: "github"}, "", t.TempDir(),
		tracker.WithExec(func(_ context.Context, cmd proc.Cmd) (proc.Result, error) {
			switch cmd.Args[1] {
			case "list":
				return proc.Result{Stdout: `[{"number":7,"headRefName":"feature","baseRefName":"main","isCrossRepository":false}]`}, nil
			case "merge":
				requested = true
				if !strings.Contains(strings.Join(cmd.Args, " "), "--match-head-commit verified-head") || !strings.Contains(strings.Join(cmd.Args, " "), "--delete-branch") {
					t.Errorf("ship merge must pin the verified head and delete its branch: %v", cmd.Args)
				}
				return proc.Result{}, nil
			case "view":
				if !requested {
					return proc.Result{Stdout: `{"headRefName":"feature","headRefOid":"verified-head","state":"OPEN"}`}, nil
				}
				reads++
				out := `{"state":"MERGED","mergeCommit":null}`
				if reads >= 2 {
					out = `{"state":"MERGED","mergeCommit":{"oid":"bbbb2222"}}`
				}
				return proc.Result{Stdout: out}, nil
			default:
				t.Fatalf("unexpected command: %v", cmd.Args)
				return proc.Result{}, nil
			}
		}, func(string) (string, error) { return "/fake", nil }),
		tracker.WithReadCache(tracker.NewReadCache()),
		func(c *tracker.CLI) { c.Sleep = func(time.Duration) {} })
	if err != nil {
		t.Fatal(err)
	}
	merged, err := MergePR(&backlog.Issues{Tracker: a}, 7, nil, nil)
	t.Logf("ship: post-merge reads=%d, confirmed=%v", reads, err == nil)
	if err != nil || merged.SHA != "bbbb222" {
		t.Fatalf("ship merged=%+v err=%v reads=%d, want bbbb222", merged, err, reads)
	}
	if reads != 2 {
		t.Errorf("reads=%d, want 2", reads)
	}
}
