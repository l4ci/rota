package fsio

import (
	"path/filepath"
	"testing"
)

func TestRelUnderRoot(t *testing.T) {
	// Neither root nor its children need to exist.
	root := filepath.Join(t.TempDir(), "root")
	for _, tt := range []struct {
		name, root, path, rel string
		ok                    bool
	}{
		{".", root, root, ".", true},
		{"..", root, filepath.Dir(root), "..", false},
		{"../x", root, filepath.Join(root, "..", "x"), filepath.FromSlash("../x"), false},
		{"..foo", root, filepath.Join(root, "..foo"), "..foo", true},
		{"absolute outside", root, filepath.Join(root, "..", "elsewhere"), filepath.FromSlash("../elsewhere"), false},
		{"absolute inside", root, filepath.Join(root, "child"), "child", true},
		{"nested", root, filepath.Join(root, "nested", "file"), filepath.FromSlash("nested/file"), true},
		{"relative paths", "root", filepath.FromSlash("root/nested/file"), filepath.FromSlash("nested/file"), true},
		{"incompatible roots", ".", root, "", false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			rel, ok := RelUnderRoot(tt.root, tt.path)
			if rel != tt.rel || ok != tt.ok {
				t.Errorf("RelUnderRoot(%q, %q) = (%q, %v), want (%q, %v)", tt.root, tt.path, rel, ok, tt.rel, tt.ok)
			}
		})
	}
}
