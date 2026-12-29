package cli

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/l4ci/rota/internal/gittest"
	"github.com/l4ci/rota/internal/rotatree"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"syscall"
	"testing"

	"github.com/l4ci/rota/internal/git"
	"github.com/l4ci/rota/internal/proc"
)

func TestReviewWorkspacePinnedAndCleanup(t *testing.T) {
	repo := newRepo(t, t.TempDir(), "repo", "main")
	d := testDeps()
	temp := t.TempDir()
	d.TempDir = func() string { return temp }
	write(t, filepath.Join(repo, "tracked.txt"), "pinned\n")
	gittest.Run(t, repo, "add", "tracked.txt")
	gittest.Run(t, repo, "commit", "-qm", "pinned")
	sha := gittest.Run(t, repo, "rev-parse", "HEAD")
	write(t, filepath.Join(repo, "tracked.txt"), "live dirty\n")
	before := gittest.Run(t, repo, "status", "--porcelain")
	o := trRunWith(t, d, repo, "", "review", "prepare", sha, "--json")
	if o.code != 0 {
		t.Fatalf("prepare must return a workspace: rc=%d %s %s", o.code, o.stdout, o.stderr)
	}
	data := envelope(t, o.stdout)["data"].(map[string]any)
	path := data["path"].(string)
	canonicalTemp, err := filepath.EvalSymlinks(temp)
	if err != nil || filepath.Dir(filepath.Dir(path)) != canonicalTemp {
		t.Fatalf("workspace %s is outside injected temp %s: %v", path, temp, err)
	}
	t.Cleanup(func() { os.RemoveAll(filepath.Dir(path)) })
	if data["head"] != sha {
		t.Fatalf("head=%v want %s", data["head"], sha)
	}
	if got, err := os.ReadFile(filepath.Join(path, "tracked.txt")); err != nil || string(got) != "pinned\n" {
		t.Fatalf("workspace content=%q err=%v", got, err)
	}
	if _, err := os.Stat(filepath.Join(path, ".review")); err != nil {
		t.Fatal(err)
	}
	o = trRunWith(t, d, repo, "", "review", "cleanup", path, "--json")
	if o.code != 0 {
		t.Fatalf("cleanup: %s %s", o.stdout, o.stderr)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("workspace survived: %v", err)
	}
	if got := gittest.Run(t, repo, "status", "--porcelain"); got != before {
		t.Fatalf("live status changed: %s -> %s", before, got)
	}
}

// Snapshot includes staged and unstaged bytes, HEAD, the index and registry.
func reviewLiveSnapshot(t *testing.T, repo string) []string {
	t.Helper()
	status := gittest.Run(t, repo, "status", "--porcelain")
	idx, err := os.ReadFile(filepath.Join(repo, ".git", "index"))
	if err != nil {
		t.Fatal(err)
	}
	content, err := os.ReadFile(filepath.Join(repo, "tracked.txt"))
	if err != nil {
		t.Fatal(err)
	}
	return []string{status, gittest.Run(t, repo, "rev-parse", "HEAD"), string(idx), gittest.Run(t, repo, "worktree", "list", "--porcelain"), string(content)}
}

func TestReviewWorkspaceFailuresPreserveLiveRepo(t *testing.T) {
	for _, mode := range []string{"missing", "archive", "extract", "setup", "cleanup", "extract-cleanup"} {
		t.Run(mode, func(t *testing.T) {
			temp := t.TempDir()
			repo := newRepo(t, t.TempDir(), "repo", "main")
			write(t, filepath.Join(repo, "tracked.txt"), "committed")
			if mode == "setup" {
				write(t, filepath.Join(repo, ".review", "existing"), "reserved")
			}
			gittest.Run(t, repo, "add", "tracked.txt")
			if mode == "setup" {
				gittest.Run(t, repo, "add", ".review")
			}
			gittest.Run(t, repo, "commit", "-qm", "content")
			write(t, filepath.Join(repo, "tracked.txt"), "staged")
			gittest.Run(t, repo, "add", "tracked.txt")
			write(t, filepath.Join(repo, "tracked.txt"), "unstaged")
			write(t, filepath.Join(repo, "untracked"), "keep")
			before := reviewLiveSnapshot(t, repo)
			deps := testDeps()
			deps.TempDir = func() string { return temp }
			ref := "HEAD"
			if mode == "missing" {
				ref = "does-not-exist"
			}
			if mode == "archive" {
				realGit := deps.Git
				deps.Git = func(ctx context.Context, dir string, args ...string) (git.Result, error) {
					if args[0] == "archive" {
						return git.Result{ExitCode: 7, Stderr: "archive failed"}, nil
					}
					return realGit(ctx, dir, args...)
				}
			}
			extracted := false
			if strings.HasPrefix(mode, "extract") {
				deps.Proc = func(ctx context.Context, cmd proc.Cmd) (proc.Result, error) {
					if cmd.Name != "tar" {
						t.Fatalf("unexpected process: %+v", cmd)
					}
					extracted = true
					write(t, filepath.Join(cmd.Args[3], "partial"), "partial extraction")
					return proc.Result{ExitCode: 2, Stderr: "extraction failed"}, nil
				}
			}
			if mode == "extract-cleanup" {
				deps.ReviewRemoveAll = func(string) error { return errors.New("preparation cleanup denied") }
			}
			o := trRunWith(t, deps, repo, "", "review", "prepare", ref, "--json")
			if mode == "cleanup" {
				if o.code != 0 {
					t.Fatalf("prepare: %s", o.stdout)
				}
				path := envelope(t, o.stdout)["data"].(map[string]any)["path"].(string)
				deps.ReviewRemoveAll = func(string) error { return errors.New("removal denied") }
				o = trRunWith(t, deps, repo, "", "review", "cleanup", path, "--json")
				if _, err := os.Stat(path); err != nil {
					t.Fatalf("failed cleanup removed workspace: %v", err)
				}
				if !strings.Contains(o.stdout, "removal denied") {
					t.Fatalf("missing cleanup failure: %s", o.stdout)
				}
			}
			if o.code == 0 {
				t.Fatalf("%s failure returned launchable success: %s", mode, o.stdout)
			}
			if strings.HasPrefix(mode, "extract") && !extracted {
				t.Fatal("extraction failure never exercised")
			}
			if mode == "extract-cleanup" {
				if !strings.Contains(o.stdout, "preparation cleanup denied") || !strings.Contains(o.stdout, "cleanup failed for") {
					t.Fatalf("cleanup failure hidden: %s", o.stdout)
				}
			} else if mode != "cleanup" {
				entries, err := os.ReadDir(temp)
				if err != nil || len(entries) != 0 {
					t.Fatalf("failed preparation leaked: %v %v", entries, err)
				}
			}
			if got := reviewLiveSnapshot(t, repo); !reflect.DeepEqual(got, before) {
				t.Fatalf("live repository changed: before %q after %q", before, got)
			}
		})
	}
}

func TestReviewWorkspaceCleanupScope(t *testing.T) {
	temp := t.TempDir()
	d := testDeps()
	d.TempDir = func() string { return temp }
	repo := newRepo(t, t.TempDir(), "repo", "main")
	write(t, filepath.Join(repo, "keep"), "live")
	o := trRunWith(t, d, repo, "", "review", "cleanup", repo, "--json")
	if o.code != 4 {
		t.Fatalf("cleanup accepted live repository: %s", o.stdout)
	}
	o = trRunWith(t, d, repo, "", "review", "prepare", "HEAD", "--json")
	if o.code != 0 {
		t.Fatalf("prepare: %s", o.stdout)
	}
	path := envelope(t, o.stdout)["data"].(map[string]any)["path"].(string)
	// An agent may replace the tree with a symlink. Cleanup refuses it, leaves
	// the target alone, and also leaves a separately prepared workspace alone.
	other := trRunWith(t, d, repo, "", "review", "prepare", "HEAD", "--json")
	if other.code != 0 {
		t.Fatalf("second prepare: %s", other.stdout)
	}
	otherPath := envelope(t, other.stdout)["data"].(map[string]any)["path"].(string)
	if err := os.RemoveAll(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(repo, path); err != nil {
		t.Fatal(err)
	}
	o = trRunWith(t, d, repo, "", "review", "cleanup", path, "--json")
	if o.code != 4 {
		t.Fatalf("symlinked tree accepted: %s", o.stdout)
	}
	if got, err := os.ReadFile(filepath.Join(repo, "keep")); err != nil || string(got) != "live" {
		t.Fatalf("live target changed: %q %v", got, err)
	}
	if _, err := os.Stat(otherPath); err != nil {
		t.Fatalf("other workspace removed: %v", err)
	}
}

func TestReviewWorkspaceCleanupSymlinkedAncestor(t *testing.T) {
	temp := t.TempDir()
	link := filepath.Join(t.TempDir(), "var")
	if err := os.Symlink(temp, link); err != nil {
		t.Fatal(err)
	}
	d := testDeps()
	d.TempDir = func() string { return temp }
	repo := newRepo(t, t.TempDir(), "repo", "main")
	prepare := func() string {
		o := trRunWith(t, d, repo, "", "review", "prepare", "HEAD", "--json")
		if o.code != 0 {
			t.Fatalf("prepare: %s", o.stdout)
		}
		return envelope(t, o.stdout)["data"].(map[string]any)["path"].(string)
	}
	path := prepare()
	via := filepath.Join(link, filepath.Base(filepath.Dir(path)), "tree")
	o := trRunWith(t, d, repo, "", "review", "cleanup", via, "--json")
	if o.code != 0 {
		t.Fatalf("cleanup via symlinked ancestor: %s", o.stdout)
	}
	if got := envelope(t, o.stdout)["data"].(map[string]any)["path"]; got != path {
		t.Fatalf("reported %v, want canonical %s", got, path)
	}
	if _, err := os.Stat(filepath.Dir(path)); !os.IsNotExist(err) {
		t.Fatalf("workspace not removed: %v", err)
	}

	// A symlinked rota-review-* dir stays refused, even through a symlinked ancestor.
	path = prepare()
	root := filepath.Dir(path)
	moved := filepath.Join(t.TempDir(), "real")
	if err := os.Rename(root, moved); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(moved, root); err != nil {
		t.Fatal(err)
	}
	via = filepath.Join(link, filepath.Base(root), "tree")
	if o = trRunWith(t, d, repo, "", "review", "cleanup", via, "--json"); o.code != 4 {
		t.Fatalf("symlinked workspace dir accepted: %s", o.stdout)
	}
	if _, err := os.Stat(moved); err != nil {
		t.Fatalf("target removed: %v", err)
	}
}

func TestReviewWorkspaceCleanupSymlinkedTree(t *testing.T) {
	temp := t.TempDir()
	d := testDeps()
	d.TempDir = func() string { return temp }
	repo := newRepo(t, t.TempDir(), "repo", "main")
	write(t, filepath.Join(repo, "keep"), "live")
	o := trRunWith(t, d, repo, "", "review", "prepare", "HEAD", "--json")
	if o.code != 0 {
		t.Fatalf("prepare: %s", o.stdout)
	}
	path := envelope(t, o.stdout)["data"].(map[string]any)["path"].(string)
	if err := os.RemoveAll(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(repo, path); err != nil {
		t.Fatal(err)
	}
	if o = trRunWith(t, d, repo, "", "review", "cleanup", path, "--json"); o.code != 4 {
		t.Fatalf("symlinked tree accepted: %s", o.stdout)
	}
	if _, err := os.Lstat(filepath.Dir(path)); err != nil {
		t.Fatalf("workspace removed: %v", err)
	}
	if got, err := os.ReadFile(filepath.Join(repo, "keep")); err != nil || string(got) != "live" {
		t.Fatalf("live target changed: %q %v", got, err)
	}
}

func TestReviewWorkspaceRoundScratchExactBranch(t *testing.T) {
	repo := newRepo(t, t.TempDir(), "repo", "main")
	sha := gittest.Run(t, repo, "rev-parse", "HEAD")
	gittest.Run(t, repo, "branch", "ben/12")
	gittest.Run(t, repo, "branch", "dana/13")
	write(t, filepath.Join(repo, ".rota", "workers.json"), `{"prs":[{"issue":"12","branch":"ben/12","pr":"https://github.com/o/r/pull/12","from":"ben","attempt":"a","round":1},{"issue":"13","branch":"dana/13","pr":"https://github.com/o/r/pull/13","from":"dana","attempt":"b","round":1}]}`)
	d := testDeps()
	temp := t.TempDir()
	d.TempDir = func() string { return temp }
	for _, branch := range []string{"", "ben/12", "dana/13"} {
		args := []string{"review", "prepare", sha, "--json"}
		if branch != "" {
			args = append(args, "--branch", branch)
		}
		out := trRunWith(t, d, repo, "", args...)
		if out.code != 0 {
			t.Fatalf("prepare: %s %s", out.stdout, out.stderr)
		}
		data := envelope(t, out.stdout)["data"].(map[string]any)
		dir := filepath.Dir(data["path"].(string))
		t.Cleanup(func() { os.RemoveAll(dir) })
		b, err := os.ReadFile(filepath.Join(dir, rotatree.ScratchMarker))
		if branch == "" {
			if !os.IsNotExist(err) {
				t.Fatalf("SHA-only attribution: %s %v", b, err)
			}
			continue
		}
		var record rotatree.ScratchRecord
		if err != nil {
			t.Fatal(err)
		}
		if err = json.Unmarshal(b, &record); err != nil {
			t.Fatal(err)
		}
		if len(record.Owners) != 1 || record.Owners[0].Branch != branch || record.Owners[0].Head != sha {
			t.Fatalf("wrong owner: %+v", record)
		}
	}
	write(t, filepath.Join(repo, "advance"), "advance")
	gittest.Run(t, repo, "add", "advance")
	gittest.Run(t, repo, "commit", "-qm", "advance")
	gittest.Run(t, repo, "branch", "-f", "ben/12", "HEAD")
	out := trRunWith(t, d, repo, "", "review", "prepare", sha, "--branch", "ben/12", "--json")
	if out.code == 0 || !strings.Contains(out.stderr+out.stdout, "does not match prepared head") {
		t.Fatalf("accepted changed branch head: %s %s", out.stdout, out.stderr)
	}

}

func TestReviewWorkspaceFailedMarkRemovesWorkspace(t *testing.T) {
	repo := newRepo(t, t.TempDir(), "repo", "main")
	sha := gittest.Run(t, repo, "rev-parse", "HEAD")
	gittest.Run(t, repo, "branch", "ben/12")
	write(t, filepath.Join(repo, ".rota", "workers.json"), `{"prs":[{"issue":"12","branch":"ben/12","pr":"https://github.com/o/r/pull/12","from":"ben","attempt":"a","round":1}]}`)
	d := testDeps()
	temp := t.TempDir()
	d.TempDir = func() string { return temp }
	// The new dir comes out 0600, so marking refuses it as not private.
	old := syscall.Umask(0o100)
	defer syscall.Umask(old)
	out := trRunWith(t, d, repo, "", "review", "prepare", sha, "--branch", "ben/12", "--json")
	if out.code == 0 || !strings.Contains(out.stdout+out.stderr, "record scratch ownership") {
		t.Fatalf("prepare must fail: %d %s %s", out.code, out.stdout, out.stderr)
	}
	if left, err := filepath.Glob(filepath.Join(repo, ".rota", "tmp", "rota-review-*")); err != nil || len(left) != 0 {
		t.Fatalf("workspace left behind: %v %v", left, err)
	}
}
