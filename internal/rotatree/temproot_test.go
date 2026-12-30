package rotatree

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/l4ci/rota/internal/git"
	"github.com/l4ci/rota/internal/gittest"
)

func TestTempRootViaResolvesMainCheckoutAndIgnoresItself(t *testing.T) {
	repo := gittest.NewRepo(t, "main")
	real, err := filepath.EvalSymlinks(repo)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(repo, ".rota"), 0o755); err != nil {
		t.Fatal(err)
	}
	wt := filepath.Join(t.TempDir(), "wt")
	gittest.Run(t, repo, "worktree", "add", "-q", wt, "-b", "other")
	want := filepath.Join(real, ".rota", "tmp")

	for name, dir := range map[string]string{"main": repo, "linked worktree": wt} {
		got, ok, err := TempRootVia(context.Background(), git.Exec, dir)
		if err != nil || !ok || got != want {
			t.Fatalf("%s: TempRootVia = %q, %v, %v; want %q", name, got, ok, err, want)
		}
	}
	fi, err := os.Stat(want)
	if err != nil || !fi.IsDir() || fi.Mode().Perm() != 0o700 {
		t.Fatalf("temp root: %v, %v; want a 0700 directory", fi, err)
	}
	// The root ignores itself, so a project whose .gitignore predates it still
	// keeps its contents out of git status (and so out of classify and overlap).
	if err := os.WriteFile(filepath.Join(want, "scratch.txt"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if out := gittest.Run(t, repo, "status", "--porcelain", "--untracked-files=all"); out != "" {
		t.Errorf("git status shows the temp root:\n%s", out)
	}
	if got, ok := TempRoot(real); !ok || got != want {
		t.Errorf("TempRoot = %q, %v; want %q without creating", got, ok, want)
	}
}

// A project below the repository top has its temp root in its own folder of the
// main checkout. The nearest project wins when the top is one too.
func TestTempRootViaOfANestedProject(t *testing.T) {
	repo, err := filepath.EvalSymlinks(gittest.NewRepo(t, "main"))
	if err != nil {
		t.Fatal(err)
	}
	wt := filepath.Join(t.TempDir(), "wt")
	gittest.Run(t, repo, "worktree", "add", "-q", wt, "-b", "other")
	for _, dir := range []string{"m/app/.rota", "m/app/pkg", "lib"} {
		for _, top := range []string{repo, wt} {
			if err := os.MkdirAll(filepath.Join(top, dir), 0o755); err != nil {
				t.Fatal(err)
			}
		}
	}
	check := func(name, dir, want string) {
		t.Helper()
		got, ok, err := TempRootVia(context.Background(), git.Exec, dir)
		if err != nil || ok != (want != "") || got != want {
			t.Errorf("%s: TempRootVia = %q, %v, %v; want %q", name, got, ok, err, want)
		}
	}
	app := filepath.Join(repo, "m", "app", ".rota", "tmp")
	for name, top := range map[string]string{"main": repo, "worktree": wt} {
		check(name+" project", filepath.Join(top, "m", "app"), app)
		check(name+" folder in it", filepath.Join(top, "m", "app", "pkg"), app)
		check(name+" folder beside it", filepath.Join(top, "lib"), "")
	}
	if err := os.Mkdir(filepath.Join(repo, ".rota"), 0o755); err != nil {
		t.Fatal(err)
	}
	check("mixed, nested project", filepath.Join(wt, "m", "app"), app)
	check("mixed, rest of the repository", filepath.Join(wt, "lib"), filepath.Join(repo, ".rota", "tmp"))
}

func TestTempRootViaWithoutProjectFallsBack(t *testing.T) {
	plain := gittest.NewRepo(t, "main")
	if got, ok, err := TempRootVia(context.Background(), git.Exec, plain); err != nil || ok {
		t.Errorf("repo without .rota: TempRootVia = %q, %v, %v; want no root", got, ok, err)
	}
	if _, err := os.Stat(filepath.Join(plain, ".rota")); !os.IsNotExist(err) {
		t.Errorf("repo without .rota: created %v", err)
	}
	if got, ok, err := TempRootVia(context.Background(), git.Exec, t.TempDir()); err != nil || ok {
		t.Errorf("outside a repository: TempRootVia = %q, %v, %v; want no root, no error", got, ok, err)
	}
}

// A tracked symlink at .rota or .rota/tmp would steer temp workspaces, and the
// reap and cleanup anchored on them, out of the project: neither is a root.
func TestTempRootRefusesSymlinks(t *testing.T) {
	for _, link := range []string{".rota", ".rota/tmp"} {
		t.Run(link, func(t *testing.T) {
			repo := gittest.NewRepo(t, "main")
			outside := t.TempDir()
			if link == ".rota/tmp" {
				if err := os.Mkdir(filepath.Join(repo, ".rota"), 0o755); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.Symlink(outside, filepath.Join(repo, link)); err != nil {
				t.Fatal(err)
			}
			cd := filepath.Join(repo, ".git")
			if real, err := filepath.EvalSymlinks(cd); err == nil {
				cd = real
			}
			if got, ok := TempRoot(cd); ok {
				t.Errorf("TempRoot = %q, want no root through a symlinked %s", got, link)
			}
			if got, ok, err := TempRootVia(context.Background(), git.Exec, repo); ok {
				t.Errorf("TempRootVia = %q, %v, %v; want no root through a symlinked %s", got, ok, err, link)
			}
			if ents, _ := os.ReadDir(outside); len(ents) != 0 {
				t.Errorf("wrote %d entries through the symlink", len(ents))
			}
		})
	}
}

func TestOwnedTempRootNeedsItsMarker(t *testing.T) {
	root := filepath.Join(t.TempDir(), "tmp")
	if Owned(root) {
		t.Error("a missing root is not owned")
	}
	if err := ensureTempRoot(root); err != nil {
		t.Fatal(err)
	}
	if !Owned(root) {
		t.Error("a root ensureTempRoot made is owned")
	}
	if err := os.WriteFile(filepath.Join(root, IgnoreFile), []byte("other\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if Owned(root) {
		t.Error("a root whose .gitignore is not rota's is not owned")
	}
}

// A root that already exists with a looser mode is set back to 0700 on use,
// so no other user can reach what rota keeps in it.
func TestEnsureTempRootTightensMode(t *testing.T) {
	root := filepath.Join(t.TempDir(), ".rota", "tmp")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := ensureTempRoot(root); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(root)
	if err != nil || fi.Mode().Perm() != 0o700 {
		t.Fatalf("root mode = %v, %v; want 0700", fi.Mode().Perm(), err)
	}
}

// EnclosingTempRoot finds the owned root a path sits in by walking up, and
// stops at the nearest .rota/tmp: an unowned one is no root.
func TestEnclosingTempRoot(t *testing.T) {
	top, _ := filepath.EvalSymlinks(t.TempDir())
	root := filepath.Join(top, ".rota", "tmp")
	deep := filepath.Join(root, "rota-review-1", "tree", "pkg")
	if err := os.MkdirAll(deep, 0o755); err != nil {
		t.Fatal(err)
	}
	if got, ok := EnclosingTempRoot(deep); ok {
		t.Fatalf("a root without its marker resolved: %s", got)
	}
	if err := ensureTempRoot(root); err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{deep, root} {
		if got, ok := EnclosingTempRoot(dir); !ok || got != root {
			t.Fatalf("EnclosingTempRoot(%s) = %q, %v; want %s", dir, got, ok, root)
		}
	}
	if got, ok := EnclosingTempRoot(top); ok {
		t.Fatalf("the project itself is not inside its temp root: %s", got)
	}
}

func TestTempRootNamesTheRootWithoutCreatingIt(t *testing.T) {
	repo := gittest.NewRepo(t, "main")
	real, err := filepath.EvalSymlinks(repo)
	if err != nil {
		t.Fatal(err)
	}
	if got, ok := TempRoot(repo); ok {
		t.Errorf("repo without .rota: TempRoot = %q, want no root", got)
	}
	if err := os.Mkdir(filepath.Join(repo, ".rota"), 0o755); err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(real, ".rota", "tmp")
	if got, ok := TempRoot(repo); !ok || got != want {
		t.Errorf("TempRoot = %q, %v; want %q", got, ok, want)
	}
	if _, err := os.Lstat(want); !os.IsNotExist(err) {
		t.Errorf("TempRoot created the root: %v", err)
	}
	if got, ok := TempRoot(t.TempDir()); ok {
		t.Errorf("outside a repo: TempRoot = %q, want no root", got)
	}
}

func TestOwnedTempRootRefusesMarkerSymlink(t *testing.T) {
	root := filepath.Join(t.TempDir(), "tmp")
	if err := ensureTempRoot(root); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(t.TempDir(), "marker")
	if err := os.WriteFile(target, []byte(selfIgnore), 0o600); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(root, IgnoreFile)
	if err := os.Remove(marker); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, marker); err != nil {
		t.Fatal(err)
	}
	if Owned(root) {
		t.Fatal("symlink marker accepted as ownership proof")
	}
}

func TestInspectTempRoot(t *testing.T) {
	for _, state := range []string{"missing root", "valid", "missing marker", "unexpected", "symlink root", "symlink marker", "directory marker", "unreadable marker", "oversized marker", "foreign root", "foreign marker"} {
		t.Run(state, func(t *testing.T) {
			root := filepath.Join(t.TempDir(), "tmp")
			if state == "missing root" {
				if c := InspectTempRoot(root); c.Owned || c.Detail != "" {
					t.Fatalf("missing root: %+v", c)
				}
				return
			}
			if err := ensureTempRoot(root); err != nil {
				t.Fatal(err)
			}
			marker := filepath.Join(root, IgnoreFile)
			switch state {
			case "missing marker":
				os.Remove(marker)
			case "unexpected":
				if err := os.WriteFile(marker, []byte("x\n"), 0o600); err != nil {
					t.Fatal(err)
				}
			case "oversized marker":
				if err := os.Truncate(marker, 1<<30); err != nil {
					t.Fatal(err)
				}
			case "symlink root":
				target := root + "-target"
				if err := os.Rename(root, target); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(target, root); err != nil {
					t.Fatal(err)
				}
			case "symlink marker":
				target := root + "-marker"
				if err := os.Rename(marker, target); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(target, marker); err != nil {
					t.Fatal(err)
				}
			case "directory marker":
				os.Remove(marker)
				os.Mkdir(marker, 0o700)
			case "unreadable marker":
				if os.Geteuid() == 0 {
					t.Skip("root reads every file")
				}
				os.Chmod(marker, 0)
			case "foreign root", "foreign marker":
				path := root
				if state == "foreign marker" {
					path = marker
				}
				if err := os.Chown(path, os.Getuid()+1, -1); err != nil {
					t.Skipf("cannot create foreign ownership: %v", err)
				}
				t.Cleanup(func() { os.Chown(path, os.Getuid(), -1) })
			}
			c := InspectTempRoot(root)
			if state == "valid" {
				if !c.Owned || c.Detail != "" {
					t.Fatalf("valid: %+v", c)
				}
				return
			}
			if c.Owned || c.Detail == "" {
				t.Fatalf("unsafe root accepted or silent: %+v", c)
			}
			repair := strings.Contains(c.Hint, "rota git tmp-dir")
			if repair != (state == "unexpected" || state == "oversized marker") {
				t.Fatalf("repair offered for %s: %+v", state, c)
			}
		})
	}
}

// Chown fixtures require privilege; this predicate test also runs as a normal
// user and pins rejection of both foreign and unrecognised ownership metadata.
type tempRootInfo struct {
	os.FileInfo
	stat any
}

func (f tempRootInfo) Sys() any { return f.stat }
func TestTempRootOwnershipPredicate(t *testing.T) {
	for _, tc := range []struct {
		stat any
		want bool
	}{
		{&syscall.Stat_t{Uid: uint32(os.Getuid())}, true},
		{&syscall.Stat_t{Uid: uint32(os.Getuid() + 1)}, false},
		{nil, false},
	} {
		if got := mine(tempRootInfo{stat: tc.stat}); got != tc.want {
			t.Errorf("mine(%+v)=%v, want %v", tc.stat, got, tc.want)
		}
	}
}
