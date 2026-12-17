package worker

import (
	"context"

	"github.com/l4ci/rota/internal/postgate"
)

// Landing adapts round execution and state to the postgate lifecycle ports.
func (e Env) Landing(release func(root, issue, slot string) error) postgate.Env {
	return postgate.Env{Runner: e, Git: e.Git, Book: landingBook{e, release}}
}

type landingBook struct {
	env     Env
	release func(root, issue, slot string) error
}

func (b landingBook) ReleaseSlice(root, issue, slot string) error {
	if b.release == nil || slot == "" {
		return nil
	}
	return b.release(root, issue, slot)
}
func (b landingBook) ClearItemStart(root, issue string) error { return ClearItemStart(root, issue) }
func (b landingBook) ClearBestOf(root, issue string) error    { return ClearBestOf(root, issue) }
func (b landingBook) ClearBounces(root, issue string) error {
	store, err := b.env.BounceStore(root)
	if err != nil {
		return err
	}
	return store.Clear(issue)
}
func (b landingBook) PostReviewBounce(root, branch, pr, head, why string) error {
	_, err := b.env.PostReviewBounce(root, branch, pr, head, why)
	return err
}
func (b landingBook) Targets(root string, args []string) (map[string]postgate.GateTarget, error) {
	targets, err := ResolveGateTargets(root, args)
	if err != nil {
		return nil, err
	}
	out := make(map[string]postgate.GateTarget, len(targets))
	for name, t := range targets {
		out[name] = postgate.GateTarget{Name: t.Name, Branch: t.Branch, PR: t.PR, Issue: t.Issue}
	}
	return out, nil
}
func (b landingBook) Remote(ctx context.Context, root string) (string, bool) {
	name, err := b.env.Remote(root)
	if err != nil {
		return "", false
	}
	// A failed probe reads as not found: the caller refuses a recorded PR
	// without the remote, so it never falls through to forge traffic.
	exists, err := b.env.remoteExists(ctx, root, name)
	return name, err == nil && exists
}
