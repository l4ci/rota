package fsio

import "path/filepath"

// RelUnderRoot returns path relative to root and whether it is lexically
// contained by root. The root itself is included (rel == "."); callers that
// require a strict descendant must also exclude ".". A name such as "..foo"
// is local, while ".." and paths that escape root are not.
//
// It does not resolve symlinks or require either path to exist. Callers must
// resolve symlinks first when they need physical rather than lexical containment.
// On failure rel is the value returned by filepath.Rel and must not be used.
func RelUnderRoot(root, path string) (rel string, ok bool) {
	rel, err := filepath.Rel(root, path)
	return rel, err == nil && filepath.IsLocal(rel)
}
