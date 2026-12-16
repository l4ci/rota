package cli

import (
	"context"
	"errors"
	"io"
	"path/filepath"
	"strings"
	"testing"

	"github.com/l4ci/rota/internal/fsio"
	"github.com/l4ci/rota/internal/gittest"
	"github.com/l4ci/rota/internal/proc"
	"github.com/l4ci/rota/internal/tracker"
	"github.com/l4ci/rota/internal/worker"
)

// spanForgeDeps answers `gh pr list` with prs, or fails it with exit 1 when
// prs is empty.
func spanForgeDeps(d *Deps, prs string) *Deps {
	d.TrackerOptions = []tracker.Option{tracker.WithExec(func(_ context.Context, cmd proc.Cmd) (proc.Result, error) {
		if len(cmd.Args) > 1 && cmd.Args[0] == "pr" && cmd.Args[1] == "list" {
			if prs == "" {
				return proc.Result{Stderr: "HTTP 500: server error", ExitCode: 1}, nil
			}
			return proc.Result{Stdout: prs}, nil
		}
		return proc.Result{Stdout: "[]"}, nil
	}, func(n string) (string, error) { return "/fake/" + n, nil })}
	return d
}

// A forge that cannot be read must not turn into a silent diff against main.
func TestReviewPackageWarnsWhenTheForgeCannotBeRead(t *testing.T) {
	plain, _ := reviewProject(t)
	write(t, filepath.Join(plain, ".rota", "config.json"), `{"forge":{"provider":"github"}}`)
	o := trRunWith(t, spanForgeDeps(testDeps(), ""), plain, "", "review", "package", "feat/x")
	if o.code != 0 {
		t.Fatalf("exit %d: %s", o.code, o.stderr)
	}
	if !strings.Contains(o.stderr, "warning") || !strings.Contains(o.stderr, "base") {
		t.Errorf("a forge error must show as a warning, got stderr %q", o.stderr)
	}
}

// ship finish reads the base of the branch's open PR, like review package.
func TestShipFinishReadsThePRBase(t *testing.T) {
	work := finishFixture(t, 2, false)
	gittest.Run(t, work, "branch", "m/01", "main")
	finishProve(t, work, "F71")
	prs := `[{"number":9,"title":"t","isCrossRepository":false,"headRefName":"rota/fin","baseRefName":"m/01","url":"u","body":""}]`
	data := finishRun(t, spanForgeDeps(finishDeps(""), prs), work, 0, "rota/fin")
	if data["base"] != "m/01" {
		t.Errorf("base = %v, want the PR's milestone branch m/01", data["base"])
	}
}

// A file added and deleted inside the span is not part of the diff.
func TestReviewPackageFilesMatchTheDiffAfterABaseMerge(t *testing.T) {
	plain := newRepo(t, t.TempDir(), "proj", "main")
	gittest.Run(t, plain, "checkout", "-q", "-b", "feat/y")
	since := gittest.Run(t, plain, "rev-parse", "HEAD")
	write(t, filepath.Join(plain, "keep.txt"), "k\n")
	write(t, filepath.Join(plain, "tmp.txt"), "t\n")
	gittest.Run(t, plain, "add", "keep.txt", "tmp.txt")
	gittest.Run(t, plain, "commit", "-q", "-m", "add both")
	gittest.Run(t, plain, "rm", "-q", "tmp.txt")
	gittest.Run(t, plain, "commit", "-q", "-m", "drop tmp")
	gittest.Run(t, plain, "checkout", "-q", "main")
	write(t, filepath.Join(plain, "base.txt"), "b\n")
	gittest.Run(t, plain, "add", "base.txt")
	gittest.Run(t, plain, "commit", "-q", "-m", "base moves")
	gittest.Run(t, plain, "checkout", "-q", "feat/y")
	gittest.Run(t, plain, "merge", "-q", "--no-edit", "main")
	o := trRun(t, plain, "", "review", "package", "feat/y", "--since", strings.TrimSpace(since), "--json")
	if o.code != 0 {
		t.Fatalf("exit %d: %s", o.code, o.stderr)
	}
	d, _ := envelope(t, o.stdout)["data"].(map[string]any)
	if d["files"] != float64(1) {
		t.Errorf("files = %v, want 1 (keep.txt; tmp.txt nets out)", d["files"])
	}
}

// An unreadable registry hides whether the branch is an open integration
// branch, so the span cannot cut at its fix boundary: fail like the sibling
// reads of the registry instead of reviewing the wider range. A missing
// registry stays a non-error with no boundary.
func TestIntegrationSinceRefusesAnUnreadableRegistry(t *testing.T) {
	plain, _ := reviewProject(t)
	d := testDeps()
	d.Getwd = func() (string, error) { return plain, nil }
	c := &Ctx{Deps: d, Stderr: io.Discard}
	if since, err := integrationSince(c, plain, "feat/x", "HEAD"); err != nil || since != "" {
		t.Fatalf("missing registry: since %q, err %v; want no boundary and no error", since, err)
	}
	write(t, worker.RegistryPath(plain), "{not json")
	if _, err := integrationSince(c, plain, "feat/x", "HEAD"); !errors.Is(err, fsio.ErrUnreadable) {
		t.Fatalf("err = %v, want an unreadable-registry error", err)
	}
}
