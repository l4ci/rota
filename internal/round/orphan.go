package round

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/l4ci/rota/internal/backlog"
	"github.com/l4ci/rota/internal/blockedby"
	"github.com/l4ci/rota/internal/marker"
	"github.com/l4ci/rota/internal/roundcfg"
	"github.com/l4ci/rota/internal/tracker"
	"github.com/l4ci/rota/internal/worker"
)

// An orphaned PR (#4666) is an open round PR no slot holds and no queued record
// carries: its slot was reaped, or its claim released. transfer adopts it by
// writing the queued record it lost, so everything after is the queued path.

// orphanPRs is the open round-branch PRs of an unheld issue, in this
// repository, that head or close it; none when a slot or a record has it.
func (e Env) orphanPRs(ctx context.Context, be backlog.Backend, reg worker.Registry, it backlog.Item) ([]tracker.PR, error) {
	if len(reg.Holders(it.ID, worker.HolderOpts{})) > 0 || reg.QueuedIssue(it.ID) != nil {
		return nil, nil
	}
	if s, q := reg.BundleHolder(it.ID, worker.HolderOpts{}); s != nil || q != nil {
		return nil, nil
	}
	prs, err := e.listOpenPRs(ctx, be)
	if err != nil {
		return nil, err
	}
	var out []tracker.PR
	for _, pr := range prs {
		if !pr.SameRepository || !worker.RoundBranch(pr.Branch) {
			continue
		}
		if _, ok := e.issuesOfPRs([]tracker.PR{pr}, "")[it.IssueKey()]; ok {
			out = append(out, pr)
		}
	}
	return out, nil
}

// onlyOrphan is the one PR of prs (orphanPRs) a slot can take over, the zero PR
// for none. It refuses a bundle's PR, which one slot cannot rebuild from the
// forge, and two PRs, between which nothing here can choose.
func (e Env) onlyOrphan(it backlog.Item, prs []tracker.PR) (tracker.PR, error) {
	switch {
	case len(prs) == 0:
		return tracker.PR{}, nil
	case len(prs) > 1:
		var refs []string
		for _, pr := range prs {
			refs = append(refs, fmt.Sprintf("#%d", pr.Number))
		}
		return tracker.PR{}, blocked(blockedby.BestOf, "%s has %d open PRs no slot holds (%s): close all but one first", it.ID, len(prs), strings.Join(refs, ", "))
	}
	pr := prs[0]
	for issue := range e.issuesOfPRs(prs, "") {
		if issue != it.IssueKey() {
			return tracker.PR{}, blocked(blockedby.Bundle, "%s shares open PR #%d with %s: an orphaned bundle is not adopted; close the PR or finish it by hand", it.ID, pr.Number, issue.Ref())
		}
	}
	return pr, nil
}

// orphanPR is the open PR of it that a transfer adopts, the zero PR for none.
func (e Env) orphanPR(ctx context.Context, be backlog.Backend, reg worker.Registry, it backlog.Item) (tracker.PR, error) {
	prs, err := e.orphanPRs(ctx, be, reg, it)
	if err != nil {
		return tracker.PR{}, err
	}
	return e.onlyOrphan(it, prs)
}

// leftoverClaims is the open claims on id that its gone owner left behind:
// `<name>@<round>` of the PR branch's agent or a roster slot that is no longer
// in the registry, or of the receiver itself. Any other claim refuses, the
// support machine's seen from main and a main claim seen from support included.
func (e Env) leftoverClaims(be Board, reg worker.Registry, id, agent, receiver string) ([]string, error) {
	st, err := statusOf(be, id)
	if err != nil || st == nil {
		return nil, err
	}
	set := e.Round
	support := e.supportClaims(be, id, "")
	claims := openClaimsOf(st)
	for _, c := range claims {
		gone := false
		if name, _, ok := marker.ParseClaimID(c); ok && !slices.Contains(support, c) {
			gone = name == receiver || reg.Slot(name) == nil && (name == agent || slices.Contains(set.Roster, name))
			if set.Role == roundcfg.RoleSupport && set.Support != "" && !strings.HasPrefix(name, set.Support+"-") {
				gone = false
			}
		}
		if !gone {
			return nil, blocked(blockedby.Claimed, "%s is claimed by %s", id, c)
		}
	}
	return claims, nil
}

// orphanRecord is the queued record the orphaned pr of id gets back, and the
// leftover claims to release with the old claim.
func (e Env) orphanRecord(be Board, reg worker.Registry, id, receiver string, pr tracker.PR, rnd int) (*worker.QueuedPR, []string, error) {
	agent, _, _ := strings.Cut(pr.Branch, "/")
	claims, err := e.leftoverClaims(be, reg, id, agent, receiver)
	if err != nil {
		return nil, nil, err
	}
	rec := &worker.QueuedPR{Issue: id, Branch: pr.Branch, PR: pr.URL, Base: pr.Base, From: agent, Round: rnd,
		ReviewSeen: worker.ReviewBaseline(e.Now()), Adopted: true}
	if len(claims) > 0 {
		rec.ClaimID = claims[0]
		rec.From, _, _ = marker.ParseClaimID(claims[0])
	}
	return rec, claims, nil
}

// assignOrphan is `round assign --accept-open-pr --agent` onto an orphaned PR:
// it is Transfer, so both verbs adopt alike. done is false when there is
// nothing to adopt and assign goes its own way: no orphan, the agent's own
// branch (a redo), a hold on the item, or a flag only assign can honor.
func (e Env) assignOrphan(ctx context.Context, root string, be Board, o AssignOpts, it *backlog.Item) (res Assigned, done bool, err error) {
	if !o.AcceptOpenPR || o.Agent == "" || o.CheckOnly || len(o.Bundle) > 0 || o.TakeOver || o.ReclaimStale != "" {
		return res, false, nil
	}
	if _, _, err := o.checkFlags(e.Round); err != nil {
		return res, false, nil // assign's own path reports it
	}
	reg, err := worker.LoadRegistry(root)
	if err != nil {
		return res, false, err
	}
	res = Assigned{ID: it.ID, Type: it.Type, Agent: o.Agent}
	// An adoption that failed after binding the agent resumes here.
	rec, s := reg.QueuedIssue(it.ID), reg.Slot(o.Agent)
	resume := rec != nil && rec.Adopted && s != nil && worker.NormID(s.HeldID()) == worker.NormID(it.ID)
	if !resume {
		prs, err := e.orphanPRs(ctx, be, reg, *it)
		if err != nil || !slices.ContainsFunc(prs, func(pr tracker.PR) bool { return !strings.HasPrefix(pr.Branch, o.Agent+"/") }) {
			return res, false, nil // a list error is assign's to tolerate
		}
		held, err := e.readHolds(ctx, be)
		if err != nil {
			return res, false, err
		}
		for _, h := range held.of(be, *it, openNumbers(prs)) {
			if h.Name == e.NeedsHuman || !o.AcceptNeedsHuman || !e.overridable(h.Name) {
				return res, false, nil
			}
		}
		if _, err := e.onlyOrphan(*it, prs); err != nil {
			return res, true, err
		}
	}
	var topics string
	if len(o.DecisionTopics) > 0 {
		if topics, err = decisionBriefContext(root, o.DecisionTopics); err != nil {
			return res, true, err
		}
	}
	t, err := e.Transfer(ctx, root, be, TransferOpts{Issue: it.ID, To: o.Agent, Decisions: o.SettledAnswers, decisionContext: topics,
		AcceptOverlap: o.AcceptOverlap, Tier: o.Tier, TierReason: o.TierReason, Kind: o.Kind, Model: o.Model})
	res.Branch, res.Dispatched, res.Changed, res.Warnings = t.Branch, t.Dispatched, t.Changed, t.Warnings
	res.Host, res.Brief, res.Worktree = t.Host, t.Brief, t.Worktree
	if len(o.Siblings) > 0 {
		res.Warnings = append(res.Warnings, "--siblings is not carried into the brief of an adopted PR")
	}
	if now := worker.LoadRegistryTolerant(root).Slot(o.Agent); now != nil && worker.NormID(now.HeldID()) == worker.NormID(it.ID) {
		res.Kind, res.Tier, res.Model, res.TierReason = now.Kind(), now.Tier(), now.Model(), strings.TrimSpace(o.TierReason)
	}
	return res, true, err
}
