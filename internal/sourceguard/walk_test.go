package sourceguard

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func plant(t *testing.T, root, rel string) {
	t.Helper()
	path := filepath.Join(root, rel)
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("source"), 0644); err != nil {
		t.Fatal(err)
	}
}

func TestWalkSkipsNonSourceTrees(t *testing.T) {
	root := t.TempDir()
	for _, rel := range []string{
		"own/source.go", "own/source_test.go", "own/vendor", "scripts/build.sh", "docs/guide.md",
		".git", ".worktrees/sam/a.go", "vendor/a.go", "node_modules/a.go",
		"pkg/testdata/a.go", "dist/a.go", ".rota/tmp/scratch.go",
		".claude/worktrees/agent/.git", ".claude/worktrees/agent/a.go",
		"clone/.git/config", "clone/a.go",
	} {
		plant(t, root, rel)
	}
	// The root's .git file makes it a linked worktree, which is still scanned.
	var got []string
	if err := Walk(root, func(path, rel string) error {
		if path != filepath.Join(root, filepath.FromSlash(rel)) {
			t.Errorf("path=%q rel=%q", path, rel)
		}
		got = append(got, rel)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	want := []string{"docs/guide.md", "own/source.go", "own/source_test.go", "own/vendor", "scripts/build.sh"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("visited %v, want %v", got, want)
	}
}

func TestWalkFreshFilesAndErrors(t *testing.T) {
	root := t.TempDir()
	plant(t, root, "first.go")
	for _, want := range []int{1, 2} {
		got := 0
		if err := Walk(root, func(_, _ string) error { got++; return nil }); err != nil {
			t.Fatal(err)
		}
		if got != want {
			t.Fatalf("visited %d files, want %d", got, want)
		}
		plant(t, root, "second.go")
	}
	stop := errors.New("predicate failed")
	if err := Walk(root, func(_, _ string) error { return stop }); !errors.Is(err, stop) {
		t.Fatalf("predicate error=%v", err)
	}
	if err := Walk(filepath.Join(root, "missing"), func(_, _ string) error { return nil }); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing root error=%v", err)
	}
}

func TestWalkDoesNotFollowSymlinks(t *testing.T) {
	root, outside := t.TempDir(), t.TempDir()
	plant(t, outside, "a.go")
	for _, target := range []string{outside, filepath.Join(outside, "a.go")} {
		if err := os.Symlink(target, filepath.Join(root, filepath.Base(target))); err != nil {
			t.Fatal(err)
		}
	}
	if err := Walk(root, func(path, _ string) error { t.Errorf("visited symlink %s", path); return nil }); err != nil {
		t.Fatal(err)
	}
}
