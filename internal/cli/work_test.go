package cli

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/l4ci/rota/internal/backlog/trackertest"
	"github.com/l4ci/rota/internal/gittest"
	"github.com/l4ci/rota/internal/initproj"
	"github.com/l4ci/rota/internal/jsonx"
	"github.com/l4ci/rota/internal/marker"
	"github.com/l4ci/rota/internal/plan"
	"github.com/l4ci/rota/internal/status"
	"github.com/l4ci/rota/internal/tracker"
	"github.com/l4ci/rota/internal/verdict"
)

// workDeps stubs the environment: no ROTA_SLOT unless slot is set.
func workDeps(slot string) *Deps {
	d := testDeps()
	real := d.Getenv
	d.Getenv = func(k string) string {
		if k == "ROTA_SLOT" {
			return slot
		}
		return real(k)
	}
	return d
}

// workRepo is a committed single-repo project on main with the file backend:
// B01 "Quick switch overlay" in the backlog, status.json ignored.
func workRepo(t *testing.T, cfg string) string {
	t.Helper()
	root := gittest.TempDir(t)
	gittest.Init(t, root, "main")
	if cfg == "" {
		cfg = `{"issues": {"source": "file"}}`
	}
	write(t, filepath.Join(root, ".rota", "config.json"), cfg+"\n")
	write(t, filepath.Join(root, ".rota", "BACKLOG.md"), "# TODO\n\n## Bugs\n- **[B01] [P1] Quick switch overlay.** x\n\n## Completed\n")
	write(t, filepath.Join(root, ".rota", "counters.json"), "{}\n")
	write(t, filepath.Join(root, ".gitignore"), ".rota/status.json\n.rota/**/*.lock\n")
	write(t, filepath.Join(root, "Foo.gd"), "extends Node\n")
	gittest.Run(t, root, "add", "-A")
	gittest.Run(t, root, "commit", "-q", "-m", "seed")
	return root
}

func workItems(t *testing.T, d *jsonx.Object) []*jsonx.Object {
	t.Helper()
	var out []*jsonx.Object
	for _, v := range list(d, "items") {
		o, ok := v.(*jsonx.Object)
		if !ok {
			t.Fatalf("items entry %v", v)
		}
		out = append(out, o)
	}
	return out
}

func TestWorkStartCreatesBranchAndRegisters(t *testing.T) {
	root := workRepo(t, "")
	d := runOKWith(t, workDeps(""), root, 0, "work", "start", "B01")
	if get(d, "branch") != "rota/b01-quick-switch-overlay" || get(d, "base") != "main" ||
		get(d, "isolation") != "branch" || get(d, "worktree") != nil || get(d, "changed") != true {
		t.Fatalf("data %v", d)
	}
	if got := gittest.Run(t, root, "rev-parse", "--abbrev-ref", "HEAD"); strings.TrimSpace(got) != "rota/b01-quick-switch-overlay" {
		t.Fatalf("current branch %q", got)
	}
	e, ok := status.Find(root, "rota/b01-quick-switch-overlay", "")
	if !ok || !reflect.DeepEqual(e.Items, []string{"B01"}) {
		t.Fatalf("status entry %v %v", e, ok)
	}
	it := workItems(t, d)
	if len(it) != 1 || get(it[0], "id") != "B01" || get(it[0], "claim") != "none" || get(it[0], "ready") != true {
		t.Fatalf("items %v", it)
	}
}

func TestWorkStartInvalidClaimBranchNamesBranchFlag(t *testing.T) {
	root := workRepo(t, "")
	code, _, stderr := rotaInWith(t, workDeps(""), root, "work", "start", "B01", "--branch", "a-->b")
	if code != ExitUsage || !strings.Contains(stderr, "--branch must be a claim ID") || strings.Contains(stderr, "--as") {
		t.Fatalf("exit %d, stderr %q; want --branch usage error", code, stderr)
	}
	if branch := gittest.Run(t, root, "branch", "--show-current"); branch != "main" || len(status.Entries(root)) != 0 {
		t.Fatalf("invalid branch changed work state: branch %q, entries %v", branch, status.Entries(root))
	}
}

func TestWorkStartSecondRunChangesNothing(t *testing.T) {
	root := workRepo(t, "")
	deps := workDeps("")
	runOKWith(t, deps, root, 0, "work", "start", "B01")
	write(t, filepath.Join(root, "wip.txt"), "work in progress\n") // a dirty tree is fine on a re-run
	d := runOKWith(t, deps, root, 0, "work", "start", "B01")
	if get(d, "changed") != false || get(d, "branch") != "rota/b01-quick-switch-overlay" {
		t.Fatalf("second run: %v", d)
	}
	if n := len(status.Entries(root)); n != 1 {
		t.Fatalf("%d status entries", n)
	}
	// Off the branch, a re-run checks it out again and says so.
	gittest.Run(t, root, "stash", "-u", "-q")
	gittest.Run(t, root, "checkout", "-q", "main")
	d = runOKWith(t, deps, root, 0, "work", "start", "B01")
	if get(d, "changed") != true {
		t.Fatalf("checkout run: %v", d)
	}
	if got := strings.TrimSpace(gittest.Run(t, root, "rev-parse", "--abbrev-ref", "HEAD")); got != "rota/b01-quick-switch-overlay" {
		t.Fatalf("current branch %q", got)
	}
}

func TestWorkStartRefusesUserChange(t *testing.T) {
	root := workRepo(t, "")
	write(t, filepath.Join(root, "notes.txt"), "mine\n")
	write(t, filepath.Join(root, "Foo.gd.uid"), "uid://x\n")
	d := runOKWith(t, workDeps(""), root, ExitFailed, "work", "start", "B01")
	if !reflect.DeepEqual(list(d, "dirty"), []any{"notes.txt"}) {
		t.Fatalf("dirty %v", get(d, "dirty"))
	}
	if gittest.Run(t, root, "branch", "--list", "rota/*") != "" {
		t.Fatal("a branch was created")
	}
	if _, ok := status.Find(root, "rota/b01-quick-switch-overlay", ""); ok {
		t.Fatal("a status entry was written")
	}
	if strings.Count(gittest.Run(t, root, "log", "--oneline"), "\n") > 1 {
		t.Fatal("a sweep commit was made")
	}
}

func TestWorkStartRefusesProjectDefinitionEdit(t *testing.T) {
	for _, mixed := range []bool{false, true} {
		name := "project only"
		if mixed {
			name = "with generated siblings"
		}
		t.Run(name, func(t *testing.T) {
			root := workRepo(t, issuesConfig)
			const project = "App.xcodeproj/project.pbxproj"
			write(t, filepath.Join(root, project), "PRODUCT_BUNDLE_IDENTIFIER = com.example.app;\n")
			gittest.Run(t, root, "add", "--", project)
			gittest.Run(t, root, "commit", "-q", "-m", "add project definition")
			head := gittest.Run(t, root, "rev-parse", "HEAD")
			const edited = "PRODUCT_BUNDLE_IDENTIFIER = com.example.changed;\n"
			write(t, filepath.Join(root, project), edited)
			if mixed {
				write(t, filepath.Join(root, "Foo.gd.uid"), "uid://x\n")
				write(t, filepath.Join(root, ".DS_Store"), "x")
			}
			dirty := gittest.Run(t, root, "status", "--porcelain")
			fake := flowFixture()
			deps := workDeps("")
			deps.NewTracker = withTracker(t, fake).NewTracker

			d := runOKWith(t, deps, root, ExitFailed, "work", "start", "7")
			if !reflect.DeepEqual(list(d, "dirty"), []any{project}) || get(d, "changed") != false {
				t.Fatalf("refusal data %v", d)
			}
			if got := gittest.Run(t, root, "rev-parse", "HEAD"); got != head {
				t.Fatalf("refusal committed changes: HEAD %s, want %s", got, head)
			}
			if branch := gittest.Run(t, root, "branch", "--show-current"); branch != "main" || gittest.Run(t, root, "branch", "--list", "rota/*") != "" {
				t.Fatal("refusal created or checked out a task branch")
			}
			if entries := status.Entries(root); len(entries) != 0 {
				t.Fatalf("refusal registered a cycle: %v", entries)
			}
			if got := gittest.Run(t, root, "status", "--porcelain"); got != dirty {
				t.Fatalf("refusal changed dirty paths: %q, want %q", got, dirty)
			}
			if got, err := os.ReadFile(filepath.Join(root, project)); err != nil || string(got) != edited {
				t.Fatalf("refusal changed project contents: %q, %v", got, err)
			}
			item := runOKWith(t, deps, root, 0, "item", "show", "7")
			if get(item, "claimedBy") != nil || get(item, "state") != nil || len(list(item, "comments")) != 0 || len(list(item, "assignees")) != 0 {
				t.Fatalf("refusal changed tracker claim: %v", item)
			}
		})
	}
}

func TestWorkStartSweepsSiblings(t *testing.T) {
	root := workRepo(t, "")
	write(t, filepath.Join(root, "Foo.gd.uid"), "uid://x\n")
	write(t, filepath.Join(root, ".DS_Store"), "x")
	write(t, filepath.Join(root, ".rota", "designs", "B01.md"), "design\n")
	store := plan.Files(root)
	ref, err := store.Resolve("M01-B01")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Create(ref, func(string) string { return "plan\n" }); err != nil {
		t.Fatal(err)
	}
	d := runOKWith(t, workDeps(""), root, 0, "work", "start", "B01")
	want := []any{".DS_Store", "Foo.gd.uid", ".rota/designs/B01.md", ".rota/plans/M01-B01.md"}
	if !reflect.DeepEqual(list(d, "swept"), want) {
		t.Fatalf("swept %v", get(d, "swept"))
	}
	log := gittest.Run(t, root, "log", "--format=%s")
	if !strings.Contains(log, "chore: sweep tool-generated siblings") || !strings.Contains(log, "chore: capture B01 design and plan") {
		t.Fatalf("log:\n%s", log)
	}
	if out := gittest.Run(t, root, "status", "--porcelain"); out != "" {
		t.Fatalf("tree still dirty: %q", out)
	}
	if got := strings.TrimSpace(gittest.Run(t, root, "rev-parse", "--abbrev-ref", "HEAD")); got != "rota/b01-quick-switch-overlay" {
		t.Fatalf("current branch %q", got)
	}
}

// ignoreRuntime commits the .gitignore rota init writes: item and proof verbs
// also write runtime files, which must not count as user changes.
func ignoreRuntime(t *testing.T, root string) {
	t.Helper()
	write(t, filepath.Join(root, ".gitignore"), initproj.MergeGitignore("", false))
	gittest.Run(t, root, "add", ".gitignore")
	gittest.Run(t, root, "commit", "-q", "-m", "ignore runtime files", "--", ".gitignore")
}

// The verbs /rota-capture, /rota-ship and /rota-work run before work start leave
// rota's own backlog files dirty. work start commits those and nothing else.
func TestWorkStartSweepsBacklogFiles(t *testing.T) {
	tagged := func(t *testing.T) string {
		root := workRepo(t, "")
		runOKWith(t, workDeps(""), root, 0, "milestone", "add", "--title", "First", "--summary", "one")
		gittest.Run(t, root, "add", "-A")
		gittest.Run(t, root, "commit", "-q", "-m", "milestone")
		return root
	}
	for _, tc := range []struct {
		name, item string
		setup      func(t *testing.T) string
		want       []any
	}{
		{"item create", "B02", func(t *testing.T) string {
			root := workRepo(t, "")
			runOKWith(t, workDeps(""), root, 0, "item", "create", "--kind", "bugs", "--title", "Crash on empty queue", "--tag", "P1", "--desc", "It exits")
			return root
		}, []any{".rota/BACKLOG.md", ".rota/counters.json"}},
		{"item create with a body and a milestone", "B01", func(t *testing.T) string {
			root := tagged(t)
			body := filepath.Join(t.TempDir(), "body.md")
			write(t, body, "# {ID}\n\ntrace\n")
			runOKWith(t, workDeps(""), root, 0, "item", "create", "--kind", "bugs", "--title", "Crash on empty queue", "--tag", "P1", "--desc", "It exits", "--milestone", "M01", "--body-file", body)
			return root
		}, []any{".rota/BACKLOG.md", ".rota/bugs/B02.md", ".rota/counters.json", ".rota/milestones/M01.md"}},
		{"ship finish", "F72", func(t *testing.T) string {
			root := finishFixture(t, 1, false)
			finishProve(t, root, "F71")
			finishRun(t, finishDeps(""), root, 0, "rota/fin")
			return root
		}, []any{".rota/BACKLOG.md", ".rota/counters.json"}},
		{"backlog archive", "B01", func(t *testing.T) string {
			root := workRepo(t, "")
			write(t, filepath.Join(root, ".rota", "BACKLOG.md"), "# TODO\n\n## Bugs\n- **[B01] [P1] Quick switch overlay.** x\n\n## Completed\n- ~~**[B00] [P1] Old bug.** x~~ Done 2020-01-02 [`abc1234`]\n")
			gittest.Run(t, root, "commit", "-q", "-am", "old item")
			runOKWith(t, workDeps(""), root, 0, "backlog", "archive", "--days", "5")
			return root
		}, []any{".rota/ARCHIVE.md", ".rota/BACKLOG.md"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := tc.setup(t)
			ignoreRuntime(t, root)
			before, err := os.ReadFile(filepath.Join(root, ".rota", "BACKLOG.md"))
			if err != nil {
				t.Fatal(err)
			}
			write(t, filepath.Join(root, "notes.txt"), "mine\n")
			d := runOKWith(t, workDeps(""), root, ExitFailed, "work", "start", tc.item)
			if !reflect.DeepEqual(list(d, "dirty"), []any{"notes.txt"}) {
				t.Fatalf("dirty %v, want only the user's file", get(d, "dirty"))
			}
			if err := os.Remove(filepath.Join(root, "notes.txt")); err != nil {
				t.Fatal(err)
			}
			d = runOKWith(t, workDeps(""), root, 0, "work", "start", tc.item)
			if !reflect.DeepEqual(list(d, "swept"), tc.want) {
				t.Fatalf("swept %v, want %v", get(d, "swept"), tc.want)
			}
			if got := gittest.Run(t, root, "log", "-1", "--format=%s"); got != "chore: record backlog changes" {
				t.Fatalf("commit subject %q", got)
			}
			if out := gittest.Run(t, root, "status", "--porcelain"); out != "" {
				t.Fatalf("tree still dirty: %q", out)
			}
			after, _ := os.ReadFile(filepath.Join(root, ".rota", "BACKLOG.md"))
			if string(after) != string(before) {
				t.Fatalf("BACKLOG.md changed:\n%s", after)
			}
		})
	}
}

// The worktree is cut from the base, so the captured item is there only when the
// sweep committed it first.
func TestWorkStartWorktreeHoldsCapturedItem(t *testing.T) {
	root := workRepo(t, `{"issues": {"source": "file"}, "work": {"isolation": "worktree"}}`)
	ignoreRuntime(t, root)
	runOKWith(t, workDeps(""), root, 0, "item", "create", "--kind", "bugs", "--title", "Crash on empty queue", "--tag", "P1", "--desc", "It exits")
	d := runOKWith(t, workDeps(""), root, 0, "work", "start", "B02")
	wt, _ := get(d, "worktree").(string)
	finishProve(t, filepath.Join(root, wt), "B02")
}

// A removed item's detail file may be deleted in the index already, where git
// add no longer finds it.
func TestWorkStartSweepsStagedDeletion(t *testing.T) {
	root := workRepo(t, "")
	detail := filepath.Join(root, ".rota", "bugs", "B02.md")
	write(t, detail, "trace\n")
	gittest.Run(t, root, "add", ".rota/bugs/B02.md")
	gittest.Run(t, root, "commit", "-q", "-m", "detail")
	gittest.Run(t, root, "rm", "-q", ".rota/bugs/B02.md")
	runOKWith(t, workDeps(""), root, 0, "work", "start", "B01")
	if out := gittest.Run(t, root, "status", "--porcelain"); out != "" {
		t.Fatalf("tree still dirty: %q", out)
	}
}

// The sweep may commit text the user typed into BACKLOG.md, so the human output
// names what was committed.
func TestWorkStartNamesSweptFiles(t *testing.T) {
	root := workRepo(t, "")
	write(t, filepath.Join(root, ".rota", "counters.json"), "{\"bugs\": 1}\n")
	code, stdout, stderr := rotaInWith(t, workDeps(""), root, "work", "start", "B01")
	if code != 0 || !strings.Contains(stdout, "committed: .rota/counters.json") {
		t.Fatalf("exit %d, stdout %q, stderr %q", code, stdout, stderr)
	}
}

// From a tracked subdirectory the verb sweeps, commits and places the worktree
// as it does from the project root.
func TestWorkStartFromSubdirectory(t *testing.T) {
	setup := func(t *testing.T, cfg string) (root, sub string) {
		root = workRepo(t, cfg)
		sub = filepath.Join(root, "src")
		write(t, filepath.Join(sub, "Bar.gd"), "extends Node\n")
		gittest.Run(t, root, "add", "src/Bar.gd")
		gittest.Run(t, root, "commit", "-q", "-m", "src")
		return root, sub
	}
	t.Run("sweep", func(t *testing.T) {
		root, sub := setup(t, "")
		write(t, filepath.Join(sub, "Bar.gd.import"), "uid://x\n")
		write(t, filepath.Join(root, ".rota", "designs", "B01.md"), "design\n")
		d := runOKWith(t, workDeps(""), sub, 0, "work", "start", "B01")
		if want := []any{"src/Bar.gd.import", ".rota/designs/B01.md"}; !reflect.DeepEqual(list(d, "swept"), want) {
			t.Fatalf("swept %v, want %v", get(d, "swept"), want)
		}
		if out := gittest.Run(t, root, "status", "--porcelain"); out != "" {
			t.Fatalf("tree still dirty: %q", out)
		}
	})
	t.Run("worktree", func(t *testing.T) {
		root, sub := setup(t, `{"issues": {"source": "file"}, "work": {"isolation": "worktree"}}`)
		d := runOKWith(t, workDeps(""), sub, 0, "work", "start", "B01")
		wt := ".claude/worktrees/rota/b01-quick-switch-overlay"
		if get(d, "worktree") != wt {
			t.Fatalf("data %v", d)
		}
		if _, err := os.Stat(filepath.Join(root, wt, "Foo.gd")); err != nil {
			t.Fatalf("recorded worktree missing: %v", err)
		}
	})
}

// A project below the repository root keeps its own git.baseBranch and its
// worktree under the project, where ship merge looks for the recorded path.
func TestWorkStartNestedProject(t *testing.T) {
	top := gittest.TempDir(t)
	gittest.Init(t, top, "main")
	root := filepath.Join(top, "app")
	write(t, filepath.Join(root, ".rota", "config.json"), `{"issues": {"source": "file"}, "work": {"isolation": "worktree"}, "git": {"baseBranch": "dev"}}`+"\n")
	write(t, filepath.Join(root, ".rota", "BACKLOG.md"), "# TODO\n\n## Bugs\n- **[B01] [P1] Quick switch overlay.** x\n\n## Completed\n")
	write(t, filepath.Join(root, ".gitignore"), ".rota/status.json\n.rota/**/*.lock\n")
	gittest.Run(t, top, "add", "-A")
	gittest.Run(t, top, "commit", "-q", "-m", "seed")
	gittest.Run(t, top, "branch", "dev")
	d := runOKWith(t, workDeps(""), root, 0, "work", "start", "B01")
	wt, _ := get(d, "worktree").(string)
	if get(d, "base") != "dev" || wt != ".claude/worktrees/rota/b01-quick-switch-overlay" {
		t.Fatalf("data %v", d)
	}
	if _, err := os.Stat(filepath.Join(root, wt)); err != nil {
		t.Fatalf("recorded worktree missing: %v", err)
	}
}

func TestWorkStartRefusesUnrelatedPlans(t *testing.T) {
	for _, key := range []string{"M01-B02", "M01-S01"} {
		t.Run(key, func(t *testing.T) {
			root := workRepo(t, "")
			store := plan.Files(root)
			ref, err := store.Resolve(key)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := store.Create(ref, func(string) string { return "plan\n" }); err != nil {
				t.Fatal(err)
			}
			d := runOKWith(t, workDeps(""), root, ExitFailed, "work", "start", "B01")
			want := []any{".rota/plans/" + key + ".md"}
			if !reflect.DeepEqual(list(d, "dirty"), want) {
				t.Fatalf("dirty = %v, want %v", list(d, "dirty"), want)
			}
			if log := gittest.Run(t, root, "log", "--format=%s"); log != "seed" {
				t.Fatalf("refusal made a commit: %s", log)
			}
		})
	}
}

func TestWorkStartNeedsABaseline(t *testing.T) {
	root := gittest.TempDir(t)
	gittest.Init(t, root, "main")
	write(t, filepath.Join(root, ".rota", "config.json"), `{"issues": {"source": "file"}}`+"\n")
	write(t, filepath.Join(root, ".rota", "BACKLOG.md"), "# TODO\n\n## Bugs\n- **[B01] [P1] Quick.** x\n\n## Completed\n")
	runOKWith(t, workDeps(""), root, ExitFailed, "work", "start", "B01")
}

func TestWorkStartWorktreeIsolation(t *testing.T) {
	root := workRepo(t, `{"issues": {"source": "file"}, "work": {"isolation": "worktree"}}`)
	d := runOKWith(t, workDeps(""), root, 0, "work", "start", "B01")
	wt := ".claude/worktrees/rota/b01-quick-switch-overlay"
	if get(d, "isolation") != "worktree" || get(d, "worktree") != wt || get(d, "changed") != true {
		t.Fatalf("data %v", d)
	}
	if _, err := os.Stat(filepath.Join(root, wt, "Foo.gd")); err != nil {
		t.Fatalf("worktree missing: %v", err)
	}
	if got := strings.TrimSpace(gittest.Run(t, root, "rev-parse", "--abbrev-ref", "HEAD")); got != "main" {
		t.Fatalf("main checkout moved to %q", got)
	}
	if e, ok := status.Find(root, "rota/b01-quick-switch-overlay", ""); !ok || e.Worktree != wt {
		t.Fatalf("status entry %v %v", e, ok)
	}
	if d = runOKWith(t, workDeps(""), root, 0, "work", "start", "B01"); get(d, "changed") != false || get(d, "worktree") != wt {
		t.Fatalf("second run %v", d)
	}
}

// The first cycle's worktree sits unignored inside the repository; it is not a
// user change, so a second item still starts, and a real change still refuses.
func TestWorkStartSecondWorktree(t *testing.T) {
	root := workRepo(t, `{"issues": {"source": "file"}, "work": {"isolation": "worktree"}}`)
	write(t, filepath.Join(root, ".rota", "BACKLOG.md"), "# TODO\n\n## Bugs\n- **[B01] [P1] First.** x\n- **[B02] [P1] Second.** x\n- **[B03] [P1] Third.** x\n\n## Completed\n")
	gittest.Run(t, root, "commit", "-q", "-am", "items")
	runOKWith(t, workDeps(""), root, 0, "work", "start", "B01")
	d := runOKWith(t, workDeps(""), root, 0, "work", "start", "B02")
	if get(d, "worktree") != ".claude/worktrees/rota/b02-second" || len(list(d, "swept")) != 0 {
		t.Fatalf("second item %v", d)
	}

	// The worktree in the index is a real change: staged as a gitlink, and
	// staged for removal once a commit recorded it.
	wt := ".claude/worktrees/rota/b01-first"
	refuses := func(state string) {
		t.Helper()
		d := runOKWith(t, workDeps(""), root, ExitFailed, "work", "start", "B03")
		if want := []any{wt}; !reflect.DeepEqual(list(d, "dirty"), want) {
			t.Fatalf("%s: dirty = %v, want %v", state, list(d, "dirty"), want)
		}
	}
	gittest.Run(t, root, "add", wt)
	refuses("staged gitlink")
	gittest.Run(t, root, "commit", "-q", "-m", "embedded")
	gittest.Run(t, root, "rm", "-q", "--cached", wt)
	refuses("staged removal")
	gittest.Run(t, root, "reset", "-q", "--hard", "HEAD~1")

	// Neither a loose file nor an unregistered repository beside them is ours.
	write(t, filepath.Join(root, ".claude", "worktrees", "notes.md"), "mine\n")
	gittest.Init(t, filepath.Join(root, ".claude", "worktrees", "clone"), "main")
	gittest.Commit(t, filepath.Join(root, ".claude", "worktrees", "clone"), "c", "a.txt", "a\n")
	d = runOKWith(t, workDeps(""), root, ExitFailed, "work", "start", "B03")
	if want := []any{".claude/worktrees/clone/", ".claude/worktrees/notes.md"}; !reflect.DeepEqual(list(d, "dirty"), want) {
		t.Fatalf("dirty = %v, want %v", list(d, "dirty"), want)
	}
}

func TestWorkStartBranchWithoutEntry(t *testing.T) {
	root := workRepo(t, "")
	gittest.Run(t, root, "branch", "rota/b01-quick-switch-overlay")
	d := runOKWith(t, workDeps(""), root, ExitRefused, "work", "start", "B01")
	if get(d, "blockedBy") != "exists" || get(d, "changed") != false {
		t.Fatalf("data %v", d)
	}
	d = runOKWith(t, workDeps(""), root, 0, "work", "start", "B01", "--branch", "rota/other")
	if get(d, "branch") != "rota/other" {
		t.Fatalf("data %v", d)
	}
}

// The branch may still be checked out in its cycle's worktree: the hinted
// command must register it there, or the next start cannot check it out.
func TestWorkStartHintNamesTheWorktree(t *testing.T) {
	const branch = "rota/b01-quick-switch-overlay"
	root := workRepo(t, `{"issues": {"source": "file"}, "work": {"isolation": "worktree"}}`)
	runOKWith(t, workDeps(""), root, 0, "work", "start", "B01")
	runOKWith(t, workDeps(""), root, 0, "status", "rm", branch) // as ship finish does when the PR opens
	code, env, _ := rotaRunWith(t, workDeps(""), "--json", "-C", root, "work", "start", "B01")
	e, _ := env["error"].(*jsonx.Object)
	if code != ExitRefused || e == nil {
		t.Fatalf("exit %d: %v", code, env)
	}
	hint, _ := get(e, "hint").(string)
	_, cmd, ok := strings.Cut(hint, "run: rota ")
	if !ok {
		t.Fatalf("hint %q", hint)
	}
	runOKWith(t, workDeps(""), root, 0, strings.Fields(cmd)...)
	d := runOKWith(t, workDeps(""), root, 0, "work", "start", "B01")
	if get(d, "branch") != branch || get(d, "worktree") != ".claude/worktrees/"+branch {
		t.Fatalf("data %v", d)
	}
}

func TestWorkStartRefusals(t *testing.T) {
	root := workRepo(t, "")
	runOKWith(t, workDeps(""), root, ExitUsage, "work", "start")
	runOKWith(t, workDeps(""), root, ExitResolution, "work", "start", "B99")
	write(t, filepath.Join(root, ".rota", "repos.json"), `{"repos":[{"name":"svc","path":"svc"}]}`)
	d := runOKWith(t, workDeps(""), root, ExitRefused, "work", "start", "B01")
	if get(d, "blockedBy") != "umbrella" {
		t.Fatalf("umbrella: %v", d)
	}
}

func TestWorkStartTrackerClaims(t *testing.T) {
	root := workRepo(t, issuesConfig)
	deps := withTracker(t, flowFixture())
	real := deps.Getenv
	deps.Getenv = func(k string) string {
		if k == "ROTA_SLOT" {
			return ""
		}
		return real(k)
	}
	d := runOKWith(t, deps, root, 0, "work", "start", "7")
	branch := "rota/7-add-export"
	if get(d, "branch") != branch || get(d, "changed") != true {
		t.Fatalf("data %v", d)
	}
	it := workItems(t, d)
	if len(it) != 1 || get(it[0], "id") != "7" || get(it[0], "claim") != "claimed" {
		t.Fatalf("items %v", it)
	}
	if get(it[0], "ready") == nil || list(it[0], "missing") == nil {
		t.Fatalf("ready/missing absent: %v", it[0])
	}
	if s := runOKWith(t, deps, root, 0, "item", "show", "7"); get(s, "claimedBy") != branch {
		t.Fatalf("claim not recorded: %v", s)
	}
	d = runOKWith(t, deps, root, 0, "work", "start", "7")
	it = workItems(t, d)
	if get(d, "changed") != false || get(it[0], "claim") != "held" {
		t.Fatalf("second run: %v", d)
	}
}

func TestWorkStartTrackerClaimedByOther(t *testing.T) {
	root := workRepo(t, issuesConfig)
	deps := withTracker(t, flowFixture())
	real := deps.Getenv
	deps.Getenv = func(k string) string {
		if k == "ROTA_SLOT" {
			return ""
		}
		return real(k)
	}
	runOKWith(t, deps, root, 0, "item", "claim", "7", "--as", "bob")
	d := runOKWith(t, deps, root, ExitRefused, "work", "start", "7")
	it := workItems(t, d)
	if get(d, "blockedBy") != "claimed" || len(it) != 1 || get(it[0], "claim") != "dropped" {
		t.Fatalf("data %v", d)
	}
	if gittest.Run(t, root, "branch", "--list", "rota/*") != "" {
		t.Fatal("a branch was created")
	}
	// The refusal names the holder and the command that ends a finished claim.
	_, env, _ := rotaRunWith(t, deps, "--json", "-C", root, "work", "start", "7")
	e, _ := env["error"].(*jsonx.Object)
	if msg, _ := get(e, "message").(string); !strings.Contains(msg, "7 by bob") {
		t.Errorf("message %q does not name the holder", msg)
	}
	if hint, _ := get(e, "hint").(string); !strings.Contains(hint, "rota item release 7 --as bob") {
		t.Errorf("hint %q does not name the release", hint)
	}
	runOKWith(t, deps, root, 0, "item", "release", "7", "--as", "bob")
	runOKWith(t, deps, root, 0, "work", "start", "7")
}

// workRepoTwo is workRepo with a second item, T01 "Add retry".
func workRepoTwo(t *testing.T, cfg string) string {
	t.Helper()
	root := workRepo(t, cfg)
	write(t, filepath.Join(root, ".rota", "BACKLOG.md"), "# TODO\n\n## Bugs\n- **[B01] [P1] Quick switch overlay.** x\n\n## Tasks\n- **[T01] Add retry.** x\n\n## Completed\n")
	gittest.Run(t, root, "commit", "-q", "-am", "second item")
	ignoreRuntime(t, root)
	return root
}

// The checkout stays on the last cycle's branch after a PR opens, or while that
// cycle is open. The next cycle starts from the base it reports, so a verdict
// on the first branch still holds the first branch's work back.
func TestWorkStartCutsFromBase(t *testing.T) {
	for _, isolation := range []string{"branch", "worktree"} {
		t.Run(isolation, func(t *testing.T) {
			root := workRepoTwo(t, `{"issues": {"source": "file"}, "forge": {"provider": "local"}}`)
			runOKWith(t, workDeps(""), root, 0, "work", "start", "B01")
			gittest.Commit(t, root, "fix half [B01]", "b01.txt", "x\n")
			b3Record(t, root, "rota/b01-quick-switch-overlay", verdict.ReviewQuality, verdict.Fail, "abc1234")
			// Captured during the first cycle: recorded on the base, where the next capture reads its ID.
			runOKWith(t, workDeps(""), root, 0, "item", "create", "--kind", "bugs", "--title", "Crash on empty queue", "--tag", "P1", "--desc", "It exits")

			args := []string{"work", "start", "T01"}
			if isolation == "worktree" {
				write(t, filepath.Join(root, ".rota", "config.local.json"), `{"work": {"isolation": "worktree"}}`+"\n")
			}
			d := runOKWith(t, workDeps(""), root, 0, args...)
			if get(d, "base") != "main" || get(d, "isolation") != isolation {
				t.Fatalf("data %v", d)
			}
			if got := gittest.Run(t, root, "log", "--format=%s", "main..rota/t01-add-retry"); got != "" {
				t.Fatalf("commits past the base on the new branch: %s", got)
			}
			if got := gittest.Run(t, root, "log", "-1", "--format=%s", "main"); got != "chore: record backlog changes" {
				t.Fatalf("captured item not recorded on main: %q", got)
			}

			dir := root
			if wt, _ := get(d, "worktree").(string); wt != "" {
				dir = filepath.Join(root, wt)
			}
			gittest.Commit(t, dir, "retry [T01]", "t01.txt", "x\n")
			finishProve(t, root, "T01")
			if o := trRun(t, root, "merge: retry\n", "ship", "merge", "rota/t01-add-retry", "--body-file", "-"); o.code != 0 {
				t.Fatalf("ship merge: exit %d\n%s%s", o.code, o.stdout, o.stderr)
			}
			if got := gittest.Run(t, root, "ls-tree", "--name-only", "main", "b01.txt", "t01.txt"); got != "t01.txt" {
				t.Fatalf("on main: %q, want only t01.txt", got)
			}
		})
	}
}

// remoteAhead gives root an origin whose main holds helper.txt, a commit that
// the local main and refs/remotes/origin/main do not have, as after a PR merge on
// the forge. It returns the origin's path.
func remoteAhead(t *testing.T, root string) string {
	t.Helper()
	bare := filepath.Join(gittest.TempDir(t), "origin.git")
	gittest.Run(t, root, "init", "-q", "--bare", "-b", "main", bare)
	gittest.Run(t, root, "remote", "add", "origin", bare)
	gittest.Run(t, root, "push", "-q", "origin", "main")
	gittest.Run(t, root, "fetch", "-q", "origin")
	other := filepath.Join(gittest.TempDir(t), "other")
	gittest.Run(t, root, "clone", "-q", bare, other)
	gittest.Commit(t, other, "landed on the forge", "helper.txt", "x\n")
	gittest.Run(t, other, "push", "-q", "origin", "main")
	return bare
}

// Nothing moves the local base when a PR lands on the forge, so the next cycle
// starts at the remote base.
func TestWorkStartCutsFromRemoteBaseAhead(t *testing.T) {
	const branch = "rota/t01-add-retry"
	holds := func(t *testing.T, root, ref, path string) bool {
		t.Helper()
		return gittest.Run(t, root, "ls-tree", "--name-only", ref, path) == path
	}
	for _, isolation := range []string{"branch", "worktree"} {
		t.Run(isolation, func(t *testing.T) {
			root := workRepoTwo(t, `{"issues": {"source": "file"}, "work": {"isolation": "`+isolation+`"}}`)
			remoteAhead(t, root)
			d := runOKWith(t, workDeps(""), root, 0, "work", "start", "T01")
			if get(d, "base") != "main" || !holds(t, root, branch, "helper.txt") {
				t.Fatalf("the branch lacks what landed on origin/main: %v", d)
			}
			// ship measures the cycle from main: what landed is not its work.
			if got := gittest.Run(t, root, "rev-list", "--count", "main.."+branch); got != "0" {
				t.Fatalf("%s commits past the base on the new branch", got)
			}
			if got := gittest.Run(t, root, "status", "--porcelain", "--untracked-files=no"); got != "" {
				t.Fatalf("root checkout: %q", got)
			}
		})
	}
	t.Run("base not checked out", func(t *testing.T) {
		root := workRepoTwo(t, "")
		runOKWith(t, workDeps(""), root, 0, "work", "start", "B01")
		remoteAhead(t, root)
		runOKWith(t, workDeps(""), root, 0, "work", "start", "T01")
		if !holds(t, root, branch, "helper.txt") || !holds(t, root, "main", "helper.txt") {
			t.Fatal("the branch or main lacks what landed on origin/main")
		}
	})
	t.Run("base checked out elsewhere", func(t *testing.T) {
		root := workRepoTwo(t, "")
		runOKWith(t, workDeps(""), root, 0, "work", "start", "B01")
		remoteAhead(t, root)
		gittest.Run(t, root, "worktree", "add", "-q", filepath.Join(gittest.TempDir(t), "wt"), "main")
		runOKWith(t, workDeps(""), root, 0, "work", "start", "T01")
		if !holds(t, root, branch, "helper.txt") || holds(t, root, "main", "helper.txt") {
			t.Fatal("want the branch at origin/main, and main left to its work tree")
		}
	})
	t.Run("item removed on the remote base", func(t *testing.T) {
		root := workRepoTwo(t, "")
		remoteAhead(t, root)
		gittest.Run(t, root, "fetch", "-q", "origin")
		gittest.Run(t, root, "checkout", "-q", "-b", "landed", "origin/main")
		gittest.Commit(t, root, "drop T01", ".rota/BACKLOG.md", "# TODO\n")
		gittest.Run(t, root, "push", "-q", "origin", "HEAD:main")
		gittest.Run(t, root, "checkout", "-q", "main")
		code, _, stderr := rotaRunWith(t, workDeps(""), "-C", root, "work", "start", "T01")
		if code != ExitFailed || !strings.Contains(stderr, "the backlog on origin/main does not hold T01") || !strings.Contains(stderr, "git merge origin/main") {
			t.Fatalf("exit %d: %s", code, stderr)
		}
	})
	for _, from := range []string{"main", "rota/b01-quick-switch-overlay"} {
		t.Run("sweep from "+from, func(t *testing.T) {
			root := workRepoTwo(t, "")
			if from != "main" {
				runOKWith(t, workDeps(""), root, 0, "work", "start", "B01")
			}
			remoteAhead(t, root)
			runOKWith(t, workDeps(""), root, 0, "item", "create", "--kind", "bugs", "--title", "Crash on empty queue", "--tag", "P1", "--desc", "It exits")
			runOKWith(t, workDeps(""), root, 0, "work", "start", "T01")
			if !holds(t, root, branch, "helper.txt") {
				t.Fatal("the branch lacks what landed on origin/main")
			}
			if got := gittest.Run(t, root, "log", "--format=%s", "origin/main..main"); got != "chore: record backlog changes" {
				t.Fatalf("on main past origin/main: %q, want the sweep only", got)
			}
			if got := gittest.Run(t, root, "rev-list", "--count", "main.."+branch); got != "0" {
				t.Fatalf("%s commits past the base on the new branch", got)
			}
		})
	}
	// The usual end of a PR cycle: its branch holds the close that landed, and the
	// next item is captured there. Only the old local base has another BACKLOG.md.
	t.Run("sweep over a landed backlog change", func(t *testing.T) {
		root := workRepoTwo(t, "")
		remoteAhead(t, root)
		runOKWith(t, workDeps(""), root, 0, "work", "start", "B01")
		gittest.Run(t, root, "pull", "-q", "--ff-only", "origin", "main")
		finishProve(t, root, "B01")
		gittest.Commit(t, root, "fix [B01]", "b01.txt", "x\n")
		runOKWith(t, workDeps(""), root, 0, "item", "complete", "B01", "--commit", "HEAD")
		gittest.Run(t, root, "commit", "-q", "-am", "chore: close B01")
		gittest.Run(t, root, "push", "-q", "origin", "HEAD:main")
		runOKWith(t, workDeps(""), root, 0, "item", "create", "--kind", "bugs", "--title", "Crash on empty queue", "--tag", "P1", "--desc", "It exits")
		runOKWith(t, workDeps(""), root, 0, "work", "start", "T01")
		if !holds(t, root, branch, "b01.txt") {
			t.Fatal("the branch lacks what landed on origin/main")
		}
	})
	t.Run("sweep the remote base cannot take", func(t *testing.T) {
		root := workRepoTwo(t, "")
		main := gittest.Run(t, root, "rev-parse", "main")
		remoteAhead(t, root)
		gittest.Run(t, root, "fetch", "-q", "origin")
		gittest.Run(t, root, "checkout", "-q", "-b", "landed", "origin/main")
		gittest.Commit(t, root, "backlog on the forge", ".rota/BACKLOG.md", "# TODO\n\n## Tasks\n- **[T01] Add retry.** landed\n")
		gittest.Run(t, root, "push", "-q", "origin", "HEAD:main")
		gittest.Run(t, root, "checkout", "-q", "main")
		runOKWith(t, workDeps(""), root, 0, "item", "create", "--kind", "bugs", "--title", "Crash on empty queue", "--tag", "P1", "--desc", "It exits")
		code, env, stderr := rotaRunWith(t, workDeps(""), "--json", "-C", root, "work", "start", "T01")
		d, _ := env["data"].(*jsonx.Object)
		if code != ExitFailed || !reflect.DeepEqual(list(d, "dirty"), []any{".rota/BACKLOG.md"}) || !strings.Contains(stderr, "git merge origin/main") {
			t.Fatalf("exit %d, %v %s", code, env, stderr)
		}
		if got := gittest.Run(t, root, "rev-parse", "main"); got != main {
			t.Fatalf("main moved to %s", got)
		}
	})
	t.Run("base with own commits", func(t *testing.T) {
		root := workRepoTwo(t, "")
		remoteAhead(t, root)
		gittest.Commit(t, root, "local only", "local.txt", "x\n")
		code, _, stderr := rotaRunWith(t, workDeps(""), "--json", "-C", root, "work", "start", "T01")
		if code != 0 || !holds(t, root, branch, "local.txt") || holds(t, root, branch, "helper.txt") {
			t.Fatalf("exit %d, not cut from main: %s", code, stderr)
		}
		if !strings.Contains(stderr, "main and origin/main have diverged") {
			t.Fatalf("no warning: %q", stderr)
		}
	})
	t.Run("offline", func(t *testing.T) {
		root := workRepoTwo(t, "")
		bare := remoteAhead(t, root)
		if err := os.RemoveAll(bare); err != nil {
			t.Fatal(err)
		}
		code, _, stderr := rotaRunWith(t, workDeps(""), "--json", "-C", root, "work", "start", "T01")
		if code != 0 || !strings.Contains(stderr, "could not fetch origin/main") {
			t.Fatalf("exit %d: %q", code, stderr)
		}
	})
}

// With nothing to record on the base, a worktree cycle leaves the root checkout alone.
func TestWorkStartWorktreeKeepsRootCheckout(t *testing.T) {
	root := workRepoTwo(t, `{"issues": {"source": "file"}, "work": {"isolation": "worktree"}}`)
	gittest.Run(t, root, "checkout", "-q", "-b", "mine")
	gittest.Commit(t, root, "mine", "mine.txt", "x\n")
	runOKWith(t, workDeps(""), root, 0, "work", "start", "T01")
	if got := gittest.Run(t, root, "branch", "--show-current"); got != "mine" {
		t.Fatalf("root checkout moved to %q", got)
	}
	if got := gittest.Run(t, root, "log", "--format=%s", "main..rota/t01-add-retry"); got != "" {
		t.Fatalf("commits past the base on the new branch: %s", got)
	}
}

// Backlog edits that git cannot carry to the base stay where they are.
func TestWorkStartRefusesEditsTheBaseCannotTake(t *testing.T) {
	root := workRepoTwo(t, "")
	runOKWith(t, workDeps(""), root, 0, "work", "start", "B01")
	backlog := filepath.Join(root, ".rota", "BACKLOG.md")
	text, err := os.ReadFile(backlog)
	if err != nil {
		t.Fatal(err)
	}
	write(t, backlog, string(text)+"\ncommitted on the branch\n")
	gittest.Run(t, root, "commit", "-q", "-am", "backlog on the branch")
	write(t, backlog, string(text)+"\ncommitted on the branch\nand not committed\n")
	write(t, filepath.Join(root, "Foo.gd.uid"), "uid://x\n")

	d := runOKWith(t, workDeps(""), root, ExitFailed, "work", "start", "T01")
	if !reflect.DeepEqual(list(d, "dirty"), []any{".rota/BACKLOG.md"}) || get(d, "changed") != false {
		t.Fatalf("data %v", d)
	}
	if got := gittest.Run(t, root, "branch", "--show-current"); got != "rota/b01-quick-switch-overlay" {
		t.Fatalf("current branch %q", got)
	}
	if got, _ := os.ReadFile(backlog); !strings.HasSuffix(string(got), "and not committed\n") {
		t.Fatalf("the edit is gone:\n%s", got)
	}
	if got := gittest.Run(t, root, "branch", "--list", "rota/t01*"); got != "" {
		t.Fatalf("branch created: %s", got)
	}
}

// An item recorded only on an unlanded branch is not on a branch cut from the
// base: every later verb would miss it, and the next capture would reuse its ID.
func TestWorkStartRefusesItemTheBaseDoesNotHold(t *testing.T) {
	const first = "rota/b01-quick-switch-overlay"
	capture := func(t *testing.T, root string) {
		t.Helper()
		runOKWith(t, workDeps(""), root, 0, "item", "create", "--kind", "bugs", "--title", "Crash on empty queue", "--tag", "P1", "--desc", "It exits")
	}
	refused := func(t *testing.T, root string) string {
		t.Helper()
		code, env, _ := rotaRunWith(t, workDeps(""), "--json", "-C", root, "work", "start", "B02")
		if code != ExitFailed {
			t.Errorf("work start B02: exit %d, want %d: %v", code, ExitFailed, env)
		}
		if got := gittest.Run(t, root, "branch", "--list", "--format=%(refname:short)", "rota/*"); got != first {
			t.Errorf("branches %q, want only %s", got, first)
		}
		if got := gittest.Run(t, root, "branch", "--show-current"); got != first {
			t.Errorf("current branch %q", got)
		}
		if es := status.Entries(root); len(es) != 1 {
			t.Errorf("status entries %v", es)
		}
		e, _ := env["error"].(*jsonx.Object)
		if e == nil {
			t.FailNow()
		}
		msg, _ := get(e, "message").(string)
		hint, _ := get(e, "hint").(string)
		return msg + "\n" + hint
	}
	land := func(t *testing.T, root string) {
		t.Helper()
		gittest.Run(t, root, "checkout", "-q", "main")
		gittest.Run(t, root, "merge", "-q", "--no-ff", "-m", "land", first)
		runOKWith(t, workDeps(""), root, 0, "work", "start", "B02")
		runOKWith(t, workDeps(""), root, 0, "item", "field", "list", "B02")
	}
	setup := func(t *testing.T) string {
		root := workRepoTwo(t, "")
		runOKWith(t, workDeps(""), root, 0, "work", "start", "B01")
		gittest.Commit(t, root, "fix half [B01]", "b01.txt", "x\n")
		return root
	}
	t.Run("committed with the close", func(t *testing.T) {
		root := setup(t)
		capture(t, root)
		finishProve(t, root, "B01")
		runOKWith(t, workDeps(""), root, 0, "item", "complete", "B01", "--commit", "HEAD")
		gittest.Run(t, root, "commit", "-q", "-m", "chore: close B01", "--", ".rota/BACKLOG.md", ".rota/counters.json")
		if text := refused(t, root); !strings.Contains(text, "B02") || !strings.Contains(text, "land "+first) {
			t.Fatalf("refusal names no way on: %s", text)
		}
		land(t, root)
	})
	// The refusal of the uncommitted capture must not lead into the same state.
	t.Run("captured after the close", func(t *testing.T) {
		root := setup(t)
		finishProve(t, root, "B01")
		runOKWith(t, workDeps(""), root, 0, "item", "complete", "B01", "--commit", "HEAD")
		gittest.Run(t, root, "commit", "-q", "-am", "chore: close B01")
		capture(t, root)
		if text := refused(t, root); !strings.Contains(text, "land ") || strings.Contains(text, "stash") {
			t.Errorf("advice: %s", text)
		}
		gittest.Run(t, root, "commit", "-q", "-am", "capture B02")
		refused(t, root)
		land(t, root)
	})
	t.Run("untracked backlog", func(t *testing.T) {
		root := workRepoTwo(t, "")
		gittest.Run(t, root, "rm", "-rq", "--cached", ".rota")
		write(t, filepath.Join(root, ".gitignore"), ".rota/\n")
		gittest.Run(t, root, "commit", "-q", "-am", "keep rota private")
		runOKWith(t, workDeps(""), root, 0, "work", "start", "B01")
		capture(t, root)
		runOKWith(t, workDeps(""), root, 0, "work", "start", "B02")
	})
}

// A generated sibling stays with its source: on a base without that file it would be an orphan.
func TestWorkStartRefusesSiblingWithoutSourceOnBase(t *testing.T) {
	root := workRepoTwo(t, "")
	runOKWith(t, workDeps(""), root, 0, "work", "start", "B01")
	gittest.Commit(t, root, "new file [B01]", "New.gd", "extends Node\n")
	write(t, filepath.Join(root, "New.gd.uid"), "uid://x\n")
	write(t, filepath.Join(root, "Foo.gd.uid"), "uid://y\n")
	d := runOKWith(t, workDeps(""), root, ExitFailed, "work", "start", "T01")
	if !reflect.DeepEqual(list(d, "dirty"), []any{"New.gd.uid"}) {
		t.Fatalf("dirty %v", get(d, "dirty"))
	}
	if got := gittest.Run(t, root, "status", "--porcelain"); got != "?? Foo.gd.uid\n?? New.gd.uid" {
		t.Fatalf("status %q", got)
	}
}

// A base that is no local branch cannot keep the sweep: the commit would be on a
// detached HEAD. With nothing to sweep, the cycle starts there.
func TestWorkStartRefusesSweepOnRemoteBase(t *testing.T) {
	root := workRepoTwo(t, `{"issues": {"source": "file"}, "git": {"baseBranch": "origin/main"}}`)
	gittest.Run(t, root, "update-ref", "refs/remotes/origin/main", "main")
	write(t, filepath.Join(root, "Foo.gd.uid"), "uid://x\n")
	d := runOKWith(t, workDeps(""), root, ExitFailed, "work", "start", "T01")
	if !reflect.DeepEqual(list(d, "dirty"), []any{"Foo.gd.uid"}) {
		t.Fatalf("data %v", d)
	}
	if got := gittest.Run(t, root, "branch", "--show-current"); got != "main" {
		t.Fatalf("current branch %q", got)
	}
	if err := os.Remove(filepath.Join(root, "Foo.gd.uid")); err != nil {
		t.Fatal(err)
	}
	runOKWith(t, workDeps(""), root, 0, "work", "start", "T01")
}

// A user on a milestone branch stacks on it on purpose, and hears that base.
func TestWorkStartOnMilestoneBranch(t *testing.T) {
	root := workRepoTwo(t, "")
	gittest.Run(t, root, "checkout", "-q", "-b", "milestone/M01")
	gittest.Commit(t, root, "milestone work", "m.txt", "x\n")
	d := runOKWith(t, workDeps(""), root, 0, "work", "start", "T01")
	if get(d, "base") != "milestone/M01" {
		t.Fatalf("base %v", get(d, "base"))
	}
	if got := gittest.Run(t, root, "log", "--format=%s", "milestone/M01..HEAD"); got != "" {
		t.Fatalf("commits past the milestone branch: %s", got)
	}
	if got := gittest.Run(t, root, "log", "--format=%s", "main..HEAD"); got != "milestone work" {
		t.Fatalf("commits past main: %s", got)
	}
}

// teamFake is the fake tracker of a team: everyone has push access. With nobody
// set it cannot name the current user.
type teamFake struct {
	*trackertest.Fake
	nobody bool
}

func (teamFake) CanPush(context.Context, string) (bool, error) { return true, nil }

func (f teamFake) AuthenticatedUser(ctx context.Context) (string, error) {
	if f.nobody {
		return "", errors.New("no user")
	}
	return f.Fake.AuthenticatedUser(ctx)
}

// The item's own cycle is found by the item, not by a name derived from its title.
func TestWorkStartResumesOwnCycle(t *testing.T) {
	tracked := func(t *testing.T) (string, *trackertest.Fake, *Deps) {
		root := workRepo(t, issuesConfig)
		ignoreRuntime(t, root)
		fake := flowFixture()
		deps := workDeps("")
		deps.NewTracker = withTracker(t, fake).NewTracker
		return root, fake, deps
	}
	const branch = "rota/7-add-export"
	resumed := func(t *testing.T, root string, deps *Deps, args ...string) *jsonx.Object {
		t.Helper()
		d := runOKWith(t, deps, root, 0, append([]string{"work", "start"}, args...)...)
		if it := workItems(t, d); get(d, "branch") != branch || get(it[0], "claim") != "held" {
			t.Fatalf("data %v, items %v", d, it)
		}
		if e, ok := status.Find(root, branch, ""); !ok || !reflect.DeepEqual(e.Items, []string{"7"}) {
			t.Fatalf("status entry %v %v", e, ok)
		}
		if got := gittest.Run(t, root, "branch", "--list", "--format=%(refname:short)", "rota/*"); got != branch {
			t.Fatalf("branches %q", got)
		}
		return d
	}
	// open is the state after ship finish at PR open and a review that asks for changes.
	open := func(t *testing.T, root string, deps *Deps) {
		t.Helper()
		d := runOKWith(t, deps, root, 0, "work", "start", "7")
		dir := root
		if wt, _ := get(d, "worktree").(string); wt != "" {
			dir = filepath.Join(root, wt)
		}
		gittest.Commit(t, dir, "export #7", "export.txt", "x\n")
		runOKWith(t, deps, root, 0, "status", "rm", branch)
		runOKWith(t, deps, root, 0, "item", "state", "7", "--to", "changes-requested")
	}

	t.Run("changes requested", func(t *testing.T) {
		root, _, deps := tracked(t)
		open(t, root, deps)
		gittest.Run(t, root, "checkout", "-q", "main")
		if d := resumed(t, root, deps, "7"); get(d, "changed") != true || get(d, "isolation") != "branch" {
			t.Fatalf("data %v", d)
		}
		if got := gittest.Run(t, root, "branch", "--show-current"); got != branch {
			t.Fatalf("current branch %q", got)
		}
		if s := runOKWith(t, deps, root, 0, "item", "show", "7"); get(s, "state") != "in-progress" {
			t.Fatalf("state %v", get(s, "state"))
		}
		if d := resumed(t, root, deps, "7"); get(d, "changed") != false {
			t.Fatalf("rerun: %v", d)
		}
	})
	for _, kept := range []bool{true, false} {
		t.Run("changes requested in a worktree", func(t *testing.T) {
			root, _, deps := tracked(t)
			write(t, filepath.Join(root, ".rota", "config.local.json"), `{"work": {"isolation": "worktree"}}`+"\n")
			open(t, root, deps)
			wt := ".claude/worktrees/" + branch
			if !kept {
				gittest.Run(t, root, "worktree", "remove", "--force", wt)
			}
			if d := resumed(t, root, deps, "7"); get(d, "worktree") != wt || get(d, "isolation") != "worktree" {
				t.Fatalf("data %v", d)
			}
			if _, err := os.Stat(filepath.Join(root, wt, "export.txt")); err != nil {
				t.Fatal(err)
			}
			if e, _ := status.Find(root, branch, ""); e.Worktree != wt {
				t.Fatalf("status entry %v", e)
			}
		})
	}
	t.Run("title edited", func(t *testing.T) {
		root, fake, deps := tracked(t)
		runOKWith(t, deps, root, 0, "work", "start", "7")
		fake.Issues[0].Title = "Export as CSV"
		if d := resumed(t, root, deps, "7"); get(d, "changed") != false {
			t.Fatalf("data %v", d)
		}
	})
	mergedCase := func(t *testing.T, remoteOnly bool) {
		root, _, deps := tracked(t)
		open(t, root, deps)
		gittest.Run(t, root, "checkout", "-q", "main")
		gittest.Run(t, root, "merge", "-q", "--no-ff", "-m", "merge", branch)
		if remoteOnly {
			gittest.Run(t, root, "update-ref", "refs/remotes/origin/main", "main")
			gittest.Run(t, root, "reset", "-q", "--hard", "HEAD~1")
		}
		d := runOKWith(t, deps, root, ExitRefused, "work", "start", "7")
		if get(d, "blockedBy") != "exists" {
			t.Fatalf("data %v", d)
		}
		d = runOKWith(t, deps, root, ExitRefused, "work", "start", "7", "--branch", "rota/7-again")
		if get(d, "blockedBy") != "claimed" {
			t.Fatalf("data %v", d)
		}
	}
	t.Run("merged branch", func(t *testing.T) { mergedCase(t, false) })
	t.Run("merged on the remote base only", func(t *testing.T) { mergedCase(t, true) })
	// A branch checked out to review a teammate's work is not this account's cycle.
	for _, tc := range []struct {
		name, author string
		nobody       bool
		want         int
	}{
		{"own claim", "fake-user", false, 0},
		{"claim by a teammate", "maintainer", false, ExitRefused},
		{"current user unknown", "fake-user", true, ExitRefused},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root, fake, deps := tracked(t)
			deps.NewTracker = withTracker(t, teamFake{fake, tc.nobody}).NewTracker
			gittest.Run(t, root, "checkout", "-q", "-b", "side")
			gittest.Commit(t, root, "side work", "side.txt", "x\n")
			gittest.Run(t, root, "checkout", "-q", "main")
			fake.Issues[0].Comments = append(fake.Issues[0].Comments, tracker.Comment{ID: "90", Author: tc.author, Body: marker.Claim("side")})
			code, env, _ := rotaRunWith(t, deps, "--json", "-C", root, "work", "start", "7")
			d, _ := env["data"].(*jsonx.Object)
			e, _ := env["error"].(*jsonx.Object)
			msg := ""
			if e != nil {
				msg, _ = get(e, "message").(string)
			}
			if code != tc.want || code == 0 && get(d, "branch") != "side" || code != 0 && !strings.Contains(msg, "7 by side") {
				t.Fatalf("exit %d, data %v, message %q", code, d, msg)
			}
			if got := gittest.Run(t, root, "branch", "--show-current"); (got == "side") != (tc.want == 0) {
				t.Fatalf("current branch %q", got)
			}
		})
	}
	t.Run("claim released, then posted again by a stranger", func(t *testing.T) {
		root, fake, deps := tracked(t)
		open(t, root, deps)
		runOKWith(t, deps, root, 0, "item", "release", "7", "--as", branch)
		fake.Issues[0].Comments = append(fake.Issues[0].Comments, tracker.Comment{ID: "90", Author: "mallory", Body: marker.Claim(branch)})
		if d := runOKWith(t, deps, root, ExitRefused, "work", "start", "7"); get(d, "blockedBy") != "exists" {
			t.Fatalf("data %v", d)
		}
	})
	t.Run("base checked out elsewhere", func(t *testing.T) {
		root, _, deps := tracked(t)
		side := filepath.Join(gittest.TempDir(t), "side")
		gittest.Run(t, root, "worktree", "add", "-q", "-b", "side", side)
		write(t, filepath.Join(side, "Foo.gd.uid"), "uid://x\n")
		d := runOKWith(t, deps, side, ExitFailed, "work", "start", "7")
		if !reflect.DeepEqual(list(d, "dirty"), []any{"Foo.gd.uid"}) {
			t.Fatalf("data %v", d)
		}
		if s := runOKWith(t, deps, root, 0, "item", "show", "7"); get(s, "claimedBy") != nil {
			t.Fatalf("a refusal left the claim of %v", get(s, "claimedBy"))
		}
	})
	t.Run("another branch named", func(t *testing.T) {
		root, _, deps := tracked(t)
		open(t, root, deps)
		d := runOKWith(t, deps, root, ExitRefused, "work", "start", "7", "--branch", "rota/7-rework")
		if get(d, "blockedBy") != "active" || get(d, "activeBranch") != branch {
			t.Fatalf("data %v", d)
		}
		if s := runOKWith(t, deps, root, 0, "item", "show", "7"); get(s, "state") != "changes-requested" {
			t.Fatalf("a refusal changed the state to %v", get(s, "state"))
		}
	})
}

// The file backend has no claims: status.json alone says which branch holds an item.
func TestWorkStartFileItemHasOneBranch(t *testing.T) {
	root := workRepoTwo(t, "")
	runOKWith(t, workDeps(""), root, 0, "work", "start", "B01", "--branch", "fix/overlay")
	if d := runOKWith(t, workDeps(""), root, 0, "work", "start", "B01"); get(d, "branch") != "fix/overlay" || get(d, "changed") != false {
		t.Fatalf("plain rerun: %v", d)
	}
	d := runOKWith(t, workDeps(""), root, ExitRefused, "work", "start", "B01", "--branch", "fix/other")
	if get(d, "blockedBy") != "active" || get(d, "activeBranch") != "fix/overlay" {
		t.Fatalf("data %v", d)
	}
	// An item joined to the cycle is registered with it.
	runOKWith(t, workDeps(""), root, 0, "work", "start", "T01,B01")
	if e, _ := status.Find(root, "fix/overlay", ""); !reflect.DeepEqual(e.Items, []string{"B01", "T01"}) || len(status.Entries(root)) != 1 {
		t.Fatalf("entries %v", status.Entries(root))
	}
	// A branch the user deleted is no open cycle.
	gittest.Run(t, root, "checkout", "-q", "main")
	gittest.Run(t, root, "branch", "-D", "fix/overlay")
	runOKWith(t, workDeps(""), root, 0, "work", "start", "B01", "--branch", "fix/other")
}

func TestWorkClassifyListsRenameDestinationsOnly(t *testing.T) {
	root := workRepo(t, "")
	write(t, filepath.Join(root, "old unstaged.txt"), "unstaged rename source content\n")
	write(t, filepath.Join(root, "old staged é.txt"), "staged rename source content\n")
	gittest.Run(t, root, "add", "--", "old unstaged.txt", "old staged é.txt")
	gittest.Run(t, root, "commit", "-q", "-m", "add rename sources")
	// Unstaged rename (" R"): intent-to-add the destination, drop the source.
	if err := os.Rename(filepath.Join(root, "old unstaged.txt"), filepath.Join(root, "new unstaged.txt")); err != nil {
		t.Fatal(err)
	}
	gittest.Run(t, root, "add", "-N", "--", "new unstaged.txt")
	// Staged rename ("R ").
	gittest.Run(t, root, "mv", "old staged é.txt", "new staged é.txt")

	tool, own, artifacts, user, err := workClassify(context.Background(), testDeps().Repo(root), "", nil)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"new staged é.txt", "new unstaged.txt"}
	if !reflect.DeepEqual(user, want) || len(tool) != 0 || len(own) != 0 || len(artifacts) != 0 {
		t.Fatalf("tool %q artifacts %v user %q, want user %q", tool, artifacts, user, want)
	}
}
