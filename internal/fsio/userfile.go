package fsio

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

// maxLinkHops bounds the walk along a dangling symlink chain.
const maxLinkHops = 40

// ErrLinkRefused is wrapped by every refusal to write through a symlink: a
// project file's link that leaves the project, and a link whose target rota
// cannot write (its directory is missing or read-only). The message names the
// link and its target. It is the user's layout, not a rota bug (exit 5).
var ErrLinkRefused = errors.New("refusing to write through symlink")

// WriteUserFile atomically rewrites a file the user owns (instruction files,
// harness settings). A symlink stays in place and its target is written, and an
// existing file keeps its permission bits; a new file is created as
// WriteFileAtomic creates it. State rota owns keeps WriteFileAtomic, and paths
// that refuse symlinks must check before they call either (SymlinkIn).
//
// root names the project a project file belongs to: a link there is written
// through only when its target lies under root and outside root's .git, since
// a cloned repository chooses its own links. Pass "" for a per-user file (such
// as ~/.claude/settings.json), whose link may point anywhere.
func WriteUserFile(root, path string, data []byte) error {
	target, err := linkTarget(path)
	if err != nil {
		return err
	}
	if target != path {
		if target, err = checkLink(root, path, target); err != nil {
			return err
		}
	}
	fi, err := os.Stat(target)
	if errors.Is(err, os.ErrNotExist) {
		err = WriteFileAtomic(target, data)
	} else if err == nil {
		err = WriteFileAtomicMode(target, data, fi.Mode().Perm())
	}
	if err != nil && target != path {
		return refuseLink(path, target, "which rota cannot write: "+cause(err))
	}
	return err
}

// checkLink resolves the directory of target, which path links to, and returns
// the resolved target. It refuses a directory it cannot resolve and, when root
// is set, a target outside root or inside root's .git.
func checkLink(root, path, target string) (string, error) {
	dir, err := filepath.EvalSymlinks(filepath.Dir(target))
	if errors.Is(err, os.ErrNotExist) {
		return "", refuseLink(path, target, "whose directory does not exist; create it or remove the link")
	}
	if err != nil {
		return "", refuseLink(path, target, "whose directory rota cannot read: "+cause(err))
	}
	target = filepath.Join(dir, filepath.Base(target))
	if root == "" {
		return target, nil
	}
	realRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		return "", err
	}
	rel, err := filepath.Rel(realRoot, target)
	first, _, _ := strings.Cut(filepath.ToSlash(rel), "/")
	if err != nil || !filepath.IsLocal(rel) || strings.EqualFold(first, ".git") {
		return "", refuseLink(path, target, "outside the project; rota writes a project file's link only inside the project")
	}
	return target, nil
}

func refuseLink(path, target, why string) error {
	return fmt.Errorf("%w: %s links to %s, %s", ErrLinkRefused, path, target, why)
}

// cause is the bare reason of a file-system error, without the temp-file path.
func cause(err error) string {
	var pe *os.PathError
	if errors.As(err, &pe) {
		return pe.Err.Error()
	}
	return err.Error()
}

// linkTarget is the file path leads to: path itself unless it is a symlink. A
// dangling link yields the missing file it points at; a loop is an error.
func linkTarget(path string) (string, error) {
	for range maxLinkHops {
		fi, err := os.Lstat(path)
		if errors.Is(err, os.ErrNotExist) {
			return path, nil
		}
		if err != nil {
			return "", err
		}
		if fi.Mode()&os.ModeSymlink == 0 {
			return path, nil
		}
		next, err := os.Readlink(path)
		if err != nil {
			return "", err
		}
		if !filepath.IsAbs(next) {
			// The link is relative to the directory it really sits in, which
			// differs from the spelled one when a parent is a link too.
			dir, err := filepath.EvalSymlinks(filepath.Dir(path))
			if errors.Is(err, os.ErrNotExist) {
				dir = filepath.Dir(path)
			} else if err != nil {
				return "", err
			}
			next = filepath.Join(dir, next)
		}
		path = next
	}
	return "", &os.PathError{Op: "readlink", Path: path, Err: syscall.ELOOP}
}
