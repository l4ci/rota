package worker

import (
	"context"
	"encoding/json"
	"os"
	"strings"

	"github.com/l4ci/rota/internal/git"
	"github.com/l4ci/rota/internal/rotatree"
)

// ScratchOwner resolves only explicit registry targets, never SHA coincidence.
func (e Env) ScratchOwner(root string, t GateTarget) rotatree.ScratchOwner {
	round, slot, attempt := t.Round, t.OwnerSlot, t.OwnerAttempt
	if t.External || t.Issue == "" || (!t.Queued && t.Attempt == "") {
		return rotatree.ScratchOwner{}
	}
	if !t.Queued {
		round = e.LedgerRound(root)
		slot = t.Name
		attempt = t.Attempt
	}
	return rotatree.ScratchOwner{Round: round, Slot: slot, Attempt: attempt, Issue: t.Issue, Branch: t.Branch, PR: t.PR}
}

func (e Env) captureScratchOwners(ctx context.Context, root string, args []string) []rotatree.ScratchOwner {
	targets, err := ResolveGateTargets(root, args)
	if err != nil {
		return nil
	}
	var owners []rotatree.ScratchOwner
	for _, arg := range args {
		t, ok := targets[arg]
		if !ok {
			return nil
		}
		o := e.ScratchOwner(root, t)
		if !o.Valid() || o.PR == "" {
			return nil
		}
		r, err := (git.Repo{Dir: root, Runner: e.Git}).Run(ctx, "rev-parse", "--verify", "refs/heads/"+o.Branch)
		if err != nil || r.ExitCode != 0 || strings.TrimSpace(r.Stdout) == "" {
			return nil
		}
		o.Head = strings.TrimSpace(r.Stdout)
		owners = append(owners, o)
	}
	return owners
}

type scratchOwnersKey struct{}

func (e Env) scratchContext(ctx context.Context) context.Context {
	if len(e.scratchOwners) == 0 {
		return ctx
	}
	b, err := json.Marshal(e.scratchOwners)
	if err != nil {
		return ctx
	}
	return context.WithValue(ctx, scratchOwnersKey{}, string(b))
}

// verificationLogDir attributes the aggregate failure log without redirecting
// the command's TMPDIR. Passing logs retain their existing immediate disposal.
func (e Env) verificationLogDir(ctx context.Context) (string, func(bool)) {
	fallback := e.Getenv("TMPDIR")
	noop := func(bool) {}
	if len(e.scratchOwners) == 0 || e.scratchRoot == "" {
		return fallback, noop
	}
	root, ok, err := rotatree.TempRootVia(ctx, e.Git, e.scratchRoot)
	if err != nil || !ok {
		return fallback, noop
	}
	dir, err := os.MkdirTemp(root, "rota-gate-logs-")
	if err != nil {
		return fallback, noop
	}
	if err := rotatree.MarkScratch(dir, "gate", e.scratchOwners); err != nil {
		_ = os.Remove(dir)
		return fallback, noop
	}
	return dir, func(keep bool) {
		if !keep {
			_ = os.RemoveAll(dir)
		}
	}
}
