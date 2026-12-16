package fsio

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

// maxLinkHops bounds the symlinks followed while resolving one path.
const maxLinkHops = 40

// ErrLinkRefused is wrapped by every refusal to write through a symlink: a
// project file that resolves outside the project, and a link whose target rota
// cannot write (its directory is missing or read-only). The message names the
// path and its target. It is the user's layout, not a rota bug (exit 5).
var ErrLinkRefused = errors.New("refusing to write through symlink")

// WriteUserFile atomically rewrites a per-user file rota manages (such as
// ~/.claude/settings.json). A symlink stays in place and its target is written,
// wherever it points, and an existing file keeps its permission bits; a new
// file is created as WriteFileAtomic creates it. State rota owns keeps
// WriteFileAtomic, and paths that refuse symlinks must check before they call
// either writer (SymlinkIn).
func WriteUserFile(path string, data []byte) error {
	target, via, err := resolveOrRefuse(path)
	if err != nil {
		return err
	}
	return writeTarget(path, target, via, data, 0o666)
}

// WriteProjectFile is WriteUserFile for a file inside the project at root (an
// instructions file, project settings). A cloned repository chooses its own
// links, so the path is written only when it resolves, through every link on
// the way, under root and outside root's .git (CheckProjectFile). root must be
// set: there is no unbounded project write.
func WriteProjectFile(root, path string, data []byte) error {
	return WriteProjectFileMode(root, path, data, 0o666)
}

// WriteProjectFileMode is WriteProjectFile with perm for a new file, subject
// to the process umask. An existing file keeps its permission bits.
func WriteProjectFileMode(root, path string, data []byte, perm os.FileMode) error {
	target, via, err := checkProjectFile(root, path)
	if err != nil {
		return err
	}
	return writeTarget(path, target, via, data, perm)
}

// CheckProjectFile resolves path, through linked parent directories and a
// linked file alike, and returns the file it leads to. It refuses with
// ErrLinkRefused a result outside root or inside root's .git. Callers that
// create directories call it first, so nothing is created outside the project.
func CheckProjectFile(root, path string) (string, error) {
	target, _, err := checkProjectFile(root, path)
	return target, err
}

func checkProjectFile(root, path string) (target, via string, err error) {
	if root == "" {
		return "", "", fmt.Errorf("fsio: project file %s written without a project root", path)
	}
	realRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		return "", "", fmt.Errorf("%w: project root %s cannot be resolved: %s", ErrLinkRefused, root, cause(err))
	}
	if target, via, err = resolveOrRefuse(path); err != nil {
		return "", "", err
	}
	rel, ok := RelUnderRoot(realRoot, target)
	first, _, _ := strings.Cut(filepath.ToSlash(rel), "/")
	if !ok || strings.EqualFold(first, ".git") {
		return "", "", refuseLink(path, target, via, "outside the project; rota writes a project file only inside the project")
	}
	return target, via, nil
}

// resolveOrRefuse is resolvePath with a path rota cannot resolve (a link
// loop, an unreadable component) refused as the user's layout.
func resolveOrRefuse(path string) (target, via string, err error) {
	target, via, err = resolvePath(path)
	if err != nil {
		return "", "", fmt.Errorf("%w: %s cannot be resolved: %s", ErrLinkRefused, path, cause(err))
	}
	return target, via, nil
}

// writeTarget writes target, which path resolves to, keeping its mode or
// using perm for a new file. When path went through a link (via), a failure
// is the user's layout and is refused naming path, the link and the target.
func writeTarget(path, target, via string, data []byte, perm os.FileMode) error {
	if via != "" {
		if _, err := os.Stat(filepath.Dir(target)); errors.Is(err, os.ErrNotExist) {
			return refuseLink(path, target, via, "whose directory does not exist; create it or remove the link")
		}
	}
	fi, err := os.Stat(target)
	if errors.Is(err, os.ErrNotExist) {
		err = writeFileAtomic(target, data, perm, false)
	} else if err == nil {
		err = WriteFileAtomicMode(target, data, fi.Mode().Perm())
	}
	if err != nil && via != "" {
		return refuseLink(path, target, via, "which rota cannot write: "+cause(err))
	}
	return err
}

// refuseLink names path, the link it goes through (path itself or a linked
// ancestor) and the file it resolves to.
func refuseLink(path, target, via, why string) error {
	switch via {
	case "":
		return fmt.Errorf("%w: %s resolves to %s, %s", ErrLinkRefused, path, target, why)
	case filepath.Clean(path):
		return fmt.Errorf("%w: %s links to %s, %s", ErrLinkRefused, path, target, why)
	}
	return fmt.Errorf("%w: %s resolves through the link %s to %s, %s", ErrLinkRefused, path, via, target, why)
}

// cause is the bare reason of a file-system error, without the temp-file path.
func cause(err error) string {
	var pe *os.PathError
	if errors.As(err, &pe) {
		return pe.Err.Error()
	}
	return err.Error()
}

// errAfterMissing: the kernel cannot open a "..", "." or "/" after a missing
// component, so readers see no file there; resolving it would let a write
// replace a file the read never saw, or create a file where a directory is
// named.
var errAfterMissing = errors.New(`"..", "." or "/" after a missing component`)

// resolvePath is filepath.EvalSymlinks that tolerates a missing tail: it
// follows every link in path, a dangling one included, and returns the
// absolute file path leads to, and via, the first symlink it followed ("" for
// none). It walks one component at a time and never cleans the path first, so
// ".." applies to the directory reached so far, as the kernel applies it.
// Components past a missing one are kept as spelled; a "..", "." or empty
// component among them (a trailing "/" included), in
// the path or a link target, is an error, as it is for the kernel, and so is
// any component after a file that is not a directory. A loop is an error.
func resolvePath(path string) (target, via string, err error) {
	sep := string(filepath.Separator)
	if !filepath.IsAbs(path) {
		wd, err := os.Getwd()
		if err != nil {
			return "", "", err
		}
		path = wd + sep + path
	}
	todo := strings.Split(path, sep)
	cur, hops, missing := sep, 0, false
	for len(todo) > 0 {
		c := todo[0]
		todo = todo[1:]
		switch c {
		case "", ".", "..":
			if missing {
				return "", "", &os.PathError{Op: "resolve", Path: cur, Err: errAfterMissing}
			}
			if c == ".." {
				cur = filepath.Dir(cur)
			}
			continue
		}
		next := filepath.Join(cur, c)
		fi, err := os.Lstat(next)
		if err == nil && fi.Mode()&os.ModeSymlink == 0 && !fi.IsDir() && len(todo) > 0 {
			// The kernel fails any component after a file with ENOTDIR.
			return "", "", &os.PathError{Op: "resolve", Path: next, Err: syscall.ENOTDIR}
		}
		if errors.Is(err, os.ErrNotExist) || err == nil && fi.Mode()&os.ModeSymlink == 0 {
			missing = missing || err != nil
			cur = next
			continue
		}
		if err != nil {
			return "", "", err
		}
		if hops++; hops > maxLinkHops {
			return "", "", &os.PathError{Op: "readlink", Path: next, Err: syscall.ELOOP}
		}
		if via == "" {
			via = next
		}
		dest, err := os.Readlink(next)
		if err != nil {
			return "", "", err
		}
		if filepath.IsAbs(dest) {
			cur = sep
		}
		todo = append(strings.Split(dest, sep), todo...)
	}
	return cur, via, nil
}
