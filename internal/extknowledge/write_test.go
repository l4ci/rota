package extknowledge

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/l4ci/rota/internal/gittest"
)

func TestCloneWriteRefusesEscapingDirectoryBeforeCreatingParents(t *testing.T) {
	f := newFixture(t, "")
	outside := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(f.a, "docs")); err != nil {
		t.Fatal(err)
	}
	p := &plan{message: "write through directory link"}
	p.set("before.md", "first\n")
	p.set("docs/new/x.md", "outside\n")
	p.set("after.md", "later\n")

	err := f.clone().writeAndCommit(context.Background(), p)
	if err == nil || !strings.Contains(err.Error(), filepath.Join(f.a, "docs/new")) {
		t.Fatalf("write must refuse and name the escaping path, got %v", err)
	}
	entries, err := os.ReadDir(outside)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("refused write created entries outside the clone: %v", entries)
	}
	if got, err := os.ReadFile(filepath.Join(f.a, "before.md")); err != nil || string(got) != "first\n" {
		t.Fatalf("earlier plan file = %q, %v", got, err)
	}
	if _, err := os.Stat(filepath.Join(f.a, "after.md")); !os.IsNotExist(err) {
		t.Fatalf("later plan file must not be written, got %v", err)
	}
}

func TestCloneWriteKeepsFileModes(t *testing.T) {
	for _, tc := range []struct {
		name  string
		umask int
		mode  os.FileMode
	}{
		{"permissive", 0, 0o644},
		{"private", 0o077, 0o600},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t, "")
			if err := os.Chmod(filepath.Join(f.a, "topics/go.md"), 0o600); err != nil {
				t.Fatal(err)
			}
			old := syscall.Umask(tc.umask)
			defer syscall.Umask(old)
			p := &plan{message: "write files with clone permissions"}
			p.set("docs/new/x.md", "new\n")
			p.set("topics/go.md", "updated\n")
			if err := f.clone().writeAndCommit(context.Background(), p); err != nil {
				t.Fatal(err)
			}
			for rel, want := range map[string]os.FileMode{"docs/new/x.md": tc.mode, "topics/go.md": 0o600} {
				fi, err := os.Stat(filepath.Join(f.a, rel))
				if err != nil {
					t.Fatal(err)
				}
				t.Logf("%s mode = %04o", rel, fi.Mode().Perm())
				if fi.Mode().Perm() != want {
					t.Errorf("%s mode = %04o, want %04o", rel, fi.Mode().Perm(), want)
				}
				if got := gittest.Run(t, f.a, "show", "HEAD:"+rel); got != strings.TrimSpace(p.files[rel]) {
					t.Errorf("committed %s = %q", rel, got)
				}
			}
		})
	}
}
