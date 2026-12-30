package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/l4ci/rota/internal/gittest"
)

// knWorktree is a fixture project committed in git, plus a linked worktree of
// it. sub places the project below the repository top.
func knWorktree(t *testing.T, sub string) (main, wt string) {
	t.Helper()
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	repo := filepath.Join(base, "main")
	knWrite(t, filepath.Join(repo, sub, ".rota", "KNOWLEDGE.md"), knFixtureKnowledge)
	knWrite(t, filepath.Join(repo, sub, ".rota", "knowledge-tier.json"), knFixtureTier)
	knWrite(t, filepath.Join(repo, ".gitignore"), "knowledge-hits.jsonl*\n*.lock\n")
	gittest.Run(t, repo, "init", "-q", "-b", "main")
	gittest.Run(t, repo, "add", ".")
	gittest.Run(t, repo, "commit", "-q", "-m", "i")
	linked := filepath.Join(base, "wt")
	gittest.Run(t, repo, "worktree", "add", "-q", "-b", "w", linked)
	return filepath.Join(repo, sub), filepath.Join(linked, sub)
}

func knOK(t *testing.T, dir string, args ...string) string {
	t.Helper()
	got := knNew(t, dir, "", args...)
	if got.rc != 0 {
		t.Fatalf("%v = %+v", args, got)
	}
	return got.stdout
}

// A worker's hit must reach the buffer the main checkout folds: the worktree's
// own .rota/ goes away with it.
func TestKnowledgeWorktreeHitFoldsInMainCheckout(t *testing.T) {
	for _, sub := range []string{"", "nested/app"} {
		t.Run("project at "+sub, func(t *testing.T) {
			main, wt := knWorktree(t, sub)
			if sub != "" {
				// The repository top is another project: its buffer is not ours.
				top := strings.TrimSuffix(main, string(filepath.Separator)+filepath.FromSlash(sub))
				knWrite(t, filepath.Join(top, ".rota", "KNOWLEDGE.md"), "# Other\n")
			}
			knOK(t, wt, "knowledge", "hit", "--topic", "Architecture", "--title", "Beta rule")
			if got := knOK(t, wt, "knowledge", "tier", "get", "--topic", "Architecture", "--title", "Beta rule"); !strings.Contains(got, "hits=2") {
				t.Errorf("worktree read misses the shared hit: %q", got)
			}
			if got := knOK(t, main, "knowledge", "tier", "fold"); !strings.Contains(got, "folded 1 hit(s)") {
				t.Errorf("main fold = %q, want the worktree's hit", got)
			}
			if out := gittest.Run(t, wt, "status", "--porcelain"); strings.TrimSpace(out) != "" {
				t.Errorf("hit dirtied the worktree: %q", out)
			}
		})
	}
}

// The shared hits outlive a demotion made in a worktree and would promote the
// bullet again at the next read, so it is refused while they are buffered.
func TestKnowledgeWorktreeDemotionRefusedWhileHitsAreBuffered(t *testing.T) {
	main, wt := knWorktree(t, "")
	set := func(title, tier string) knOut {
		return knNew(t, wt, "", "--json", "knowledge", "tier", "set", "--topic", "Architecture", "--title", title, "--tier", tier)
	}
	for range 3 {
		knOK(t, main, "knowledge", "hit", "--topic", "Architecture", "--title", "Beta rule")
	}
	sidecar := filepath.Join(wt, ".rota", "knowledge-tier.json")
	before, err := os.ReadFile(sidecar)
	if err != nil {
		t.Fatal(err)
	}
	got := set("beta rule", "provisional")
	if got.rc != ExitRefused || !strings.Contains(got.stdout, `"blockedBy": "worktree"`) || !strings.Contains(got.stdout+got.stderr, main) {
		t.Errorf("demotion = %+v, want a refusal naming %s", got, main)
	}
	if after, err := os.ReadFile(sidecar); err != nil || string(after) != string(before) {
		t.Errorf("refused set wrote the sidecar: %s (%v)", after, err)
	}
	// Another bullet has no buffered hits, and no hit undoes the other tiers.
	if got := set("Alpha rule", "provisional"); got.rc != 0 {
		t.Errorf("demotion without buffered hits = %+v", got)
	}
	if got := set("Beta rule", "deprecated"); got.rc != 0 {
		t.Errorf("deprecate = %+v", got)
	}
	if got := knOK(t, wt, "knowledge", "tier", "get", "--topic", "Architecture", "--title", "Beta rule"); !strings.Contains(got, "deprecated") {
		t.Errorf("deprecated bullet reads %q", got)
	}
}

// A worktree can hit a bullet main does not have yet: main's fold drops it and
// says so, rather than track a title no bullet holds.
func TestKnowledgeFoldReportsDroppedHits(t *testing.T) {
	main, wt := knWorktree(t, "")
	body := bodyFile(t, "only on the branch")
	knOK(t, wt, "knowledge", "add", "--topic", "Build", "--title", "Branch tip", "--body-file", body)
	knOK(t, wt, "knowledge", "hit", "--topic", "Build", "--title", "Branch tip")
	if got := knOK(t, main, "knowledge", "tier", "fold"); got != "folded no hits; dropped 1 hit(s) whose bullet no longer exists\n" {
		t.Errorf("fold = %q", got)
	}
	knOK(t, wt, "knowledge", "hit", "--topic", "Build", "--title", "Branch tip")
	if got := knOK(t, main, "--json", "knowledge", "tier", "fold"); !strings.Contains(got, `"hits": 0`) || !strings.Contains(got, `"changed": false`) || !strings.Contains(got, `"dropped": 1`) {
		t.Errorf("json fold = %q", got)
	}
	if got := knOK(t, main, "knowledge", "tier", "list"); strings.Contains(got, "Branch tip") {
		t.Errorf("tier list tracks a missing bullet: %q", got)
	}
}

// A fold in a worktree would move everyone's hits into a branch's sidecar.
func TestKnowledgeWorktreeLeavesTheSharedBuffer(t *testing.T) {
	main, wt := knWorktree(t, "")
	hit := func(title string) { knOK(t, main, "knowledge", "hit", "--topic", "Architecture", "--title", title) }
	hit("Alpha rule")
	hit("Beta rule")
	hit("Old rule")
	hp := filepath.Join(main, ".rota", "knowledge-hits.jsonl")
	before, err := os.ReadFile(hp)
	if err != nil {
		t.Fatal(err)
	}
	got := knNew(t, wt, "", "--json", "knowledge", "tier", "fold")
	if got.rc != ExitRefused || !strings.Contains(got.stdout, `"blockedBy": "worktree"`) || !strings.Contains(got.stdout+got.stderr, main) {
		t.Errorf("fold in a worktree = %+v, want a refusal naming %s", got, main)
	}
	knOK(t, wt, "knowledge", "rm", "--topic", "Architecture", "--title", "Beta rule")
	knOK(t, wt, "knowledge", "replace", "--topic", "Architecture", "--old", "**Alpha rule**", "--new", "**Alpha law**")
	knOK(t, wt, "knowledge", "rename-topic", "--from", "Architecture", "--to", "Build", "--title", "Old rule")
	knOK(t, wt, "knowledge", "tier", "set", "--topic", "Build", "--title", "Old rule", "--tier", "confirmed")
	after, err := os.ReadFile(hp)
	if err != nil || string(after) != string(before) {
		t.Fatalf("shared buffer = %q (%v), want it untouched: %q", after, err, before)
	}
	if got := knOK(t, main, "knowledge", "tier", "fold"); !strings.Contains(got, "folded 3 hit(s)") {
		t.Errorf("main fold = %q", got)
	}
}
