package doctor

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/l4ci/rota/internal/rotatree"
)

func TestTempRootWarningIndependentOfDisk(t *testing.T) {
	for _, disk := range []*Disk{nil, {Path: "/disk", Free: 90, Total: 100}, {Path: "/disk", Free: 1, Total: 100}} {
		for _, min := range []int{0, 10} {
			root := t.TempDir()
			marker := filepath.Join(root, ".gitignore")
			const content = "exported ignore\n"
			if err := os.WriteFile(marker, []byte(content), 0o600); err != nil {
				t.Fatal(err)
			}
			f := &fake{}
			scan := func() ([]string, []string) {
				return nil, []string{rotatree.InspectTempRoot(root).SkipWarning(), "unrelated warning"}
			}
			r := Run(context.Background(), Input{TempRoot: root, ScanLeftovers: scan, Disk: disk, MinFreeDiskPercent: min, Exec: f.exec, Look: f.look})
			if disk.Low(min) {
				hint := statusOf(r, "disk").Hint
				if strings.Contains(hint, "rota git tmp-dir") || !strings.Contains(hint, "unrelated warning") {
					t.Fatalf("duplicate or lost warning: %s", hint)
				}
			}
			c := statusOf(r, "temp-root")
			if c.Status != Warn || !strings.Contains(c.Detail, marker) || !strings.Contains(c.Detail, "unexpected content") || !strings.Contains(c.Hint, "rota git tmp-dir") {
				t.Fatalf("warning missing: %+v", c)
			}
			if b, err := os.ReadFile(marker); err != nil || string(b) != content {
				t.Fatalf("doctor changed marker: %q, %v", b, err)
			}
		}
	}
}

func TestTempRootCheckMissingAndUnsafe(t *testing.T) {
	root := t.TempDir()
	for _, path := range []string{"", filepath.Join(root, "absent")} {
		d := runner{in: Input{TempRoot: path}}
		if c, ok := d.tempRoot(); ok {
			t.Fatalf("missing root: %+v", c)
		}
	}
	marker := filepath.Join(root, ".gitignore")
	target := filepath.Join(t.TempDir(), "keep")
	if err := os.WriteFile(target, []byte("*\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, marker); err != nil {
		t.Fatal(err)
	}
	d := runner{in: Input{TempRoot: root}}
	c, ok := d.tempRoot()
	if !ok || c.Status != Warn || strings.Contains(c.Hint, "rota git tmp-dir") {
		t.Fatalf("unsafe repair hint: %+v", c)
	}
	if b, err := os.ReadFile(target); err != nil || string(b) != "*\n" {
		t.Fatalf("target changed: %q, %v", b, err)
	}
}
