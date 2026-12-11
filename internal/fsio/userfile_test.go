package fsio

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// rota:tree-scan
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
			if err := WriteUserFile(filepath.Join(root, "outer"), []byte(want)); err != nil {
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

	// writeFor picks the writer a caller with that bound uses.
	writeFor := func(root, path string, data []byte) error {
		if root == "" {
			return WriteUserFile(path, data)
		}
		return WriteProjectFile(root, path, data)
	}

	t.Run("loop", func(t *testing.T) {
		dir := t.TempDir()
		a, b := filepath.Join(dir, "a"), filepath.Join(dir, "b")
		link(t, b, a)
		link(t, a, b)
		if err := WriteUserFile(a, []byte("x")); !errors.Is(err, ErrLinkRefused) || !strings.Contains(err.Error(), a) {
			t.Fatalf("loop: err = %v, want ErrLinkRefused naming %s", err, a)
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
				err := writeFor(tc.root, l, []byte("rota"))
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
				err := writeFor(root, l, []byte("x"))
				if !errors.Is(err, ErrLinkRefused) || !strings.Contains(err.Error(), l) || !strings.Contains(err.Error(), target) {
					t.Errorf("%s (root %q): err = %v, want ErrLinkRefused naming link and target", name, root, err)
				}
			}
		}
	})

	// A linked parent directory counts like a linked file: the resolved
	// path decides, and a project file's directory link out of the project
	// is refused (#4438).
	t.Run("linked parent directory", func(t *testing.T) {
		project, outside := t.TempDir(), t.TempDir()
		if err := os.MkdirAll(filepath.Join(project, "docs"), 0o755); err != nil {
			t.Fatal(err)
		}
		link(t, outside, filepath.Join(project, ".claude"))
		link(t, "docs", filepath.Join(project, "inner"))
		out := filepath.Join(project, ".claude", "settings.json")
		if err := WriteProjectFile(project, out, []byte("x")); !errors.Is(err, ErrLinkRefused) || !strings.Contains(err.Error(), out) {
			t.Fatalf("err = %v, want ErrLinkRefused naming %s", err, out)
		}
		if _, err := os.Stat(filepath.Join(outside, "settings.json")); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("written outside the project: %v", err)
		}
		if err := WriteProjectFile(project, filepath.Join(project, "inner", "f"), []byte("in")); err != nil {
			t.Fatal(err)
		}
		if got := read(t, filepath.Join(project, "docs", "f")); got != "in" {
			t.Fatalf("docs/f = %q", got)
		}
		if err := WriteUserFile(out, []byte("user")); err != nil {
			t.Fatal(err)
		}
		if got := read(t, filepath.Join(outside, "settings.json")); got != "user" {
			t.Fatalf("user write = %q", got)
		}
	})

	// There is no unbounded project write: an empty root is an error, and a
	// root that cannot be resolved is a refusal, not exit 70.
	t.Run("root guard", func(t *testing.T) {
		dir := t.TempDir()
		p := filepath.Join(dir, "CLAUDE.md")
		err := WriteProjectFile("", p, []byte("x"))
		if err == nil || errors.Is(err, ErrLinkRefused) {
			t.Fatalf("empty root: err = %v, want a plain error", err)
		}
		if _, serr := os.Stat(p); !errors.Is(serr, os.ErrNotExist) {
			t.Fatal("empty root wrote the file")
		}
		if err := WriteProjectFile(filepath.Join(dir, "gone"), p, []byte("x")); !errors.Is(err, ErrLinkRefused) {
			t.Fatalf("missing root: err = %v, want ErrLinkRefused", err)
		}
	})

	// The kernel fails a ".." under a missing directory, so rota refuses it
	// too, in the path or a link target: resolving it to the parent would
	// escape through a later link, or replace a file the read never saw.
	t.Run("dot-dot after a missing directory", func(t *testing.T) {
		project, outside := t.TempDir(), t.TempDir()
		if err := os.Mkdir(filepath.Join(outside, "sub"), 0o755); err != nil {
			t.Fatal(err)
		}
		for name, body := range map[string]string{"inner.md": "mine\n", "real.json": "{\"keep\":1}\n"} {
			if err := os.WriteFile(filepath.Join(project, name), []byte(body), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		link(t, outside, filepath.Join(project, "outlink"))
		link(t, filepath.Join(outside, "sub"), filepath.Join(project, "inlink"))
		for _, l := range [][2]string{
			{"nonexistent/../outlink/file", "escape"},
			{"gone/../inner.md", "CLAUDE.md"},
			{"gone/../real.json", "settings.json"},
		} {
			link(t, l[0], filepath.Join(project, l[1]))
		}
		for name, tc := range map[string]struct{ root, path string }{
			"escape through a link target":   {project, filepath.Join(project, "escape")},
			"escape in the spelled path":     {project, project + "/missing/../inlink/../file"},
			"project file read sees nothing": {project, filepath.Join(project, "CLAUDE.md")},
			"user file read sees nothing":    {"", filepath.Join(project, "settings.json")},
		} {
			err := writeFor(tc.root, tc.path, []byte("x"))
			if !errors.Is(err, ErrLinkRefused) || !strings.Contains(err.Error(), tc.path) {
				t.Errorf("%s: err = %v, want ErrLinkRefused naming %s", name, err, tc.path)
			}
		}
		if got := read(t, filepath.Join(project, "inner.md")); got != "mine\n" {
			t.Errorf("inner.md replaced: %q", got)
		}
		if got := read(t, filepath.Join(project, "real.json")); got != "{\"keep\":1}\n" {
			t.Errorf("real.json replaced: %q", got)
		}
		for _, p := range []string{filepath.Join(outside, "file"), filepath.Join(project, "file"), filepath.Join(project, "nonexistent")} {
			if _, err := os.Lstat(p); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("%s exists after refused writes: %v", p, err)
			}
		}
	})

	// The kernel cannot open "gone/" or "gone/." when gone is missing, so
	// rota refuses them rather than create a regular file "gone".
	t.Run("slash or dot after a missing component", func(t *testing.T) {
		for _, tc := range []struct{ spelled, dest string }{
			{"/gone/", ""}, {"/gone/.", ""},
			{"", "gone/"}, {"", "gone/."}, {"", "../%s/gone/"},
		} {
			for _, root := range []bool{true, false} {
				project := t.TempDir()
				p := project + tc.spelled
				if tc.dest != "" {
					p = filepath.Join(project, "link")
					dest := tc.dest
					if strings.Contains(dest, "%s") {
						dest = fmt.Sprintf(dest, filepath.Base(project))
					}
					link(t, dest, p)
				}
				r := ""
				if root {
					r = project
				}
				if err := writeFor(r, p, []byte("x")); !errors.Is(err, ErrLinkRefused) || !strings.Contains(err.Error(), p) {
					t.Errorf("%s%s (root %q): err = %v, want ErrLinkRefused naming %s", tc.spelled, tc.dest, r, err, p)
				}
				if _, err := os.Lstat(filepath.Join(project, "gone")); !errors.Is(err, os.ErrNotExist) {
					t.Errorf("%s%s: gone created: %v", tc.spelled, tc.dest, err)
				}
			}
		}
	})

	// The kernel fails a component after a file (ENOTDIR), so rota refuses
	// it too rather than treating the file as a directory.
	t.Run("component after a file", func(t *testing.T) {
		project := t.TempDir()
		if err := os.WriteFile(filepath.Join(project, "README.md"), []byte("r\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		paths := map[string]string{
			"spelled ..":    project + "/README.md/../x",
			"spelled .":     project + "/README.md/.",
			"spelled slash": project + "/README.md/",
			"trailing name": project + "/README.md/x",
		}
		for i, dest := range []string{"README.md/../x", "README.md/.", "README.md/"} {
			l := filepath.Join(project, fmt.Sprintf("link%d", i))
			link(t, dest, l)
			paths["link to "+dest] = l
		}
		for name, p := range paths {
			for _, root := range []string{project, ""} {
				if err := writeFor(root, p, []byte("x")); !errors.Is(err, ErrLinkRefused) || !strings.Contains(err.Error(), p) {
					t.Errorf("%s (root %q): err = %v, want ErrLinkRefused naming %s", name, root, err, p)
				}
			}
		}
		if _, err := os.Lstat(filepath.Join(project, "x")); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("x written: %v", err)
		}
		if got := read(t, filepath.Join(project, "README.md")); got != "r\n" {
			t.Errorf("README.md changed: %q", got)
		}
	})

	// A path rota cannot resolve or write is the user's layout (exit 5), and
	// the message names the linked ancestor, not the file, as the link.
	t.Run("unreadable component and linked ancestor", func(t *testing.T) {
		if os.Geteuid() == 0 {
			t.Skip("root reads a mode 000 directory")
		}
		dir := t.TempDir()
		closed, ro := filepath.Join(dir, "closed"), filepath.Join(dir, "ro")
		for _, d := range []string{closed, ro} {
			if err := os.Mkdir(d, 0o755); err != nil {
				t.Fatal(err)
			}
		}
		link(t, ro, filepath.Join(dir, "alias"))
		if err := os.Chmod(closed, 0); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(ro, 0o555); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { os.Chmod(closed, 0o755); os.Chmod(ro, 0o755) })
		p := filepath.Join(closed, "sub", "f")
		if err := WriteProjectFile(dir, p, []byte("x")); !errors.Is(err, ErrLinkRefused) || !strings.Contains(err.Error(), p) {
			t.Errorf("unreadable: err = %v, want ErrLinkRefused naming %s", err, p)
		}
		f := filepath.Join(dir, "alias", "f")
		err := WriteUserFile(f, []byte("x"))
		if !errors.Is(err, ErrLinkRefused) || !strings.Contains(err.Error(), "through the link "+filepath.Join(dir, "alias")) || strings.Contains(err.Error(), f+" links to") {
			t.Errorf("linked ancestor: err = %v, want the alias named as the link", err)
		}
	})
}
