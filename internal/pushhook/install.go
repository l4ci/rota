// Package pushhook installs the worker's git effect-level push guard.
package pushhook

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/l4ci/rota/internal/git"
)

// Directory is private to one linked worktree's git directory.
func Directory(ctx context.Context, run git.Runner, wt string) (string, error) {
	r := git.Repo{Dir: wt, Runner: run}
	gd, ok, err := r.Output(ctx, "rev-parse", "--absolute-git-dir")
	if err != nil {
		return "", err
	}
	if !ok || !filepath.IsAbs(gd) {
		return "", fmt.Errorf("cannot resolve absolute worker git directory")
	}
	cd, ok, err := git.CommonDirVia(ctx, run, wt)
	if err != nil || !ok || filepath.Clean(gd) == filepath.Clean(cd) {
		return "", fmt.Errorf("push hook requires a linked worker worktree")
	}
	return filepath.Join(gd, "rota-hooks"), nil
}

// Install sets worktree-local hooksPath, retaining the project's hook directory.
// Other hooks are linked through; pre-push checks policy before chaining.
func Install(ctx context.Context, run git.Runner, wt string) error {
	dir, err := Directory(ctx, run, wt)
	if err != nil {
		return err
	}
	r := git.Repo{Dir: wt, Runner: run}
	current, ok, err := r.Output(ctx, "config", "--get", "core.hooksPath")
	if err != nil {
		return err
	}
	if current != dir {
		if !ok {
			cd, _, err := git.CommonDirVia(ctx, run, wt)
			if err != nil {
				return err
			}
			current = filepath.Join(cd, "hooks")
		} else if !filepath.IsAbs(current) {
			current = filepath.Join(wt, current)
		}
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(dir, "project-path"), []byte(current), 0o600); err != nil {
			return err
		}
	}
	original, err := os.ReadFile(filepath.Join(dir, "project-path"))
	if err != nil {
		return err
	}
	entries, err := os.ReadDir(string(original))
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	for _, ent := range entries {
		if ent.Name() == "pre-push" {
			continue
		}
		target := filepath.Join(dir, ent.Name())
		if _, err := os.Lstat(target); os.IsNotExist(err) {
			if err := os.Symlink(filepath.Join(string(original), ent.Name()), target); err != nil {
				return err
			}
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "pre-push"), []byte("#!/bin/sh\nexec rota hook pre-push \"$@\"\n"), 0o755); err != nil {
		return err
	}
	// Enabling worktree config must not make shared core.worktree/core.bare
	// settings apply to linked worktrees. Refuse that unusual layout rather
	// than silently change how the main checkout is interpreted.
	enabled, _, err := r.Output(ctx, "config", "--bool", "extensions.worktreeConfig")
	if err != nil {
		return err
	}
	if enabled != "true" {
		for _, key := range []string{"core.worktree", "core.bare"} {
			value, present, err := r.Output(ctx, "config", "--local", "--get", key)
			if err != nil {
				return err
			}
			if present && (key == "core.worktree" || strings.EqualFold(value, "true")) {
				return fmt.Errorf("move shared %s to main worktree config before installing worker hooks", key)
			}
		}
		if err := r.Check(ctx, "config", "--local", "extensions.worktreeConfig", "true"); err != nil {
			return err
		}
	}
	return r.Check(ctx, "config", "--worktree", "core.hooksPath", dir)
}

// ProjectHook returns the saved hook path, interpreted from the worker root.
func ProjectHook(ctx context.Context, run git.Runner, wt string) (string, error) {
	dir, err := Directory(ctx, run, wt)
	if err != nil {
		return "", err
	}
	b, err := os.ReadFile(filepath.Join(dir, "project-path"))
	if err != nil {
		return "", err
	}
	return filepath.Join(string(b), "pre-push"), nil
}
