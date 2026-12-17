package cli

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/l4ci/rota/internal/git"
	"github.com/l4ci/rota/internal/proc"
	"github.com/l4ci/rota/internal/pushhook"
	"github.com/l4ci/rota/internal/repos"
	"github.com/l4ci/rota/internal/worker"
)

// hookPrePush is fail-closed: unlike a session notification, a broken check
// must stop the push. Identity comes from the worktree registry, never ROTA_SLOT.
func hookPrePush(c *Ctx, args []string) (Result, error) {
	c.JSON = false
	if len(args) != 2 {
		return Result{}, Usage("hook pre-push needs the remote name and URL supplied by git")
	}
	cwd, err := c.deps().Getwd()
	if err != nil {
		return Result{}, err
	}
	top, ok, err := c.deps().Repo(cwd).Toplevel(c.Context())
	if err != nil || !ok {
		return Result{}, Refused("cannot resolve push worktree")
	}
	poolRoot, poolErr := pushhook.PoolRoot(c.Context(), c.deps().Git, top)
	fallback := poolErr != nil
	if fallback {
		if !errors.Is(poolErr, os.ErrNotExist) {
			return Result{}, prePushPoolRootRefusal(poolErr)
		}
		common, ok, err := git.CommonDirVia(c.Context(), c.deps().Git, top)
		if err != nil {
			return Result{}, prePushPoolRootRefusal(fmt.Errorf("%v; resolve fallback registry: %w", poolErr, err))
		}
		if !ok {
			return Result{}, prePushPoolRootRefusal(poolErr)
		}
		poolRoot = filepath.Dir(common)
	}
	reg, err := worker.LoadRegistry(poolRoot)
	if err != nil {
		if fallback {
			return Result{}, prePushPoolRootRefusal(fmt.Errorf("%v; fallback registry: %w", poolErr, err))
		}
		return Result{}, err
	}
	var slot *worker.Slot
	for _, s := range reg.Slots() {
		if s.Worktree() != "" && repos.Realpath(s.Worktree()) == repos.Realpath(top) {
			slot = s
			break
		}
	}
	if fallback {
		if slot == nil {
			installed, err := prePushWorkerHookPresent(c, top)
			if err != nil {
				return Result{}, prePushPoolRootRefusal(fmt.Errorf("%v; inspect worker hook: %w", poolErr, err))
			}
			if !installed {
				return Result{}, nil
			}
		}
		return Result{}, prePushPoolRootRefusal(poolErr)
	}
	if slot == nil || slot.Branch() == "" || slot.Base() == "" {
		return Result{}, Refused("push worktree has no registered worker branch and base")
	}
	input, err := io.ReadAll(c.Stdin)
	if err != nil {
		return Result{}, err
	}
	if err := pushhook.Check(c.Context(), c.deps().Git, top, slot.Branch(), slot.ProtectedBases(), bytes.NewReader(input)); err != nil {
		return Result{}, Refused("rota pre-push: %v", err)
	}
	path, err := pushhook.ProjectHook(c.Context(), c.deps().Git, top)
	if err != nil {
		return Result{}, err
	}
	info, err := os.Stat(path)
	if os.IsNotExist(err) {
		return Result{}, nil
	}
	if err != nil {
		return Result{}, err
	}
	if info.Mode()&0o111 == 0 {
		return Result{}, nil
	}
	r, err := c.deps().Proc(c.Context(), proc.Cmd{Name: path, Args: args, Dir: top, Timeout: proc.NoTimeout,
		Stdio: &proc.Stdio{In: bytes.NewReader(input), Out: c.Stdout, Err: c.Stderr}})
	if err != nil {
		return Result{}, err
	}
	if r.ExitCode != 0 {
		return Result{}, Failed("project pre-push hook: exit %d", r.ExitCode)
	}
	return Result{}, nil
}

// prePushWorkerHookPresent preserves refusals when the fallback registry is
// outside the owning pool, as in standalone clones or nested rota projects.
func prePushWorkerHookPresent(c *Ctx, top string) (bool, error) {
	dir, err := pushhook.Directory(c.Context(), c.deps().Git, top)
	if err != nil {
		return false, err
	}
	if _, err := os.Lstat(dir); !errors.Is(err, os.ErrNotExist) {
		return true, err
	}
	r, err := c.deps().Git(c.Context(), top, "config", "--path", "--get", "core.hooksPath")
	if err != nil {
		return false, err
	}
	if r.ExitCode == 1 {
		return false, nil
	}
	if r.ExitCode != 0 {
		return false, fmt.Errorf("read core.hooksPath: git exit %d: %s", r.ExitCode, strings.TrimSpace(r.Stderr))
	}
	path := strings.TrimSpace(r.Stdout)
	if !filepath.IsAbs(path) {
		path = filepath.Join(top, path)
	}
	return repos.Realpath(path) == repos.Realpath(dir), nil
}

func prePushPoolRootRefusal(err error) error {
	return Refused("rota pre-push: %v; ask the orchestrator to reinstall worker hooks from the pool checkout with 'rota round start' (round slots) or 'rota worker pool init --slots <n> --base <branch>' (numbered slots)", err)
}
