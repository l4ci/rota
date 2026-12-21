package reap

import (
	"context"
	"fmt"
	"strings"

	"github.com/l4ci/rota/internal/postgate"
)

// CleanupLanded removes only the named, confirmed round topic. It never scans
// candidates or mutates a worktree. Ownership comes from the captured registry,
// never a branch-name pattern. Every missing protection fails closed.
func CleanupLanded(ctx context.Context, in Input, req postgate.CleanupRequest) postgate.CleanupResult {
	out := postgate.CleanupResult{Request: req}
	hold := func(why string) postgate.CleanupResult { out.Holds = append(out.Holds, why); return out }
	if req.Round <= 0 || req.Issue == "" || req.PR == "" || req.Branch == "" || req.LocalHead == "" || req.Head == "" || req.Base == "" || req.MergeCommit == "" {
		return hold("missing landing ownership evidence")
	}
	if in.Refresh == nil {
		return hold("fresh live set unavailable")
	}
	rep, err := in.Refresh(ctx)
	if err != nil {
		return hold("live set unreadable: " + err.Error())
	}
	in.Report = rep
	s, err := newState(ctx, in)
	if err != nil {
		return hold(err.Error())
	}
	if !s.hostOK {
		return hold("host unavailable")
	}
	if s.checkedOut[req.Branch] || s.live.Branch(req.Branch) || protectedBranch(req.Branch, req.Base) {
		return hold("checked out, active or protected")
	}
	probe := func(args ...string) (string, error) {
		r, err := in.Git(ctx, s.root, args...)
		if err != nil {
			return "", err
		}
		if r.ExitCode != 0 {
			return "", fmt.Errorf("git %s: %s", strings.Join(args, " "), strings.TrimSpace(r.Stderr))
		}
		return strings.TrimSpace(r.Stdout), nil
	}
	ref := "refs/heads/" + req.Branch
	if _, err := probe("check-ref-format", ref); err != nil {
		return hold("invalid topic ref")
	}
	// Reject symbolic topics explicitly and delete with --no-deref as well,
	// so even replacement by a symbolic ref cannot affect its target.
	symbolic, err := in.Git(ctx, s.root, "symbolic-ref", "-q", ref)
	if err != nil || symbolic.ExitCode != 1 {
		return hold("symbolic topic or ref type unverifiable")
	}
	tip, err := probe("rev-parse", "--verify", ref)
	if err != nil {
		return hold("topic missing or unverifiable")
	}
	if tip != req.LocalHead {
		return hold("topic tip moved since ownership capture")
	}
	// The remote tracking base is the one the gate updated, whereas the local
	// base may be stale. Require the exact landing commit on that actual base.
	if in.Remote == "" {
		return hold("actual remote base unavailable")
	}
	baseRef := "refs/remotes/" + in.Remote + "/" + req.Base
	base, err := probe("rev-parse", "--verify", baseRef+"^{commit}")
	if err != nil {
		return hold("actual base unverifiable")
	}
	merge, err := probe("rev-parse", "--verify", req.MergeCommit+"^{commit}")
	if err != nil || merge == "" {
		return hold("landing commit unverifiable")
	}
	if _, err := probe("merge-base", "--is-ancestor", merge, base); err != nil {
		return hold("landing not on actual base")
	}
	if _, err := probe("merge-base", "--is-ancestor", tip, merge); err != nil {
		return hold("topic tip not covered by confirmed landing")
	}
	if _, err := probe("merge-base", "--is-ancestor", tip, base); err != nil {
		return hold("topic has commits not on actual base")
	}
	// Re-read protections after Git's ancestry probes too: another assignment
	// or checkout may have appeared while those commands ran.
	rep, err = in.Refresh(ctx)
	if err != nil {
		return hold("live set unreadable before removal: " + err.Error())
	}
	in.Report = rep
	s, err = newState(ctx, in)
	if err != nil {
		return hold(err.Error())
	}
	if !s.hostOK || s.checkedOut[req.Branch] || s.live.Branch(req.Branch) {
		return hold("topic acquired a live owner or protection")
	}
	// Compare-and-delete: advancement after the ancestry check cannot lose work.
	if _, err := probe("update-ref", "--no-deref", "-d", ref, tip); err != nil {
		out.Warnings = append(out.Warnings, "could not remove "+req.Branch+": "+err.Error())
		return out
	}
	out.Removed = append(out.Removed, postgate.CleanupEntry{Kind: KindBranch, Name: req.Branch})
	return out
}
