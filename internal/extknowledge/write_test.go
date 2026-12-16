package extknowledge

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/l4ci/rota/internal/fsio"
	"github.com/l4ci/rota/internal/gittest"
)

func TestAddRefusesEscapingDirectoryBeforeWriting(t *testing.T) {
	f := newFixture(t, "")
	outside := t.TempDir()
	gittest.Write(t, outside, "new/x.md", "keep\n")
	gittest.Run(t, f.a, "rm", "-r", "--", TopicsDir)
	gittest.Write(t, f.a, IndexFile, "# Knowledge index\n")
	if err := os.Symlink(outside, filepath.Join(f.a, TopicsDir)); err != nil {
		t.Fatal(err)
	}
	gittest.Run(t, f.a, "add", "--", IndexFile, TopicsDir)
	gittest.Run(t, f.a, "commit", "-q", "-m", "link topics outside")
	gittest.Run(t, f.a, "push", "-q")
	index, err := os.Open(filepath.Join(f.a, IndexFile))
	if err != nil {
		t.Fatal(err)
	}
	defer index.Close() // keep the inode alive even if a failed write replaces it
	before, err := index.Stat()
	if err != nil {
		t.Fatal(err)
	}
	head := headSHA(t, f)

	_, err = f.clone().Add(context.Background(), AddIn{Topic: "Fresh", Title: "T", Body: "b"})
	if !errors.Is(err, fsio.ErrLinkRefused) {
		t.Fatalf("write must refuse the escaping path, got %v", err)
	}
	after, err := os.Stat(filepath.Join(f.a, IndexFile))
	if err != nil {
		t.Fatal(err)
	}
	if !os.SameFile(before, after) {
		t.Error("refused plan replaced the index before rollback")
	}
	if got, err := os.ReadFile(filepath.Join(outside, "new/x.md")); err != nil || string(got) != "keep\n" {
		t.Fatalf("outside file = %q, %v", got, err)
	}
	if _, err := os.Stat(filepath.Join(outside, "fresh.md")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("outside topic must not be written: %v", err)
	}
	if headSHA(t, f) != head || gittest.Run(t, f.a, "status", "--porcelain") != "" {
		t.Fatal("refused plan changed the clone")
	}
}

func TestAddRollbackPreservesEscapingFilesAndDirectories(t *testing.T) {
	for _, mode := range []string{"push", "pr"} {
		for _, contents := range []string{"file", "empty"} {
			t.Run(mode+"/"+contents, func(t *testing.T) {
				f := newFixture(t, `{"write":"`+mode+`","branch":"main"}`)
				gittest.Write(t, f.a, "topics/new/README.md", "# New\n\n")
				gittest.Write(t, f.a, IndexFile, seedIndex+"- [New](topics/new/README.md) — new tips\n")
				gittest.Run(t, f.a, "add", "--", IndexFile, "topics/new/README.md")
				gittest.Run(t, f.a, "commit", "-q", "-m", "seed split topic")
				gittest.Run(t, f.a, "push", "-q")
				head := headSHA(t, f)
				outside := t.TempDir()
				if err := os.Mkdir(filepath.Join(outside, "new"), 0o755); err != nil {
					t.Fatal(err)
				}
				if contents == "file" {
					gittest.Write(t, outside, "new/x.md", "keep\n")
				}
				backup := filepath.Join(t.TempDir(), "topics")
				swapped := false
				// Change the filesystem at the staging boundary, after validation
				// and writing, so Add must roll back through the changed layout.
				f.hook = func(args []string) {
					if len(args) == 0 || args[0] != "add" || swapped {
						return
					}
					if err := os.Rename(filepath.Join(f.a, TopicsDir), backup); err != nil {
						t.Fatal(err)
					}
					if err := os.Symlink(outside, filepath.Join(f.a, TopicsDir)); err != nil {
						t.Fatal(err)
					}
					swapped = true
				}

				res, err := f.clone().Add(context.Background(), AddIn{Topic: "New: X", Title: "T", Body: "b"})
				if err == nil || !swapped {
					t.Fatalf("expected a staging refusal after the directory changed: %v, swapped=%v", err, swapped)
				}
				if contents == "file" {
					if got, err := os.ReadFile(filepath.Join(outside, "new/x.md")); err != nil || string(got) != "keep\n" {
						t.Errorf("rollback changed an outside file: %q, %v", got, err)
					}
				}
				entries, err := os.ReadDir(filepath.Join(outside, "new"))
				if err != nil {
					t.Fatalf("rollback removed an outside directory: %v", err)
				}
				if contents == "empty" && len(entries) != 0 || contents == "file" && (len(entries) != 1 || entries[0].Name() != "x.md") {
					t.Errorf("outside directory contents changed: %v", entries)
				}
				if headSHA(t, f) != head || res.Pushed || res.PR != "" {
					t.Fatalf("failed write landed: %+v", res)
				}
				if got := gittest.Run(t, f.a, "rev-parse", "--abbrev-ref", "HEAD"); got != "main" {
					t.Errorf("clone left on branch %q", got)
				}
			})
		}
	}
}

func TestPlanRefusesEscapingDeletions(t *testing.T) {
	for _, when := range []string{"preflight", "staging"} {
		t.Run(when, func(t *testing.T) {
			f := newFixture(t, "")
			outside := t.TempDir()
			gittest.Write(t, outside, "new/x.md", "keep\n")
			link := func() {
				if err := os.Symlink(outside, filepath.Join(f.a, "docs")); err != nil {
					t.Fatal(err)
				}
			}
			if when == "preflight" {
				link()
			} else {
				f.hook = func(args []string) {
					if len(args) > 0 && args[0] == "add" {
						link()
					}
				}
			}
			p := &plan{message: "refuse an outside deletion", deletes: []string{"docs/new/x.md"}}
			p.set("inside.md", "new\n")
			_, err := f.clone().land(context.Background(), Policy{Write: "push", Branch: "main"}, p)
			if !errors.Is(err, fsio.ErrLinkRefused) {
				t.Errorf("delete must refuse the escaping path, got %v", err)
			}
			if got, err := os.ReadFile(filepath.Join(outside, "new/x.md")); err != nil || string(got) != "keep\n" {
				t.Errorf("outside file = %q, %v", got, err)
			}
			if _, err := os.Stat(filepath.Join(f.a, "inside.md")); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("refused plan left a write behind: %v", err)
			}
		})
	}
}

func TestAddRefusesDirectoryChangedAfterPreflightBeforeCreatingParents(t *testing.T) {
	f := newFixture(t, `{"write":"pr","branch":"main"}`)
	gittest.Commit(t, f.a, "index an unwritten split topic", IndexFile, seedIndex+"- [New](topics/new/README.md) — new tips\n")
	gittest.Run(t, f.a, "push", "-q")
	outside := t.TempDir()
	backup := filepath.Join(t.TempDir(), "topics")
	swapped := false
	f.hook = func(args []string) {
		if len(args) == 0 || args[0] != "switch" || swapped {
			return
		}
		if err := os.Rename(filepath.Join(f.a, TopicsDir), backup); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(outside, filepath.Join(f.a, TopicsDir)); err != nil {
			t.Fatal(err)
		}
		swapped = true
	}

	_, err := f.clone().Add(context.Background(), AddIn{Topic: "New", Title: "T", Body: "b"})
	if !errors.Is(err, fsio.ErrLinkRefused) || !swapped || !strings.Contains(err.Error(), filepath.Join(f.a, "topics/new")) {
		t.Fatalf("write must refuse and name the changed escaping path: %v, swapped=%v", err, swapped)
	}
	entries, err := os.ReadDir(outside)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("refused write created entries outside the clone: %v", entries)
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
