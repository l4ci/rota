package cli

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/l4ci/rota/internal/gittest"
	"github.com/l4ci/rota/internal/tracker"
	"github.com/l4ci/rota/internal/worker"
)

// A real merge followed by an unrelated push, at the forge boundary.
type landedCommitForge struct {
	worker.Forge
	t                   *testing.T
	origin, head, merge string
}

func (f *landedCommitForge) PRView(context.Context, int) (tracker.PRInfo, error) {
	state := "OPEN"
	if f.merge != "" {
		state = "MERGED"
	}
	return tracker.PRInfo{Head: "rota-worker/w1", HeadSHA: f.head, Base: "main", State: state, MergeSHA: f.merge, Body: decisionSectionsFixture}, nil
}
func (f *landedCommitForge) PRMergeable(context.Context, int) (tracker.Mergeability, error) {
	return tracker.Mergeability{State: tracker.MergeClean}, nil
}
func (f *landedCommitForge) PRRequestMerge(_ context.Context, _ int, o tracker.MergeOpts) error {
	if o.HeadSHA != f.head {
		return fmt.Errorf("merge pin %s differs from head %s", o.HeadSHA, f.head)
	}
	clone := f.t.TempDir()
	gittest.Run(f.t, clone, "clone", "-q", f.origin, ".")
	gittest.Run(f.t, clone, "merge", "--no-ff", "-q", "-m", "merge PR", "origin/rota-worker/w1")
	f.merge = gittest.Run(f.t, clone, "rev-parse", "HEAD")
	gittest.Run(f.t, clone, "commit", "-q", "--allow-empty", "-m", "later base commit")
	gittest.Run(f.t, clone, "push", "-q", "origin", "main")
	return nil
}

func TestWorkerGateReportsLandedCommit(t *testing.T) {
	for _, jsonMode := range []bool{false, true} {
		t.Run(fmt.Sprintf("json=%t", jsonMode), func(t *testing.T) {
			dir := workerProject(t, `{"forge":{"provider":"github"},"ship":{"review":"none"},"test":{"full":["test -f feature.txt"]}}`)
			origin := filepath.Join(t.TempDir(), "origin.git")
			gittest.Run(t, dir, "init", "-q", "--bare", "-b", "main", origin)
			gittest.Run(t, dir, "remote", "add", "origin", origin)
			gittest.Run(t, dir, "push", "-q", "origin", "main")
			var posted string
			deps := useForge(t, &forge{answer: func(_ string, args []string) (string, string, int) {
				call := strings.Join(args, " ")
				switch {
				case strings.HasPrefix(call, "pr view "):
					return `{"headRefName":"rota-worker/w1","body":""}`, "", 0
				case strings.HasPrefix(call, "api user"):
					return `{"login":"rota-user"}`, "", 0
				case strings.Contains(call, "-X POST"):
					for _, arg := range args {
						if body, ok := strings.CutPrefix(arg, "body="); ok {
							posted = body
						}
					}
					return `{"id":1}`, "", 0
				case strings.Contains(call, "/comments"):
					return `[]`, "", 0
				default:
					t.Fatalf("unexpected forge call: %s", call)
					return "", "", 1
				}
			}})
			if code, out, errs := rotaInWith(t, deps, dir, "worker", "pool", "init", "--slots", "1", "--base", "main"); code != 0 {
				t.Fatalf("pool: %d %s %s", code, out, errs)
			}
			wt := filepath.Join(dir, ".worktrees", "w1")
			write(t, filepath.Join(wt, "feature.txt"), "feature\n")
			gittest.Run(t, wt, "add", "feature.txt")
			gittest.Run(t, wt, "commit", "-q", "-m", "feature")
			gittest.Run(t, wt, "push", "-q", "origin", "HEAD")
			if _, err := worker.UpdateSlot(dir, "w1", func(s *worker.Slot) { s.SetPR("https://github.com/o/r/pull/7") }); err != nil {
				t.Fatal(err)
			}
			f := &landedCommitForge{t: t, origin: origin, head: gittest.Run(t, wt, "rev-parse", "HEAD")}
			deps.WorkerEnv = func() worker.Env {
				return worker.Env{Forge: func(string, string, tracker.Settings) (worker.Forge, error) { return f, nil }}
			}
			args := []string{"worker", "gate", "w1", "--base", "main", "--no-assign-check"}
			if jsonMode {
				args = append(args, "--json")
			}
			code, out, errs := rotaInWith(t, deps, dir, args...)
			if code != 0 {
				t.Fatalf("gate: %d %s %s", code, out, errs)
			}
			want := f.merge[:7]
			later := gittest.Run(t, dir, "rev-parse", "--short=7", "HEAD")
			if want == later {
				t.Fatal("fixture did not advance base after landing")
			}
			if jsonMode {
				if got := data(t, out)["sha"]; got != want {
					t.Errorf("JSON sha = %v, want landed %s (HEAD %s)", got, want, later)
				}
			} else if !strings.Contains(out, "-> main ("+want+")") {
				t.Errorf("text must name landed %s: %s", want, out)
			}
			if !strings.Contains(posted, "Merge commit: `"+want+"`") || !strings.Contains(posted, "<!-- rota:report gate sha="+want+" -->") {
				t.Errorf("posted report must name landed %s: %s; stderr %s", want, posted, errs)
			}
		})
	}
}
