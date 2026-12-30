package cli

import (
	"errors"
	"fmt"
	"github.com/l4ci/rota/internal/land"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/l4ci/rota/internal/gittest"
	"github.com/l4ci/rota/internal/golden"
	"github.com/l4ci/rota/internal/initproj"
	"github.com/l4ci/rota/internal/tracker"
)

// The ship verbs run against fixtures in temp repos: exit code and `data`
// against goldens that freeze what the retired helpers answered (through the
// old test shim) on copies of the same fixture, and for the writers the same
// .rota/ bytes and git state. Fixed git identity and dates (shipDeterministic)
// keep the commit hashes in the goldens stable.

// shipDeterministic pins git identity and dates so two runs on copies of a
// fixture make identical commits.
func shipDeterministic(t *testing.T) {
	t.Helper()
	// The goldens hold hashes made under gittest's default identity; the code
	// under test commits from the process env, so pin that same identity.
	for _, kv := range gittest.Identity {
		k, v, _ := strings.Cut(kv, "=")
		t.Setenv(k, v)
	}
	for k, v := range map[string]string{
		"GIT_AUTHOR_DATE": "2026-01-01T00:00:00Z", "GIT_COMMITTER_DATE": "2026-01-01T00:00:00Z",
	} {
		t.Setenv(k, v)
	}
}

// shipCallIn describes one call; the golden holds the retired helper's data for it.
type shipCallIn struct {
	Name  string
	Args  []string
	Stdin string
	Code  int
}

// shipSame runs args as the Go verb in dir and requires the exit code and the
// data the golden recorded.
func shipSame(t *testing.T, name, dir, stdin string, wantCode int, args ...string) map[string]any {
	t.Helper()
	return shipSameWith(t, testDeps(), name, dir, stdin, wantCode, args...)
}

// shipSameWith is shipSame with the given deps.
func shipSameWith(t *testing.T, deps *Deps, name, dir, stdin string, wantCode int, args ...string) map[string]any {
	t.Helper()
	masked := make([]string, len(args)) // the project's temp dir is not part of the case
	for i, a := range args {
		masked[i] = strings.ReplaceAll(a, dir, "DIR")
	}
	n := trRunWith(t, deps, dir, stdin, append(append([]string{}, args...), "--json")...)
	nenv := envelope(t, n.stdout)
	if n.code != wantCode {
		t.Errorf("%s: exit %d, want %d\n%s%s", name, n.code, wantCode, n.stdout, n.stderr)
		return nenv
	}
	golden.Check(t, shipCallIn{name, masked, stdin, wantCode}, nenv["data"])
	return nenv
}

// shipFixture is a project in <tmp>/work: backend file, a bare origin next to
// it, main pushed, and a BACKLOG with two completed items.
func shipFixture(t *testing.T, cfg string) string {
	t.Helper()
	base := t.TempDir()
	work := filepath.Join(base, "work")
	origin := filepath.Join(base, "origin.git")
	gittest.Run(t, base, "init", "-q", "--bare", origin)
	gittest.Run(t, base, "init", "-q", "-b", "main", work)
	if cfg == "" {
		cfg = `{"forge": {"provider": "github"}, "issues": {"source": "file"}}`
	}
	write(t, filepath.Join(work, ".rota", "config.json"), cfg+"\n")
	write(t, filepath.Join(work, ".rota", "BACKLOG.md"), `# TODO

## Bugs

## Features

## Tasks

## Completed
- ~~**[B70] [P1] Ship demo bug.** Broken badge. GH: #42~~ Done 2026-04-18 [`+"`aaa1111`"+`]
- ~~**[F70] [Minor] Ship demo feature.** Overlay. GL: #43 GH: #42~~ Done 2026-04-18 [`+"`bbb2222`"+`]
`)
	write(t, filepath.Join(work, "seed.txt"), "seed\n")
	gittest.Run(t, work, "add", "-A")
	gittest.Run(t, work, "commit", "-q", "-m", "seed")
	gittest.Run(t, work, "remote", "add", "origin", origin)
	gittest.Run(t, work, "push", "-q", "origin", "main")
	return work
}

// shipCopy copies a fixture tree (the origin it points at stays shared).
func shipCopy(t *testing.T, dir string) string {
	t.Helper()
	dst := filepath.Join(t.TempDir(), "work")
	if out, err := exec.Command("cp", "-a", dir, dst).CombinedOutput(); err != nil {
		t.Fatalf("cp: %v\n%s", err, out)
	}
	return dst
}

// shipCommit adds one commit with the given subject and body on the current branch.
func shipCommit(t *testing.T, dir, file, subject, body string) {
	t.Helper()
	write(t, filepath.Join(dir, file), subject+"\n")
	gittest.Run(t, dir, "add", file)
	msg := subject
	if body != "" {
		msg += "\n\n" + body
	}
	gittest.Run(t, dir, "commit", "-q", "-m", msg)
}

func shipBranchOf(t *testing.T, dir, name string, commits ...[3]string) {
	t.Helper()
	gittest.Run(t, dir, "checkout", "-q", "-b", name)
	for _, c := range commits {
		shipCommit(t, dir, c[0], c[1], c[2])
	}
	gittest.Run(t, dir, "checkout", "-q", "main")
}

// shipTree is every file under dir's .rota/ with its bytes.
func shipTree(t *testing.T, dir string) map[string]string {
	t.Helper()
	out := map[string]string{}
	filepath.Walk(filepath.Join(dir, ".rota"), func(p string, fi os.FileInfo, err error) error {
		if err == nil && !fi.IsDir() && !strings.HasSuffix(p, ".lock") {
			b, _ := os.ReadFile(p)
			rel, _ := filepath.Rel(dir, p)
			out[rel] = string(b)
		}
		return nil
	})
	return out
}

func shipErrHas(t *testing.T, name string, o trOut, code int, sub string) {
	t.Helper()
	if o.code != code || !strings.Contains(o.stderr, sub) {
		t.Errorf("%s: exit %d (want %d), stderr %q (want %q)", name, o.code, code, o.stderr, sub)
	}
}

// ---- ship body ---------------------------------------------------------------

func TestShipBody(t *testing.T) {
	shipDeterministic(t)
	work := shipFixture(t, "")
	shipBranchOf(t, work, "rota/ship-demo",
		[3]string{"a.txt", "fix: badge invalidation [B70]", ""},
		[3]string{"b.txt", "feat: overlay [F70]", "Refs [B70] again and [F99]"},
		[3]string{"c.txt", "chore: plain", ""})
	shipBranchOf(t, work, "rota/plain", [3]string{"p.txt", "chore: nothing", ""})

	nenv := shipSame(t, "items and closes", work, "", 0, "ship", "body", "rota/ship-demo")
	body := nenv["data"].(map[string]any)["body"].(string)
	for _, want := range []string{"## Summary\n\n- chore: plain\n- feat: overlay [F70]\n- fix: badge invalidation [B70]\n\n", "## Items resolved\n\n- [F70] Ship demo feature\n- [B70] Ship demo bug\n- [F99]\n\n", "Closes #43\nCloses #42\n\n"} {
		if !strings.Contains(body, want) {
			t.Errorf("body lacks %q:\n%s", want, body)
		}
	}
	if o := trRun(t, work, "", "proof", "add", "B70", "--check", "unit", "--result", "PASS", "--evidence", "ok", "--sha", "abc"); o.code != 0 {
		t.Fatalf("proof add: %d %s", o.code, o.stderr)
	}
	pb := trRun(t, work, "", "ship", "body", "rota/ship-demo")
	if want := "## Evidence\n\n**[B70]**\n\n| Check | Result | Evidence |\n| --- | --- | --- |\n| unit | PASS | ok |\n"; !strings.Contains(pb.stdout, want) {
		t.Errorf("evidence:\n%s", pb.stdout)
	}
	shipSame(t, "no items", work, "", 0, "ship", "body", "rota/plain")
	gittest.Run(t, work, "checkout", "-q", "rota/plain")
	shipSame(t, "current branch", work, "", 0, "ship", "body")
	gittest.Run(t, work, "checkout", "-q", "main")
	shipSame(t, "base branch has no commits", work, "", 1, "ship", "body", "main")
	shipSame(t, "unknown branch", work, "", 3, "ship", "body", "rota/none")

	o := trRun(t, work, "", "ship", "body", "rota/plain")
	if o.code != 0 || !strings.HasPrefix(o.stdout, "## Summary\n\n- chore: nothing\n") || strings.HasSuffix(o.stdout, "\n\n\n") {
		t.Errorf("text mode: %q", o.stdout)
	}
	shipErrHas(t, "no commits message", trRun(t, work, "", "ship", "body", "main"), 1, "no commits between base and main")

	u := umbrella(t)
	shipBranchOf(t, filepath.Join(u, "svc"), "feat/x", [3]string{"x.txt", "feat: x [B01]", ""})
	shipSame(t, "umbrella root", u, "", 2, "ship", "body", "feat/x")
	shipSame(t, "--repo", u, "", 0, "ship", "body", "feat/x", "--repo", "svc")
}

// In issue mode the item titles come from the tracker, not the (empty) file
// corpus; an ID the tracker does not know is listed bare.
func TestShipBodyIssueMode(t *testing.T) {
	shipDeterministic(t)
	cfg := `{"forge": {"provider": "github"}, "issues": {"source": "github"}}`
	work := shipFixture(t, cfg)
	shipBranchOf(t, work, "feat/t",
		[3]string{"a.txt", "feat: export [F07]", ""},
		[3]string{"b.txt", "fix: crash [B09]", "Refs [F99]"})
	deps := useForge(t, shipPRForge("https://x.test/pull/5"))
	deps.NewTracker = withTracker(t, issueFixture()).NewTracker

	o := trRunWith(t, deps, work, "", "ship", "body", "feat/t")
	if o.code != 0 {
		t.Fatalf("%+v", o)
	}
	for _, want := range []string{"- [F07] Add export\n", "- [B09] Crash on start\n", "- [F99]\n"} {
		if !strings.Contains(o.stdout, want) {
			t.Errorf("body lacks %q:\n%s", want, o.stdout)
		}
	}
}

// ---- ship merge --------------------------------------------------------------

func TestShipMerge(t *testing.T) {
	shipDeterministic(t)
	work := shipFixture(t, "")
	shipBranchOf(t, work, "rota/ok", [3]string{"ok.txt", "feat: ok", ""})
	shipBranchOf(t, work, "rota/wt", [3]string{"wt.txt", "feat: wt", ""})
	shipBranchOf(t, work, "rota/clash", [3]string{"clash.txt", "feat: other side", ""})
	shipCommit(t, work, "clash.txt", "chore: base side", "")

	// ok: a registered cycle worktree on the branch is removed first.
	wt := filepath.Join(t.TempDir(), "wt")
	gittest.Run(t, work, "worktree", "add", "-q", wt, "rota/wt")
	write(t, filepath.Join(work, ".git", "info", "exclude"), ".rota/status.json*\n")
	if o := trRun(t, work, "", "status", "add", "rota/wt", "--items", "B70", "--worktree", wt); o.code != 0 {
		t.Fatalf("register cycle worktree: %+v", o)
	}
	nenv := shipSame(t, "merge with worktree", work, "merge: wt branch\n\nbody\n", 0, "ship", "merge", "rota/wt", "--body-file", "-")
	if d := nenv["data"].(map[string]any); d["base"] != "main" || d["changed"] != true || d["sha"] != gittest.Run(t, work, "rev-parse", "--short", "HEAD") {
		t.Errorf("merge data %v", d)
	}
	golden.Check(t, "HEAD after the merge of rota/wt", gittest.Run(t, work, "rev-parse", "HEAD"))
	if gittest.Run(t, work, "branch", "--list", "rota/wt") != "" || strings.Contains(gittest.Run(t, work, "worktree", "list", "--porcelain"), "rota/wt") {
		t.Errorf("branch or worktree left behind: %s", gittest.Run(t, work, "worktree", "list", "--porcelain"))
	}
	if msg := gittest.Run(t, work, "log", "-1", "--format=%B"); msg != "merge: wt branch\n\nbody" {
		t.Errorf("merge message %q", msg)
	}
	shipSame(t, "plain merge", work, "merge: ok", 0, "ship", "merge", "rota/ok", "--body-file", "-")

	// refusals
	shipSame(t, "base branch", work, "merge: x", 4, "ship", "merge", "main", "--body-file", "-")
	head := gittest.Run(t, work, "rev-parse", "HEAD")
	shipSame(t, "conflict", work, "merge: x", 4, "ship", "merge", "rota/clash", "--body-file", "-")
	if gittest.Run(t, work, "rev-parse", "HEAD") != head || gittest.Run(t, work, "status", "--porcelain") != "" {
		t.Errorf("a conflicting merge must leave the tree as it was")
	}
	if gittest.Run(t, work, "branch", "--list", "rota/clash") == "" {
		t.Errorf("the conflicting branch must stay")
	}
	// usage and resolution
	shipSame(t, "empty body", work, "\n", 2, "ship", "merge", "rota/clash", "--body-file", "-")
	shipSame(t, "no --body-file", work, "", 2, "ship", "merge", "rota/clash")
	shipSame(t, "unknown branch", work, "merge: x", 3, "ship", "merge", "rota/none", "--body-file", "-")
	shipSame(t, "unreadable file", work, "", 2, "ship", "merge", "rota/clash", "--body-file", filepath.Join(work, "nope"))
	// a body file
	bf := filepath.Join(t.TempDir(), "msg")
	write(t, bf, "merge: from file\n")
	shipBranchOf(t, work, "rota/file", [3]string{"f.txt", "feat: f", ""})
	if o := trRun(t, work, "", "ship", "merge", "rota/file", "--body-file", bf); o.code != 0 {
		t.Errorf("--body-file path: %+v", o)
	}
	// git failure: checking out the base fails on an uncommitted change
	shipBranchOf(t, work, "rota/dirty", [3]string{"seed.txt", "feat: touches seed", ""})
	gittest.Run(t, work, "checkout", "-q", "rota/dirty")
	write(t, filepath.Join(work, "seed.txt"), "uncommitted\n")
	if o := trRun(t, work, "merge: x", "ship", "merge", "rota/dirty", "--body-file", "-"); o.code != ExitUnavailable {
		t.Errorf("a checkout that git refuses should exit 5: %+v", o)
	}
	gittest.Run(t, work, "checkout", "-q", "--", "seed.txt")
	gittest.Run(t, work, "checkout", "-q", "main")

	u := umbrella(t)
	shipBranchOf(t, filepath.Join(u, "svc"), "feat/x", [3]string{"x.txt", "feat: x", ""})
	shipSame(t, "umbrella root", u, "merge: x", 2, "ship", "merge", "feat/x", "--body-file", "-")
	n := trRun(t, u, "merge: x", "ship", "merge", "feat/x", "--body-file", "-", "--repo", "svc", "--json")
	if n.code != 0 || gittest.Run(t, filepath.Join(u, "svc"), "branch", "--list", "feat/x") != "" {
		t.Errorf("--repo merge: %+v", n)
	}
}

// A capture after the item's close commit leaves rota's own backlog files dirty,
// and git cannot carry them over the checkout of the base: the refusal names them
// and the command that commits them, and running it lets the branch land.
func TestShipMergeNamesDirtyBacklogFiles(t *testing.T) {
	shipDeterministic(t)
	work := shipFixture(t, "")
	backlogFile := filepath.Join(work, ".rota", "BACKLOG.md")
	seed, err := os.ReadFile(backlogFile)
	if err != nil {
		t.Fatal(err)
	}
	gittest.Run(t, work, "checkout", "-q", "-b", "rota/b01-x")
	merge := func() trOut {
		return trRunWith(t, testDeps(), work, "merge: x", "ship", "merge", "rota/b01-x", "--body-file", "-", "--json")
	}

	// Both sides hold the same version, so git carries the change over.
	shipCommit(t, work, "x.txt", "feat: x", "")
	write(t, backlogFile, string(seed)+"- captured\n")
	if o := merge(); o.code != 0 {
		t.Fatalf("a change git can carry must not block: %+v", o)
	}
	if got := gittest.Run(t, work, "status", "--porcelain"); !strings.Contains(got, "BACKLOG.md") {
		t.Fatalf("the captured item is gone: %q", got)
	}
	gittest.Run(t, work, "checkout", "-q", "--", ".rota/BACKLOG.md")

	gittest.Run(t, work, "checkout", "-q", "-b", "rota/b01-x")
	write(t, backlogFile, string(seed)+"- closed\n")
	gittest.Run(t, work, "commit", "-q", "-am", "chore: close B01")
	write(t, backlogFile, string(seed)+"- closed\n- captured\n")
	write(t, filepath.Join(work, ".rota", "bugs", "B02.md"), "detail\n")
	head := gittest.Run(t, work, "rev-parse", "HEAD")

	o := merge()
	env := envelope(t, o.stdout)
	if d, _ := env["data"].(map[string]any); o.code != ExitRefused || d["blockedBy"] != "dirty tree" || d["changed"] != false {
		t.Fatalf("%+v", o)
	}
	e := env["error"].(map[string]any)
	if msg := e["message"].(string); !strings.Contains(msg, ".rota/BACKLOG.md") || strings.Contains(msg, "B02.md") {
		t.Errorf("message %q, want only the file that blocks", msg)
	}
	if gittest.Run(t, work, "rev-parse", "HEAD") != head || gittest.Run(t, work, "branch", "--show-current") != "rota/b01-x" {
		t.Error("the refusal changed the checkout")
	}
	_, cmd, _ := strings.Cut(e["hint"].(string), "`")
	cmd, _, _ = strings.Cut(cmd, "`")
	sh := exec.Command("sh", "-c", cmd)
	sh.Dir = t.TempDir() // the command must not depend on the directory it runs in
	if out, err := sh.CombinedOutput(); err != nil {
		t.Fatalf("%s: %v\n%s", cmd, err, out)
	}
	if o := merge(); o.code != 0 || gittest.Run(t, work, "status", "--porcelain") != "" {
		t.Fatalf("merge after the hint: %+v", o)
	}
}

// ---- ship pr -----------------------------------------------------------------

func shipPRForge(url string) *forge {
	return &forge{answer: func(name string, args []string) (string, string, int) {
		if len(args) > 1 && (args[0] == "pr" || args[0] == "mr") && args[1] == "create" {
			return url + "\n", "", 0
		}
		if len(args) > 1 && (args[0] == "pr" || args[0] == "mr") && args[1] == "list" {
			return "[]", "", 0
		}
		return "", "", 0
	}}
}

func TestShipPRGitHubConfiguredBase(t *testing.T) {
	shipDeterministic(t)
	cfg := `{"forge":{"provider":"github"},"issues":{"source":"file"},"git":{"baseBranch":"develop"}}`
	work := shipFixture(t, cfg)
	gittest.Run(t, work, "branch", "develop", "main")
	shipBranchOf(t, work, "feat/x", [3]string{"x.txt", "work", ""})
	f := shipPRForge("https://github.com/fake/repo/pull/1")
	deps := useForge(t, f)

	n := trRunWith(t, deps, work, "Summary line\n", "ship", "pr", "feat/x", "--title", "My title", "--body-file", "-", "--json")
	if n.code != 0 {
		t.Fatalf("exit %d\n%s%s", n.code, n.stdout, n.stderr)
	}
	if len(f.calls) != 2 || f.calls[1] != "gh pr create --title My title --body-file - --base develop --head feat/x" {
		t.Errorf("gh call %q", f.calls)
	}
}

func TestShipPRFileMode(t *testing.T) {
	shipDeterministic(t)
	for _, tc := range []struct{ prov, url string }{
		{"github", "https://github.com/fake/repo/pull/1"},
		{"gitlab", "https://gitlab.com/fake/repo/-/merge_requests/1"},
	} {
		t.Run(tc.prov, func(t *testing.T) {
			cfg := `{"forge":{"provider":"` + tc.prov + `"},"issues":{"source":"file"}}`
			work := shipFixture(t, cfg)
			shipBranchOf(t, work, "feat/x", [3]string{"x.txt", "work", ""})
			f := shipPRForge(tc.url)
			deps := useForge(t, f)

			n := trRunWith(t, deps, work, "Summary line\n", "ship", "pr", "feat/x", "--title", "My title", "--body-file", "-", "--items", "F1,2", "--json")
			if n.code != 0 {
				t.Fatalf("exit %d\n%s%s", n.code, n.stdout, n.stderr)
			}
			nenv := envelope(t, n.stdout)
			golden.Check(t, map[string]any{"provider": tc.prov, "url": tc.url, "stdin": "Summary line",
				"args": []string{"ship", "pr", "feat/x", "--title", "My title", "--body-file", "-", "--items", "F1,2"}}, nenv["data"])
			d := nenv["data"].(map[string]any)
			if d["provider"] != tc.prov || d["number"] != 1.0 || d["changed"] != true || !reflect.DeepEqual(d["items"], []any{"F1", "2"}) {
				t.Errorf("data %v", d)
			}
			if tc.prov == "github" {
				if len(f.calls) != 2 || f.calls[1] != "gh pr create --title My title --body-file - --base main --head feat/x" || f.stdins[1] != "Summary line" {
					t.Errorf("gh call %q stdin %q", f.calls, f.stdins)
				}
			} else if len(f.calls) != 2 || f.calls[1] != "glab mr create --title My title --description Summary line --source-branch feat/x --target-branch main --yes" {
				t.Errorf("glab call %q", f.calls)
			}
			if f.dirs[0] != work {
				if real, _ := filepath.EvalSymlinks(work); f.dirs[0] != real {
					t.Errorf("CLI ran in %q, want %q", f.dirs[0], work)
				}
			}
			origin := filepath.Join(filepath.Dir(work), "origin.git")
			if gittest.Run(t, work, "--git-dir="+origin, "rev-parse", "--verify", "-q", "refs/heads/feat/x") == "" {
				t.Errorf("branch not pushed")
			}
			if gittest.Run(t, work, "config", "branch.feat/x.remote") != "origin" {
				t.Errorf("upstream not set")
			}
			if n.stdout == "" || trRunWith(t, deps, work, "b", "ship", "pr", "feat/x", "--title", "T", "--body-file", "-").stdout != tc.url+"\n" {
				t.Errorf("text mode must print the URL")
			}
		})
	}
}

// A branch sent back for changes ships again: the forge refuses a second PR for
// the head, so the verb pushes to the open one and leaves its text alone.
func TestShipPRReusesTheOpenPR(t *testing.T) {
	shipDeterministic(t)
	for _, tc := range []struct{ prov, url, list, refusal string }{
		{"github", "https://github.com/fake/repo/pull/3",
			`[{"number":3,"title":"Old","body":"Closes #1","headRefName":"feat/x","baseRefName":"main","url":"https://github.com/fake/repo/pull/3","isCrossRepository":false}]`,
			"a pull request for branch \"feat/x\" into branch \"main\" already exists:\nhttps://github.com/fake/repo/pull/3"},
		{"gitlab", "https://gitlab.com/fake/repo/-/merge_requests/3",
			`[{"iid":3,"title":"Old","description":"Closes #1","source_branch":"feat/x","target_branch":"main","web_url":"https://gitlab.com/fake/repo/-/merge_requests/3","source_project_id":1,"target_project_id":1}]`,
			"Another open merge request already exists for this source branch: !3"},
	} {
		t.Run(tc.prov, func(t *testing.T) {
			work := shipFixture(t, `{"forge":{"provider":"`+tc.prov+`"},"issues":{"source":"file"}}`)
			shipBranchOf(t, work, "feat/x", [3]string{"x.txt", "rework", ""})
			f := &forge{answer: func(_ string, args []string) (string, string, int) {
				switch args[1] {
				case "list":
					return tc.list, "", 0
				case "create":
					return "", tc.refusal, 1
				}
				t.Errorf("unexpected forge call %q", args)
				return "", "", 1
			}}
			deps := useForge(t, f)
			for _, changed := range []bool{true, false} { // the second run has nothing to push
				n := trRunWith(t, deps, work, "b", "ship", "pr", "feat/x", "--title", "T", "--body-file", "-", "--json")
				if n.code != 0 {
					t.Fatalf("exit %d\n%s%s", n.code, n.stdout, n.stderr)
				}
				d := envelope(t, n.stdout)["data"].(map[string]any)
				if d["url"] != tc.url || d["number"] != 3.0 || d["existing"] != true || d["changed"] != changed {
					t.Errorf("data %v, want changed %v", d, changed)
				}
				if !strings.Contains(n.stderr, "title and body are unchanged") {
					t.Errorf("no warning that the text was not used: %q", n.stderr)
				}
			}
			origin := filepath.Join(filepath.Dir(work), "origin.git")
			if gittest.Run(t, work, "--git-dir="+origin, "rev-parse", "feat/x") != gittest.Run(t, work, "rev-parse", "feat/x") {
				t.Error("branch not pushed")
			}
		})
	}
}

func TestShipPRUsageAndResolution(t *testing.T) {
	shipDeterministic(t)
	work := shipFixture(t, "")
	shipBranchOf(t, work, "feat/y", [3]string{"y.txt", "work", ""})
	f := shipPRForge("https://github.com/fake/repo/pull/9")
	deps := useForge(t, f)
	pr := []string{"ship", "pr", "feat/y", "--title", "T", "--body-file", "-"}
	shipSameWith(t, deps, "no title", work, "b", 2, "ship", "pr", "feat/y", "--body-file", "-")
	shipSameWith(t, deps, "no body-file", work, "b", 2, "ship", "pr", "feat/y", "--title", "T")
	shipSameWith(t, deps, "empty body", work, "\n", 2, pr...)
	shipSameWith(t, deps, "unknown branch", work, "b", 3, "ship", "pr", "no/such", "--title", "T", "--body-file", "-")
	u := umbrella(t)
	shipBranchOf(t, filepath.Join(u, "svc"), "feat/y", [3]string{"y.txt", "work", ""})
	shipSameWith(t, deps, "umbrella root", u, "b", 2, pr...)
	if len(f.calls) != 0 {
		t.Errorf("no forge call expected: %q", f.calls)
	}
	// the push fails: no origin
	gittest.Run(t, work, "remote", "remove", "origin")
	shipErrHas(t, "push fails", trRunWith(t, deps, work, "b", pr...), ExitUnavailable, "git push")
	gittest.Run(t, work, "remote", "add", "origin", filepath.Join(t.TempDir(), "gone.git"))
	if o := trRunWith(t, deps, work, "b", pr...); o.code != ExitUnavailable {
		t.Errorf("unreachable origin: %+v", o)
	}
}

func TestShipPRTrackerFailures(t *testing.T) {
	shipDeterministic(t)
	work := shipFixture(t, "")
	shipBranchOf(t, work, "feat/z", [3]string{"z.txt", "work", ""})
	f := &forge{answer: func(string, []string) (string, string, int) { return "", "boom", 1 }}
	deps := useForge(t, f)
	pr := []string{"ship", "pr", "feat/z", "--title", "T", "--body-file", "-"}
	shipErrHas(t, "lookup fails", trRunWith(t, deps, work, "b", pr...), ExitUnavailable, "boom")
	if origin := filepath.Join(filepath.Dir(work), "origin.git"); gittest.Run(t, work, "--git-dir="+origin, "branch", "--list", "feat/z") != "" {
		t.Error("a failed PR lookup must push nothing")
	}
	f.answer = func(_ string, args []string) (string, string, int) {
		if args[1] == "list" {
			return "[]", "", 0
		}
		return "", "boom", 1
	}
	shipErrHas(t, "create fails", trRunWith(t, deps, work, "b", pr...), ExitUnavailable, "gh pr create exited 1: boom")
	f.answer = func(string, []string) (string, string, int) { return "", "secondary rate limit", 1 }
	if o := trRunWith(t, deps, work, "b", pr...); o.code != ExitRetry {
		t.Errorf("rate limit: %+v", o)
	}
	f.found = false
	if o := trRunWith(t, deps, work, "b", pr...); o.code != ExitUnavailable {
		t.Errorf("gh missing: %+v", o)
	}
}

func TestShipPRProviderDetection(t *testing.T) {
	shipDeterministic(t)
	// forge.provider auto: the origin host decides (read through git, not the
	// forge CLI), an origin naming no forge is the actor refusal, and no origin
	// at all is the local forge: there is no PR to open.
	for _, tc := range []struct{ url, want string }{
		{"git@gitlab.example.com:g/r.git", "gitlab"},
		{"https://github.example.com/g/r.git", "github"},
		{"https://git.example.com/g/r.git", "refused"},
		{"", "local"},
	} {
		work := shipFixture(t, `{"issues": {"source": "file"}}`)
		shipBranchOf(t, work, "feat/p", [3]string{"p.txt", "work", ""})
		if tc.url != "" {
			// fetch URL names the host, pushes still reach the bare repo
			origin := gittest.Run(t, work, "remote", "get-url", "origin")
			gittest.Run(t, work, "remote", "set-url", "origin", tc.url)
			gittest.Run(t, work, "remote", "set-url", "--push", "origin", origin)
		} else {
			gittest.Run(t, work, "remote", "remove", "origin")
		}
		f := shipPRForge("https://x.test/p/7")
		deps := useForge(t, f)
		n := trRunWith(t, deps, work, "b", "ship", "pr", "feat/p", "--title", "T", "--body-file", "-", "--json")
		switch tc.want {
		case "local":
			if n.code != ExitUnavailable || !strings.Contains(n.stderr, "the forge is local") || len(f.calls) != 0 {
				t.Errorf("no origin: %+v calls %q", n, f.calls)
			}
			continue
		case "refused":
			d, _ := envelope(t, n.stdout)["data"].(map[string]any)
			if n.code != ExitRefused || d["blockedBy"] != "forge" || !strings.Contains(n.stderr, "cannot determine the forge from origin "+tc.url) || len(f.calls) != 0 {
				t.Errorf("unknown origin: %+v calls %q", n, f.calls)
			}
			continue
		}
		if n.code != 0 {
			t.Fatalf("%s: %+v", tc.url, n)
		}
		if d := envelope(t, n.stdout)["data"].(map[string]any); d["provider"] != tc.want {
			t.Errorf("%q: provider %v, want %s", tc.url, d["provider"], tc.want)
		}
	}
}

func TestShipPRIssueMode(t *testing.T) {
	shipDeterministic(t)
	for _, prov := range []string{"github", "gitlab"} {
		t.Run(prov, func(t *testing.T) {
			cfg := `{"forge": {"provider": "` + prov + `"}, "issues": {"source": "` + prov + `"}}`
			work := shipFixture(t, cfg)
			shipBranchOf(t, work, "feat/i", [3]string{"i.txt", "work", ""})
			f := shipPRForge("https://x.test/pull/5")
			deps := useForge(t, f)
			deps.NewTracker = withTracker(t, issueFixture()).NewTracker

			// --items resolves through the issue backend: F7 and 9 -> issues 7 and 9
			n := trRunWith(t, deps, work, "Summary line\n", "ship", "pr", "feat/i", "--title", "T", "--body-file", "-", "--items", "F7,9", "--json")
			if n.code != 0 {
				t.Fatalf("%+v", n)
			}
			d := envelope(t, n.stdout)["data"].(map[string]any)
			if !reflect.DeepEqual(d["items"], []any{"F7", "9"}) || d["number"] != 5.0 {
				t.Errorf("data %v", d)
			}
			want := "Summary line\n\nCloses #7\nCloses #9"
			created := -1
			for i, call := range f.calls {
				if strings.HasPrefix(call, "gh pr create ") || strings.HasPrefix(call, "glab mr create ") {
					created = i
					break
				}
			}
			if created < 0 {
				t.Fatalf("no PR created: %v", f.calls)
			}
			if prov == "github" && f.stdins[created] != want {
				t.Errorf("body %q, want %q", f.stdins[created], want)
			}
			if prov == "gitlab" && !strings.Contains(f.calls[created], "--description "+want+" --source-branch") {
				t.Errorf("glab call %q", f.calls[created])
			}

			// an unknown item fails before anything is pushed
			shipBranchOf(t, work, "feat/j", [3]string{"j.txt", "work", ""})
			before := len(f.calls)
			o := trRunWith(t, deps, work, "b", "ship", "pr", "feat/j", "--title", "T", "--body-file", "-", "--items", "F99")
			shipErrHas(t, "unknown item", o, ExitResolution, "F99")
			if len(f.calls) != before {
				t.Errorf("forge called after a bad item")
			}
			origin := filepath.Join(filepath.Dir(work), "origin.git")
			if gittest.Run(t, work, "--git-dir="+origin, "branch", "--list", "feat/j") != "" {
				t.Errorf("a bad --items must push nothing")
			}
		})
	}
}

func TestShipPRIssueModeUmbrella(t *testing.T) {
	shipDeterministic(t)
	u := umbrella(t)
	write(t, filepath.Join(u, ".rota", "config.json"), `{"forge": {"provider": "github"}, "issues": {"source": "github"}}`)
	svc := filepath.Join(u, "svc")
	shipBranchOf(t, svc, "feat/u", [3]string{"u.txt", "work", ""})
	deps := useForge(t, shipPRForge("https://x.test/pr/1"))
	deps.NewTracker = withTracker(t, issueFixture()).NewTracker
	origin := t.TempDir()
	gittest.Run(t, origin, "init", "-q", "--bare")
	gittest.Run(t, svc, "remote", "add", "origin", origin)
	// The items resolve inside the --repo sub-repo, and one qualified with
	// another sub-repo is unknown there.
	o := trRunWith(t, deps, u, "b", "ship", "pr", "feat/u", "--title", "T", "--body-file", "-", "--items", "web:7", "--repo", "svc")
	if o.code != 3 {
		t.Errorf("item of another sub-repo: %+v", o)
	}
	o = trRunWith(t, deps, u, "b", "ship", "pr", "feat/u", "--title", "T", "--body-file", "-", "--items", "7", "--repo", "svc", "--json")
	if o.code != 0 {
		t.Fatalf("umbrella ship pr --items: %+v", o)
	}
	if d := envelope(t, o.stdout)["data"].(map[string]any); d["url"] != "https://x.test/pr/1" {
		t.Errorf("data %v", d)
	}
}

// ---- ship pr-merge -----------------------------------------------------------

func TestShipPRMerge(t *testing.T) {
	f := a8Fixture()
	root, deps := a8Project(t, f)
	code, data, msg := a8RunWith(t, deps, root, "ship", "pr-merge", "10")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, msg)
	}
	if data["pr"] != float64(10) || data["sha"] != "0123456" || !reflect.DeepEqual(data["closed"], []any{"1"}) || data["changed"] != true {
		t.Fatalf("data %v", data)
	}
	if is := f.Fake.Issues[0]; is.State != "closed" || is.StateReason != "completed" || slices.Contains(is.Labels, "needs-review") {
		t.Fatalf("issue 1 %+v", is)
	}
	if !reflect.DeepEqual(f.merged, []int{10}) {
		t.Fatalf("merged %v", f.merged)
	}
	// Key order is the contract's, and text mode prints the old helper's lines.
	f2 := a8Fixture()
	o := trRunIn(t, f2, "", "--json", "ship", "pr-merge", "10")
	if !strings.Contains(o.stdout, `"data": {"pr": 10, "sha": "0123456", "closed": ["1"], "changed": true}`) {
		t.Fatalf("key order: %s", o.stdout)
	}
	f3 := a8Fixture()
	if o := trRunIn(t, f3, "", "ship", "pr-merge", "10"); o.code != 0 || o.stdout != "merged 10 as 0123456\nclosed F1\n" {
		t.Fatalf("text %+v", o)
	}
}

func TestShipPRMergeItems(t *testing.T) {
	f := a8Fixture()
	root, deps := a8Project(t, f)
	// An explicit list replaces the PR body's links; spaces and empty entries are dropped.
	code, data, msg := a8RunWith(t, deps, root, "ship", "pr-merge", "12", "--items", " F1 ,, ")
	if code != 0 || !reflect.DeepEqual(data["closed"], []any{"1"}) {
		t.Fatalf("exit %d %v %s", code, data, msg)
	}
	// No linked items: the PR merges and nothing is closed.
	f = a8Fixture()
	code, data, msg = a8RunIn(t, f, "ship", "pr-merge", "12")
	if code != 0 || !reflect.DeepEqual(data["closed"], []any{}) || !reflect.DeepEqual(f.merged, []int{12}) {
		t.Fatalf("exit %d %v %s", code, data, msg)
	}
}

func TestShipPRMergeUnproven(t *testing.T) {
	f := a8Fixture()
	root, deps := a8Project(t, f)
	code, data, _ := a8RunWith(t, deps, root, "ship", "pr-merge", "11")
	want := map[string]any{"pr": float64(11), "merged": false, "unproven": []any{"2"}, "changesRequested": []any{"2"}, "changed": true}
	if code != 4 || !reflect.DeepEqual(data, want) {
		t.Fatalf("exit %d data %v", code, data)
	}
	if len(f.merged) != 0 {
		t.Fatal("merged an unproven PR")
	}
	is := f.Fake.Issues[1]
	if !slices.Contains(is.Labels, "changes-requested") || slices.Contains(is.Labels, "needs-review") || is.State != "open" ||
		!strings.Contains(is.Comments[len(is.Comments)-1].Body, "rota:comment feedback") {
		t.Fatalf("issue 2 %+v", is)
	}
	o := trRunIn(t, a8Fixture(), "", "--json", "ship", "pr-merge", "11")
	if !strings.Contains(o.stdout, `"data": {"pr": 11, "merged": false, "unproven": ["2"], "changesRequested": ["2"], "changed": true}`) {
		t.Fatalf("key order: %s", o.stdout)
	}
}

func TestShipPRMergeExits(t *testing.T) {
	root, deps := a8Project(t, a8Fixture())
	for _, c := range []struct {
		args []string
		code int
	}{
		{[]string{"x"}, 2},
		{[]string{"1x"}, 2},
		{[]string{}, 2},
		{[]string{"10", "11"}, 2},
		{[]string{"9999"}, 3},                 // unknown PR
		{[]string{"12", "--items", "99"}, 3},  // unknown item
		{[]string{"12", "--items", "B1"}, 3},  // type letter mismatch
		{[]string{"12", "--items", "M01"}, 3}, // not an item
		{[]string{"12", "--items", "3"}, 3},   // the milestone tracking issue
	} {
		code, _, msg := a8RunWith(t, deps, root, append([]string{"ship", "pr-merge"}, c.args...)...)
		if code != c.code {
			t.Errorf("%v: exit %d (%s), want %d", c.args, code, msg, c.code)
		}
	}
	// Already merged: no longer open.
	f := a8Fixture()
	root, deps = a8Project(t, f)
	if code, _, _ := a8RunWith(t, deps, root, "ship", "pr-merge", "12"); code != 0 {
		t.Fatalf("first merge: exit %d", code)
	}
	if code, _, _ := a8RunWith(t, deps, root, "ship", "pr-merge", "12"); code != 3 {
		t.Errorf("already merged: exit %d, want 3", code)
	}
}

func TestShipPRMergeRefused(t *testing.T) {
	f := a8Fixture()
	f.mergeErr = &tracker.Error{Kind: tracker.KindFailed, Code: 1, Message: "gh pr merge 12: not mergeable"}
	code, data, _ := a8RunIn(t, f, "ship", "pr-merge", "12")
	want := map[string]any{"pr": float64(12), "merged": false, "unproven": []any{}, "changesRequested": []any{}, "changed": false}
	if code != 4 || !reflect.DeepEqual(data, want) {
		t.Fatalf("exit %d data %v", code, data)
	}
	f = a8Fixture()
	f.mergeErr = &tracker.Error{Kind: tracker.KindRateLimited, Code: 4, Message: "rate limit"}
	if code, _, _ := a8RunIn(t, f, "ship", "pr-merge", "12"); code != 6 {
		t.Errorf("rate limited: exit %d", code)
	}
	f = a8Fixture()
	f.mergeErr = &tracker.Error{Kind: tracker.KindUnavailable, Code: 3, Message: "gh missing"}
	if code, _, _ := a8RunIn(t, f, "ship", "pr-merge", "12"); code != 5 {
		t.Errorf("unavailable: exit %d", code)
	}
	f = a8Fixture()
	f.Fake.Fail = map[string]error{"open_prs": &tracker.Error{Kind: tracker.KindUnavailable, Code: 3, Message: "boom"}}
	if code, _, _ := a8RunIn(t, f, "ship", "pr-merge", "12"); code != 5 {
		t.Errorf("PR list failure: exit %d", code)
	}
}

// Closing by hand without the milestone label would hide that the work is not
// on main, so the hint names the label first.
func TestShipPRMergeMilestoneLabelFailureHint(t *testing.T) {
	f := a8Fixture()
	for i := range f.prs {
		f.prs[i].Base = "milestone/M01"
	}
	f.Fake.Fail = map[string]error{"add_labels": &tracker.Error{Kind: tracker.KindFailed, Code: 1, Message: "no label access"}}
	o := trRunIn(t, f, "", "--json", "ship", "pr-merge", "10")
	if o.code != 1 || !strings.Contains(o.stdout+o.stderr, "--add on-milestone/M01, then rota item complete") {
		t.Fatalf("result %+v", o)
	}
	if is := f.Fake.Issues[0]; is.State != "open" {
		t.Fatalf("issue 1 %+v", is)
	}
}

// An open partial slice survives a milestone merge: the verb says which item
// and why, in text and in the envelope.
func TestShipPRMergeNamesPartialSliceLeftOpen(t *testing.T) {
	for _, mode := range []string{"", "--json"} {
		f := a8Fixture()
		for i := range f.prs {
			f.prs[i].Base = "milestone/M01"
		}
		f.Fake.Issues[0].Labels = append(f.Fake.Issues[0].Labels, "partial-slice")
		args := []string{"ship", "pr-merge", "10"}
		if mode != "" {
			args = append([]string{mode}, args...)
		}
		o := trRunIn(t, f, "", args...)
		out := o.stderr
		if mode != "" {
			out = o.stdout
		}
		if o.code != 0 || !strings.Contains(out, "1 stays open: it is labelled partial-slice") {
			t.Errorf("%q: %+v", mode, o)
		}
		if is := f.Fake.Issues[0]; is.State != "open" {
			t.Errorf("%q: issue 1 %+v", mode, is)
		}
	}
}

// A request the forge accepted but could not confirm is no refusal: the verb
// says so and claims nothing about whether the merge landed.
func TestShipPRMergeUnconfirmed(t *testing.T) {
	f := a8Fixture()
	f.mergeErr = &tracker.UnconfirmedError{PR: 12, SHA: "aaaa1111",
		Err: &tracker.Error{Kind: tracker.KindFailed, Code: 1, Message: "git fetch origin failed"}}
	code, data, msg := a8RunIn(t, f, "ship", "pr-merge", "12")
	if code != 5 || data["merged"] != nil || data["changed"] != nil {
		t.Fatalf("exit %d data %v", code, data)
	}
	for _, want := range []string{"not confirmed", "aaaa1111", "git fetch origin failed"} {
		if !strings.Contains(msg, want) {
			t.Errorf("message %q lacks %q", msg, want)
		}
	}
}

func TestShipPRMergeBackend(t *testing.T) {
	code, data, _ := a8Run(t, a8FileProject(t), "ship", "pr-merge", "1")
	if code != 4 || data["blockedBy"] != "backend" || data["changed"] != false {
		t.Fatalf("file: exit %d data %v", code, data)
	}
	// Umbrella: without --repo a usage error, with it not ported.
	_, umb := reviewProject(t)
	if o := trRun(t, umb, "", "ship", "pr-merge", "1"); o.code != 2 {
		t.Errorf("umbrella without --repo: exit %d", o.code)
	}
	if o := trRun(t, umb, "", "ship", "pr-merge", "1", "--repo", "svc"); o.code != 4 {
		t.Errorf("file-backend umbrella --repo: exit %d, want 4 (backend)", o.code)
	}
	write(t, filepath.Join(umb, ".rota", "config.json"), `{"backlog":{"backend":"issues"}}`) // legacy keys: with no origin the tracker cannot resolve
	if o := trRun(t, umb, "", "ship", "pr-merge", "1", "--repo", "svc"); o.code != 5 {
		t.Errorf("umbrella --repo, no forge: exit %d, want 5", o.code)
	}
	// Scope S: inside a sub-repo no --repo is needed; it reaches that tracker.
	if o := trRun(t, filepath.Join(umb, "svc"), "", "ship", "pr-merge", "1"); o.code != 5 {
		t.Errorf("from the svc cwd, no forge: exit %d, want 5\n%s", o.code, o.stderr)
	}
}

// ---- ship undo ---------------------------------------------------------------

// shipCycle builds a /rota-work cycle on a fixture: feature branch with two
// commits, a no-ff `merge: ` into main, and F03 completed against the impl hash.
func shipCycle(t *testing.T) string {
	t.Helper()
	shipDeterministic(t)
	dir := t.TempDir()
	root := filepath.Join(dir, "work")
	gittest.Run(t, dir, "init", "-q", "-b", "main", root)
	write(t, filepath.Join(root, ".rota", "BACKLOG.md"), "# TODO\n\n## Bugs\n- **[B01] [P1] Sample bug.** Body.\n\n## Features\n- **[F03] [Minor] Sample feature.** Body.\n\n## Tasks\n\n## Completed\n")
	write(t, filepath.Join(root, ".rota", "counters.json"), "{\n  \"bugs\": 1,\n  \"features\": 3,\n  \"tasks\": 0,\n  \"milestones\": 0,\n  \"since_refactor\": {\"features\": 0, \"bugs\": 0, \"tasks\": 0}\n}\n")
	write(t, filepath.Join(root, ".rota", "config.json"), "{}\n")
	write(t, filepath.Join(root, "seed.txt"), "seed\n")
	gittest.Run(t, root, "add", "-A")
	gittest.Run(t, root, "commit", "-q", "-m", "seed")
	gittest.Run(t, root, "checkout", "-q", "-b", "rota/F03-test")
	shipCommit(t, root, "prep.txt", "chore: prep for F03", "")
	shipCommit(t, root, "impl.txt", "feat: implement F03", "")
	short := gittest.Run(t, root, "rev-parse", "--short", "HEAD")
	shortPrep := gittest.Run(t, root, "rev-parse", "--short", "HEAD~1")
	gittest.Run(t, root, "checkout", "-q", "main")
	gittest.Run(t, root, "merge", "--no-ff", "-q", "rota/F03-test", "-m", "merge: F03 — test cycle")
	gittest.Run(t, root, "branch", "-q", "-d", "rota/F03-test")
	b, _ := os.ReadFile(filepath.Join(root, ".rota", "BACKLOG.md"))
	text := strings.Replace(string(b), "- **[F03] [Minor] Sample feature.** Body.\n", "", 1)
	text = strings.Replace(text, "## Completed\n", "## Completed\n- ~~**[F03] [Minor] Sample feature.** Body.~~ Done 2026-01-15 [`"+short+"`]\n"+
		"- ~~**[B01] [P1] Sample bug.** Body.~~ Done 2026-01-15 [`"+shortPrep+"`]\n", 1)
	text = strings.Replace(text, "- **[B01] [P1] Sample bug.** Body.\n", "", 1)
	write(t, filepath.Join(root, ".rota", "BACKLOG.md"), text)
	gittest.Run(t, root, "add", ".rota/BACKLOG.md")
	gittest.Run(t, root, "commit", "-q", "--amend", "--no-edit")
	return root
}

// shipUndoWant is what an undo answered and left behind: data,
// the .rota/ tree, HEAD and git status.
type shipUndoWant struct {
	Data   any
	Tree   map[string]string
	Head   string
	Status string
}

// shipUndoBoth runs ship undo on a copy of src and compares exit, data, the
// .rota/ tree, HEAD and status with the golden.
func shipUndoBoth(t *testing.T, name string, src string, wantCode int, args ...string) map[string]any {
	t.Helper()
	nu := shipCopy(t, src)
	oargs := append([]string{"ship", "undo"}, args...)
	n := trRun(t, nu, "", append(append([]string{}, oargs...), "--json")...)
	nenv := envelope(t, n.stdout)
	if n.code != wantCode {
		t.Fatalf("%s: exit %d want %d\n%s%s", name, n.code, wantCode, n.stdout, n.stderr)
	}
	golden.Check(t, shipCallIn{Name: name, Args: oargs, Code: wantCode}, shipUndoWant{
		Data: nenv["data"], Tree: shipTree(t, nu), Head: gittest.Run(t, nu, "rev-parse", "HEAD"), Status: gittest.Run(t, nu, "status", "--porcelain")})
	return nenv
}

func TestShipUndoPreviewAndApply(t *testing.T) {
	src := shipCycle(t)
	pre := gittest.Run(t, src, "rev-parse", "HEAD~1")
	n := shipUndoBoth(t, "preview", src, 0)
	d := n["data"].(map[string]any)
	if d["applied"] != false || d["changed"] != false || d["base"] != "main" || d["subject"] != "merge: F03 — test cycle" ||
		!reflect.DeepEqual(d["items"], []any{"F03", "B01"}) {
		t.Errorf("preview data %v", d)
	}
	if w, _ := n["warnings"].([]any); len(w) != 1 || w[0] != "preview only; pass --apply" {
		t.Errorf("warnings %v", n["warnings"])
	}
	// the preview changes nothing
	o := trRun(t, src, "", "ship", "undo")
	short := gittest.Run(t, src, "rev-parse", "--short", "HEAD")
	wantText := "Undo plan for last cycle: " + short + "\n\nSubject:  merge: F03 — test cycle\n" +
		"Base:     main will reset --hard " + short + "^1 (currently " + short + ")\n" +
		"Items:    F03 will be restored to BACKLOG.md (Features)\n          B01 will be restored to BACKLOG.md (Bugs)\n\n" +
		"Branch:   deleted by rota ship merge; rerun `git branch <name> " + short + "^2` to keep the work\n" +
		"Status:   no active entry to clear (cycle already removed it)\nHandoff:  gitignored — not restorable\nPlans:    removed on ship for milestone items — not restored\n\nRe-run with --apply to apply.\n"
	if o.code != 0 || o.stdout != wantText {
		t.Errorf("plan text:\n%q\nwant\n%q", o.stdout, wantText)
	}
	if gittest.Run(t, src, "rev-parse", "HEAD") == pre {
		t.Errorf("preview moved HEAD")
	}

	n = shipUndoBoth(t, "apply", src, 0, "--apply")
	d = n["data"].(map[string]any)
	if d["applied"] != true || d["changed"] != true || d["restoredTo"] != gittest.Run(t, src, "rev-parse", "--short", "HEAD~1") ||
		!reflect.DeepEqual(d["restored"], []any{"F03", "B01"}) {
		t.Errorf("apply data %v", d)
	}
	nu := shipCopy(t, src)
	o = trRun(t, nu, "", "ship", "undo", "--apply")
	if o.code != 0 || o.stdout != "Undone cycle "+short+". Reset main to "+gittest.Run(t, nu, "rev-parse", "--short", "HEAD")+". Restored: F03,B01.\n" {
		t.Errorf("apply text %q", o.stdout)
	}
	if gittest.Run(t, nu, "rev-parse", "HEAD") != pre {
		t.Errorf("not reset to the pre-merge commit")
	}
}

func TestShipUndoNoItems(t *testing.T) {
	src := shipCycle(t)
	write(t, filepath.Join(src, ".rota", "BACKLOG.md"), "# TODO\n\n## Completed\n")
	gittest.Run(t, src, "add", "-A")
	gittest.Run(t, src, "commit", "-q", "--amend", "--no-edit")
	n := shipUndoBoth(t, "no items", src, 0, "--apply")
	d := n["data"].(map[string]any)
	if !reflect.DeepEqual(d["items"], []any{}) || !reflect.DeepEqual(d["restored"], []any{}) {
		t.Errorf("data %v", d)
	}
	o := trRun(t, shipCopy(t, src), "", "ship", "undo")
	if !strings.Contains(o.stdout, "Items:    none (cycle resolved no tracked items)\n") {
		t.Errorf("%q", o.stdout)
	}
}

// An unreadable done source must stop the undo before any reset: reading it
// as empty would restore no items while reset --hard drops the cycle. Only
// ARCHIVE.md can be broken here without dirtying the tree; the BACKLOG.md
// side is covered in the backlog package.
func TestShipUndoUnreadableArchive(t *testing.T) {
	work := shipCopy(t, shipCycle(t))
	// a directory fails the read with EISDIR, root or not
	if err := os.Mkdir(filepath.Join(work, ".rota", "ARCHIVE.md"), 0o755); err != nil {
		t.Fatal(err)
	}
	head := gittest.Run(t, work, "rev-parse", "HEAD")
	for _, args := range [][]string{{"ship", "undo"}, {"ship", "undo", "--apply"}} {
		o := trRun(t, work, "", args...)
		if o.code != ExitUnavailable || !strings.Contains(o.stderr, "ARCHIVE.md") {
			t.Errorf("%v: exit %d (want %d), stderr %q", args, o.code, ExitUnavailable, o.stderr)
		}
	}
	if got := gittest.Run(t, work, "rev-parse", "HEAD"); got != head {
		t.Errorf("HEAD moved %s -> %s", head, got)
	}
}

func TestShipUndoRefusals(t *testing.T) {
	src := shipCycle(t)
	blocked := func(by string) map[string]any { return map[string]any{"blockedBy": by, "changed": false} }
	check := func(name string, dir string, code int, by string, args ...string) {
		t.Helper()
		n := shipUndoBoth(t, name, dir, code, args...)
		if by != "" && !reflect.DeepEqual(n["data"], any(blocked(by))) {
			t.Errorf("%s: data %v, want blockedBy %s", name, n["data"], by)
		}
	}

	feat := shipCopy(t, src)
	gittest.Run(t, feat, "checkout", "-q", "-b", "feat/other")
	check("not on base", feat, 4, "not on base branch")

	dirty := shipCopy(t, src)
	write(t, filepath.Join(dirty, "stray.txt"), "x\n")
	check("dirty tree", dirty, 4, "dirty tree")

	flat := shipCopy(t, src)
	shipCommit(t, flat, "after.txt", "chore: after", "")
	check("commits after the cycle merge", flat, 4, "post-merge commits")
	check("--allow-post-merge without --cycle", flat, 0, "", "--allow-post-merge")
	check("--cycle with post-merge commits", flat, 4, "post-merge commits", "--cycle", "HEAD~1")
	n := shipUndoBoth(t, "--allow-post-merge", flat, 0, "--cycle", "HEAD~1", "--allow-post-merge", "--apply")
	if n["data"].(map[string]any)["restoredTo"] == nil {
		t.Errorf("allow-post-merge data %v", n["data"])
	}
	po := trRun(t, shipCopy(t, flat), "", "ship", "undo", "--cycle", "HEAD~1", "--allow-post-merge")
	if !strings.Contains(po.stdout, "(currently ") || !strings.Contains(po.stdout, ", 1 commit(s) past the merge will be discarded)") {
		t.Errorf("post-merge note: %q", po.stdout)
	}
	check("--cycle not a merge", flat, 4, "not a merge", "--cycle", "HEAD")
	check("--cycle bad hash", src, 3, "", "--cycle", "nonsense")

	plain := shipCopy(t, src)
	gittest.Run(t, plain, "reset", "-q", "--hard", "HEAD~1")
	check("root commit", plain, 4, "not a merge")

	sub := shipCopy(t, src)
	gittest.Run(t, sub, "commit", "-q", "--amend", "-m", "Merge branch rota/F03-test")
	check("subject is not merge:", sub, 4, "merge subject")
	check("--cycle subject is not merge:", sub, 4, "merge subject", "--cycle", "HEAD")

	pr := shipCopy(t, src)
	gittest.Run(t, pr, "update-ref", "refs/remotes/origin/rota/F03-test", gittest.Run(t, pr, "rev-parse", "HEAD^2"))
	check("PR mode", pr, 4, "pr mode")

	empty := t.TempDir()
	gittest.Run(t, empty, "init", "-q", "-b", "main")
	write(t, filepath.Join(empty, ".rota", "config.json"), "{}\n")
	o := trRun(t, empty, "", "ship", "undo")
	if o.code == 0 {
		t.Errorf("an empty repo has nothing to undo: %+v", o)
	}

	u := umbrella(t)
	if o := trRun(t, u, "", "ship", "undo"); o.code != ExitUsage {
		t.Errorf("umbrella root: %+v", o)
	}
}

// undoCycle ships B01 on the file backend, up to and including the merge, with
// the project in sub of the repository. complete closes B01 before the merge,
// as /rota-work does, and commits BACKLOG.md alone; else ship finish closes it.
func undoCycle(t *testing.T, sub string, complete bool) (root string) {
	t.Helper()
	top := workRepo(t, "")
	ignoreRuntime(t, top)
	root = top
	if sub != "" {
		root = filepath.Join(top, sub)
		if err := os.MkdirAll(root, 0o755); err != nil {
			t.Fatal(err)
		}
		gittest.Run(t, top, "mv", ".rota", ".gitignore", sub+"/")
		gittest.Run(t, top, "commit", "-q", "-m", "move the project")
	}
	const branch = "rota/b01-quick-switch-overlay"
	runOKWith(t, workDeps(""), root, 0, "work", "start", "B01")
	shipCommit(t, root, "impl.txt", "fix: overlay [B01]", "")
	finishProve(t, root, "B01")
	if complete {
		runOKWith(t, workDeps(""), root, 0, "item", "complete", "B01", "--commit", gittest.Run(t, root, "rev-parse", "--short", "HEAD"))
		gittest.Run(t, root, "commit", "-q", "-m", "chore: close B01", "--", ".rota/BACKLOG.md")
	}
	if o := trRunWith(t, finishDeps(""), root, "merge: B01\n", "ship", "merge", branch, "--body-file", "-"); o.code != 0 {
		t.Fatalf("ship merge: %+v", o)
	}
	if !complete {
		finishRun(t, finishDeps(""), root, 0, branch)
	}
	return root
}

// ship finish and item complete write tracked backlog files and commit
// nothing, so undo must accept them, reopen the item and keep every other
// uncommitted line in them.
func TestShipUndoKeepsUncommittedBacklog(t *testing.T) {
	for _, tc := range []struct {
		name, sub string
		complete  bool
		stage     bool
	}{
		{name: "ship finish"},
		{name: "ship finish, everything staged", stage: true},
		{name: "ship finish in a project below the repository root", sub: "app"},
		{name: "item complete before the merge", complete: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := undoCycle(t, tc.sub, tc.complete)
			pre := gittest.Run(t, root, "rev-parse", "HEAD^1")
			if !tc.complete {
				body := filepath.Join(t.TempDir(), "body.md")
				write(t, body, "# {ID}\n\ntrace\n")
				runOKWith(t, workDeps(""), root, 0, "item", "create", "--kind", "bugs", "--title", "Crash on empty queue", "--tag", "P1", "--desc", "It exits", "--body-file", body)
			}
			if tc.stage {
				gittest.Run(t, root, "add", ".rota")
			}
			before := shipTree(t, root)
			runOKWith(t, workDeps(""), root, 0, "ship", "undo")
			if !reflect.DeepEqual(shipTree(t, root), before) {
				t.Error("the preview changed .rota/")
			}
			d := runOKWith(t, workDeps(""), root, 0, "ship", "undo", "--apply")
			if !reflect.DeepEqual(list(d, "restored"), []any{"B01"}) {
				t.Errorf("restored %v", get(d, "restored"))
			}
			if gittest.Run(t, root, "rev-parse", "HEAD") != pre {
				t.Error("not reset to the pre-merge commit")
			}
			if _, err := os.Stat(filepath.Join(root, "impl.txt")); !os.IsNotExist(err) {
				t.Errorf("the cycle's code is still there: %v", err)
			}
			after := shipTree(t, root)
			backlog := after[".rota/BACKLOG.md"]
			if strings.Count(backlog, "[B01]") != 1 || !strings.Contains(backlog, "- **[B01] [P1] Quick switch overlay.** x\n") {
				t.Errorf("B01 is not open once:\n%s", backlog)
			}
			if !strings.Contains(after[".rota/counters.json"], "\"bugs\": 0") {
				t.Errorf("since_refactor still counts B01: %s", after[".rota/counters.json"])
			}
			if !tc.complete && (!strings.Contains(backlog, "- **[B02] [P1] Crash on empty queue.**") || !strings.Contains(after[".rota/bugs/B02.md"], "trace")) {
				t.Errorf("the item captured after the merge is lost:\n%s\ndetail %q", backlog, after[".rota/bugs/B02.md"])
			}
		})
	}
}

// A capture that the user commits on the cycle branch, as the refusal of ship
// merge says, is part of the cycle but not work that the undo rolls back.
func TestShipUndoKeepsItemsCapturedInCycle(t *testing.T) {
	for _, closed := range []bool{false, true} {
		t.Run(fmt.Sprintf("closed in the cycle too: %v", closed), func(t *testing.T) {
			root, _ := closedB01(t)
			body := filepath.Join(t.TempDir(), "body.md")
			write(t, body, "# {ID}\n\ntrace\n")
			runOKWith(t, workDeps(""), root, 0, "item", "create", "--kind", "bugs", "--title", "Crash on empty queue", "--tag", "P1", "--desc", "It exits", "--body-file", body)
			restored := []any{"B01"}
			if closed {
				shipCommit(t, root, "queue.txt", "fix: queue [B02]", "")
				finishProve(t, root, "B02")
				runOKWith(t, workDeps(""), root, 0, "item", "complete", "B02", "--commit", gittest.Run(t, root, "rev-parse", "--short", "HEAD"))
				restored = append(restored, "B02")
			}
			o := trRunWith(t, finishDeps(""), root, "merge: B01\n", "ship", "merge", "rota/b01", "--body-file", "-")
			shipErrHas(t, "merge with a dirty capture", o, 4, "uncommitted backlog changes")
			gittest.Run(t, root, "add", "--", ".rota/BACKLOG.md", ".rota/counters.json", ".rota/bugs/B02.md")
			gittest.Run(t, root, "commit", "-q", "-m", "chore: record backlog changes")
			mergeB01(t, root)
			if s := gittest.Run(t, root, "status", "--porcelain"); s != "" {
				t.Fatalf("the tree is dirty: %s", s)
			}
			if o := trRun(t, root, "", "ship", "undo"); !strings.Contains(o.stdout, "\nBacklog:  kept over the reset") || !strings.Contains(o.stdout, ".rota/bugs/B02.md") {
				t.Errorf("the preview does not name the kept backlog:\n%s", o.stdout)
			}
			d := runOKWith(t, workDeps(""), root, 0, "ship", "undo", "--apply")
			if !sameIDs(list(d, "restored"), restored) {
				t.Errorf("restored %v, want %v", list(d, "restored"), restored)
			}
			tree := shipTree(t, root)
			for _, id := range []string{"B01", "B02"} {
				if b := tree[".rota/BACKLOG.md"]; strings.Count(b, "["+id+"]") != 1 || !strings.Contains(b, "\n- **["+id+"]") {
					t.Errorf("%s is not open once:\n%s", id, b)
				}
			}
			if !strings.Contains(tree[".rota/bugs/B02.md"], "trace") {
				t.Errorf("the detail file of B02 is lost: %q", tree[".rota/bugs/B02.md"])
			}
			if d := runOKWith(t, workDeps(""), root, 0, "item", "create", "--kind", "bugs", "--title", "Another crash", "--tag", "P1", "--desc", "It exits"); get(d, "id") != "B03" {
				t.Errorf("the next item is %v, want B03", get(d, "id"))
			}
		})
	}
}

// shipLaterCycle captures B02 after undoCycle's merge and ships it, leaving its
// done line uncommitted.
func shipLaterCycle(t *testing.T, root, subject string) {
	t.Helper()
	runOKWith(t, workDeps(""), root, 0, "item", "create", "--kind", "bugs", "--title", "Crash on empty queue", "--tag", "P1", "--desc", "It exits")
	runOKWith(t, workDeps(""), root, 0, "work", "start", "B02", "--branch", "rota/b02")
	shipCommit(t, root, "queue.txt", subject, "")
	finishProve(t, root, "B02")
	if o := trRunWith(t, finishDeps(""), root, "merge: B02\n", "ship", "merge", "rota/b02", "--body-file", "-"); o.code != 0 {
		t.Fatalf("ship merge: %+v", o)
	}
	finishRun(t, finishDeps(""), root, 0, "rota/b02")
}

// closedB01 closes B01 on rota/b01 as /rota-work does before the merge, and
// returns the task commit its done line names.
func closedB01(t *testing.T) (root, task string) {
	t.Helper()
	root = workRepo(t, "")
	ignoreRuntime(t, root)
	runOKWith(t, workDeps(""), root, 0, "work", "start", "B01", "--branch", "rota/b01")
	shipCommit(t, root, "impl.txt", "fix: overlay [B01]", "")
	finishProve(t, root, "B01")
	task = gittest.Run(t, root, "rev-parse", "--short", "HEAD")
	runOKWith(t, workDeps(""), root, 0, "item", "complete", "B01", "--commit", task)
	gittest.Run(t, root, "commit", "-q", "-m", "chore: close B01", "--", ".rota/BACKLOG.md")
	return root, task
}

func mergeB01(t *testing.T, root string) {
	t.Helper()
	if o := trRunWith(t, finishDeps(""), root, "merge: B01\n", "ship", "merge", "rota/b01", "--body-file", "-"); o.code != 0 {
		t.Fatalf("ship merge: %+v", o)
	}
	finishRun(t, finishDeps(""), root, 0, "rota/b01")
}

// rebasedCycle ships B01, but main moves before the merge, so the branch is
// rebased and the done line names a replaced commit.
func rebasedCycle(t *testing.T) string {
	t.Helper()
	root, task := closedB01(t)
	gittest.Run(t, root, "stash", "-q")
	gittest.Run(t, root, "checkout", "-q", "main")
	shipCommit(t, root, "hotfix.txt", "fix: hotfix", "")
	gittest.Run(t, root, "checkout", "-q", "rota/b01")
	gittest.Run(t, root, "rebase", "-q", "main")
	gittest.Run(t, root, "stash", "pop", "-q")
	if now := gittest.Run(t, root, "rev-parse", "--short", "HEAD~1"); now == task {
		t.Fatalf("the rebase kept %s", task)
	}
	mergeB01(t, root)
	return root
}

// A rebase before the merge replaces the commit the done line names. The kept
// backlog would leave the item completed with its code gone.
func TestShipUndoRebasedCycle(t *testing.T) {
	root := rebasedCycle(t)
	d := runOKWith(t, workDeps(""), root, 0, "ship", "undo", "--apply")
	if !reflect.DeepEqual(list(d, "restored"), []any{"B01"}) {
		t.Errorf("restored %v, want B01", list(d, "restored"))
	}
	if b := shipTree(t, root)[".rota/BACKLOG.md"]; strings.Count(b, "[B01]") != 1 || !strings.Contains(b, "\n- **[B01]") {
		t.Errorf("B01 is not open once:\n%s", b)
	}
}

// An item an earlier cycle closed stays closed when the undone cycle only names
// it, also when the commit in its done line was replaced before that cycle landed.
func TestShipUndoKeepsMentionedOlderItem(t *testing.T) {
	for name, older := range map[string]func(*testing.T) string{
		"merged as committed": func(t *testing.T) string { return undoCycle(t, "", true) },
		"closed by finish":    func(t *testing.T) string { return undoCycle(t, "", false) },
		"rebased":             rebasedCycle,
		"reworded": func(t *testing.T) string {
			root, _ := closedB01(t)
			gittest.Run(t, root, "reset", "-q", "--soft", "main")
			gittest.Run(t, root, "commit", "-q", "-m", "fix: quick overlay [B01]")
			mergeB01(t, root)
			return root
		},
		"squashed onto main": func(t *testing.T) string {
			root, _ := closedB01(t)
			gittest.Run(t, root, "checkout", "-q", "main")
			gittest.Run(t, root, "merge", "-q", "--squash", "rota/b01")
			gittest.Run(t, root, "commit", "-q", "-m", "Quick overlay (#12)")
			return root
		},
	} {
		t.Run(name, func(t *testing.T) {
			root := older(t)
			shipLaterCycle(t, root, "fix: queue [B02], after [B01]")
			d := runOKWith(t, workDeps(""), root, 0, "ship", "undo", "--apply")
			if !reflect.DeepEqual(list(d, "restored"), []any{"B02"}) {
				t.Errorf("restored %v, want B02 only", list(d, "restored"))
			}
		})
	}
}

// Undoing an older cycle discards the later ones too, so their items reopen
// with it: the kept backlog would otherwise list them as done.
func TestShipUndoOlderCycleReopensLaterItems(t *testing.T) {
	root := undoCycle(t, "", false)
	older := gittest.Run(t, root, "rev-parse", "HEAD")
	shipLaterCycle(t, root, "fix: queue [B02]")
	runOKWith(t, workDeps(""), root, 0, "ship", "undo", "--cycle", older, "--allow-post-merge", "--apply")
	tree := shipTree(t, root)
	for _, id := range []string{"B01", "B02"} {
		if b := tree[".rota/BACKLOG.md"]; strings.Count(b, "["+id+"]") != 1 || !strings.Contains(b, "\n- **["+id+"]") {
			t.Errorf("%s is not open once:\n%s", id, b)
		}
	}
	if !strings.Contains(tree[".rota/counters.json"], "\"bugs\": 0") {
		t.Errorf("since_refactor: %s", tree[".rota/counters.json"])
	}
}

// A gitignored .rota/ leaves the tree clean, but the reset does not touch it:
// the done lines of the later cycle stay, so its item reopens too.
func TestShipUndoOlderCycleWithIgnoredBacklog(t *testing.T) {
	root := workRepo(t, "")
	write(t, filepath.Join(root, ".gitignore"), ".rota/\n")
	gittest.Run(t, root, "rm", "-r", "-q", "--cached", ".rota")
	gittest.Run(t, root, "commit", "-q", "-am", "keep .rota local")
	pre := gittest.Run(t, root, "rev-parse", "HEAD")
	runOKWith(t, workDeps(""), root, 0, "work", "start", "B01", "--branch", "rota/b01")
	shipCommit(t, root, "impl.txt", "fix: overlay [B01]", "")
	finishProve(t, root, "B01")
	if o := trRunWith(t, finishDeps(""), root, "merge: B01\n", "ship", "merge", "rota/b01", "--body-file", "-"); o.code != 0 {
		t.Fatalf("ship merge: %+v", o)
	}
	finishRun(t, finishDeps(""), root, 0, "rota/b01")
	older := gittest.Run(t, root, "rev-parse", "HEAD")
	shipLaterCycle(t, root, "fix: queue [B02]")
	if s := gittest.Run(t, root, "status", "--porcelain"); s != "" {
		t.Fatalf("the tree is dirty: %s", s)
	}
	d := runOKWith(t, workDeps(""), root, 0, "ship", "undo", "--cycle", older, "--allow-post-merge", "--apply")
	if want := []any{"B01", "B02"}; !sameIDs(list(d, "restored"), want) {
		t.Errorf("restored %v, want %v", list(d, "restored"), want)
	}
	if got := gittest.Run(t, root, "rev-parse", "HEAD"); got != pre {
		t.Errorf("HEAD is %s, want %s", got, pre)
	}
	b := shipTree(t, root)[".rota/BACKLOG.md"]
	for _, id := range []string{"B01", "B02"} {
		if strings.Count(b, "["+id+"]") != 1 || !strings.Contains(b, "\n- **["+id+"]") {
			t.Errorf("%s is not open once:\n%s", id, b)
		}
	}
}

// With a clean tree the backlog is reset too, and an item captured after the
// merge goes with it: there is nothing to reopen it in.
func TestShipUndoOlderCycleOnCleanTree(t *testing.T) {
	root := undoCycle(t, "", false)
	older := gittest.Run(t, root, "rev-parse", "HEAD")
	shipLaterCycle(t, root, "fix: queue [B02]")
	gittest.Run(t, root, "commit", "-q", "-m", "chore: close B02", "--", ".rota")
	d := runOKWith(t, workDeps(""), root, 0, "ship", "undo", "--cycle", older, "--allow-post-merge", "--apply")
	if !reflect.DeepEqual(list(d, "restored"), []any{"B01"}) {
		t.Errorf("restored %v", get(d, "restored"))
	}
	if b := shipTree(t, root)[".rota/BACKLOG.md"]; !strings.Contains(b, "\n- **[B01]") || strings.Contains(b, "[B02]") {
		t.Errorf("backlog is not the one before the merge:\n%s", b)
	}
	if s := gittest.Run(t, root, "status", "--porcelain"); s != "" {
		t.Errorf("the tree is dirty: %s", s)
	}
}

// Backlog files beside a user change do not make the tree acceptable, and the
// refusal names only the user's file: stashing the backlog hides the done line.
func TestShipUndoRefusesUserChangeBesideBacklog(t *testing.T) {
	root := undoCycle(t, "", false)
	write(t, filepath.Join(root, "notes.txt"), "mine\n")
	head, before := gittest.Run(t, root, "rev-parse", "HEAD"), shipTree(t, root)
	for _, args := range [][]string{{"ship", "undo"}, {"ship", "undo", "--apply"}} {
		o := trRunWith(t, workDeps(""), root, "", args...)
		if o.code != 4 || !strings.Contains(o.stderr, "notes.txt") || strings.Contains(o.stderr, "BACKLOG.md") {
			t.Errorf("%v: %+v", args, o)
		}
	}
	if gittest.Run(t, root, "rev-parse", "HEAD") != head || !reflect.DeepEqual(shipTree(t, root), before) {
		t.Error("a refused undo changed the repository")
	}
}

// oldIgnoreWorktrees is a project with worktree isolation whose .gitignore was
// written before rota ignored .claude/worktrees/, with B01 and B02 started.
func oldIgnoreWorktrees(t *testing.T) (root string) {
	t.Helper()
	root = workRepo(t, `{"issues": {"source": "file"}, "work": {"isolation": "worktree"}}`)
	write(t, filepath.Join(root, ".gitignore"), strings.ReplaceAll(initproj.MergeGitignore("", false), ".claude/worktrees/\n", ""))
	write(t, filepath.Join(root, ".rota", "BACKLOG.md"), "# TODO\n\n## Bugs\n- **[B01] [P1] First.** x\n- **[B02] [P1] Second.** x\n\n## Completed\n")
	gittest.Run(t, root, "commit", "-q", "-am", "items")
	runOKWith(t, workDeps(""), root, 0, "work", "start", "B01")
	runOKWith(t, workDeps(""), root, 0, "work", "start", "B02")
	if s := gittest.Run(t, root, "status", "--porcelain"); s != "?? .claude/" {
		t.Fatalf("the worktrees are not the only untracked files: %q", s)
	}
	return root
}

// Another cycle's open worktree is not a user change, so it does not stop the
// undo and survives it. A loose file beside it is one, and is the only path named.
func TestShipUndoBesideOpenWorktree(t *testing.T) {
	root := oldIgnoreWorktrees(t)
	pre := gittest.Run(t, root, "rev-parse", "HEAD")
	const first, second = ".claude/worktrees/rota/b01-first", ".claude/worktrees/rota/b02-second"
	shipCommit(t, filepath.Join(root, first), "impl.txt", "fix: first [B01]", "")
	finishProve(t, root, "B01")
	if o := trRunWith(t, finishDeps(""), root, "merge: B01\n", "ship", "merge", "rota/b01-first", "--body-file", "-"); o.code != 0 {
		t.Fatalf("ship merge: %+v", o)
	}
	finishRun(t, finishDeps(""), root, 0, "rota/b01-first")

	notes := filepath.Join(root, ".claude", "worktrees", "notes.md")
	write(t, notes, "mine\n")
	if o := trRunWith(t, workDeps(""), root, "", "ship", "undo"); o.code != 4 || !strings.Contains(o.stderr, "uncommitted changes in .claude/worktrees/notes.md\n") {
		t.Errorf("beside a loose file: %+v", o)
	}
	if err := os.Remove(notes); err != nil {
		t.Fatal(err)
	}
	if d := runOKWith(t, workDeps(""), root, 0, "ship", "undo", "--apply"); !reflect.DeepEqual(list(d, "restored"), []any{"B01"}) {
		t.Errorf("restored %v", get(d, "restored"))
	}
	if got := gittest.Run(t, root, "rev-parse", "HEAD"); got != pre {
		t.Errorf("HEAD is %s, want %s", got, pre)
	}
	if got := gittest.Run(t, filepath.Join(root, second), "rev-parse", "--abbrev-ref", "HEAD"); got != "rota/b02-second" {
		t.Errorf("the open worktree is on %q", got)
	}
}

func TestShipUndoItemFromArchive(t *testing.T) {
	src := shipCycle(t)
	// the done line sits in ARCHIVE.md instead of BACKLOG.md ## Completed
	b, _ := os.ReadFile(filepath.Join(src, ".rota", "BACKLOG.md"))
	var keep, arch []string
	for _, l := range strings.Split(string(b), "\n") {
		if strings.HasPrefix(l, "- ~~**[F03]") {
			arch = append(arch, l)
		} else {
			keep = append(keep, l)
		}
	}
	write(t, filepath.Join(src, ".rota", "BACKLOG.md"), strings.Join(keep, "\n"))
	write(t, filepath.Join(src, ".rota", "ARCHIVE.md"), "# Archive\n\n"+strings.Join(arch, "\n")+"\n")
	gittest.Run(t, src, "add", "-A")
	gittest.Run(t, src, "commit", "-q", "--amend", "--no-edit")
	n := shipUndoBoth(t, "archive", src, 0, "--apply")
	if d := n["data"].(map[string]any); !reflect.DeepEqual(d["restored"], []any{"B01", "F03"}) && !reflect.DeepEqual(d["restored"], []any{"F03", "B01"}) {
		t.Errorf("data %v", d)
	}
}

// The direct path completes items with the merge commit's own hash. With an
// ignored backlog the reset leaves that line in place, so only the restore can
// reopen the item.
// rota:tree-scan
func TestShipUndoItemFinishedWithMergeHash(t *testing.T) {
	shipDeterministic(t)
	dir := t.TempDir()
	root := filepath.Join(dir, "work")
	gittest.Run(t, dir, "init", "-q", "-b", "main", root)
	write(t, filepath.Join(root, ".gitignore"), ".rota/BACKLOG.md\n")
	write(t, filepath.Join(root, ".rota", "config.json"), "{}\n")
	gittest.Run(t, root, "add", "-A")
	gittest.Run(t, root, "commit", "-q", "-m", "seed")
	gittest.Run(t, root, "checkout", "-q", "-b", "rota/F03-x")
	shipCommit(t, root, "impl.txt", "feat: impl F03", "")
	gittest.Run(t, root, "checkout", "-q", "main")
	gittest.Run(t, root, "merge", "--no-ff", "-q", "rota/F03-x", "-m", "merge: F03")
	short := gittest.Run(t, root, "rev-parse", "--short", "HEAD")
	write(t, filepath.Join(root, ".rota", "BACKLOG.md"), "# TODO\n\n## Features\n\n## Completed\n- ~~**[F03] [Minor] Sample feature.** Body.~~ Done 2026-01-15 [`"+short+"`]\n")

	n := trRun(t, root, "", "ship", "undo", "--apply", "--json")
	if n.code != 0 {
		t.Fatalf("%+v", n)
	}
	d := envelope(t, n.stdout)["data"].(map[string]any)
	if !reflect.DeepEqual(d["items"], []any{"F03"}) || !reflect.DeepEqual(d["restored"], []any{"F03"}) {
		t.Errorf("data %v", d)
	}
	b, _ := os.ReadFile(filepath.Join(root, ".rota", "BACKLOG.md"))
	if !strings.Contains(string(b), "## Features\n\n- **[F03] [Minor] Sample feature.** Body.") {
		t.Errorf("F03 not restored:\n%s", b)
	}
}

// A restore that fails after the reset is exit 5 and says the reset happened.
func TestShipUndoRestoreFails(t *testing.T) {
	shipDeterministic(t)
	dir := t.TempDir()
	root := filepath.Join(dir, "work")
	gittest.Run(t, dir, "init", "-q", "-b", "main", root)
	write(t, filepath.Join(root, "seed.txt"), "seed\n")
	gittest.Run(t, root, "add", "-A")
	gittest.Run(t, root, "commit", "-q", "-m", "seed")
	gittest.Run(t, root, "checkout", "-q", "-b", "rota/F03-x")
	shipCommit(t, root, "impl.txt", "feat: impl", "")
	short := gittest.Run(t, root, "rev-parse", "--short", "HEAD")
	// A reopen lowers the count in counters.json, so it refuses a broken one.
	write(t, filepath.Join(root, ".rota", "counters.json"), "{\n")
	write(t, filepath.Join(root, ".rota", "BACKLOG.md"), "# TODO\n\n## Features\n\n## Completed\n- ~~**[F03] [Minor] Sample.** Body.~~ Done 2026-01-15 [`"+short+"`]\n")
	gittest.Run(t, root, "add", "-A")
	gittest.Run(t, root, "commit", "-q", "-m", "chore: backlog")
	gittest.Run(t, root, "checkout", "-q", "main")
	gittest.Run(t, root, "merge", "--no-ff", "-q", "rota/F03-x", "-m", "merge: F03")
	gittest.Run(t, root, "branch", "-q", "-d", "rota/F03-x")
	// the done line must carry a hash of the cycle: it does (short is on the branch)
	nu := shipCopy(t, root)
	n := trRun(t, nu, "", "ship", "undo", "--apply", "--json")
	if n.code != 5 {
		t.Fatalf("exit %d %s%s", n.code, n.stdout, n.stderr)
	}
	if !strings.Contains(n.stderr, "the reset already happened (HEAD is now "+gittest.Run(t, nu, "rev-parse", "--short", "HEAD")+")") {
		t.Errorf("message %q", n.stderr)
	}
	if gittest.Run(t, nu, "rev-parse", "HEAD") != gittest.Run(t, root, "rev-parse", "HEAD^1") {
		t.Errorf("the run must stop at the reset")
	}
}

func TestShipUndoRepo(t *testing.T) {
	u := umbrella(t)
	svc := filepath.Join(u, "svc")
	shipDeterministic(t)
	write(t, filepath.Join(u, ".rota", "BACKLOG.md"), "# TODO\n\n## Features\n\n## Completed\n")
	gittest.Run(t, svc, "checkout", "-q", "-b", "rota/F03-t")
	shipCommit(t, svc, "impl.txt", "feat: impl F03", "")
	short := gittest.Run(t, svc, "rev-parse", "--short", "HEAD")
	gittest.Run(t, svc, "checkout", "-q", "main")
	gittest.Run(t, svc, "merge", "--no-ff", "-q", "rota/F03-t", "-m", "merge: F03")
	write(t, filepath.Join(u, ".rota", "BACKLOG.md"), "# TODO\n\n## Features\n\n## Completed\n- ~~**[F03] [Minor] Sample.** Body.~~ Done 2026-01-15 [`"+short+"`]\n")
	n := trRun(t, u, "", "ship", "undo", "--repo", "svc", "--apply", "--json")
	if n.code != 0 {
		t.Fatalf("%+v", n)
	}
	if d := envelope(t, n.stdout)["data"].(map[string]any); !reflect.DeepEqual(d["restored"], []any{"F03"}) {
		t.Errorf("data %v", d)
	}
	b, _ := os.ReadFile(filepath.Join(u, ".rota", "BACKLOG.md"))
	if !strings.Contains(string(b), "## Features\n\n- **[F03] [Minor] Sample.** Body.") {
		t.Errorf("F03 not restored in the umbrella backlog:\n%s", b)
	}
	if gittest.Run(t, svc, "rev-list", "--count", "HEAD") != "1" {
		t.Errorf("svc not reset")
	}
}

// The umbrella's backlog is outside the sub-repo that is reset, so it keeps the
// done lines of the later cycles the reset discards: their items reopen too.
func TestShipUndoOlderCycleInUmbrella(t *testing.T) {
	u := umbrella(t)
	svc := filepath.Join(u, "svc")
	backlog := filepath.Join(u, ".rota", "BACKLOG.md")
	write(t, backlog, "# TODO\n\n## Bugs\n\n- **[B01] [P1] First.** x\n- **[B02] [P1] Second.** x\n\n## Completed\n")
	pre := gittest.Run(t, svc, "rev-parse", "HEAD")
	var merges []string
	for _, id := range []string{"B01", "B02"} {
		gittest.Run(t, svc, "checkout", "-q", "-b", "rota/"+id)
		shipCommit(t, svc, id+".txt", "fix: "+id, "")
		runOKWith(t, workDeps(""), u, 0, "item", "complete", id, "--no-proof", "--commit", gittest.Run(t, svc, "rev-parse", "--short", "HEAD"))
		if o := trRunWith(t, finishDeps(""), u, "merge: "+id+"\n", "ship", "merge", "rota/"+id, "--repo", "svc", "--body-file", "-"); o.code != 0 {
			t.Fatalf("ship merge: %+v", o)
		}
		merges = append(merges, gittest.Run(t, svc, "rev-parse", "HEAD"))
	}
	undo := []string{"ship", "undo", "--repo", "svc", "--cycle", merges[0], "--allow-post-merge"}
	both := []any{"B02", "B01"}
	if d := runOKWith(t, workDeps(""), u, 0, undo...); !sameIDs(list(d, "items"), both) {
		t.Errorf("the preview names %v, want %v", list(d, "items"), both)
	}
	if d := runOKWith(t, workDeps(""), u, 0, append(undo, "--apply")...); !sameIDs(list(d, "restored"), both) {
		t.Errorf("restored %v, want %v", list(d, "restored"), both)
	}
	if got := gittest.Run(t, svc, "rev-parse", "HEAD"); got != pre {
		t.Errorf("svc is at %s, want %s", got, pre)
	}
	b, err := os.ReadFile(backlog)
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"B01", "B02"} {
		if strings.Count(string(b), "["+id+"]") != 1 || !strings.Contains(string(b), "\n- **["+id+"]") {
			t.Errorf("%s is not open once:\n%s", id, b)
		}
	}
}

// sameIDs compares two ID lists without their order.
func sameIDs(got, want []any) bool {
	return len(got) == len(want) && !slices.ContainsFunc(want, func(id any) bool { return !slices.Contains(got, id) })
}

func TestShipErrPreservesCleanupFailure(t *testing.T) {
	original := Unavailable("merge interrupted")
	failure := &land.CleanupError{Merge: original, Cleanup: fmt.Errorf("git merge --abort failed: index locked")}
	_, err := shipErr(failure)
	if err == nil || !strings.Contains(err.Error(), "merge interrupted") || !strings.Contains(err.Error(), "index locked") || !strings.Contains(err.Error(), "git status") {
		t.Fatalf("cleanup detail lost: %v", err)
	}
	var rendered *Error
	if !errors.As(err, &rendered) || rendered == original {
		t.Fatalf("nested merge error replaced cleanup error: %v", err)
	}
}

func TestShipPlanRestoreLinePerBackend(t *testing.T) {
	file := shipPlan("abc", "s", "main", 0, []string{"F03", "B01", "T02"}, nil, false, false)
	for _, w := range []string{
		"Items:    F03 will be restored to BACKLOG.md (Features)\n",
		"          B01 will be restored to BACKLOG.md (Bugs)\n",
		"          T02 will be restored to BACKLOG.md (Tasks)\n",
	} {
		if !strings.Contains(file, w) {
			t.Errorf("file plan lacks %q:\n%s", w, file)
		}
	}
	tr := shipPlan("abc", "s", "main", 0, []string{"#12", "#7"}, nil, false, true)
	if strings.Contains(tr, "BACKLOG.md") {
		t.Errorf("tracker plan names BACKLOG.md:\n%s", tr)
	}
	if !strings.Contains(tr, "Items:    #12 will be reopened (open on the tracker)\n          #7 will be reopened (open on the tracker)\n") {
		t.Errorf("tracker plan lines:\n%s", tr)
	}
}
