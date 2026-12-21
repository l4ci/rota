package worker

import (
	"context"
	"encoding/json"
	"os"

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

func (e Env) captureScratchOwners(_ context.Context, root string, args []string) []rotatree.ScratchOwner {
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

// checkedScratchHead attributes gate artifacts only after the PR identity and
// pushed head match. Copy owners because gate stages share the initial snapshot.
func (e Env) checkedScratchHead(branch, pr, head string) Env {
	owners := append([]rotatree.ScratchOwner(nil), e.scratchOwners...)
	for i := range owners {
		if owners[i].Branch == branch && owners[i].PR == pr {
			owners[i].Head = head
		}
	}
	e.scratchOwners = owners
	return e
}
