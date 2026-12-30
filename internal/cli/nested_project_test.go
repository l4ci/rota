package cli

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/l4ci/rota/internal/gittest"
	"github.com/l4ci/rota/internal/harness"
	"github.com/l4ci/rota/internal/ledger"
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
