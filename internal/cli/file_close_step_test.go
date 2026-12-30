package cli

import (
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/l4ci/rota"
	"github.com/l4ci/rota/internal/gittest"
	"github.com/l4ci/rota/internal/initproj"
	"github.com/l4ci/rota/internal/landing"
	"github.com/l4ci/rota/internal/tracker"
	"github.com/l4ci/rota/internal/worker"
)

// skillText is the part of an embedded skill file from start up to end (the
// rest of the file when end is not found).
func skillText(t *testing.T, name, start, end string) string {
	t.Helper()
	b, err := rota.FS.ReadFile("skills/" + name)
	if err != nil {
		t.Fatal(err)
	}
	_, text, ok := strings.Cut(string(b), start)
	if !ok {
		t.Fatalf("%s has no %q", name, start)
	}
	text, _, _ = strings.Cut(text, end)
	return text
}

var (
	rotaPath    = regexp.MustCompile(`\.rota/[\w{][\w./{},<>-]*\w`)
	placeholder = regexp.MustCompile(`<\w+>`)
)

// commitClose commits what the skills tell the closer to commit: the dirty
// files that text names, itself or through the file it refers to.
func commitClose(t *testing.T, dir, text string) {
	t.Helper()
	if strings.Contains(text, "file-backend-close.md") {
		text += skillText(t, "rota-work/file-backend-close.md", "**Commit by name.**", "\n4. ")
	}
	if strings.Contains(text, "sibling-sweep.md") {
		text += skillText(t, "rota-work/sibling-sweep.md", "rota's own backlog verbs wrote", "\n")
	}
	var named []string
	for _, p := range rotaPath.FindAllString(text, -1) {
		p = placeholder.ReplaceAllString(regexp.QuoteMeta(p), `[^/]+`)
		named = append(named, strings.NewReplacer(`\{`, "(", `\}`, ")", ",", "|").Replace(p))
	}
	owned := regexp.MustCompile("^(" + strings.Join(named, "|") + ")$")
	add := []string{"add", "--"}
	for _, l := range strings.Split(gittest.Run(t, dir, "status", "--porcelain", "-uall"), "\n") {
		if f := strings.Fields(l); len(f) == 2 && len(named) > 0 && owned.MatchString(f[1]) {
			add = append(add, f[1])
		}
	}
	if len(add) == 2 {
		return
	}
	gittest.Run(t, dir, add...)
	gittest.Run(t, dir, "commit", "-q", "-m", "chore: close B01")
}

// seedCloseItem commits a B01 whose close writes every kind of file: the
// backlog, the counters, its milestone and its detail file; its plan goes too.
func seedCloseItem(t *testing.T, dir string) {
	t.Helper()
	for name, text := range map[string]string{
		"BACKLOG.md":        "# TODO\n\n## Bugs\n- **[B01] [P1] Quick switch overlay.** x Milestone: M01. Detail: `.rota/bugs/B01.md`\n\n## Completed\n",
		"counters.json":     "{}\n",
		"bugs/B01.md":       "# B01\n\n## Acceptance\n\n- [ ] AC-1: shipped\n",
		"milestones/M01.md": "---\nid: M01\ntitle: One\nstatus: active\n---\n\n# M01\n",
		"plans/M01-B01.md":  "# Plan\n",
	} {
		write(t, filepath.Join(dir, ".rota", name), text)
	}
	gittest.Run(t, dir, "add", ".rota")
	gittest.Run(t, dir, "commit", "-q", "-m", "seed the item")
}

func closeItem(t *testing.T, dir string) {
	t.Helper()
	finishProve(t, dir, "B01")
	runOKWith(t, workDeps(""), dir, 0, "plan", "rm", "M01-B01")
	runOKWith(t, workDeps(""), dir, 0, "item", "complete", "B01", "--commit", "HEAD", "--unmet-reason", "later")
	dirty := gittest.Run(t, dir, "status", "--porcelain", "-uall")
	for _, f := range []string{"BACKLOG.md", "counters.json", "bugs/B01.md", "milestones/M01.md", "plans/M01-B01.md"} {
		if !strings.Contains(dirty, ".rota/"+f) {
			t.Fatalf("the close did not write %s:\n%s", f, dirty)
		}
	}
}

func TestShipMergeAfterTheDocumentedCloseInAWorktree(t *testing.T) {
	for name, text := range map[string]string{
		"rota-work":  skillText(t, "rota-work/SKILL.md", "## Step 9", "\n## "),
		"rota-debug": skillText(t, "rota-debug/SKILL.md", "**File backend:** `rota item complete", "\n"),
	} {
		t.Run(name, func(t *testing.T) {
			root, branch, wt := cycleWorktree(t)
			seedCloseItem(t, wt)
			closeItem(t, wt)
			commitClose(t, wt, text)
			if o := trRunWith(t, workDeps(""), root, "merge: work", "ship", "merge", branch, "--body-file", "-"); o.code != 0 {
				t.Fatalf("ship merge: %+v\nleft in the worktree:\n%s", o, gittest.Run(t, wt, "status", "--porcelain", "-uall"))
			}
		})
	}
}

// The gate merges on the forge and fast-forwards the local base, so a close
// that is committed but not pushed leaves the next PR merged and unverified.
func TestGateAfterTheDocumentedRoundClose(t *testing.T) {
	dir := workerProject(t, `{"forge":{"provider":"github"},"ship":{"review":"none"},"test":{"full":["test -f feature.txt"]}}`)
	write(t, filepath.Join(dir, ".gitignore"), initproj.MergeGitignore("", false))
	gittest.Run(t, dir, "add", ".gitignore")
	seedCloseItem(t, dir)
	origin := filepath.Join(t.TempDir(), "origin.git")
	gittest.Run(t, dir, "init", "-q", "--bare", "-b", "main", origin)
	gittest.Run(t, dir, "remote", "add", "origin", origin)
	gittest.Run(t, dir, "push", "-q", "origin", "main")
	deps := useForge(t, &forge{answer: func(_ string, args []string) (string, string, int) {
		switch call := strings.Join(args, " "); {
		case strings.HasPrefix(call, "pr view "):
			return `{"headRefName":"rota-worker/w1","body":""}`, "", 0
		case strings.HasPrefix(call, "api user"):
			return `{"login":"rota-user"}`, "", 0
		case strings.Contains(call, "-X POST"):
			return `{"id":1}`, "", 0
		}
		return "[]", "", 0
	}})
	if code, out, errs := rotaInWith(t, deps, dir, "worker", "pool", "init", "--slots", "1", "--base", "main"); code != 0 {
		t.Fatalf("pool: %d %s %s", code, out, errs)
	}
	wt := filepath.Join(dir, ".worktrees", "w1")
	gittest.Commit(t, wt, "feature", "feature.txt", "feature\n")
	gittest.Run(t, wt, "push", "-q", "origin", "HEAD")
	if _, err := worker.UpdateSlot(dir, "w1", func(s *worker.Slot) { s.SetPR("https://github.com/o/r/pull/7") }); err != nil {
		t.Fatal(err)
	}
	f := &landedCommitForge{t: t, origin: origin, head: gittest.Run(t, wt, "rev-parse", "HEAD")}
	deps.WorkerEnv = func() worker.Env {
		return worker.Env{Forge: func(string, string, tracker.Settings) (worker.Forge, error) { return f, nil }}
	}

	closeItem(t, dir)
	text := skillText(t, "rota-orchestrate/merge-train-and-approval.md", "**Completing items.**", "\n")
	commitClose(t, dir, text)
	if strings.Contains(text, "push the base") {
		gittest.Run(t, dir, "push", "-q", "origin", "main")
	}
	code, out, errs := rotaInWith(t, deps, dir, "worker", "gate", "w1", "--base", "main", "--no-assign-check", "--json")
	if d := data(t, out); code != 0 || d["verdict"] != landing.GatePass {
		t.Fatalf("the next gate: exit %d\n%s%s", code, out, errs)
	}
}

func TestWindDownAfterTheDocumentedRoundClose(t *testing.T) {
	dir, _, _ := startedRound(t, `"true"`)
	write(t, filepath.Join(dir, ".gitignore"), initproj.MergeGitignore("", false))
	gittest.Run(t, dir, "add", ".gitignore", ".rota")
	seedCloseItem(t, dir)
	closeItem(t, dir)
	commitClose(t, dir, skillText(t, "rota-orchestrate/merge-train-and-approval.md", "**Completing items.**", "\n"))
	if code, out, errOut := windDown(t, dir); code != 0 {
		t.Fatalf("wind-down: exit %d\n%s%s\nleft uncommitted:\n%s", code, out, errOut, gittest.Run(t, dir, "status", "--porcelain"))
	}
}
