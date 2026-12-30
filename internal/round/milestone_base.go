package round

import (
	"context"
	"fmt"
	"github.com/l4ci/rota/internal/blockedby"

	"github.com/l4ci/rota/internal/backlog"
	"github.com/l4ci/rota/internal/milestone"
	"github.com/l4ci/rota/internal/worker"
)

// milestoneTarget is the first active milestone the issue is tagged to, "" for
// none. It reads the tags and the milestone store only: no git, so a caller
// that polls (the reconcile pass) can compare before it asks origin anything.
func milestoneTarget(be backlog.Backend, it *backlog.Item) (string, error) {
	if len(milestone.IDs(it.Fields.Get("milestone"))) == 0 {
		return "", nil
	}
	active, err := activeMilestoneIDs(be)
	if err != nil {
		return "", err
	}
	if tags := activeTags(*it, active); len(tags) > 0 {
		return tags[0], nil
	}
	return "", nil
}

// milestoneBase is the branch the issue targets: milestone/<id> for the first
// milestone it is tagged to that is active, "" for an untagged issue, one
// tagged only to a milestone that is not active, or a project whose origin
// holds no milestone branches (no origin remote, so none was ever cut). An
// active milestone whose branch origin lacks keeps the round base, with a
// warning.
func (e Env) milestoneBase(ctx context.Context, root string, be Board, it *backlog.Item) (base, warning string, err error) {
	id, err := milestoneTarget(be, it)
	if err != nil || id == "" {
		return "", "", err
	}
	remote, err := e.remote(root)
	if err != nil {
		return "", "", err
	}
	if res, err := e.Git(ctx, root, "remote", "get-url", remote); err != nil || res.ExitCode != 0 {
		return "", "", nil
	}
	branch := milestone.Branch(id)
	has, err := e.remoteHas(ctx, root, remote, branch)
	if err != nil {
		return "", "", err
	}
	if !has {
		// An active milestone from before branches were cut: its issues
		// keep the round base rather than stall.
		return "", fmt.Sprintf("%s is tagged to active milestone %s, but %s has no %s: it keeps the round base (run `rota milestone status %s --to active` to cut it)", it.ID, id, remote, branch, id), nil
	}
	return branch, "", nil
}

// remoteHas asks the remote itself whether it has branch. A remote that cannot
// answer is a fetch refusal, never "no".
func (e Env) remoteHas(ctx context.Context, root, remote, branch string) (bool, error) {
	res, err := e.Git(ctx, root, "ls-remote", "--exit-code", "--heads", remote, "refs/heads/"+branch)
	if err != nil || (res.ExitCode != 0 && res.ExitCode != 2) {
		return false, blocked(blockedby.Fetch, "could not read %s to look for %s (%s)", remote, branch, gitWhy(res.Stderr, err))
	}
	return res.ExitCode == 0, nil
}

// cutOnRoute points the slot at the issue's base and tag, then resets it onto
// branch cut from the given start point ("" for the slot's base). The base goes
// first: the reset and every later verb read the slot's.
func (e Env) cutOnRoute(ctx context.Context, root, agent, id, branch, base, tag, from string) error {
	s := worker.LoadRegistryTolerant(root).Slot(agent)
	// An unbound slot still routed to an earlier issue's base (parked by an older
	// version, or left by a failed assign) goes home first: re-routing it would
	// lose the base its landed commits are judged against. Once the remote has
	// deleted that base, only the registered one is left to judge by.
	if s != nil && s.ClaimID() == "" && s.HomeBase() != "" && !e.routeGone(ctx, root, s.Base()) {
		if _, err := e.Worker.ResetTo(root, agent, "", worker.ParkBranch(agent), false); err != nil {
			return err
		}
	}
	if err := editSlot(root, agent, func(s *worker.Slot) error { s.RouteBase(base); s.SetRoutedTag(tag); return nil }); err != nil {
		return err
	}
	_, err := e.Worker.ResetFrom(root, agent, id, branch, from, false)
	return err
}

// routeGone says the remote answered and no longer has base.
func (e Env) routeGone(ctx context.Context, root, base string) bool {
	remote, err := e.remote(root)
	if err != nil {
		return false
	}
	has, err := e.remoteHas(ctx, root, remote, base)
	return err == nil && !has
}

// fetchBase fetches <remote>/<base> and keeps a local <base> beside it (the
// worktree-side verbs that cut from or compare against a slot's base read the
// local branch), then returns the ref a branch is cut from. A local branch
// that cannot fast-forward (checked out elsewhere) stays as it is.
func (e Env) fetchBase(ctx context.Context, root, base string) (string, error) {
	remote, err := e.remote(root)
	if err != nil {
		return "", err
	}
	res, err := e.Git(ctx, root, "fetch", "-q", remote, base)
	if err != nil || res.ExitCode != 0 {
		return "", blocked(blockedby.Fetch, "could not fetch %s/%s to cut the branch from (%s)", remote, base, gitWhy(res.Stderr, err))
	}
	from := remote + "/" + base
	if res, err := e.Git(ctx, root, "rev-parse", "--verify", "--quiet", "refs/heads/"+base); err == nil && res.ExitCode != 0 {
		if res, err := e.Git(ctx, root, "branch", base, from); err != nil || res.ExitCode != 0 {
			return "", blocked(blockedby.Fetch, "could not create %s from %s (%s)", base, from, gitWhy(res.Stderr, err))
		}
	} else {
		e.Git(ctx, root, "fetch", "-q", remote, base+":"+base)
	}
	return from, nil
}
