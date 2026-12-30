package worker

import (
	"bytes"
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/l4ci/rota/internal/fsio"
	"github.com/l4ci/rota/internal/jsonx"
)

// SharedDir is what round.sharedDirs did for one directory of one slot.
type SharedDir struct {
	Slot, Dir string
	// Action is linked, kept, unlinked or skipped.
	Action, Reason string
}

// guardLockfiles are the files whose content must match main's for a slot to
// share main's dependency directories: the envSetup lockfiles plus Cargo.lock
// and bun.lockb, which no setup hash reads.
func guardLockfiles(root, wt string) []string {
	names := append([]string(nil), lockfiles...)
	names = append(names, "Cargo.lock", "bun.lockb")
	for _, d := range []string{root, wt} {
		for _, p := range fsio.GlobDir(d, "requirements*.txt") {
			names = append(names, filepath.Base(p))
		}
	}
	return names
}

// lockfilesDiffer reports the first lockfile whose content in the slot is not
// main's, or a read error that prevents comparison. A file absent from both
// is equal.
func lockfilesDiffer(root, wt string) (string, bool, error) {
	for _, n := range guardLockfiles(root, wt) {
		a, err := os.ReadFile(filepath.Join(root, n))
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return n, false, err
		}
		b, err := os.ReadFile(filepath.Join(wt, n))
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return n, false, err
		}
		if !bytes.Equal(a, b) {
			return n, true, nil
		}
	}
	return "", false, nil
}

// safeRel cleans a configured directory and refuses one that leaves the repo.
func safeRel(dir string) (string, bool) {
	c := filepath.Clean(dir)
	if c == "." || filepath.IsAbs(c) || c == ".." || strings.HasPrefix(c, ".."+string(filepath.Separator)) {
		return "", false
	}
	return c, true
}

// shareDeps links each of dirs, paths in the project, from the main checkout
// into wt, the project folder of the slot's worktree.
// It is all or nothing: when any directory cannot be shared (a lockfile differs
// from main's or cannot be read, the directory is missing in main, the slot
// holds a real one), none is, and every link rota made is removed so the slot
// installs its own.
// A link that fails part way also removes the links made earlier in the call.
// shareAll reports that every directory is shared (linked or kept).
func (e Env) shareDeps(root, slot, wt string, dirs []string) (rows []SharedDir, shareAll bool) {
	type item struct{ rel, src, dst, reason string }
	var items []item
	lock, differ, readErr := lockfilesDiffer(root, wt)
	for _, d := range dirs {
		rel, ok := safeRel(d)
		if !ok {
			items = append(items, item{rel: d, reason: "not a path inside the repo"})
			continue
		}
		it := item{rel: rel, src: filepath.Join(root, rel), dst: filepath.Join(wt, rel)}
		switch {
		case readErr != nil:
			it.reason = "cannot compare lockfiles: " + readErr.Error()
		case differ:
			it.reason = lock + " differs from main's"
		case !fsio.IsDir(it.src):
			it.reason = "missing in the main checkout"
		default:
			if fi, err := os.Lstat(it.dst); err == nil && fi.Mode()&os.ModeSymlink == 0 {
				it.reason = "the slot has its own"
			}
		}
		items = append(items, it)
	}
	shareAll = len(items) > 0
	for _, it := range items {
		if it.reason != "" {
			shareAll = false
		}
	}
	for _, it := range items {
		row := SharedDir{Slot: slot, Dir: it.rel}
		ours := it.src != "" && isLinkTo(it.dst, it.src)
		switch {
		case !shareAll:
			row.Action, row.Reason = "skipped", it.reason
			if it.reason == "" {
				row.Reason = "another directory cannot be shared"
			}
			if ours {
				os.Remove(it.dst)
				row.Action = "unlinked"
			}
		case ours:
			row.Action = "kept"
		default:
			// A symlink pointing elsewhere or dangling is replaced.
			os.Remove(it.dst)
			err := os.MkdirAll(filepath.Dir(it.dst), 0o777)
			if err == nil {
				err = os.Symlink(it.src, it.dst)
			}
			if err != nil {
				row.Action, row.Reason = "skipped", err.Error()
				shareAll = false
				// Undo the links this call made or kept before the failure, so
				// envSetup cannot write through them into main's directories.
				for i := range rows {
					if rows[i].Action == "linked" || rows[i].Action == "kept" {
						os.Remove(filepath.Join(wt, rows[i].Dir))
						rows[i].Action = "unlinked"
					}
				}
				break
			}
			row.Action = "linked"
			e.excludeLink(wt, it.rel)
		}
		rows = append(rows, row)
	}
	return rows, shareAll
}

func isLinkTo(path, target string) bool {
	got, err := os.Readlink(path)
	return err == nil && got == target
}

// excludeLink keeps a linked directory out of `git status`: a gitignore line
// like node_modules/ matches a directory, not the symlink that replaces it.
func (e Env) excludeLink(wt, rel string) {
	p, code := e.git(wt, "rev-parse", "--git-path", "info/exclude")
	if code != 0 || p == "" {
		return
	}
	if !filepath.IsAbs(p) {
		p = filepath.Join(wt, p)
	}
	// The file's paths start at the git top, which may lie above wt.
	prefix, _ := e.git(wt, "rev-parse", "--show-prefix")
	// Advisory: a failed write leaves the link showing in `git status`.
	_, _ = fsio.AppendLineUnique(p, "/"+prefix+filepath.ToSlash(rel), 0o644)
}

// slotDeps prepares a slot's dependencies: it shares round.sharedDirs when it
// can, and otherwise runs round.envSetup, which stays hash-skipped. It returns
// what the sharing did. With nothing configured to share it only runs
// envSetup when runSetup is set (pool init), never on a dispatch.
func (e Env) slotDeps(ctx context.Context, root, slot, wt string, cfg DepsConfig, portBase, width int, runSetup ...bool) ([]SharedDir, error) {
	setup, dirs := cfg.EnvSetup, cfg.SharedDirs
	var rows []SharedDir
	shared := false
	if len(dirs) > 0 {
		rows, shared = e.shareDeps(root, slot, wt, dirs)
	}
	if setup != "" && !shared && (len(dirs) > 0 || (len(runSetup) > 0 && runSetup[0])) {
		if _, err := e.envSetup(ctx, slot, wt, setup, portBase, width); err != nil {
			return rows, err
		}
	}
	return rows, nil
}

// SharedList is the `shared` array of the JSON: one object per slot and
// directory, naming the action and, for a skip or unlink, why.
func SharedList(rows []SharedDir) []any {
	out := make([]any, 0, len(rows))
	for _, r := range rows {
		o := jsonx.NewObject()
		o.Set("slot", r.Slot)
		o.Set("dir", r.Dir)
		o.Set("action", r.Action)
		if r.Reason != "" {
			o.Set("reason", r.Reason)
		}
		out = append(out, o)
	}
	return out
}
