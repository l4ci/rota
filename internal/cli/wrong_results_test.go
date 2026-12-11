package cli

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/l4ci/rota/internal/gittest"
	"github.com/l4ci/rota/internal/proc"
	"github.com/l4ci/rota/internal/tracker"
	"github.com/l4ci/rota/internal/worker"
)

// A refused gate still prints the notes it collected, whether it refuses on its
// record checks or on an error from a step (#4693).
func TestWorkerGatePrintsNotesWhenItDoesNotPass(t *testing.T) {
	for _, badStore := range []bool{false, true} {
		name := map[bool]string{false: "record gaps", true: "unreadable verdict store"}[badStore]
		t.Run(name, func(t *testing.T) {
			dir := workerProject(t, `{"forge":{"provider":"github"},"issues":{"source":"github"},"ship":{"review":"none"},"test":{"full":["true"]}}`)
			deps := testDeps()
			const prURL = "https://github.com/o/r/pull/7"
			// Without the decision sections the gate refuses on its record checks.
			body := "Closes #5\n"
			if badStore {
				body += decisionSectionsFixture
			}
			var headSHA string
			deps.TrackerOptions = []tracker.Option{tracker.WithExec(func(_ context.Context, cmd proc.Cmd) (proc.Result, error) {
				line := strings.Join(cmd.Args, " ")
				switch {
				case strings.HasPrefix(line, "pr list"):
					b, _ := json.Marshal([]map[string]any{{"number": 7, "title": "t", "isCrossRepository": false, "headRefName": "w1", "url": prURL, "body": body}})
					return proc.Result{Stdout: string(b)}, nil
				case strings.HasPrefix(line, "pr view"):
					b, _ := json.Marshal(map[string]any{"headRefName": "w1", "headRefOid": headSHA, "baseRefName": "main", "state": "OPEN", "title": "t", "body": body})
					return proc.Result{Stdout: string(b)}, nil
				case strings.HasPrefix(line, "api graphql"):
					return proc.Result{ExitCode: 1, Stderr: "boom"}, nil
				case strings.HasPrefix(line, "issue view"):
					return proc.Result{Stdout: `{"number":5,"title":"i","state":"OPEN","labels":[]}`}, nil
				}
				return proc.Result{Stdout: "[]"}, nil
			}, func(n string) (string, error) { return "/fake/" + n, nil })}
			if code, out, errOut := rotaInWith(t, deps, dir, "worker", "pool", "init", "--slots", "1", "--base", "main"); code != 0 {
				t.Fatalf("init: %d %s %s", code, out, errOut)
			}
			wt := filepath.Join(dir, ".worktrees", "w1")
			gittest.Run(t, wt, "branch", "-m", "w1")
			write(t, filepath.Join(wt, "feature.txt"), "f\n")
			gittest.Run(t, wt, "add", "feature.txt")
			gittest.Run(t, wt, "commit", "-q", "-m", "f")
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
			if badStore {
				write(t, filepath.Join(dir, ".rota", "verdicts.json"), "{not json")
			}
			code, out, errOut := rotaInWith(t, deps, dir, "worker", "gate", "w1", "--base", "main", "--no-assign-check")
			if code != 4 {
				t.Fatalf("exit %d, want 4: %s %s", code, out, errOut)
			}
			if !strings.Contains(errOut, "CLOSING-REFS-UNKNOWN w1") {
				t.Errorf("exit %d lost the note:\n%s%s", code, out, errOut)
			}
		})
	}
}

// The brief carries the same diffs from a subdirectory as from the root (#4693).
func TestReviewBriefFromSubdirectory(t *testing.T) {
	plain, _ := reviewProject(t)
	sub := filepath.Join(plain, "sub")
	if err := os.MkdirAll(sub, 0o777); err != nil {
		t.Fatal(err)
	}
	root := trRun(t, plain, "", "review", "brief", "feat/x")
	gittest.Run(t, plain, "config", "diff.relative", "true")
	got := trRun(t, sub, "", "review", "brief", "feat/x")
	if root.code != 0 || got.code != 0 {
		t.Fatalf("exit root %d sub %d: %s", root.code, got.code, got.stderr)
	}
	if !strings.Contains(root.stdout, "+extra") {
		t.Fatalf("root brief lacks the diff:\n%s", root.stdout)
	}
	if got.stdout != root.stdout {
		t.Errorf("subdirectory brief differs:\n%s", got.stdout)
	}
}

// Findings name the right file and line for added "++" lines, names git quotes
// and names with a space, under any diff prefix config (#4693).
func TestReviewScaffoldingNamesFileAndLine(t *testing.T) {
	for _, cfg := range []string{"", "diff.noprefix", "diff.mnemonicPrefix", "core.quotePath"} {
		t.Run("config="+cfg, func(t *testing.T) {
			repo := newRepo(t, t.TempDir(), "proj", "main")
			if cfg != "" {
				gittest.Run(t, repo, "config", cfg, "true")
			}
			gittest.Run(t, repo, "checkout", "-q", "-b", "feat/y")
			write(t, filepath.Join(repo, "a.txt"), "++ counter\n-- x\nplaceholder\n")
			write(t, filepath.Join(repo, "b c.txt"), "placeholder\n")
			write(t, filepath.Join(repo, "q\"x.txt"), "placeholder\n")
			write(t, filepath.Join(repo, "zé2.txt"), "placeholder\n")
			gittest.Run(t, repo, "add", "a.txt", "b c.txt", "q\"x.txt", "zé2.txt")
			gittest.Run(t, repo, "commit", "-q", "-m", "files")
			o := trRun(t, repo, "", "review", "scaffolding", "feat/y", "--base", "main")
			if o.code != 0 {
				t.Fatalf("exit %d: %s", o.code, o.stderr)
			}
			want := "a.txt:3:placeholder\nb c.txt:1:placeholder\nq\"x.txt:1:placeholder\nzé2.txt:1:placeholder"
			if got := strings.TrimRight(o.stdout, "\n"); got != want {
				t.Errorf("findings:\n%s\nwant:\n%s", got, want)
			}
		})
	}
}

// An unreadable verdict store refuses the Iron Law and reset decisions rather
// than reading as empty (#4693).
func TestDebugDecisionsRefuseAnUnreadableStore(t *testing.T) {
	for _, args := range [][]string{
		{"debug", "counter", "init", "B07"},
		{"debug", "counter", "record-attempt", "--hypothesis", "h", "--commit", "abc"},
		{"debug", "reset", "B07", "--reason", "r"},
		{"debug", "work-fix", "reset", "B07", "--reason", "r"},
	} {
		t.Run(strings.Join(args[:len(args)-2], " ")+" "+args[len(args)-2], func(t *testing.T) {
			dir := gitRepo(t)
			if args[2] == "record-attempt" {
				if code, _, errOut := rotaIn(t, dir, "debug", "counter", "init", "B07"); code != 0 {
					t.Fatalf("init: %d %s", code, errOut)
				}
			}
			write(t, filepath.Join(dir, ".rota", "verdicts.json"), "{not json")
			code, out, errOut := rotaIn(t, dir, args...)
			if code != 4 || !strings.Contains(out+errOut, "unparseable") {
				t.Errorf("exit %d, want 4 naming the unparseable store: %s%s", code, out, errOut)
			}
		})
	}
}

// A bad tag in any record refuses the batch before anything is filed (#4693).
// rota:tree-scan
func TestItemCreateBatchBadTagFilesNothing(t *testing.T) {
	root := trackerProject(t, "")
	bl := filepath.Join(root, ".rota", "BACKLOG.md")
	const empty = "# TODO\n\n## Bugs\n\n## Tasks\n\n## Completed\n"
	write(t, bl, empty)
	batch := filepath.Join(t.TempDir(), "batch.json")
	write(t, batch, `[{"kind":"tasks","title":"Alpha seam extraction"},{"kind":"tasks","title":"Beta helper cleanup","tag":"P1"}]`)
	code, out, errOut := rotaIn(t, root, "item", "create", "--batch-file", batch)
	if code != 2 || !strings.Contains(out+errOut, "record 2: invalid tag 'P1' for tasks (tasks take no tag)") {
		t.Errorf("exit %d: %s%s", code, out, errOut)
	}
	if b, _ := os.ReadFile(bl); string(b) != empty {
		t.Errorf("a record was filed:\n%s", b)
	}
}
