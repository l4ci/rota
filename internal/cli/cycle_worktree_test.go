package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/l4ci/rota/internal/gittest"
	"github.com/l4ci/rota/internal/jsonx"
	"github.com/l4ci/rota/internal/status"
)

const t01Branch = "rota/t01-add-retry"

// t01Worktree is a project with B01 and T01, and the worktree of T01's cycle.
func t01Worktree(t *testing.T) (root, wt string) {
	t.Helper()
	root = workRepoTwo(t, `{"issues": {"source": "file"}, "work": {"isolation": "worktree"}}`)
	d := runOKWith(t, workDeps(""), root, 0, "work", "start", "T01")
	rel, _ := get(d, "worktree").(string)
	return root, filepath.Join(root, rel)
}

// slotWorktree adds a round slot's worktree to root.
func slotWorktree(t *testing.T, root, rel string) string {
	t.Helper()
	slot := filepath.Join(root, rel)
	gittest.Run(t, root, "worktree", "add", "-q", "-b", "park/"+filepath.Base(rel), slot)
	return slot
}

func statusBranches(t *testing.T, dir string) string {
	t.Helper()
	var out []string
	for _, v := range list(runOKWith(t, workDeps(""), dir, 0, "status", "show"), "entries") {
		b, _ := get(v.(*jsonx.Object), "branch").(string)
		out = append(out, b)
	}
	return strings.Join(out, " ")
}

// A cycle worktree is a second view of the project: it shows and changes the
// streams of the main checkout.
func TestCycleWorktreeSharesStatus(t *testing.T) {
	root, wt := t01Worktree(t)
	if got := statusBranches(t, wt); got != t01Branch {
		t.Errorf("status show in the worktree: %q", got)
	}
	if got := list(runOKWith(t, workDeps(""), wt, 0, "backlog", "list"), "inProgress"); len(got) != 1 {
		t.Errorf("backlog list in the worktree: in progress %v", got)
	}
	if d := runOKWith(t, workDeps(""), wt, 0, "work", "start", "T01"); get(d, "changed") != false || get(d, "branch") != t01Branch {
		t.Errorf("rerun in the worktree: %v", d)
	}
	runOKWith(t, workDeps(""), wt, 0, "status", "rm", t01Branch)
	if got := statusBranches(t, root); got != "" {
		t.Errorf("after status rm in the worktree the main checkout lists %q", got)
	}
}

// Another item's cycle starts in the main checkout, where its files are swept and
// its branch or worktree is made. From here nothing moves there.
func TestCycleWorktreeStartsOnlyItsOwnItem(t *testing.T) {
	refused := func(t *testing.T, root, wt, item string, extra ...string) {
		t.Helper()
		state := func() string {
			return strings.Join([]string{gittest.Run(t, root, "status", "--porcelain", "--branch"), gittest.Run(t, root, "for-each-ref"),
				gittest.Run(t, root, "worktree", "list"), statusBranches(t, root), gittest.Run(t, wt, "status", "--porcelain", "--branch")}, "\n")
		}
		before := state()
		args := append([]string{"--json", "-C", wt, "work", "start", item}, extra...)
		code, env, _ := rotaRunWith(t, workDeps(""), args...)
		d, _ := env["data"].(*jsonx.Object)
		e, _ := env["error"].(*jsonx.Object)
		if code != ExitRefused || d == nil || e == nil || get(d, "blockedBy") != "worktree" || get(d, "changed") != false {
			t.Errorf("%v: exit %d, %v", args, code, env)
		} else if hint, _ := get(e, "hint").(string); !strings.Contains(hint, "rota -C "+root+" work start "+item) {
			t.Errorf("%v: hint %q", args, hint)
		}
		if after := state(); after != before {
			t.Errorf("%v changed something:\n%s\nbefore:\n%s", args, after, before)
		}
	}
	for _, isolation := range []string{"branch", "worktree"} {
		t.Run(isolation, func(t *testing.T) {
			root, wt := t01Worktree(t)
			write(t, filepath.Join(root, ".rota", "config.local.json"), `{"work": {"isolation": "`+isolation+`"}}`+"\n")
			gittest.Run(t, root, "checkout", "-q", "-b", "feature")
			// B02 is known, and still uncommitted, in the main checkout only.
			runOKWith(t, workDeps(""), root, 0, "item", "create", "--kind", "bugs", "--title", "Crash on empty queue", "--tag", "P1", "--desc", "It exits")
			refused(t, root, wt, "B01")
			refused(t, root, wt, "B02")
			refused(t, root, wt, "T01,B01")
			refused(t, root, wt, "B01", "--branch", t01Branch)
		})
	}
	t.Run("in work in the main checkout", func(t *testing.T) {
		root, wt := t01Worktree(t)
		write(t, filepath.Join(root, ".rota", "config.local.json"), `{"work": {"isolation": "branch"}}`+"\n")
		runOKWith(t, workDeps(""), root, 0, "work", "start", "B01")
		gittest.Run(t, root, "checkout", "-q", "main")
		refused(t, root, wt, "B01")
	})
	t.Run("tracker", func(t *testing.T) {
		root := workRepo(t, `{"issues": {"source": "github"}, "work": {"isolation": "worktree"}}`)
		ignoreRuntime(t, root)
		fake := flowFixture()
		deps := workDeps("")
		deps.NewTracker = withTracker(t, fake).NewTracker
		wt := filepath.Join(root, ".claude", "worktrees", "rota", "9-other")
		gittest.Run(t, root, "worktree", "add", "-q", "-b", "rota/9-other", wt)
		if d := runOKWith(t, deps, wt, ExitRefused, "work", "start", "7"); get(d, "blockedBy") != "worktree" {
			t.Errorf("data %v", d)
		}
		if d := runOKWith(t, deps, root, 0, "item", "show", "7"); get(d, "claimedBy") != nil {
			t.Errorf("the refusal left a claim: %v", d)
		}
	})
}

// ship finish drops the entry when the PR opens. A review that asks for changes
// is worked on in the same worktree, which is registered as before.
func TestCycleWorktreeResumesItsClaim(t *testing.T) {
	root := workRepo(t, `{"issues": {"source": "github"}, "work": {"isolation": "worktree"}}`)
	ignoreRuntime(t, root)
	deps := workDeps("")
	deps.NewTracker = withTracker(t, flowFixture()).NewTracker
	rel, _ := get(runOKWith(t, deps, root, 0, "work", "start", "7"), "worktree").(string)
	wt := filepath.Join(root, rel)
	gittest.Commit(t, wt, "export #7", "export.txt", "x\n")
	runOKWith(t, deps, root, 0, "status", "rm", "rota/7-add-export")
	d := runOKWith(t, deps, wt, 0, "work", "start", "7")
	if get(d, "worktree") != rel || get(d, "isolation") != "worktree" {
		t.Errorf("data %v", d)
	}
	if e, ok := status.Find(root, "rota/7-add-export", ""); !ok || e.Worktree != rel {
		t.Errorf("status entry %v %v", e, ok)
	}
}

// Claude Code keeps its own worktrees beside rota's. A cycle started there is
// that session's: the main checkout must not move under whoever works in it.
func TestWorkStartInAForeignWorktreeLeavesTheMainCheckout(t *testing.T) {
	root := workRepoTwo(t, "")
	foo := filepath.Join(root, ".claude", "worktrees", "foo")
	gittest.Run(t, root, "worktree", "add", "-q", "-b", "worktree-foo", foo)
	d := runOKWith(t, workDeps(""), foo, 0, "work", "start", "B01")
	branch, _ := get(d, "branch").(string)
	if got := gittest.Run(t, root, "branch", "--show-current"); got != "main" {
		t.Errorf("main checkout moved to %q", got)
	}
	if got := gittest.Run(t, foo, "branch", "--show-current"); got != branch {
		t.Errorf("the session's worktree is on %q, want %q", got, branch)
	}
	if got := statusBranches(t, foo); got != branch {
		t.Errorf("status show in the session's worktree: %q", got)
	}
}

// A stream recorded without its worktree is still the caller's own.
func TestCycleWorktreeRerunWithoutRecordedWorktree(t *testing.T) {
	root, wt := t01Worktree(t)
	runOKWith(t, workDeps(""), root, 0, "status", "add", t01Branch, "--items", "T01")
	if d := runOKWith(t, workDeps(""), wt, 0, "work", "start", "T01"); get(d, "branch") != t01Branch || get(d, "changed") != false {
		t.Errorf("data %v", d)
	}
	if got := gittest.Run(t, root, "branch", "--show-current"); got != "main" {
		t.Errorf("main checkout moved to %q", got)
	}
}

// A paused cycle's note outlives its worktree, and the streams of the round and
// its slots stay apart.
func TestCycleWorktreeSharesHandoffNote(t *testing.T) {
	root, wt := t01Worktree(t)
	note := filepath.Join(root, ".rota", "handoff", filepath.FromSlash(t01Branch)+".md")
	d := runOKWith(t, workDeps(""), wt, 0, "status", "handoff", t01Branch, "--canonical")
	if got, _ := get(d, "path").(string); got != note {
		t.Fatalf("canonical path in the worktree %q, want %q", got, note)
	}
	write(t, note, "paused\n")
	if d := runOKWith(t, workDeps(""), wt, 0, "status", "handoff", t01Branch); get(d, "exists") != true || get(d, "path") != note {
		t.Errorf("read in the worktree: %v", d)
	}
	if d := runOKWith(t, workDeps(""), root, 0, "status", "handoff", t01Branch); get(d, "path") != ".rota/handoff/"+t01Branch+".md" {
		t.Errorf("read in the main checkout: %v", d)
	}
	if d := runOKWith(t, workDeps(""), wt, 0, "status", "rm", t01Branch); get(d, "handoffRemoved") != true {
		t.Errorf("status rm in the worktree: %v", d)
	}
}

// A round slot is no cycle: it neither shows nor changes the streams of the main checkout.
func TestSlotWorktreeKeepsItsOwnStatus(t *testing.T) {
	for _, rel := range []string{".worktrees/ben", ".claude/worktrees/rota-worker/w1"} {
		t.Run(rel, func(t *testing.T) {
			root, _ := t01Worktree(t)
			slot := slotWorktree(t, root, rel)
			if got := statusBranches(t, slot); got != "" {
				t.Errorf("status show in the slot: %q", got)
			}
			runOKWith(t, workDeps("ben"), slot, 0, "status", "add", "ben/7-x", "--items", "B01")
			runOKWith(t, workDeps("ben"), slot, 0, "status", "rm", t01Branch)
			if got := statusBranches(t, root); got != t01Branch {
				t.Errorf("the slot changed the main checkout's streams: %q", got)
			}
		})
	}
}

// Only a session in the main checkout takes the orchestrator's note.
func TestLinkedWorktreeSessionLeavesOrchestratorNote(t *testing.T) {
	root, wt := t01Worktree(t)
	note := filepath.Join(root, ".rota", "handoff", "main.md")
	write(t, note, hookHandoffBody)
	fresh := time.Date(2026, 10, 3, 11, 59, 0, 0, time.UTC)
	if err := os.Chtimes(note, fresh, fresh); err != nil {
		t.Fatal(err)
	}
	pin := func(dir string) {
		pinDir(t, dir, func(d *Deps) { pinHolder(d, os.Getpid()); pinNow(d, "2026-10-03T12:00:00Z") })
	}
	for _, dir := range []string{wt, slotWorktree(t, root, ".worktrees/ben")} {
		pin(dir)
		if out := sessionStart(t, dir, "startup"); out != "" {
			t.Errorf("%s: injected %q", dir, out)
		}
	}
	pin(root)
	if out := sessionStart(t, root, "startup"); !strings.Contains(out, "body") {
		t.Errorf("main checkout: %q", out)
	}
}

// Entries an older rota wrote into the worktree's own file stay there, and the
// verbs that no longer read them say so until the main checkout lists them.
func TestCycleWorktreeNamesStreamsLeftInItsOwnFile(t *testing.T) {
	root, wt := t01Worktree(t)
	own := filepath.Join(wt, ".rota", "status.json")
	const left = `{"active": [{"branch": "rota/b01-nested", "repo": null, "items": ["B01"], "worktree": ".claude/worktrees/rota/b01-nested"}]}` + "\n"
	write(t, own, left)
	for _, args := range [][]string{{"status", "show"}, {"backlog", "list"}, {"work", "start", "T01"}, {"status", "rm", "rota/b01-nested"}} {
		_, _, stderr := rotaInWith(t, workDeps(""), wt, args...)
		if !strings.Contains(stderr, own) || !strings.Contains(stderr, "rota/b01-nested") {
			t.Errorf("%v: no message about %s: %q", args, own, stderr)
		}
	}
	if b, err := os.ReadFile(own); err != nil || string(b) != left {
		t.Errorf("the worktree's file changed: %q, %v", b, err)
	}
	if _, _, stderr := rotaInWith(t, workDeps(""), root, "status", "show"); stderr != "" {
		t.Errorf("main checkout: %q", stderr)
	}
	runOKWith(t, workDeps(""), wt, 0, "status", "add", "rota/b01-nested", "--items", "B01")
	if _, _, stderr := rotaInWith(t, workDeps(""), wt, "status", "show"); stderr != "" {
		t.Errorf("after the stream was recorded: %q", stderr)
	}
	if _, ok := status.Find(root, "rota/b01-nested", ""); !ok {
		t.Error("status add in the worktree did not reach the main checkout")
	}

	note := filepath.Join(wt, ".rota", "handoff", filepath.FromSlash(t01Branch)+".md")
	write(t, note, "paused\n")
	if _, _, stderr := rotaInWith(t, workDeps(""), wt, "status", "handoff", t01Branch); !strings.Contains(stderr, note) {
		t.Errorf("no message about the note at %s: %q", note, stderr)
	}
}
