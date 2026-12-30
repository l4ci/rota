package cli

import (
	"context"
	"fmt"

	"github.com/l4ci/rota/internal/backlog"
	"github.com/l4ci/rota/internal/blockedby"
	"github.com/l4ci/rota/internal/config"
	"github.com/l4ci/rota/internal/proof"
	"github.com/l4ci/rota/internal/repos"
	"github.com/l4ci/rota/internal/tracker"
)

// Backend selection: the one place in cli that reads issues.source, builds a
// file backend, or asks a backend for a tracker capability. Verbs state what
// they need (any backend, file-only, issue-only) and get the refusal policy,
// the warn wiring and the capability lookup from here.
//
// Documented exception: the file-mode-only proof store builds
// backlog.File{Root:} itself; it is a file store by definition and cannot
// import cli.

// backendMode reads issues.source of the project at root: what the configured
// backend can do (IssueIDs is the tracker test) and the loaded config. An invalid value is a corrupt
// config (contract, shared definitions): exit 70, never a quiet fall back.
func backendMode(d *Deps, root string) (caps backlog.Capabilities, cfg any, err error) {
	return modeOf(d.Config(root))
}

// backendMode is the package backendMode on the invocation's memoized config
// (Ctx.Project), so a verb and preflight read issues.source from one load.
func (c *Ctx) backendMode(root string) (backlog.Capabilities, any, error) {
	return modeOf(c.projectConfig(root))
}

// modeOf judges a loaded config: the backend's capabilities and a valid forge.
func modeOf(cfg any) (caps backlog.Capabilities, _ any, err error) {
	caps, err = backlog.CapabilitiesFor(cfg)
	if err == nil {
		_, err = config.ForgeProvider(cfg)
	}
	if err != nil {
		return backlog.Capabilities{}, nil, &Error{Exit: ExitInternal, Message: err.Error()}
	}
	return caps, cfg, nil
}

// issueBackend reports whether issues.source is a tracker.
func issueBackend(d *Deps, root string) (bool, error) {
	caps, _, err := backendMode(d, root)
	if err != nil {
		return false, err
	}
	return caps.IssueIDs, nil
}

// issueBackend is the package issueBackend on the memoized config.
func (c *Ctx) issueBackend(root string) (bool, error) {
	caps, _, err := c.backendMode(root)
	if err != nil {
		return false, err
	}
	return caps.IssueIDs, nil
}

// modeRoot is the project root and whether issues.source is a tracker.
func modeRoot(c *Ctx) (root string, issue bool, err error) {
	root, err = c.Root()
	if err != nil {
		return "", false, err
	}
	issue, err = c.issueBackend(root)
	if err != nil {
		return "", false, err
	}
	return root, issue, nil
}

// fileBackend is the file backend at root, for reads and writes that are file
// mode by definition (the corpus, the refactor counters).
func fileBackend(root string) *backlog.File { return &backlog.File{Root: root} }

// backlogScope finds the project root and checks --repo against the registry (exit
// 3 for an unregistered name, before any check of the verb's own). A file-mode
// umbrella keeps one backlog at its root, so a valid scope needs nothing more;
// issue mode narrows the backend to the sub-repo in openBacklog.
func backlogScope(c *Ctx) (string, error) {
	root, err := c.Root()
	if err != nil {
		return "", err
	}
	if _, err := c.RepoPath(); err != nil {
		return "", err
	}
	return root, nil
}

// openBacklog selects the backlog backend from issues.source. A file-only verb
// under issues is refused (exit 4, backend) before the tracker is built. In an
// umbrella, issue mode opens one tracker per sub-repo, built on first use;
// --repo narrows reads and bare references to one sub-repo and names the
// capture target, and a capture with none goes to the sub-repo the working
// directory is in. Backend notices go to stderr and into the envelope's
// warnings.
func openBacklog(c *Ctx, root string, fileOnly bool, hint string) (backlog.Backend, error) {
	return openBacklogVia(c, root, fileOnly, hint, nil)
}

// backlogOpener opens the backlog when a caller first needs it. Wrapped in
// sync.OnceValues it is shared by one verb run: later calls get the same
// backend, or the same error to put through the caller's own policy.
type backlogOpener func() (backlog.Backend, error)

// openBacklogVia is openBacklog with the tracker constructor swapped, for a
// caller that already shares one tracker per directory (doctor's remote scan).
func openBacklogVia(c *Ctx, root string, fileOnly bool, hint string, via func(context.Context, string) (backlog.Tracker, error)) (backlog.Backend, error) {
	caps, cfg, err := c.backendMode(root)
	if err != nil {
		return nil, err
	}
	if caps.IssueIDs && fileOnly {
		return nil, &backlog.RefusedError{BlockedBy: blockedby.Backend, Hint: hint, Err: backlog.ErrWrongBackend,
			Msg: `not available when issues.source is a tracker`}
	}
	cwd, _ := c.deps().Getwd()
	return backlog.Open(c.Context(), root, cfg, backlog.Options{
		Scope:       c.Repo,
		Git:         c.deps().Git,
		Cwd:         cwd,
		CountProof:  proof.CountRows,
		LookupProof: proof.Lookup,
		Today:       c.deps().Today,
		Warn:        func(msg string) { c.Warn("%s", msg) },
		NoteLimit:   c.deps().Getenv("ROTA_NOTE_LIMIT"),
		NewTracker: func(ctx context.Context, dir string) (backlog.Tracker, error) {
			if via != nil {
				return via(ctx, dir)
			}
			tr, err := c.deps().NewTracker(ctx, dir, cfg)
			if it, ok := tr.(tracker.IssueTracker); ok && err == nil {
				if note := tracker.AssumedNote(it); note != "" {
					c.Warn("%s", note) // a read on a guessed github; writes refuse
				}
			}
			return tr, err
		},
		NewForge: func(ctx context.Context, dir string) (backlog.PRForge, error) {
			return c.deps().forge(ctx, cfg, "", dir)
		},
	})
}

// openBacklogFile opens the backlog for a file-only verb: a refusal (exit 4,
// backend) under issues, else the file backend's FileOps.
func openBacklogFile(c *Ctx, root, hint string) (backlog.FileOps, error) {
	be, err := openBacklog(c, root, true, hint)
	if err != nil {
		return nil, err
	}
	ops, ok := be.(backlog.FileOps)
	if !ok {
		return nil, &Error{Exit: ExitInternal, Message: "backlog backend " + be.Name() + " has no file operations"}
	}
	return ops, nil
}

// openIssueBackend opens the issue backend for an issue-only verb. An unknown
// --repo is exit 3 and the file backend is refused (RefusedError, backend; map
// it with backlogFail, or backlogFailRead for a read-only verb). At an
// umbrella root a verb that acts on one sub-repo (perRepo) needs --repo
// (exit 2).
func openIssueBackend(c *Ctx, hint string, perRepo bool) (backlog.IssueBackend, error) {
	root, err := backlogScope(c)
	if err != nil {
		return nil, err
	}
	caps, _, err := c.backendMode(root)
	if err != nil {
		return nil, err
	}
	if !caps.IssueIDs {
		return nil, &backlog.RefusedError{BlockedBy: blockedby.Backend, Hint: hint, Err: backlog.ErrWrongBackend,
			Msg: c.Path + ` is not available when issues.source is file`}
	}
	if perRepo && c.Repo == "" && repos.Umbrella(root) {
		// Scope S: inside a sub-repo the verb acts on it; only the umbrella
		// root itself needs --repo.
		if cwd, err := c.deps().Getwd(); err != nil || backlog.CwdSubRepo(c.deps().Git, cwd, repos.Load(root)) == "" {
			return nil, Usage("%s from the umbrella root needs --repo <name>", c.Path)
		}
	}
	be, err := openBacklog(c, root, false, hint)
	if err != nil {
		return nil, err
	}
	ib, ok := be.(backlog.IssueBackend)
	if !ok {
		return nil, &Error{Exit: ExitInternal, Message: fmt.Sprintf("%s: backend %T has no issue verbs", c.Path, be)}
	}
	return ib, nil
}
