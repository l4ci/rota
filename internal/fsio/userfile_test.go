package fsio

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestWriteUserFile(t *testing.T) {
	read := func(t *testing.T, p string) string {
		t.Helper()
		b, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	link := func(t *testing.T, target, name string) {
		t.Helper()
		if err := os.Symlink(target, name); err != nil {
			t.Fatal(err)
		}
	}

	t.Run("chain through a linked directory", func(t *testing.T) {
		root := t.TempDir()
		real := filepath.Join(root, "real", "deep")
		if err := os.MkdirAll(real, 0o755); err != nil {
			t.Fatal(err)
		}
		link(t, real, filepath.Join(root, "alias"))
		// Relative to real/deep, so it names real/file, not root/file.
		link(t, "../file", filepath.Join(real, "inner"))
		link(t, filepath.Join("alias", "inner"), filepath.Join(root, "outer"))
		// The chain dangles on the first write and exists on the second.
		for _, want := range []string{"one", "two"} {
			if err := WriteUserFile("", filepath.Join(root, "outer"), []byte(want)); err != nil {
				t.Fatal(err)
			}
			if got := read(t, filepath.Join(root, "real", "file")); got != want {
				t.Fatalf("target = %q, want %q", got, want)
			}
		}
		for _, p := range []string{filepath.Join(root, "outer"), filepath.Join(real, "inner")} {
			if fi, err := os.Lstat(p); err != nil || fi.Mode()&os.ModeSymlink == 0 {
				t.Errorf("%s is no longer a symlink: %v", p, err)
			}
		}
	})

	t.Run("loop", func(t *testing.T) {
		dir := t.TempDir()
		a, b := filepath.Join(dir, "a"), filepath.Join(dir, "b")
		link(t, b, a)
		link(t, a, b)
		if err := WriteUserFile("", a, []byte("x")); err == nil {
			t.Fatal("a symlink loop was written")
		}
	})

	// Rule A (#4438): a project file's link is written through only inside the
	// project and outside its .git; a user file's link may point anywhere.
	t.Run("project and user bounds", func(t *testing.T) {
		project, outside := t.TempDir(), t.TempDir()
		if err := os.MkdirAll(filepath.Join(project, ".git", "hooks"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(project, "docs"), 0o755); err != nil {
			t.Fatal(err)
		}
		for _, tc := range []struct {
			name, root, target string
			refused            bool
		}{
			{"project link inside", project, filepath.Join(project, "docs", "CLAUDE.md"), false},
			{"project link outside", project, filepath.Join(outside, "bashrc"), true},
			{"project link into .git", project, filepath.Join(project, ".git", "hooks", "pre-commit"), true},
			{"user link outside", "", filepath.Join(outside, "settings.json"), false},
		} {
			t.Run(tc.name, func(t *testing.T) {
				if err := os.WriteFile(tc.target, []byte("mine\n"), 0o640); err != nil {
					t.Fatal(err)
				}
				l := filepath.Join(project, "link-"+filepath.Base(tc.target))
				link(t, tc.target, l)
				err := WriteUserFile(tc.root, l, []byte("rota"))
				got := read(t, tc.target)
				if tc.refused {
					if !errors.Is(err, ErrLinkRefused) || !strings.Contains(err.Error(), l) || !strings.Contains(err.Error(), tc.target) {
						t.Fatalf("err = %v, want ErrLinkRefused naming %s and %s", err, l, tc.target)
					}
					if got != "mine\n" {
						t.Fatalf("refused target was written: %q", got)
					}
				} else {
					if err != nil || got != "rota" {
						t.Fatalf("err = %v, target = %q, want written", err, got)
					}
					if fi, _ := os.Stat(tc.target); fi.Mode().Perm() != 0o640 {
						t.Errorf("mode = %o, want 640", fi.Mode().Perm())
					}
				}
				if fi, err := os.Lstat(l); err != nil || fi.Mode()&os.ModeSymlink == 0 {
					t.Errorf("link replaced: %v", err)
				}
			})
		}
	})

	// A target rota cannot write is a refusal naming link and target, never
	// a bare file-system error (that would exit 70).
	t.Run("unwritable target directory", func(t *testing.T) {
		if os.Geteuid() == 0 {
			t.Skip("root writes into a read-only directory")
		}
		project := t.TempDir()
		ro := filepath.Join(project, "ro")
		if err := os.Mkdir(ro, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(ro, 0o555); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { os.Chmod(ro, 0o755) })
		for name, target := range map[string]string{
			"missing":   filepath.Join(project, "gone", "file"),
			"read-only": filepath.Join(ro, "file"),
		} {
			l := filepath.Join(project, "link-"+name)
			link(t, target, l)
			for _, root := range []string{project, ""} {
				err := WriteUserFile(root, l, []byte("x"))
				if !errors.Is(err, ErrLinkRefused) || !strings.Contains(err.Error(), l) || !strings.Contains(err.Error(), target) {
					t.Errorf("%s (root %q): err = %v, want ErrLinkRefused naming link and target", name, root, err)
				}
			}
		}
	})
}
