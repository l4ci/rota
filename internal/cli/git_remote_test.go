package cli

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/l4ci/rota/internal/gittest"
	"github.com/l4ci/rota/internal/worker"
)

// remoteProject is a repo whose only remote is "upstream" (git.remote set to
// it), with feat/x one commit ahead of main on that remote.
func remoteProject(t *testing.T) string {
	t.Helper()
	root := tierProject(t, `{"git":{"remote":"upstream"}}`)
	bare := filepath.Join(t.TempDir(), "upstream.git")
	gittest.Run(t, root, "init", "-q", "--bare", bare)
	gittest.Run(t, root, "remote", "add", "upstream", bare)
	gittest.Run(t, root, "checkout", "-q", "-b", "feat/x")
	write(t, filepath.Join(root, "up.txt"), "u")
	gittest.Run(t, root, "add", "up.txt")
	gittest.Run(t, root, "commit", "-q", "-m", "upstream work")
	gittest.Run(t, root, "update-ref", "refs/remotes/upstream/main", "HEAD")
	write(t, filepath.Join(root, "mine.txt"), "m")
	gittest.Run(t, root, "add", "mine.txt")
	gittest.Run(t, root, "commit", "-q", "-m", "mine")
	return root
}

// AC-1/AC-4: {files} follows git.remote, so a lagging local main does not
// inflate the list when the remote is not named origin.
func TestExpandFilesUsesConfiguredRemote(t *testing.T) {
	root := remoteProject(t)
	got, err := expandFiles(expandCtx(), root, "", []string{"t {files}"})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || strings.Contains(got[0], "up.txt") || !strings.Contains(got[0], "mine.txt") {
		t.Errorf("files: %q, want only the branch changes", got)
	}
}

// AC-2/AC-4: the pushed-head guard compares with the configured remote and
// names it in the refusal.
func TestReviewPackagePushedHeadUsesConfiguredRemote(t *testing.T) {
	root := remoteProject(t)
	gittest.Run(t, root, "push", "-q", "upstream", "feat/x")
	write(t, filepath.Join(root, "later.txt"), "l")
	gittest.Run(t, root, "add", "later.txt")
	gittest.Run(t, root, "commit", "-q", "-m", "unpushed")
	o := trRun(t, root, "", "review", "package", "feat/x")
	if o.code != 3 || !strings.Contains(o.stderr, "upstream/feat/x") {
		t.Fatalf("unpushed head: exit %d, want 3 naming upstream/feat/x\n%s", o.code, o.stderr)
	}
	gittest.Run(t, root, "push", "-q", "upstream", "feat/x")
	if o := trRun(t, root, "", "review", "package", "feat/x"); o.code != 0 {
		t.Fatalf("pushed head: exit %d %s", o.code, o.stderr)
	}
}

// AC-3: a branch that exists only on the configured remote resolves to it.
func TestRemoteOnlyArgUsesConfiguredRemote(t *testing.T) {
	root := remoteProject(t)
	gittest.Run(t, root, "update-ref", "refs/remotes/upstream/integration/r1", "HEAD")
	c := expandCtx()
	d := testDeps()
	d.Getwd = func() (string, error) { return root, nil }
	c.Deps = d
	got, err := remoteOnlyArg(c, []string{"integration/r1"})
	if err != nil || len(got) != 1 || got[0] != "upstream/integration/r1" {
		t.Errorf("got %q, %v", got, err)
	}
}

// AC-3: the gate fingerprint reads the branch head on the configured remote.
func TestTargetHeadReadsConfiguredRemote(t *testing.T) {
	root := remoteProject(t)
	gittest.Run(t, root, "update-ref", "refs/remotes/upstream/only", "HEAD")
	sha := strings.TrimSpace(gittest.Run(t, root, "rev-parse", "HEAD"))
	if got := targetHead(expandCtx(), root, worker.GateTarget{Branch: "only"}); got != sha+"," {
		t.Errorf("head %q, want %q", got, sha+",")
	}
}

// AC-3/AC-4: verdict add --sha binds a bare local branch to the head on the
// configured remote: a stale or unpushed sha is refused naming upstream, and
// the pushed head is accepted, with no origin remote at all.
func TestVerdictAddShaUsesConfiguredRemote(t *testing.T) {
	root := remoteProject(t)
	pushed := strings.TrimSpace(gittest.Run(t, root, "rev-parse", "HEAD"))
	gittest.Run(t, root, "push", "-q", "upstream", "feat/x")
	write(t, filepath.Join(root, "later.txt"), "l")
	gittest.Run(t, root, "add", "later.txt")
	gittest.Run(t, root, "commit", "-q", "-m", "unpushed")
	unpushed := strings.TrimSpace(gittest.Run(t, root, "rev-parse", "HEAD"))
	add := func(sha string) trOut {
		return trRun(t, root, "", "verdict", "add", "feat/x", "--kind", "review-spec", "--verdict", "PASS", "--sha", sha)
	}
	if o := add(unpushed); o.code == 0 || !strings.Contains(o.stderr, "upstream/feat/x") {
		t.Fatalf("unpushed sha: exit %d, want a refusal naming upstream/feat/x\n%s", o.code, o.stderr)
	}
	if o := add(pushed); o.code != 0 {
		t.Fatalf("pushed sha: exit %d %s", o.code, o.stderr)
	}
}
