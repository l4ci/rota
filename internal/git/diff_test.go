package git

import (
	"context"
	"errors"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"

	"github.com/l4ci/rota/internal/gittest"
	"github.com/l4ci/rota/internal/pathglob"
)

func branchWithChanges(t *testing.T) string {
	t.Helper()
	dir := gittest.NewRepo(t, "main")
	gittest.Run(t, dir, "checkout", "-q", "-b", "feat")
	writeFile(t, dir, "b.txt", "1\n2\n3\n")
	gittest.Run(t, dir, "add", "b.txt")
	gittest.Run(t, dir, "commit", "-q", "-m", "add b")
	return dir
}

func writeFile(t *testing.T, dir, name, content string) {
	t.Helper()
	gittest.Write(t, dir, name, content)
}

func TestChangedPathsAndLines(t *testing.T) {
	dir := branchWithChanges(t)
	ctx := context.Background()
	repo := Repo{Dir: dir}
	paths, err := ChangedPaths(ctx, Exec, dir, "main...feat")
	if err != nil || !reflect.DeepEqual(paths, []string{"b.txt"}) {
		t.Fatalf("paths = %v, %v", paths, err)
	}
	n, err := repo.ChangedLines(ctx, "main...feat")
	if err != nil || n != 3 {
		t.Fatalf("lines = %d, %v; want 3", n, err)
	}
	if _, err := ChangedPaths(ctx, Exec, dir, "nope...feat"); err == nil {
		t.Fatal("bad span: want error")
	}
	if _, err := repo.ChangedLines(ctx, "nope...feat"); err == nil {
		t.Fatal("bad span: want error")
	}
}

func TestChangedLinesIgnoresDiffConfig(t *testing.T) {
	dir := gittest.NewRepo(t, "main")
	gittest.Run(t, dir, "checkout", "-q", "-b", "feat")
	gittest.Run(t, dir, "mv", "seed", "renamed.txt")
	writeFile(t, dir, "outside.txt", "1\n2\n3\n")
	writeFile(t, dir, "sub/added.txt", "1\n2\n")
	gittest.Run(t, dir, "add", "renamed.txt", "outside.txt", "sub/added.txt")
	gittest.Run(t, dir, "commit", "-q", "-m", "rename and add files")

	check := func(t *testing.T) {
		t.Helper()
		for _, cwd := range []string{dir, filepath.Join(dir, "sub")} {
			// The one-line move is a deletion plus an addition (2),
			// alongside three root lines and two subdirectory lines.
			got, counted, err := ChangedLinesCounted(context.Background(), Exec, cwd, "main...feat")
			if err != nil || got != 7 || !counted {
				t.Errorf("cwd=%s: lines=%d, counted=%v, err=%v; want 7, true, nil", cwd, got, counted, err)
			}
			if got, err := (Repo{Dir: cwd}).ChangedLines(context.Background(), "main...feat"); err != nil || got != 7 {
				t.Errorf("cwd=%s: ChangedLines=%d, err=%v; want 7, nil", cwd, got, err)
			}
		}
	}
	t.Run("defaults", check)
	for _, renames := range []string{"false", "true"} {
		for _, relative := range []string{"false", "true"} {
			t.Run("renames="+renames+"/relative="+relative, func(t *testing.T) {
				gittest.Run(t, dir, "config", "diff.renames", renames)
				gittest.Run(t, dir, "config", "diff.relative", relative)
				check(t)
			})
		}
	}
}

// Path lists return byte-exact repository paths: no display quoting, no
// trimming, whatever core.quotePath says. The names feed path matching.
func TestPathListsExactNames(t *testing.T) {
	dir := gittest.NewRepo(t, "main")
	ctx := context.Background()
	gittest.Run(t, dir, "checkout", "-q", "-b", "feat")
	names := []string{
		" lead.txt",
		"trail.txt ",
		"tab\there.txt",
		"new\nline.txt",
		`q"uote.txt`,
		`back\slash.txt`,
		"café.txt",
		"sp ace/über 日.txt",
	}
	for _, n := range names {
		writeFile(t, dir, n, "x\n")
	}
	gittest.Run(t, dir, "add", "-A")
	gittest.Run(t, dir, "commit", "-q", "-m", "odd names")
	for _, quote := range []string{"true", "false"} {
		gittest.Run(t, dir, "config", "core.quotePath", quote)
		for _, list := range []func(context.Context, Runner, string, string) ([]string, error){ChangedPaths, DiffFiles} {
			got, err := list(ctx, Exec, dir, "main...feat")
			if err != nil {
				t.Fatal(err)
			}
			want := append([]string(nil), names...)
			sort.Strings(got)
			sort.Strings(want)
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("core.quotePath=%s: paths = %q, want %q", quote, got, want)
			}
			// a consumer matching the returned names against declared entries
			// finds them: exact, directory and glob
			for _, entry := range []string{" lead.txt", "trail.txt ", "sp ace/", "café.*"} {
				hit := false
				for _, p := range got {
					hit = hit || pathglob.MatchEntry(pathglob.SingleLevel, entry, p)
				}
				if !hit {
					t.Errorf("core.quotePath=%s: entry %q matches none of %q", quote, entry, got)
				}
			}
		}
	}
}

func TestDisplayPath(t *testing.T) {
	for _, c := range []struct{ in, want string }{
		{"a/b.go", "a/b.go"},
		{"café.txt", "café.txt"},
		{"sp ace/x.txt", "sp ace/x.txt"},
		{"tab\there", `"tab\there"`},
		{"new\nline", `"new\nline"`},
		{"back`tick", "\"back`tick\""},
		{" lead.txt", `" lead.txt"`},
		{"trail.txt ", `"trail.txt "`},
		{"bad\xffbyte", `"bad\xffbyte"`},
		{"", `""`},
	} {
		if got := DisplayPath(c.in); got != c.want {
			t.Errorf("DisplayPath(%q) = %s, want %s", c.in, got, c.want)
		}
	}
}

func TestCountLinesSkipsBinary(t *testing.T) {
	if got := countLines("3\t1\ta.go\n-\t-\timg.png\n\n"); got != 4 {
		t.Fatalf("got %d, want 4", got)
	}
}

func TestChangedLinesCountedBinary(t *testing.T) {
	dir := gittest.NewRepo(t, "main")
	gittest.Run(t, dir, "checkout", "-q", "-b", "feat")
	gittest.Commit(t, dir, "add binary", "img.bin", "a\x00b\x00\x01")
	n, counted, err := ChangedLinesCounted(context.Background(), Exec, dir, "main...feat")
	if err != nil || n != 0 || counted {
		t.Fatalf("lines=%d, counted=%v, err=%v; want 0, false, nil", n, counted, err)
	}
	t.Logf("binary lines=%d, counted=%v", n, counted)
}

func TestRemoteBase(t *testing.T) {
	dir := gittest.NewRepo(t, "main")
	ctx := context.Background()
	if got := RemoteBase(ctx, Exec, dir, "origin", "main"); got != "main" {
		t.Fatalf("no remote: got %q", got)
	}
	if _, ok := RemoteRef(ctx, Exec, dir, "origin", ""); ok {
		t.Fatal("empty base resolved")
	}
	gittest.Run(t, dir, "update-ref", "refs/remotes/origin/main", "HEAD")
	if got := RemoteBase(ctx, Exec, dir, "origin", "main"); got != "origin/main" {
		t.Fatalf("with remote: got %q", got)
	}
	if ref, ok := RemoteRef(ctx, Exec, dir, "origin", "main"); !ok || ref != "origin/main" {
		t.Fatalf("RemoteRef = %q, %v", ref, ok)
	}
	if got := RemoteBase(ctx, Exec, dir, "upstream", "main"); got != "main" {
		t.Fatalf("other remote absent: got %q", got)
	}
	gittest.Run(t, dir, "update-ref", "refs/remotes/upstream/main", "HEAD")
	if ref, ok := RemoteRef(ctx, Exec, dir, "upstream", "main"); !ok || ref != "upstream/main" {
		t.Fatalf("RemoteRef(upstream) = %q, %v", ref, ok)
	}
}

func TestExitErrorCarriesStderr(t *testing.T) {
	dir := gittest.NewRepo(t, "main")
	var ee *ExitError
	for _, list := range []func(context.Context, Runner, string, string) ([]string, error){ChangedPaths, DiffFiles} {
		_, err := list(context.Background(), Exec, dir, "nope...main")
		if !errors.As(err, &ee) || ee.ExitCode == 0 || !strings.Contains(ee.Stderr, "nope") {
			t.Fatalf("err = %#v, want ExitError with git's stderr", err)
		}
	}
	_, err := Repo{Dir: dir}.ChangedLines(context.Background(), "nope...main")
	if !errors.As(err, &ee) || ee.Stderr == "" {
		t.Fatalf("lines err = %#v", err)
	}
}

func TestPathListsPropagateRunnerFailure(t *testing.T) {
	want := errors.New("runner failed")
	fail := func(context.Context, string, ...string) (Result, error) {
		return Result{}, want
	}
	for _, list := range []func(context.Context, Runner, string, string) ([]string, error){ChangedPaths, DiffFiles} {
		if got, err := list(context.Background(), fail, ".", "main...feat"); got != nil || !errors.Is(err, want) {
			t.Errorf("paths = %q, err = %v; want nil, %v", got, err, want)
		}
	}
}

// The error of a failed path listing names the options that ran, so it can be
// repeated by hand.
func TestPathListingErrorNamesOptions(t *testing.T) {
	fail := func(context.Context, string, ...string) (Result, error) {
		return Result{ExitCode: 128, Stderr: "boom"}, nil
	}
	ctx := context.Background()
	_, changed := ChangedPaths(ctx, fail, ".", "a..b")
	_, files := DiffFiles(ctx, fail, ".", "a..b")
	_, unmerged := UnmergedPaths(Runner(fail).In(ctx, "."))
	for _, tc := range []struct {
		err  error
		want string
	}{
		{changed, "git diff --name-only -z --no-relative --end-of-options a..b exited 128"},
		{files, "git diff --name-only -z --no-relative --no-renames --end-of-options a..b exited 128"},
		{unmerged, "git diff --name-only -z --no-relative --diff-filter=U exited 128"},
	} {
		if tc.err == nil || tc.err.Error() != tc.want {
			t.Errorf("err = %v, want %q", tc.err, tc.want)
		}
	}
}

func TestPathListsRenameBinaryEmpty(t *testing.T) {
	dir := gittest.NewRepo(t, "main")
	ctx := context.Background()
	repo := Repo{Dir: dir}
	for _, list := range []func(context.Context, Runner, string, string) ([]string, error){ChangedPaths, DiffFiles} {
		if p, err := list(ctx, Exec, dir, "main...main"); err != nil || p != nil {
			t.Fatalf("empty diff: %v, %v", p, err)
		}
	}
	if n, err := repo.ChangedLines(ctx, "main...main"); err != nil || n != 0 {
		t.Fatalf("empty lines: %d, %v", n, err)
	}
	gittest.Run(t, dir, "checkout", "-q", "-b", "feat")
	gittest.Run(t, dir, "mv", "seed", "renamed.txt")
	gittest.Write(t, dir, "img.bin", "a\x00b\x00\x01")
	gittest.Run(t, dir, "add", "-A")
	gittest.Run(t, dir, "commit", "-q", "-m", "rename and binary")
	paths, err := ChangedPaths(ctx, Exec, dir, "main...feat")
	if err != nil {
		t.Fatal(err)
	}
	sort.Strings(paths)
	if want := []string{"img.bin", "renamed.txt"}; !reflect.DeepEqual(paths, want) {
		t.Fatalf("paths = %v, want %v", paths, want)
	}
	files, err := DiffFiles(ctx, Exec, dir, "main...feat")
	if want := []string{"img.bin", "renamed.txt", "seed"}; err != nil || !reflect.DeepEqual(files, want) {
		t.Fatalf("files = %v, %v; want %v", files, err, want)
	}
	// The one-line rename is a deletion plus an addition; the binary adds nothing.
	if n, err := repo.ChangedLines(ctx, "main...feat"); err != nil || n != 2 {
		t.Fatalf("lines = %d, %v; want 2", n, err)
	}
}

func TestRemoteBaseSpellings(t *testing.T) {
	dir := gittest.NewRepo(t, "main")
	ctx := context.Background()
	gittest.Run(t, dir, "update-ref", "refs/remotes/origin/release/1.x", "HEAD")
	gittest.Run(t, dir, "update-ref", "refs/remotes/origin/main", "HEAD")
	if got := RemoteBase(ctx, Exec, dir, "origin", "release/1.x"); got != "origin/release/1.x" {
		t.Fatalf("slash base: got %q", got)
	}
	// a base already spelled origin/x asks for origin/origin/x, which is absent,
	// so it comes back unchanged
	if got := RemoteBase(ctx, Exec, dir, "origin", "origin/main"); got != "origin/main" {
		t.Fatalf("origin-spelled base: got %q", got)
	}
}

// A span that starts with a dash is a revision to git, never an option
// (`rota change --base` is user-supplied).
func TestDiffSpanIsNeverAnOption(t *testing.T) {
	var seen [][]string
	run := func(_ context.Context, _ string, args ...string) (Result, error) {
		seen = append(seen, args)
		return Result{}, nil
	}
	span := "--output=/tmp/pwned"
	ChangedPaths(context.Background(), run, ".", span)
	DiffFiles(context.Background(), run, ".", span)
	ChangedLines(context.Background(), run, ".", span)
	ChangedLinesCounted(context.Background(), run, ".", span)
	if len(seen) != 4 {
		t.Fatalf("ran %d git calls", len(seen))
	}
	for _, args := range seen {
		for i, a := range args {
			if a == span && (i == 0 || args[i-1] != "--end-of-options") {
				t.Errorf("git %v: span not guarded by --end-of-options", args)
			}
		}
	}
}
