package hook

import (
	"fmt"
	"path/filepath"
	"strings"

	"github.com/l4ci/rota/internal/rotatree"
)

// GitFunc runs `git <args>` in dir and returns trimmed stdout; a non-zero exit
// is an error.
type GitFunc func(dir string, args ...string) (string, error)

// GuardRequest is one PreToolUse call the guard has to decide on. Nothing in it
// reads the process: the caller supplies the decoded payload, the worker's slot, a
// fallback cwd and the git runner.
type GuardRequest struct {
	// Payload is the hook's decoded input.
	Payload Payload
	// Slot is the worker's slot name (ROTA_SLOT).
	Slot string
	// DefaultCwd is used when the payload carries no cwd.
	DefaultCwd string
	// Bases returns the branches the guard protects besides main and master
	// (nil when unresolved). Called at most once, and only when a line reaches
	// a check that needs it. Nil means unresolved.
	Bases func() []string
	// Git runs git for the guard. Required whenever a Bash line reaches a git
	// check; DecideGuard panics on nil there.
	Git GitFunc
}

// DecideGuard returns "" when the call may proceed, else the one-line reason it
// may not. A non-Bash tool and an empty command all
// pass, so the guard never blocks a build step on its own malfunction.
func DecideGuard(r GuardRequest) string {
	tool, command := r.Payload.String("tool_name"), r.Payload.String("tool_input", "command")
	if (tool != "" && tool != "Bash") || command == "" {
		return ""
	}
	cwd := r.Payload.CwdOr(r.DefaultCwd)
	return Guard(command, GuardEnv{
		Cwd:      cwd,
		Bases:    once(r.Bases),
		Worktree: once(func() string { return slotWorktree(cwd, r.Slot, r.Git) }),
		Branch: func(dir string) (string, error) {
			return r.Git(dir, "branch", "--show-current")
		},
		Toplevel: func(dir string) (string, error) {
			return r.Git(dir, "rev-parse", "--show-toplevel")
		},
		Upstream: func(dir string) (string, string, error) {
			// for-each-ref prints nothing and exits 0 for a branch with no
			// upstream, so a non-zero exit is a real read failure, not "none".
			ref, err := r.Git(dir, "symbolic-ref", "--quiet", "HEAD")
			if err != nil {
				return "", "", err
			}
			// A remote name may hold a slash, so the branch comes from
			// remoteref and is never cut out of the short form (#4828).
			out, err := r.Git(dir, "for-each-ref", "--format=%(upstream:short)%09%(upstream:remoteref)", ref)
			if err != nil || out == "" {
				return "", "", err
			}
			up, remoteRef, ok := strings.Cut(out, "\t")
			if !ok || remoteRef == "" {
				return "", "", fmt.Errorf("no remote branch for upstream %s", up)
			}
			return up, strings.TrimPrefix(remoteRef, "refs/heads/"), nil
		},
		Config: func(dir string) (map[string][]string, error) {
			out, err := r.Git(dir, "config", "--list", "-z")
			if err != nil {
				return nil, err
			}
			cfg := map[string][]string{}
			for _, entry := range strings.Split(out, "\x00") {
				k, v, _ := strings.Cut(entry, "\n")
				cfg[k] = append(cfg[k], v)
			}
			return cfg, nil
		},
	})
}

// once memoises a getter; nil stays nil so "no getter" reads as unknown.
func once[T any](f func() T) func() T {
	if f == nil {
		return nil
	}
	var v T
	var done bool
	return func() T {
		if !done {
			v, done = f(), true
		}
		return v
	}
}

// PreToolRequest is one PreToolUse call. The caller supplies both decisions'
// inputs; DecidePreTool picks by tool_name and touches only that side. Payload
// and DefaultCwd are shared: DecidePreTool copies them into Recall and Guard.
type PreToolRequest struct {
	Payload    Payload
	DefaultCwd string
	// Recall serves Edit and Write; CanRecall is false when the session has no
	// project root or common dir, which passes those calls silently.
	Recall    RecallRequest
	CanRecall bool
	// Guard serves every other tool; GuardWorker is false outside a worker
	// session (no ROTA_SLOT), which passes silently.
	Guard       GuardRequest
	GuardWorker bool
}

// PreToolDecision is the outcome: Context is recall text to inject, Deny the
// one-line reason the call may not run. At most one is set.
type PreToolDecision struct {
	Context, Deny string
}

// DecidePreTool is the single tool_name split of the PreToolUse hook.
func DecidePreTool(r PreToolRequest) PreToolDecision {
	r.Recall.Payload, r.Recall.DefaultCwd = r.Payload, r.DefaultCwd
	r.Guard.Payload, r.Guard.DefaultCwd = r.Payload, r.DefaultCwd
	switch r.Payload.String("tool_name") {
	case "Edit", "Write":
		if r.CanRecall {
			return PreToolDecision{Context: DecideRecall(r.Recall)}
		}
	default:
		if r.GuardWorker {
			return PreToolDecision{Deny: DecideGuard(r.Guard)}
		}
	}
	return PreToolDecision{}
}

// slotWorktree is the slot's own worktree: the `.worktrees/<slot>` ancestor of
// cwd, else the entry of `git worktree list` with that name. "" when neither.
func slotWorktree(cwd, slot string, git GitFunc) string {
	for d := cwd; d != "" && d != filepath.Dir(d); d = filepath.Dir(d) {
		if filepath.Base(d) == slot && filepath.Base(filepath.Dir(d)) == rotatree.WorktreeRoot {
			return d
		}
	}
	out, err := git(cwd, "worktree", "list", "--porcelain")
	if err != nil {
		return ""
	}
	for _, line := range strings.Split(out, "\n") {
		if p, ok := strings.CutPrefix(line, "worktree "); ok && filepath.Base(p) == slot {
			return p
		}
	}
	return ""
}
