package git

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/l4ci/rota/internal/gittest"
)

func TestRunMapsExitCodeToResult(t *testing.T) {
	dir := gittest.NewRepo(t, "main")
	res, err := Repo{Dir: dir}.Run(context.Background(), "rev-parse", "--verify", "-q", "nope")
	if err != nil || res.ExitCode == 0 {
		t.Fatalf("got %+v, %v; want non-zero Result and nil error", res, err)
	}
	res, err = Repo{Dir: dir}.Run(context.Background(), "rev-parse", "--git-dir")
	if err != nil || res.ExitCode != 0 || strings.TrimSpace(res.Stdout) != ".git" {
		t.Fatalf("got %+v, %v", res, err)
	}
}

func TestRunNoGit(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	if _, err := (Repo{}).Run(context.Background(), "--version"); !errors.Is(err, ErrNoGit) {
		t.Fatalf("err = %v, want ErrNoGit", err)
	}
}

func TestRunContextCancel(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := (Repo{}).Run(ctx, "--version"); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
}

func TestRunTimeout(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Nanosecond)
	defer cancel()
	time.Sleep(time.Millisecond)
	if _, err := (Repo{}).Run(ctx, "--version"); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v, want DeadlineExceeded", err)
	}
}

func TestRunForcesCLocale(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("LC_ALL", "de_DE.UTF-8")
	res, err := Repo{Dir: dir}.Run(context.Background(), "status")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(res.Stderr, "not a git repository") {
		t.Fatalf("stderr = %q, want English message", res.Stderr)
	}
}

func TestIsBranchName(t *testing.T) {
	r := Repo{Dir: gittest.NewRepo(t, "main")}
	gittest.Run(t, r.Dir, "checkout", "-q", "-b", "other") // gives @{-1} a branch to expand to
	for name, want := range map[string]bool{"rota/7-x": true, "": false, "-f": false, "@{-1}": false, "a*": false, "a b": false} {
		if ok, err := r.IsBranchName(context.Background(), name); err != nil || ok != want {
			t.Errorf("IsBranchName(%q) = %v, %v; want %v", name, ok, err, want)
		}
	}
}

func TestQueries(t *testing.T) {
	ctx := context.Background()
	dir := gittest.NewRepo(t, "main")
	r := Repo{Dir: dir}

	if got, ok, err := CommonDirVia(ctx, Exec, r.Dir); err != nil || !ok || got != filepath.Join(dir, ".git") {
		t.Fatalf("CommonDir = %q, %v, %v", got, ok, err)
	}
	if got, ok, err := r.Toplevel(ctx); err != nil || !ok || got != dir {
		t.Fatalf("Toplevel = %q, %v, %v", got, ok, err)
	}
	if got, ok, err := r.ShortHead(ctx); err != nil || !ok || len(got) < 4 {
		t.Fatalf("ShortHead = %q, %v, %v", got, ok, err)
	}
	if got, ok, err := r.LastCommitDate(ctx, "seed"); err != nil || !ok || len(got) != len("2006-01-02") {
		t.Fatalf("LastCommitDate = %q, %v, %v", got, ok, err)
	}
	if _, ok, _ := r.LastCommitDate(ctx, "missing.txt"); ok {
		t.Fatal("LastCommitDate of an untracked path should not be ok")
	}
	gittest.Run(t, dir, "branch", "spike/x")
	gittest.Run(t, dir, "branch", "spike/y")
	refs, ok, err := r.ForEachRef(ctx, "refs/heads/spike/")
	if err != nil || !ok || strings.Join(refs, ",") != "spike/x,spike/y" {
		t.Fatalf("ForEachRef = %v, %v, %v", refs, ok, err)
	}
}

func TestCommonDirOfLinkedWorktree(t *testing.T) {
	dir := gittest.NewRepo(t, "main")
	wt := filepath.Join(t.TempDir(), "wt")
	gittest.Run(t, dir, "worktree", "add", "-q", "-b", "side", wt)
	got, ok, err := CommonDirVia(context.Background(), Exec, wt)
	if err != nil || !ok || got != filepath.Join(dir, ".git") {
		t.Fatalf("CommonDir = %q, %v, %v; want %s", got, ok, err, filepath.Join(dir, ".git"))
	}
}

func TestQueriesOutsideRepo(t *testing.T) {
	ctx := context.Background()
	r := Repo{Dir: t.TempDir()}
	if _, ok, err := CommonDirVia(ctx, Exec, r.Dir); ok || err != nil {
		t.Fatalf("CommonDir ok=%v err=%v", ok, err)
	}
	if _, ok, err := r.ShortHead(ctx); ok || err != nil {
		t.Fatalf("ShortHead ok=%v err=%v", ok, err)
	}
}

func TestIsMergeConflict(t *testing.T) {
	for out, want := range map[string]bool{
		"CONFLICT (content): Merge conflict in work.txt": true,
		"Automatic merge failed; fix conflicts":          true,
		"fatal: unable to auto-detect email address":     false,
		"": false,
	} {
		if got := IsMergeConflict(out); got != want {
			t.Errorf("IsMergeConflict(%q) = %v", out, got)
		}
	}
}

func TestOutputAndCheck(t *testing.T) {
	ctx := context.Background()
	dir := gittest.NewRepo(t, "main")
	r := Repo{Dir: dir}

	if got, ok, err := r.Output(ctx, "log", "-1", "--format=%s"); err != nil || !ok || got != "first" {
		t.Fatalf("Output = %q, %v, %v", got, ok, err)
	}
	if got, ok, err := r.Output(ctx, "log", "-1", "--format=%s", "nope"); err != nil || ok || got != "" {
		t.Fatalf("Output of a failing call = %q, %v, %v; want empty, !ok, nil", got, ok, err)
	}

	if err := r.Check(ctx, "rev-parse", "--git-dir"); err != nil {
		t.Fatalf("Check of a good call = %v", err)
	}
	err := r.Check(ctx, "rev-parse", "--verify", "refs/heads/nope")
	if err == nil || strings.TrimSpace(err.Error()) == "" {
		t.Fatalf("Check of a failing call = %v; want git's stderr", err)
	}
	if err := (Repo{Dir: dir, Runner: func(context.Context, string, ...string) (Result, error) {
		return Result{ExitCode: 3}, nil
	}}).Check(ctx, "status"); err == nil || !strings.Contains(err.Error(), "git status: exit status 3") {
		t.Fatalf("Check with empty stderr = %v", err)
	}
}

func TestDirtyPathsNamesUnusualFilesVerbatim(t *testing.T) {
	ctx := context.Background()
	dir := gittest.NewRepo(t, "main")
	r := Repo{Dir: dir}

	if got, ok, err := r.DirtyPaths(ctx); err != nil || !ok || len(got) != 0 {
		t.Fatalf("clean tree: DirtyPaths = %v, %v, %v", got, ok, err)
	}

	names := []string{"with space.txt", "café.txt", "plain.txt"}
	for _, n := range names {
		if err := os.WriteFile(filepath.Join(dir, n), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	got, ok, err := r.DirtyPaths(ctx)
	if err != nil || !ok {
		t.Fatalf("DirtyPaths = %v, %v, %v", got, ok, err)
	}
	slices.Sort(got)
	want := slices.Clone(names)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Errorf("DirtyPaths = %q, want %q", got, want)
	}

	// A rename reports its destination only, not "old -> new".
	gittest.Run(t, dir, "add", "--", "with space.txt")
	gittest.Run(t, dir, "commit", "-q", "-m", "add")
	gittest.Run(t, dir, "mv", "with space.txt", "moved é.txt")
	got, ok, err = r.DirtyPaths(ctx)
	if err != nil || !ok || !slices.Contains(got, "moved é.txt") || slices.Contains(got, "with space.txt") {
		t.Errorf("rename: DirtyPaths = %q, %v, %v", got, ok, err)
	}
}

func TestDirtyPathsOutsideRepo(t *testing.T) {
	if got, ok, _ := (Repo{Dir: t.TempDir()}).DirtyPaths(context.Background()); ok || got != nil {
		t.Errorf("outside a repo: DirtyPaths = %v, %v, want nil, false", got, ok)
	}
}
