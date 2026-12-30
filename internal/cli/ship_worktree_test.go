package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/l4ci/rota/internal/gittest"
	"github.com/l4ci/rota/internal/initproj"
	"github.com/l4ci/rota/internal/status"
)

// Use a throwaway clone and a local origin: this regression must never run
// destructive ship code against the developer's checkout or round slots.
func TestShipPRPreservesSlotWorktree(t *testing.T) {
	shipDeterministic(t)
	for _, where := range []string{"inside", "outside"} {
		for _, dirty := range []bool{false, true} {
			t.Run(where+map[bool]string{false: "/clean", true: "/dirty"}[dirty], func(t *testing.T) {
				seed := shipFixture(t, "")
				work := filepath.Join(t.TempDir(), "clone")
				gittest.Run(t, seed, "clone", "-q", "--no-local", seed, work)
				branch := "nia/366-ship-worktree"
				shipBranchOf(t, work, branch, [3]string{"feature.txt", "feat: work", ""})
				wt := filepath.Join(work, ".worktrees", "nia")
				gittest.Run(t, work, "worktree", "add", "-q", wt, branch)
				write(t, filepath.Join(work, ".rota", "workers.json"), `{"slots":[{"name":"nia","worktree":".worktrees/nia"}]}`)
				if dirty {
					write(t, filepath.Join(wt, "feature.txt"), "uncommitted\n")
					write(t, filepath.Join(wt, "untracked.txt"), "untracked\n")
				}
				dir := work
				if where == "inside" {
					dir = filepath.Join(wt, "nested")
					if err := os.Mkdir(dir, 0755); err != nil {
						t.Fatal(err)
					}
				}
				before := gittest.Run(t, work, "worktree", "list", "--porcelain")
				o := trRunWith(t, useForge(t, shipPRForge("https://example.test/pull/366")), dir, "body", "ship", "pr", branch, "--title", "Fix", "--body-file", "-")
				if o.code != 0 {
					t.Errorf("ship pr: exit %d: %s", o.code, o.stderr)
				}
				if _, err := os.Stat(filepath.Join(wt, "feature.txt")); err != nil {
					t.Fatalf("slot worktree was removed: %v", err)
				}
				if got := gittest.Run(t, work, "worktree", "list", "--porcelain"); got != before {
					t.Errorf("worktrees changed:\n%s", got)
				}
				if _, err := os.Stat(dir); err != nil {
					t.Errorf("cwd removed: %v", err)
				}
				if dirty {
					for file, want := range map[string]string{"feature.txt": "uncommitted\n", "untracked.txt": "untracked\n"} {
						got, err := os.ReadFile(filepath.Join(wt, file))
						if err != nil || string(got) != want {
							t.Errorf("%s lost: %q, %v", file, got, err)
						}
					}
				}
				if !strings.Contains(o.stdout, "/pull/366") {
					t.Errorf("PR not opened: %+v", o)
				}
			})
		}
	}
}

func TestShipMergeProtectsWorktrees(t *testing.T) {
	shipDeterministic(t)
	for _, kind := range []string{"unregistered", "slot", "cwd", "cwd-symlink", "tracked", "staged", "untracked", "ignored", "owned"} {
		t.Run(kind, func(t *testing.T) {
			seed := shipFixture(t, "")
			work := filepath.Join(t.TempDir(), "clone")
			gittest.Run(t, seed, "clone", "-q", "--no-local", seed, work)
			branch := "nia/366-ship-worktree"
			shipBranchOf(t, work, branch, [3]string{"feature.txt", "feat: work", ""})
			wt := filepath.Join(work, ".claude", "worktrees", branch)
			gittest.Run(t, work, "worktree", "add", "-q", wt, branch)
			if kind != "unregistered" {
				rel, _ := filepath.Rel(work, wt)
				if _, err := status.Add(work, time.Now(), branch, "", nil, rel, false); err != nil {
					t.Fatal(err)
				}
			}
			if kind == "slot" {
				// A slot can have a nonstandard path and a stale cycle record.
				write(t, filepath.Join(work, ".rota", "workers.json"), `{"slots":[{"name":"nia","worktree":".claude/worktrees/nia/366-ship-worktree"}]}`)
			}
			dir := work
			if strings.HasPrefix(kind, "cwd") {
				dir = filepath.Join(wt, "nested")
				if err := os.Mkdir(dir, 0755); err != nil {
					t.Fatal(err)
				}
				if kind == "cwd-symlink" {
					alias := filepath.Join(t.TempDir(), "alias")
					if err := os.Symlink(dir, alias); err != nil {
						t.Fatal(err)
					}
					dir = alias
				}
			}
			switch kind {
			case "tracked", "staged":
				write(t, filepath.Join(wt, "feature.txt"), "uncommitted\n")
				if kind == "staged" {
					gittest.Run(t, wt, "add", "feature.txt")
				}
			case "untracked", "ignored":
				write(t, filepath.Join(wt, "scratch.txt"), "uncommitted\n")
				if kind == "ignored" {
					write(t, filepath.Join(work, ".git", "info", "exclude"), "scratch.txt\n")
				}
			}
			head := gittest.Run(t, work, "rev-parse", "main")
			before := gittest.Run(t, wt, "status", "--porcelain", "--untracked-files=all", "--ignored")
			o := trRun(t, dir, "merge: work", "ship", "merge", branch, "--body-file", "-")
			if kind == "owned" {
				if o.code != 0 {
					t.Fatalf("owned cleanup: %+v", o)
				}
				if _, err := os.Stat(wt); !os.IsNotExist(err) {
					t.Errorf("owned worktree left: %v", err)
				}
				return
			}
			if o.code != ExitRefused {
				t.Errorf("unsafe cleanup should refuse: %+v", o)
			}
			if _, err := os.Stat(filepath.Join(wt, "feature.txt")); err != nil {
				t.Fatalf("worktree removed: %v", err)
			}
			if got := gittest.Run(t, wt, "status", "--porcelain", "--untracked-files=all", "--ignored"); got != before {
				t.Errorf("worktree changed: %s", got)
			}
			if got := gittest.Run(t, work, "rev-parse", "main"); got != head {
				t.Errorf("refused merge changed main")
			}
		})
	}
}

// cycleWorktree starts B01 as a work.isolation worktree cycle and commits a
// change for it, so the state the cycle records comes from the worktree.
func cycleWorktree(t *testing.T) (root, branch, wt string) {
	t.Helper()
	shipDeterministic(t)
	root = workRepo(t, `{"forge": {"provider": "local"}, "issues": {"source": "file"}, "work": {"isolation": "worktree"}}`)
	write(t, filepath.Join(root, ".gitignore"), initproj.MergeGitignore("", false))
	gittest.Run(t, root, "commit", "-q", "-am", "ignore")
	runOKWith(t, workDeps(""), root, 0, "work", "start", "B01")
	branch = "rota/b01-quick-switch-overlay"
	wt = filepath.Join(root, ".claude", "worktrees", branch)
	shipCommit(t, wt, "fix.txt", "fix: overlay [B01]", "")
	return root, branch, wt
}

func TestShipLandsACycleProvenInItsWorktree(t *testing.T) {
	root, branch, wt := cycleWorktree(t)
	if o := trRunWith(t, workDeps(""), wt, "", "proof", "record", "B01", "--", "test", "-f", "fix.txt"); o.code != 0 {
		t.Fatalf("proof record: %+v", o)
	}
	// The write must take the lock that writers in the main checkout take.
	sidecar := filepath.Join(".rota", "bugs", "B01.proof.lock")
	if _, err := os.Stat(filepath.Join(root, sidecar)); err != nil {
		t.Errorf("main checkout's lock not taken: %v", err)
	}
	if _, err := os.Stat(filepath.Join(wt, sidecar)); !os.IsNotExist(err) {
		t.Errorf("the worktree has a lock of its own: %v", err)
	}
	if o := trRunWith(t, workDeps(""), wt, "", "verdict", "add", branch, "--kind", "review-quality", "--verdict", "PASS"); o.code != 0 {
		t.Fatalf("verdict add: %+v", o)
	}
	// The verdict report is in the item's tracked detail file.
	gittest.Run(t, wt, "add", ".rota")
	gittest.Run(t, wt, "commit", "-q", "-m", "chore: report")
	// A verb that locks a tracked file leaves its lock sidecar in the worktree.
	write(t, filepath.Join(wt, ".rota", "BACKLOG.md.lock"), "")
	if o := trRunWith(t, workDeps(""), root, "merge: work", "ship", "merge", branch, "--body-file", "-"); o.code != 0 {
		t.Fatalf("ship merge: %+v", o)
	}
	if o := trRunWith(t, workDeps(""), root, "", "ship", "finish", branch, "--json"); o.code != 0 || !strings.Contains(o.stdout, `"completed": ["B01"]`) {
		t.Fatalf("ship finish: %+v", o)
	}
}

func TestShipMergeSeesAFailRecordedInTheCycleWorktree(t *testing.T) {
	root, branch, wt := cycleWorktree(t)
	if o := trRunWith(t, workDeps(""), wt, "", "verdict", "add", branch, "--kind", "review-quality", "--verdict", "FAIL"); o.code != 0 {
		t.Fatalf("verdict add: %+v", o)
	}
	o := trRunWith(t, workDeps(""), root, "merge: work", "ship", "merge", branch, "--body-file", "-", "--json")
	if o.code != ExitRefused || !strings.Contains(o.stdout, `"blockedBy": "verdict"`) {
		t.Errorf("merge over a FAIL: %+v", o)
	}
}

// Closing a debug session leaves only the .gitignore rota wrote beside it, so
// nothing is left to preserve. An open session, or a marker someone edited, is.
func TestShipMergeAfterADebugSessionInTheCycleWorktree(t *testing.T) {
	for name, tc := range map[string]struct {
		open   bool
		marker string
		code   int
	}{
		"closed":        {code: 0},
		"open":          {open: true, code: ExitRefused},
		"edited marker": {marker: "*\n# keep\n", code: ExitRefused},
	} {
		t.Run(name, func(t *testing.T) {
			root, branch, wt := cycleWorktree(t)
			if o := trRunWith(t, workDeps(""), wt, "## Symptom\n", "debug", "session", "put", "fix-1", "--body-file", "-"); o.code != 0 {
				t.Fatalf("session put: %+v", o)
			}
			marker := filepath.Join(wt, ".rota", "debug", ".gitignore")
			if _, err := os.Stat(marker); err != nil {
				t.Fatalf("the session was not kept in the worktree: %v", err)
			}
			if !tc.open {
				if o := trRunWith(t, workDeps(""), wt, "", "debug", "session", "rm", "fix-1"); o.code != 0 {
					t.Fatalf("session rm: %+v", o)
				}
			}
			if tc.marker != "" {
				write(t, marker, tc.marker)
			}
			o := trRunWith(t, workDeps(""), root, "merge: work", "ship", "merge", branch, "--body-file", "-", "--json")
			if o.code != tc.code || (tc.code != 0) != strings.Contains(o.stdout, `"blockedBy": "worktree"`) {
				t.Errorf("ship merge: %+v", o)
			}
			if _, err := os.Stat(wt); os.IsNotExist(err) != (tc.code == 0) {
				t.Errorf("worktree after exit %d: %v", o.code, err)
			}
		})
	}
}

// Rota's gitignored files in the worktree can hold the only copy of someone's
// notes, or a FAIL an older rota stored there: the merge must not delete them.
func TestShipMergeKeepsRotaStateLeftInTheCycleWorktree(t *testing.T) {
	for _, name := range []string{"debug/fix-other.md", "handoff/x.report.md", "qa-runs/a.txt", "tmp/notes.txt", "verdicts.json", "bugs/B01.proof"} {
		t.Run(name, func(t *testing.T) {
			root, branch, wt := cycleWorktree(t)
			left := filepath.Join(wt, ".rota", name)
			write(t, left, "kept\n")
			o := trRunWith(t, workDeps(""), root, "merge: work", "ship", "merge", branch, "--body-file", "-", "--json")
			if o.code != ExitRefused || !strings.Contains(o.stdout, `"blockedBy": "worktree"`) {
				t.Errorf("merge over %s: %+v", name, o)
			}
			if _, err := os.Stat(left); err != nil {
				t.Errorf("%s is gone: %v", name, err)
			}
		})
	}
}
