// Package sourceguard supplies repository traversal for source guard tests.
package sourceguard

import (
	"io/fs"
	"path/filepath"

	"github.com/l4ci/rota/internal/testiso"
)

// Walk visits regular files under root in lexical order. The predicate receives
// the on-disk path and a slash-separated path relative to root.
// Generated/dependency/fixture trees, project scratch, nested checkouts and
// symlinks are never source. Each invocation walks once; fixture mutations
// between invocations are visible.
//
// rota:tree-scan
func Walk(root string, visit func(path, rel string) error) error {
	root = filepath.Clean(root)
	return filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if path != root {
			if d.IsDir() || d.Name() == ".git" {
				switch d.Name() {
				case ".git", ".worktrees", "vendor", "node_modules", "testdata", "dist":
					if d.IsDir() {
						return filepath.SkipDir
					}
					return nil
				}
			}
			if testiso.ProjectTemp(root, path, d) || testiso.NestedCheckout(root, path, d) {
				return filepath.SkipDir
			}
		}
		if !d.Type().IsRegular() {
			return nil
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		return visit(path, filepath.ToSlash(rel))
	})
}
