package cli

import (
	"bytes"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/l4ci/rota/internal/gittest"
	"github.com/l4ci/rota/internal/harness"
	"github.com/l4ci/rota/internal/ledger"
	"github.com/l4ci/rota/internal/worker"
)

// nestedSlot is a project in the app folder of its repository whose slot ben
// holds B07 in a worktree with one commit on it. It returns the project's place
// in the main checkout and in that worktree.
func nestedSlot(t *testing.T, cfg string) (app, wtApp string) {
	t.Helper()
	repo := gittest.TempDir(t)
	gittest.Init(t, repo, "main")
	app = filepath.Join(repo, "app")
	write(t, filepath.Join(app, ".rota", "config.json"), `{"issues":{"source":"file"},"forge":{"provider":"local"},`+cfg+`}`)
	write(t, filepath.Join(app, ".rota", "BACKLOG.md"), "# Backlog\n\n## Bugs\n\n- **[B07] [Major] Broken.** Fix it.\n")
	write(t, filepath.Join(app, ".gitignore"), ".worktrees/\n.rota/*\n!.rota/config.json\n!.rota/BACKLOG.md\n")
	gittest.Run(t, repo, "add", "app")
	gittest.Run(t, repo, "commit", "-q", "-m", "app")
	wt := filepath.Join(app, ".worktrees", "ben")
	gittest.Run(t, repo, "worktree", "add", "-q", "-b", "ben/x", wt)
	wtApp = filepath.Join(wt, "app")
	write(t, filepath.Join(wtApp, "a.go"), "package a\n")
	write(t, filepath.Join(wt, "other.txt"), "x\n")
	gittest.Run(t, wt, "add", "app/a.go", "other.txt")
	gittest.Run(t, wt, "commit", "-q", "-m", "work")
	pushWorktreeBranch(t, repo, wt, "ben/x")
	write(t, filepath.Join(app, ".rota", "workers.json"),
		`{"slots":[{"name":"ben","branch":"ben/x","task":"B07","state":"busy","worktree":"`+wt+`"}]}`)
	return app, wtApp
}

// The slot registry of a nested project lies in its folder of the main
// checkout, not at the repository top.
func TestNestedProjectWorkerFindsItsSlot(t *testing.T) {
	app, wtApp := nestedSlot(t, `"test":{}`)
	postMail(t, app, "REVIEW https://github.com/o/r/pull/9 (1 items)\n> please rename x")
	code, out, errOut := rotaIn(t, wtApp, "worker", "inbox", "ben", "--ack", "--json")
	if code != 0 || data(t, out)["acked"] != 1.0 {
		t.Fatalf("inbox: %d %s %s", code, out, errOut)
	}
	if code, out, errOut = rotaIn(t, wtApp, "worker", "inbox", "ben", "--handled", "1", "--reason", "renamed"); code != 0 {
		t.Fatalf("handled: %d %s %s", code, out, errOut)
	}
	code, out, errOut = rotaIn(t, wtApp, "worker", "done", "ben", "--base", "main", "--json")
	if code != 0 || slotState(t, app) != "done" {
		t.Fatalf("done: %d %s %s", code, out, errOut)
	}
}

func TestNestedProjectReapsItsMainCheckout(t *testing.T) {
	app, wtApp := nestedSlot(t, `"test":{}`)
	if got := reapRoot(wtApp); got != app {
		t.Errorf("reap root %q, want %q", got, app)
	}
	code, out, _ := rotaIn(t, wtApp, "git", "tmp-dir", "--json")
	if want := filepath.Join(app, ".rota", "tmp"); code != 0 || data(t, out)["path"] != want {
		t.Errorf("tmp-dir: %d %s, want %s", code, out, want)
	}
}

// The review depth and the test audit read the round records of the main
// checkout: the author's harness decides who the cross reviewer is.
func TestNestedProjectReadsTheRoundLedger(t *testing.T) {
	app, wtApp := nestedSlot(t, `"round":{"harnesses":["claude","codex"]},"ship":{"review":"full"}`)
	for _, e := range []ledger.Entry{
		{TS: time.Now(), Kind: ledger.KindAssign, Slot: "ben", Issue: "B07", Harness: harness.Codex},
		{TS: time.Now(), Kind: ledger.KindMerge, PR: "#1"},
	} {
		if err := ledger.Append(app, e); err != nil {
			t.Fatal(err)
		}
	}
	code, out, errOut := rotaIn(t, wtApp, "review", "depth", "ben/x", "--labels", "size:Major", "--json")
	if code != 0 || data(t, out)["cross"] != harness.Claude {
		t.Errorf("review depth: %d %s %s, want cross claude", code, out, errOut)
	}
	code, out, errOut = rotaIn(t, wtApp, "test-audit", "--check", "--json")
	if code != 0 || !strings.Contains(out, `"mergedPRsSinceAudit": 1`) {
		t.Errorf("test-audit: %d %s %s, want one merged PR", code, out, errOut)
	}
}

// {files} names paths from the folder the command runs in, and a done expands it
// there too: the row `proof record` wrote is the one it looks for.
func TestNestedProjectExpandsFilesInItsFolder(t *testing.T) {
	app, wtApp := nestedSlot(t, `"test":{"fast":["ls {files}"]}`)
	write(t, filepath.Join(wtApp, "new.txt"), "x\n")
	code, out, errOut := rotaIn(t, wtApp, "test", "run", "fast", "--base", "main", "--json")
	if want := "ls 'a.go' 'new.txt'"; code != 0 || !strings.Contains(out, want) {
		t.Errorf("test run: %d %s %s, want %s", code, out, errOut, want)
	}
	if err := os.Remove(filepath.Join(wtApp, "new.txt")); err != nil {
		t.Fatal(err)
	}
	code, out, errOut = rotaIn(t, wtApp, "proof", "record", "B07", "--base", "main", "--json", "--", "ls {files}")
	if code != 0 || data(t, out)["check"] != "ls 'a.go'" {
		t.Fatalf("proof record: %d %s %s", code, out, errOut)
	}
	// The slot's proof is read from the main checkout.
	if code, out, errOut = rotaIn(t, app, "proof", "add", "B07", "--check", data(t, out)["check"].(string), "--result", "PASS", "--evidence", "x", "--sha", headOf(t, wtApp)); code != 0 {
		t.Fatalf("proof add: %d %s %s", code, out, errOut)
	}
	for _, dir := range []string{app, wtApp} {
		if err := worker.Update(app, func(d *worker.Doc) { d.Slots()[0].MarkState("busy", "") }); err != nil {
			t.Fatal(err)
		}
		if code, out, errOut = rotaIn(t, dir, "worker", "done", "ben", "--base", "main", "--json"); code != 0 {
			t.Errorf("done from %s: %d %s %s", dir, code, out, errOut)
		}
	}
}

// A fixture or a second project in the worktree has a .rota/ of its own, which
// holds no slot. The guard still finds the slot, in the project around it.
func TestHookGuardFindsTheSlotFromAnInnerProject(t *testing.T) {
	for name, place := range map[string]string{"project at the top": ".", "nested project": "m/app"} {
		t.Run(name, func(t *testing.T) {
			repo := gittest.NewRepo(t, "main")
			root := filepath.Join(repo, place)
			wt := filepath.Join(root, ".worktrees", "dana")
			gittest.Run(t, repo, "worktree", "add", "-q", "-b", "dana/1-x", wt)
			inner := filepath.Join(place, "testdata", "app")
			for _, top := range []string{repo, wt} {
				write(t, filepath.Join(top, inner, ".rota", "config.json"), "{}")
				write(t, filepath.Join(top, place, ".rota", "config.json"), "{}")
			}
			slot := worker.NewSlot("dana", "dana/1-x", wt, "develop", "")
			if err := worker.Update(root, func(d *worker.Doc) { d.SetSlots([]*worker.Slot{slot}) }); err != nil {
				t.Fatal(err)
			}
			cwd := filepath.Join(wt, inner)
			d := testDeps()
			d.Getwd = func() (string, error) { return cwd, nil }
			d.Getenv = func(key string) string {
				if key == "ROTA_SLOT" {
					return "dana"
				}
				return ""
			}
			var out, errOut bytes.Buffer
			code := mainWith(d, []string{"hook", "guard"}, strings.NewReader(guardPayload(cwd, "Bash", "git push origin HEAD:develop")), &out, &errOut)
			if code != 2 || !strings.Contains(errOut.String(), "develop") {
				t.Errorf("push to the slot's base: exit %d %q, want a refusal", code, errOut.String())
			}
		})
	}
}

// A path that looks like an option reaches the command as a file.
func TestNestedProjectFilesAreNoOptions(t *testing.T) {
	_, wtApp := nestedSlot(t, `"test":{"fast":["ls {files}"]}`)
	write(t, filepath.Join(wtApp, "--version"), "x\n")
	code, out, errOut := rotaIn(t, wtApp, "test", "run", "fast", "--base", "main", "--json")
	if want := "ls 'a.go' './--version'"; code != 0 || !strings.Contains(out, want) {
		t.Errorf("test run: %d %s %s, want %s", code, out, errOut, want)
	}
}

// The files rota's backlog verbs leave dirty are swept in a nested project too;
// those of a project around it are not this project's.
func TestNestedProjectSweepsItsBacklogFiles(t *testing.T) {
	app, _ := nestedSlot(t, `"test":{}`)
	repo := filepath.Dir(app)
	write(t, filepath.Join(repo, ".rota", "BACKLOG.md"), "# Backlog\n")
	write(t, filepath.Join(repo, "Foo.gd"), "extends Node\n")
	gittest.Run(t, repo, "add", ".rota/BACKLOG.md", "Foo.gd")
	gittest.Run(t, repo, "commit", "-q", "-m", "a project at the top")
	runOKWith(t, workDeps(""), app, 0, "item", "create", "--kind", "bugs", "--title", "Crash on empty queue", "--tag", "P1", "--desc", "It exits")
	write(t, filepath.Join(repo, "Foo.gd.import"), "x\n") // a tool sibling matches anywhere in the repository

	write(t, filepath.Join(repo, ".rota", "BACKLOG.md"), "# Backlog\n\nedited\n")
	d := runOKWith(t, workDeps(""), app, ExitFailed, "work", "start", "B08")
	if !reflect.DeepEqual(list(d, "dirty"), []any{".rota/BACKLOG.md"}) {
		t.Fatalf("dirty %v, want the other project's backlog only", get(d, "dirty"))
	}
	gittest.Run(t, repo, "checkout", "-q", "--", ".rota/BACKLOG.md")

	d = runOKWith(t, workDeps(""), app, 0, "work", "start", "B08")
	if !reflect.DeepEqual(list(d, "swept"), []any{"Foo.gd.import", "app/.rota/BACKLOG.md"}) {
		t.Fatalf("swept %v", get(d, "swept"))
	}
	if got := gittest.Run(t, repo, "log", "-1", "--format=%s", "main"); got != "chore: record backlog changes" {
		t.Fatalf("last commit on main %q", got)
	}
}
