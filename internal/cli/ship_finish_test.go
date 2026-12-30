package cli

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/l4ci/rota/internal/gittest"
	"github.com/l4ci/rota/internal/verdict"
)

// finishDeps is testDeps with ROTA_SLOT unset (or slot), whatever the
// developer's shell holds.
func finishDeps(slot string) *Deps { return finishWith(testDeps(), slot) }

func finishWith(d *Deps, slot string) *Deps {
	spanForgeDeps(d, "[]") // finish reads the PR base: no PRs by default
	real := d.Getenv
	d.Getenv = func(k string) string {
		if k == "ROTA_SLOT" {
			return slot
		}
		return real(k)
	}
	return d
}

// finishFixture is shipFixture with two open features and a branch rota/fin
// that touches `files` files and names F71 (and F72 when both).
func finishFixture(t *testing.T, files int, both bool) string {
	t.Helper()
	shipDeterministic(t)
	work := shipFixture(t, "")
	write(t, filepath.Join(work, ".git", "info", "exclude"), ".rota/status.json*\n.rota/proof/\n")
	b, _ := os.ReadFile(filepath.Join(work, ".rota", "BACKLOG.md"))
	open := "## Features\n\n- **[F71] [Minor] First feature.** One.\n- **[F72] [Minor] Second feature.** Two.\n"
	write(t, filepath.Join(work, ".rota", "BACKLOG.md"), strings.Replace(string(b), "## Features\n", open, 1))
	gittest.Run(t, work, "add", "-A")
	gittest.Run(t, work, "commit", "-q", "-m", "open items")
	var cs [][3]string
	for i := 0; i < files; i++ {
		body := ""
		if i == 0 {
			body = "Refs [F71]"
			if both {
				body += " and [F72]"
			}
		}
		cs = append(cs, [3]string{"f" + string(rune('a'+i)) + ".txt", "feat: part", body})
	}
	shipBranchOf(t, work, "rota/fin", cs...)
	return work
}

func finishRun(t *testing.T, d *Deps, dir string, wantCode int, args ...string) map[string]any {
	t.Helper()
	o := trRunWith(t, d, dir, "", append([]string{"ship", "finish", "--json"}, args...)...)
	if o.code != wantCode {
		t.Fatalf("exit %d, want %d\n%s%s", o.code, wantCode, o.stdout, o.stderr)
	}
	env := envelope(t, o.stdout)
	d2, _ := env["data"].(map[string]any)
	return d2
}

func finishProve(t *testing.T, dir string, ids ...string) {
	t.Helper()
	for _, id := range ids {
		if o := trRun(t, dir, "", "proof", "add", id, "--check", "unit", "--result", "PASS", "--evidence", "ok", "--sha", "abc"); o.code != 0 {
			t.Fatalf("proof add %s: %d %s", id, o.code, o.stderr)
		}
	}
}

func sub(m map[string]any, k string) map[string]any { v, _ := m[k].(map[string]any); return v }

func TestShipFinishPRPath(t *testing.T) {
	work := finishFixture(t, 5, false)
	finishProve(t, work, "F71")
	if o := trRun(t, work, "", "status", "add", "rota/fin", "--items", "F71"); o.code != 0 {
		t.Fatalf("status add: %+v", o)
	}
	d := finishDeps("")
	data := finishRun(t, d, work, 0, "rota/fin")
	if data["branch"] != "rota/fin" || data["base"] != "main" || data["changed"] != true || data["autonomy"] != "off" {
		t.Errorf("data %v", data)
	}
	if data["commit"] != gittest.Run(t, work, "rev-parse", "--short", "rota/fin") {
		t.Errorf("commit %v", data["commit"])
	}
	if st := sub(data, "status"); st["removed"] != float64(1) {
		t.Errorf("status %v", st)
	}
	if it := sub(data, "items"); !reflect.DeepEqual(it["completed"], []any{"F71"}) || !reflect.DeepEqual(it["referenced"], []any{"F71"}) || it["skipped"] != nil {
		t.Errorf("items %v", it)
	}
	if sg := sub(data, "signals"); sg["files"] != float64(5) || sg["items"] != float64(1) || sg["debugCycles"] != float64(0) {
		t.Errorf("signals %v", sg)
	}
	l := sub(data, "learn")
	if l["action"] != "fire" || !strings.Contains(l["reason"].(string), "5 files") || !strings.Contains(l["nudge"].(string), "/rota-learn") {
		t.Errorf("learn %v", l)
	}
	if sub(data, "docs")["action"] != "skip" || sub(data, "docs")["reason"] != "docs.afterWork off" {
		t.Errorf("docs %v", sub(data, "docs"))
	}
	if b, _ := os.ReadFile(filepath.Join(work, ".rota", "BACKLOG.md")); !strings.Contains(string(b), "~~**[F71]") {
		t.Errorf("F71 not completed:\n%s", b)
	}
	if o := trRun(t, work, "", "status", "show", "rota/fin", "--json"); !strings.Contains(o.stdout, `"active": false`) {
		t.Errorf("status entry left: %s", o.stdout)
	}

	// Second run: nothing left to do.
	data = finishRun(t, d, work, 0, "rota/fin")
	if data["changed"] != false {
		t.Errorf("second run changed: %v", data)
	}
	if it := sub(data, "items"); !reflect.DeepEqual(it["alreadyDone"], []any{"F71"}) || !reflect.DeepEqual(it["completed"], []any{}) {
		t.Errorf("items %v", it)
	}
	for _, g := range []string{"learn", "docs", "release"} {
		if x := sub(data, g); x["action"] != "skip" || x["reason"] != "already finished" {
			t.Errorf("%s %v", g, x)
		}
	}
}

// In worktree isolation finish runs from the root, whose backlog does not hold
// what the branch did. Until the PR lands, an item must not be closed there.
func TestShipFinishLeavesTheBaseAloneWhileThePRIsOpen(t *testing.T) {
	const branch = "rota/b01-quick-switch-overlay"
	openPR := `[{"number":9,"title":"t","isCrossRepository":false,"headRefName":"` + branch + `","baseRefName":"main","url":"u","body":""}]`
	for _, tc := range []struct {
		name         string
		prs          string // "" is a forge that cannot be read
		close, prove bool
		code         int
		list         string // the items list that must name B01
	}{
		{name: "closed on the branch", prs: openPR, close: true, prove: true, list: "alreadyDone"},
		{name: "closed on the branch, no PR", prs: "[]", close: true, prove: true, list: "alreadyDone"},
		{name: "not closed on the branch", prs: openPR, prove: true, list: "leftOpen"},
		{name: "not closed, forge unreadable", prove: true, list: "leftOpen"},
		{name: "not closed and no proof", prs: openPR, code: 4, list: "unproven"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := workRepo(t, `{"issues": {"source": "file"}, "forge": {"provider": "github"}, "work": {"isolation": "worktree"}}`)
			ignoreRuntime(t, root)
			runOKWith(t, workDeps(""), root, 0, "work", "start", "B01")
			wt := filepath.Join(root, ".claude", "worktrees", branch)
			gittest.Commit(t, wt, "fix overlay [B01]", "b01.txt", "x\n")
			if tc.prove {
				finishProve(t, root, "B01")
				finishProve(t, wt, "B01")
			}
			if tc.close {
				runOKWith(t, workDeps(""), wt, 0, "item", "complete", "B01", "--commit", "HEAD")
				gittest.Run(t, wt, "commit", "-q", "-am", "chore: close B01")
			}
			before, _ := os.ReadFile(filepath.Join(root, ".rota", "BACKLOG.md"))

			d := spanForgeDeps(finishDeps(""), tc.prs)
			items := sub(finishRun(t, d, root, tc.code, branch), "items")
			for _, list := range []string{"completed", "alreadyDone", "leftOpen", "unproven", "unknown"} {
				want := []any{}
				if list == tc.list {
					want = []any{"B01"}
				}
				if !reflect.DeepEqual(items[list], want) {
					t.Errorf("items.%s = %v, want %v", list, items[list], want)
				}
			}
			if after, _ := os.ReadFile(filepath.Join(root, ".rota", "BACKLOG.md")); string(after) != string(before) {
				t.Errorf("finish changed the base backlog:\n%s", after)
			}
			if tc.list == "leftOpen" {
				o := trRunWith(t, d, root, "", "ship", "finish", branch)
				if !strings.Contains(o.stdout, "left open until the PR lands: B01") {
					t.Errorf("the text does not name the open item: %q", o.stdout)
				}
			}
		})
	}
}

func TestShipFinishAfterMerge(t *testing.T) {
	work := finishFixture(t, 5, false)
	finishProve(t, work, "F71")
	if o := trRun(t, work, "merge: fin\n", "ship", "merge", "rota/fin", "--body-file", "-"); o.code != 0 {
		t.Fatalf("merge: %+v", o)
	}
	if gittest.Run(t, work, "branch", "--list", "rota/fin") != "" {
		t.Fatal("branch still there")
	}
	data := finishRun(t, finishDeps(""), work, 0, "rota/fin")
	if data["commit"] != gittest.Run(t, work, "rev-parse", "--short", "HEAD") {
		t.Errorf("commit %v", data["commit"])
	}
	if sg := sub(data, "signals"); sg["files"] != float64(5) || sg["items"] != float64(1) {
		t.Errorf("signals %v", sg)
	}
	if it := sub(data, "items"); !reflect.DeepEqual(it["completed"], []any{"F71"}) {
		t.Errorf("items %v", it)
	}
	if sub(data, "learn")["action"] != "fire" {
		t.Errorf("learn %v", sub(data, "learn"))
	}
	// A commit that is not a merge is exit 3; the base branch needs a name.
	gittest.Run(t, work, "checkout", "-q", "HEAD^1")
	if o := trRunWith(t, finishDeps(""), work, "", "ship", "finish", "rota/gone", "--json"); o.code != 3 {
		t.Errorf("not a merge commit: %+v", o)
	}
	gittest.Run(t, work, "checkout", "-q", "main")
	if o := trRunWith(t, finishDeps(""), work, "", "ship", "finish", "--json"); o.code != 2 {
		t.Errorf("no branch name on base: %+v", o)
	}
}

func TestShipFinishUsesExplicitMergeWithRetainedBranch(t *testing.T) {
	work := finishFixture(t, 1, false)
	finishProve(t, work, "F71", "F72")
	pin := gittest.Run(t, work, "rev-parse", "rota/fin")
	gittest.Run(t, work, "checkout", "-q", "rota/fin")
	shipCommit(t, work, "later.txt", "feat: later work", "Refs [F72]")
	tip := gittest.Run(t, work, "rev-parse", "HEAD")
	gittest.Run(t, work, "checkout", "-q", "main")
	gittest.Run(t, work, "update-ref", "refs/heads/rota/fin", pin)
	deps := finishDeps("")
	shipMoveAfterPin(t, deps, work, "rota/fin", tip)
	out := trRunWith(t, deps, work, "merge: fin", "ship", "merge", "rota/fin", "--body-file", "-", "--json")
	landed := data(t, out.stdout)
	if out.code != ExitRefused || landed["changed"] != true || landed["blockedBy"] != "branch moved" {
		t.Fatalf("merge must land and retain branch: %+v", out)
	}
	merge := landed["sha"].(string)
	got := finishRun(t, finishDeps(""), work, 0, "rota/fin", "--commit", merge)
	if got["commit"] != merge {
		t.Errorf("bookkeeping commit = %v, want landed merge %s", got["commit"], merge)
	}
	if items := sub(got, "items"); !reflect.DeepEqual(items["completed"], []any{"F71"}) || !reflect.DeepEqual(items["referenced"], []any{"F71"}) {
		t.Errorf("only pinned work may be completed: %v", items)
	}
	if signals := sub(got, "signals"); signals["files"] != float64(1) || signals["items"] != float64(1) {
		t.Errorf("only pinned work may count toward post-merge gates: %v", signals)
	}
	if got := gittest.Run(t, work, "rev-parse", "rota/fin"); got != tip {
		t.Errorf("bookkeeping changed kept branch: %s, want %s", got, tip)
	}
	b, err := os.ReadFile(filepath.Join(work, ".rota", "BACKLOG.md"))
	if err != nil || !strings.Contains(string(b), "- **[F72]") || strings.Contains(string(b), "~~**[F72]") {
		t.Errorf("later work must stay open: %s, %v", b, err)
	}
}

// The debug-cycle signal reads the per-item debug verdicts, which outlive the
// session `/rota-debug` clears before ship.
// rota:tree-scan
func TestShipFinishCountsDebugVerdicts(t *testing.T) {
	work := finishFixture(t, 1, false)
	finishProve(t, work, "F71")
	rota := func(args ...string) {
		t.Helper()
		if o := trRun(t, work, "", args...); o.code != 0 {
			t.Fatalf("%v: %+v", args, o)
		}
	}
	rota("status", "add", "rota/fin", "--items", "F71")
	rota("debug", "counter", "init", "F71")
	for _, v := range []string{"FAIL", "FAIL", "PASS"} {
		rota("debug", "verdict", "F71", "--verdict", v)
	}
	// F72 is not referenced by the branch, so its failures do not count.
	for i := 0; i < 3; i++ {
		rota("debug", "verdict", "F72", "--verdict", "FAIL")
	}
	rota("debug", "counter", "clear")

	data := finishRun(t, finishDeps(""), work, 0, "rota/fin")
	if sg := sub(data, "signals"); sg["debugCycles"] != float64(2) {
		t.Errorf("signals %v", sg)
	}
	if l := sub(data, "learn"); l["action"] != "fire" || l["reason"] != "2 debug cycles" {
		t.Errorf("learn %v", l)
	}
}

// On a tracker the branch refs are "#9" while the store key is "9".
// rota:tree-scan
func TestShipFinishCountsDebugVerdictsForIssueRefs(t *testing.T) {
	work := finishFixture(t, 1, false)
	gittest.Run(t, work, "checkout", "-q", "rota/fin")
	shipCommit(t, work, "fix.txt", "fix: the bug", "Closes #9")
	gittest.Run(t, work, "checkout", "-q", "main")
	write(t, filepath.Join(work, ".rota", "config.json"), issuesConfig)
	for i := 0; i < 2; i++ {
		if _, err := verdict.AddItem(work, "9", verdict.NewRecord(verdict.DebugFix, verdict.Fail, "abc1234", verdict.Body{}, testNow)); err != nil {
			t.Fatal(err)
		}
	}
	if o := trRun(t, work, "", "status", "add", "rota/fin", "--items", "9"); o.code != 0 {
		t.Fatalf("status add: %+v", o)
	}

	data := finishRun(t, finishWith(withTracker(t, issueFixture()), ""), work, 0, "rota/fin")
	if sg := sub(data, "signals"); sg["debugCycles"] != float64(2) {
		t.Errorf("signals %v, items %v", sg, data["items"])
	}
}

// The branch's leading issue counts however finish reads the cycle: from the
// branch, from the merge at HEAD once it is gone, or from an explicit merge.
func TestShipFinishCountsTheLeadingIssue(t *testing.T) {
	for _, tc := range []struct {
		name          string
		merge, delete bool
		explicit      bool
	}{
		{name: "branch"},
		{name: "merged and deleted", merge: true, delete: true},
		{name: "explicit merge, branch deleted", merge: true, delete: true, explicit: true},
		{name: "explicit merge, branch kept", merge: true, explicit: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			work := finishFixture(t, 1, false)
			shipBranchOf(t, work, "kit/9-crash", [3]string{"fix.txt", "fix: the bug", ""})
			if tc.merge {
				gittest.Run(t, work, "merge", "-q", "--no-ff", "-m", "Merge the fix", "kit/9-crash")
			}
			if tc.delete {
				gittest.Run(t, work, "branch", "-q", "-D", "kit/9-crash")
			}
			write(t, filepath.Join(work, ".rota", "config.json"), issuesConfig)
			for i := 0; i < 2; i++ {
				if _, err := verdict.AddItem(work, "9", verdict.NewRecord(verdict.DebugFix, verdict.Fail, "abc1234", verdict.Body{}, testNow)); err != nil {
					t.Fatal(err)
				}
			}
			if o := trRun(t, work, "", "status", "add", "kit/9-crash", "--items", "9"); o.code != 0 {
				t.Fatalf("status add: %+v", o)
			}
			args := []string{"kit/9-crash"}
			if tc.explicit {
				args = append(args, "--commit", gittest.Run(t, work, "rev-parse", "HEAD"))
			}

			data := finishRun(t, finishWith(withTracker(t, issueFixture()), ""), work, 0, args...)
			sg, learn := sub(data, "signals"), sub(data, "learn")
			if sg["items"] != float64(1) || sg["files"] != float64(1) || sg["debugCycles"] != float64(2) || learn["action"] != "fire" {
				t.Errorf("signals %v, learn %v, want 1 item, 1 file, 2 debug cycles and fire", sg, learn)
			}
		})
	}
}

func TestShipFinishUmbrella(t *testing.T) {
	u := umbrella(t)
	shipBranchOf(t, filepath.Join(u, "svc"), "feat/x", [3]string{"x.txt", "feat: x", ""})
	if o := trRunWith(t, finishDeps(""), u, "", "ship", "finish", "feat/x", "--json"); o.code != 2 {
		t.Errorf("umbrella root: %+v", o)
	}
	if o := trRunWith(t, finishDeps(""), u, "", "ship", "finish", "feat/x", "--repo", "svc", "--json"); o.code != 4 || !strings.Contains(o.stdout, `"blockedBy": "umbrella"`) {
		t.Errorf("--repo: %+v", o)
	}
}

func TestShipFinishUnproven(t *testing.T) {
	work := finishFixture(t, 2, true)
	finishProve(t, work, "F71")
	data := finishRun(t, finishDeps(""), work, 4, "rota/fin")
	it := sub(data, "items")
	if !reflect.DeepEqual(it["completed"], []any{"F71"}) || !reflect.DeepEqual(it["unproven"], []any{"F72"}) || data["blockedBy"] != "proof missing" {
		t.Errorf("data %v", data)
	}
	if data["changed"] != true {
		t.Errorf("changed %v", data["changed"])
	}
}

func TestShipFinishIssueBackend(t *testing.T) {
	shipDeterministic(t)
	cfg := `{"forge": {"provider": "github"}, "issues": {"source": "github"}}`
	work := shipFixture(t, cfg)
	shipBranchOf(t, work, "feat/t", [3]string{"a.txt", "feat: export [F07]", ""})
	deps := finishWith(withTracker(t, issueFixture()), "")
	data := finishRun(t, deps, work, 0, "feat/t")
	if it := sub(data, "items"); it["skipped"] != "issue backend" || !reflect.DeepEqual(it["completed"], []any{}) {
		t.Errorf("items %v", it)
	}
}
