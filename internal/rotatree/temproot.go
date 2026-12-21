package rotatree

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"syscall"

	"github.com/l4ci/rota/internal/fsio"
	"github.com/l4ci/rota/internal/git"
	"github.com/l4ci/rota/internal/rotastate"
)

// IgnoreFile is the temp root's own .gitignore, never temp data itself.
const IgnoreFile = ".gitignore"

// selfIgnore is the content of IgnoreFile: it ignores everything under
// the root, itself included, so a project whose .gitignore predates the root
// still keeps it out of git status, classify and footprint overlap.
const selfIgnore = "*\n"

// TempRoot is the project temp root of the repository a common dir belongs
// to: <main checkout>/.rota/tmp, so a worker's runs and the orchestrator's land
// in one place. ok is false when there is no main checkout (a bare repository)
// or it holds no .rota/ (not a rota project); callers then use the system temp
// dir. It creates nothing.
//
// A .rota or .rota/tmp that is a symlink (a tracked link, say) is no root: it
// would steer workspaces, and the cleanup and reap anchored on the root, out
// of the project.
func TempRoot(commonDir string) (string, bool) {
	main, ok := rotastate.MainCheckout(commonDir)
	if !ok || !realDir(Dir(main)) {
		return "", false
	}
	root := File(main, TmpDir)
	if _, err := os.Lstat(root); err == nil && !realDir(root) {
		return "", false
	}
	return root, true
}

// EnclosingTempRoot is the project temp root that holds dir (dir itself or an
// ancestor), found by path: a review tree prepared there is fenced from git by
// its own empty repository, so git cannot name the project, and the walk up
// stops at the nearest .rota/tmp (IsTempRoot) as rota's root walks do.
// ok is false when that nearest one is no root rota owns under a real .rota/.
func EnclosingTempRoot(dir string) (string, bool) {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return "", false
	}
	if real, err := filepath.EvalSymlinks(abs); err == nil {
		abs = real
	}
	for d := abs; ; {
		if IsTempRoot(d) {
			if realDir(filepath.Dir(d)) && Owned(d) {
				return d, true
			}
			return "", false
		}
		parent := filepath.Dir(d)
		if parent == d {
			return "", false
		}
		d = parent
	}
}

// FindTempRoot is the project temp root of the repository that holds dir, as
// TempRoot names it: nothing is created, so a read-only caller (doctor, reap)
// can use it where TempRootVia would make the directory. ok is false outside
// a repository or rota project.
func FindTempRoot(ctx context.Context, run git.Runner, dir string) (string, bool) {
	cd, err := rotastate.CommonDirVia(ctx, run, dir)
	if err != nil {
		return "", false
	}
	return TempRoot(cd)
}

// TempRootVia is TempRoot for the repository that holds dir, created on first
// use (0700, self-ignoring) and symlink-resolved, so a caller can anchor on it
// as an exact parent. ok is false with a nil error outside a repository or
// rota project; err is a failure to create the root.
func TempRootVia(ctx context.Context, run git.Runner, dir string) (string, bool, error) {
	cd, err := rotastate.CommonDirVia(ctx, run, dir)
	if errors.Is(err, rotastate.ErrNotRepo) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	root, ok := TempRoot(cd)
	if !ok {
		return "", false, nil
	}
	if err := ensureTempRoot(root); err != nil {
		return "", false, err
	}
	if !realDir(root) {
		return "", false, nil
	}
	real, err := filepath.EvalSymlinks(root)
	if err != nil {
		return "", false, err
	}
	return real, true, nil
}

// ensureTempRoot creates root (0700) and its self-ignoring .gitignore when
// either is missing. An existing root must belong to the current user and is
// set back to 0700, so no other user can reach what rota keeps there; an
// existing .gitignore is left as it is.
func ensureTempRoot(root string) error {
	if err := os.MkdirAll(root, 0o700); err != nil {
		return err
	}
	fi, err := os.Lstat(root)
	if err != nil {
		return err
	}
	if !mine(fi) {
		return fmt.Errorf("%s belongs to another user", root)
	}
	if fi.Mode().Perm() != 0o700 {
		if err := os.Chmod(root, 0o700); err != nil {
			return err
		}
	}
	ignore := filepath.Join(root, IgnoreFile)
	if _, err := os.Lstat(ignore); err == nil || !os.IsNotExist(err) {
		return err
	}
	return fsio.WriteFileAtomicMode(ignore, []byte(selfIgnore), 0o600)
}

// Owned reports whether root is a temp root rota made: a real directory (not a
// symlink) of the current user holding the self-ignoring IgnoreFile. Reap
// removes entries only under an owned root.
func Owned(root string) bool {
	return InspectTempRoot(root).Owned
}

// TempRootCheck classifies the ownership proof without changing the root.
// A missing root has no finding. Hint offers marker repair only for a real,
// current-user root and a regular marker owned by the current user.
type TempRootCheck struct {
	Owned        bool
	Detail, Hint string
}

// SkipWarning includes the repair in standalone reap output. Doctor reports
// it separately, even when it also runs the disk census.
func (c TempRootCheck) SkipWarning() string {
	if c.Detail == "" {
		return ""
	}
	return c.Detail + "; tmp candidates skipped; " + c.Hint
}

// InspectTempRoot is the shared fail-closed classification for doctor and reap.
// In particular, a marker symlink is never read as ownership proof.
func InspectTempRoot(root string) TempRootCheck {
	if root == "" {
		return TempRootCheck{}
	}
	unsafe := func(reason string) TempRootCheck {
		return TempRootCheck{Detail: reason + "; tmp reaping disabled", Hint: "inspect the temp root manually; do not replace symlinked or foreign-owned paths"}
	}
	fi, err := os.Lstat(root)
	if os.IsNotExist(err) {
		return TempRootCheck{}
	}
	if err != nil {
		return unsafe(fmt.Sprintf("cannot inspect temp root %s: %v", root, err))
	}
	if !fi.IsDir() {
		return unsafe(root + " is not a real temp directory (possibly a symlink)")
	}
	if !mine(fi) {
		return unsafe(root + " belongs to another user")
	}
	marker := filepath.Join(root, IgnoreFile)
	fi, err = os.Lstat(marker)
	if err != nil {
		return unsafe(fmt.Sprintf("cannot inspect temp-root marker %s: %v", marker, err))
	}
	if !fi.Mode().IsRegular() {
		return unsafe(marker + " is not a regular file (possibly a symlink)")
	}
	if !mine(fi) {
		return unsafe(marker + " belongs to another user")
	}
	unexpected := func() TempRootCheck {
		return TempRootCheck{Detail: marker + " has unexpected content; tmp reaping disabled",
			Hint: "from the main checkout, confirm `rota git tmp-dir` names this directory, move the marker to a unique backup outside the repository, then rerun `rota git tmp-dir` (see docs/usage/doctor-and-reap.md#repairing-the-temp-root-marker)"}
	}
	if fi.Size() != int64(len(selfIgnore)) {
		return unexpected()
	}
	f, err := os.OpenFile(marker, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return unsafe(fmt.Sprintf("cannot read temp-root marker %s: %v", marker, err))
	}
	defer f.Close()
	opened, err := f.Stat()
	if err != nil || !opened.Mode().IsRegular() || !mine(opened) || !os.SameFile(fi, opened) {
		return unsafe("cannot verify opened temp-root marker " + marker)
	}
	// Bound the read even if the file grows after Lstat.
	b, err := io.ReadAll(io.LimitReader(f, int64(len(selfIgnore)+1)))
	if err != nil {
		return unsafe(fmt.Sprintf("cannot read temp-root marker %s: %v", marker, err))
	}
	if string(b) != selfIgnore {
		return unexpected()
	}
	return TempRootCheck{Owned: true}
}

// realDir reports whether path is a directory reached without following a
// symlink at path itself.
func realDir(path string) bool {
	fi, err := os.Lstat(path)
	return err == nil && fi.IsDir()
}

// mine reports whether fi belongs to the current user.
func mine(fi os.FileInfo) bool {
	st, ok := fi.Sys().(*syscall.Stat_t)
	return ok && int(st.Uid) == os.Getuid()
}
