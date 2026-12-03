package cli

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"github.com/l4ci/rota/internal/gittest"
	"github.com/l4ci/rota/internal/proc"
	"github.com/l4ci/rota/internal/tracker"
	"github.com/l4ci/rota/internal/worker"
)

// Both landing commands explain how a final slice can close its issue and how
// an intermediate slice can keep it open, in text and in the JSON error hint.
func TestWorkerGateAndTrainPartialSliceHint(t *testing.T) {
	dir := workerProject(t, `{"forge":{"provider":"github"},"issues":{"source":"github"},"test":{"full":["true"]}}`)
	deps := testDeps()
	const prURL = "https://github.com/o/r/pull/7"
	const body = "Closes #5\n" + decisionSectionsFixture
	var headSHA string
	deps.TrackerOptions = []tracker.Option{tracker.WithExec(func(_ context.Context, cmd proc.Cmd) (proc.Result, error) {
		line := strings.Join(cmd.Args, " ")
		switch {
		case strings.HasPrefix(line, "pr list"):
			b, _ := json.Marshal([]map[string]any{{"number": 7, "title": "slice", "isCrossRepository": false, "headRefName": "w1", "url": prURL, "body": body}})
			return proc.Result{Stdout: string(b)}, nil
		case strings.HasPrefix(line, "pr view"):
			b, _ := json.Marshal(map[string]any{"headRefName": "w1", "headRefOid": headSHA, "baseRefName": "main", "state": "OPEN", "title": "slice", "body": body})
			return proc.Result{Stdout: string(b)}, nil
		case strings.HasPrefix(line, "api graphql"):
			return proc.Result{Stdout: `{"data":{"repository":{"pullRequest":{"closingIssuesReferences":{"nodes":[{"number":5}]}}}}}`}, nil
		case strings.HasPrefix(line, "issue view"):
			return proc.Result{Stdout: `{"number":5,"title":"sliced issue","state":"OPEN","labels":[{"name":"partial-slice"}]}`}, nil
		}
		return proc.Result{Stdout: "[]"}, nil
	}, func(n string) (string, error) { return "/fake/" + n, nil })}
	if code, out, errOut := rotaInWith(t, deps, dir, "worker", "pool", "init", "--slots", "1", "--base", "main"); code != 0 {
		t.Fatalf("init: %d %s %s", code, out, errOut)
	}
	wt := filepath.Join(dir, ".worktrees", "w1")
	gittest.Run(t, wt, "branch", "-m", "w1")
	write(t, filepath.Join(wt, "feature.txt"), "slice\n")
	gittest.Run(t, wt, "add", "feature.txt")
	gittest.Run(t, wt, "commit", "-q", "-m", "slice")
	origin := filepath.Join(t.TempDir(), "origin.git")
	gittest.Run(t, dir, "init", "-q", "--bare", origin)
	gittest.Quiet(t, origin)
	gittest.Run(t, dir, "remote", "add", "origin", origin)
	gittest.Run(t, dir, "push", "-q", "origin", "main")
	gittest.Run(t, wt, "push", "-q", "origin", "w1")
	headSHA = gittest.Run(t, wt, "rev-parse", "HEAD")
	if err := worker.Update(dir, func(d *worker.Doc) {
		d.Slot("w1").SetTask("#5")
		d.Slot("w1").SetBranch("w1")
		d.Slot("w1").SetPR(prURL)
	}); err != nil {
		t.Fatal(err)
	}
	const hint = "drop the closing keyword for #5 from the PR body (use `Refs`), or, if this is the last slice, remove the partial-slice label from #5 or pass --final-slice (train: `--final-slice w1`)"
	for _, command := range [][]string{{"gate"}, {"gate", "--check-only"}, {"train"}} {
		for _, asJSON := range []bool{false, true} {
			t.Run(strings.Join(command, " ")+"/json="+map[bool]string{false: "false", true: "true"}[asJSON], func(t *testing.T) {
				args := append([]string{"worker"}, command...)
				args = append(args, "w1", "--base", "main", "--no-assign-check")
				if asJSON {
					args = append([]string{"--json"}, args...)
				}
				code, out, errOut := rotaInWith(t, deps, dir, args...)
				if code != 4 {
					t.Fatalf("exit %d, want 4: %s %s", code, out, errOut)
				}
				if asJSON {
					var envelope struct {
						Error struct{ Hint string }
					}
					if err := json.Unmarshal([]byte(out), &envelope); err != nil {
						t.Fatal(err)
					}
					d := data(t, out)
					if d["verdict"] != "closes" || d["blockedBy"] != "closes" || d["changed"] != false || envelope.Error.Hint != hint {
						t.Errorf("unexpected refusal: %s", out)
					}
				} else if !strings.Contains(out+errOut, hint) {
					t.Errorf("missing hint %q: %s %s", hint, out, errOut)
				}
			})
		}
	}
}
