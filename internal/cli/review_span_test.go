package cli

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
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

const stalePR = `[{"number":9,"title":"t","headRefName":"feat/r","baseRefName":"main","url":"u","body":"","isCrossRepository":false}]`

// spanFiles runs the verbs that share the review span on branch and fails when
// one of them does not measure exactly want against base.
func spanFiles(t *testing.T, deps *Deps, repo, branch, base string, want []string) {
	t.Helper()
	run := func(args ...string) map[string]any {
		t.Helper()
		o := trRunWith(t, deps, repo, "", append(args, branch, "--json")...)
		if o.code != 0 {
			t.Fatalf("%v: exit %d %s", args, o.code, o.stderr)
		}
		return envelope(t, o.stdout)["data"].(map[string]any)
	}
	d := run("review", "scope")
	got := []string{}
	for _, f := range d["touchedFiles"].([]any) {
		got = append(got, f.(string))
	}
	if !reflect.DeepEqual(got, want) || d["base"] != base {
		t.Errorf("scope: base %v files %v, want %s %v", d["base"], got, base, want)
	}
	for _, verb := range [][]string{{"review", "depth"}, {"change", "classify"}} {
		if d := run(verb...); d["changedLines"] != float64(len(want)) || d["base"] != base {
			t.Errorf("%v: base %v changedLines %v, want %s %d", verb, d["base"], d["changedLines"], base, len(want))
		}
	}
	d = run("review", "package")
	body, err := os.ReadFile(d["path"].(string))
	if err != nil {
		t.Fatal(err)
	}
	if d["files"] != float64(len(want)) || !strings.HasPrefix(string(body), "# Review package: "+branch+" vs "+base+"\n") {
		t.Errorf("package: %v files, want %d against %s:\n%s", d["files"], len(want), base, body)
	}
}

// A branch that merged origin/main while local main lags carries none of the
// base's commits in its span, as at the gate; the reported base stays the name.
func TestReviewSpanStaleLocalBase(t *testing.T) {
	for name, prs := range map[string]string{"no PR": "[]", "open PR": stalePR} {
		t.Run(name, func(t *testing.T) {
			repo, _ := reviewStaleBase(t)
			write(t, filepath.Join(repo, ".rota", "config.json"), `{"forge": {"provider": "github"}}`)
			spanFiles(t, spanForgeDeps(testDeps(), prs), repo, "feat/r", "main", []string{"fix.txt", "own.txt"})

			// An explicit base is measured as given.
			o := trRunWith(t, spanForgeDeps(testDeps(), prs), repo, "", "change", "classify", "feat/r", "--base", "main", "--json")
			if d := envelope(t, o.stdout)["data"].(map[string]any); d["changedLines"] != float64(3) {
				t.Errorf("explicit base: %v", d)
			}
		})
	}
}

// Without a PR, landings not pushed yet belong to the base, not to the branch.
func TestReviewSpanUnpushedLocalBase(t *testing.T) {
	repo, _ := reviewStaleBase(t)
	write(t, filepath.Join(repo, ".rota", "config.json"), `{"forge": {"provider": "github"}}`)
	gittest.Run(t, repo, "checkout", "-q", "main")
	gittest.Run(t, repo, "merge", "-q", "--ff-only", "origin/main")
	write(t, filepath.Join(repo, "landed.txt"), "landed")
	gittest.Run(t, repo, "add", "landed.txt")
	gittest.Run(t, repo, "commit", "-q", "-m", "local landing")
	gittest.Run(t, repo, "checkout", "-q", "-b", "feat/s")
	write(t, filepath.Join(repo, "s.txt"), "s")
	gittest.Run(t, repo, "add", "s.txt")
	gittest.Run(t, repo, "commit", "-q", "-m", "own work")
	spanFiles(t, spanForgeDeps(testDeps(), "[]"), repo, "feat/s", "main", []string{"s.txt"})
}

// ship finish counts the open PR's files over the same span.
func TestShipFinishStaleLocalBase(t *testing.T) {
	repo, _ := reviewStaleBase(t)
	write(t, filepath.Join(repo, ".rota", "config.json"), `{"forge": {"provider": "github"}, "issues": {"source": "file"}}`)
	d := finishRun(t, spanForgeDeps(finishDeps(""), stalePR), repo, 0, "feat/r")
	if files := d["signals"].(map[string]any)["files"]; d["base"] != "main" || files != float64(2) {
		t.Errorf("finish: base %v files %v, want main 2", d["base"], files)
	}
}
