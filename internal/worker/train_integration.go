package worker

import (
	"context"
	"errors"
	"fmt"
	"github.com/l4ci/rota/internal/landing"
	"regexp"
	"slices"
	"strings"

	"github.com/l4ci/rota/internal/exitcode"
	"github.com/l4ci/rota/internal/fsio"
	"github.com/l4ci/rota/internal/git"
	"github.com/l4ci/rota/internal/land"
	"github.com/l4ci/rota/internal/rotastate"
	"github.com/l4ci/rota/internal/strutil"
)

// An integration train (`worker train --integration <name>`, #3096) merges its
// members into a pushed integration/r<round>-<name> branch instead of landing
// them: the members merge --no-ff onto the branch's tip, the base merges in
// after them, the tip is pushed before verify (so a red tip still leaves a
// branch to fix on) and a green verify is recorded on the branch's registry
// record. One PR from the branch lands everything later, through the gate.

// integrationNameRe is the name part of an integration branch: one ref
// component of letters, digits, - and _, so the branch stays
// integration/r<round>-<name>. With no dot it can be neither ".." nor end in
// git's lock suffix.
var integrationNameRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]*$`)

// integrationOpts refuses the train options an integration train has no
// meaning for: it lands nothing, so it has no green prefix to land; a preview pushes nothing, so it has no branch.
func integrationOpts(o TrainOpts) error {
	if o.Integration == "" {
		if o.Onto != "" {
			return fail(exitcode.ExitUsage, "--onto needs --integration")
		}
		return nil
	}
	if o.Onto != "" {
		if !integrationNameRe.MatchString(o.Onto) {
			return fail(exitcode.ExitUsage, fmt.Sprintf("--onto %q is not a valid branch name component", o.Onto))
		}
		if o.Onto == o.Integration {
			return fail(exitcode.ExitUsage, "an integration branch cannot stack on itself")
		}
	}
	if !integrationNameRe.MatchString(o.Integration) {
		return fail(exitcode.ExitUsage, fmt.Sprintf("--integration %q is not a valid branch name component", o.Integration))
	}
	for flag, set := range map[string]bool{"--land-green": o.LandGreen, "--plan": o.Plan} {
		if set {
			return fail(exitcode.ExitUsage, "--integration cannot be combined with "+flag)
		}
	}
	return nil
}

// resolveOnto points a stacked train (`--onto a`) at the open integration
// branch it stacks on: that branch is the train's base, so the members and a's
// tip merge onto it and its PR targets it. The base the caller gave must be
// the one a integrates into, since that is where b returns when a lands.
func resolveOnto(root string, o TrainOpts) (TrainOpts, string, error) {
	if o.Onto == "" {
		return o, "", nil
	}
	reg, err := LoadRegistry(root)
	if err != nil {
		return o, "", err
	}
	round, ok := reg.Round()
	if !ok {
		return o, "", fail(exitcode.ExitResolution, "no round recorded: an integration branch is named for its round (rota round start)")
	}
	branch := IntegrationBranch(round, o.Onto)
	rec, ok := reg.IntegrationByBranch(branch)
	switch {
	case !ok:
		return o, "", fail(exitcode.ExitRefused, fmt.Sprintf("--onto %s: %s is not an open integration (rota has no record of it)", o.Onto, branch))
	case rec.Landed:
		return o, "", fail(exitcode.ExitRefused, fmt.Sprintf("--onto %s: %s already landed; train onto %s without --onto", o.Onto, branch, rec.Base))
	case rec.Base != o.Base:
		return o, "", fail(exitcode.ExitUsage, fmt.Sprintf("--onto %s: %s integrates into %s, not %s; pass --base %s", o.Onto, branch, rec.Base, o.Base, rec.Base))
	}
	o.Base = branch
	return o, rec.Base, nil
}

// refuseIntegrationPRs refuses a train with an integration PR among its
// members: a train lands its members without the integration preflight and
// lock (moved members, the verified-tip binding, the member bookkeeping), so
// that PR lands through `rota worker gate` alone.
func refuseIntegrationPRs(root string, targets []string) error {
	reg, err := LoadRegistry(root)
	if err != nil {
		return err
	}
	for _, tg := range targets {
		ref := tg
		if gt, err := reg.GateTargetAny(tg); err == nil && gt.PR != "" {
			ref = gt.PR
		}
		if rec, ok := reg.IntegrationByPR(ref); ok && !rec.Landed {
			return fail(exitcode.ExitUsage, fmt.Sprintf("%s is the PR of integration branch %s: land it with `rota worker gate %s`, not in a train", tg, rec.Branch, tg))
		}
	}
	return nil
}

// WithIntegrationLock serializes the trains of one integration branch. It is
// not the land lock: an integration train moves no base, so a long verify of
// it never holds up another landing.
//
// Exported for the callers outside the package that publish what a train
// recorded (the integration PR body).
func (e Env) WithIntegrationLock(ctx context.Context, root, name string, fn func() error) error {
	common, err := rotastate.CommonDirVia(ctx, e.Git, root)
	if err != nil {
		return err
	}
	return fsio.LockedCtx(ctx, rotastate.File(common, "integration-"+name), landLockTimeout, fn)
}

// integrationPlan starts the record of the run: the branch named for the
// round, carrying the earlier record when the branch has one.
func integrationPlan(reg Registry, o TrainOpts, ontoBase string, withPR, targets int) (*landing.Integration, error) {
	if withPR != targets {
		return nil, fail(exitcode.ExitUsage, "an integration train merges PRs: every member needs an open PR")
	}
	round, ok := reg.Round()
	if !ok {
		return nil, fail(exitcode.ExitResolution, "no round recorded: an integration branch is named for its round (rota round start)")
	}
	it := landing.Integration{Name: o.Integration, Branch: IntegrationBranch(round, o.Integration), Round: round, Base: o.Base}
	if o.Onto != "" {
		it.Onto, it.OntoBase = o.Base, ontoBase
	}
	if rec, ok := reg.IntegrationByBranch(it.Branch); ok {
		if rec.Landed {
			return nil, fail(exitcode.ExitRefused, fmt.Sprintf("%s already landed; name a new integration", it.Branch))
		}
		if rec.Base != o.Base {
			why := ""
			if rec.Onto != "" {
				why = fmt.Sprintf(" (it is stacked on %s: pass --onto %s)", rec.Onto, rec.OntoName())
			}
			return nil, fail(exitcode.ExitRefused, fmt.Sprintf("%s integrates into %s, not %s%s", it.Branch, rec.Base, o.Base, why))
		}
		it = rec
	}
	return &it, nil
}

// integrationStart is the commit the scratch tree starts at: the pushed
// branch's tip, else the base. A pushed tip must descend from the tip rota
// recorded, or commits reviewed by the since-range rule could be rewritten.
func (t *trainRun) integrationStart(p *trainPlanning) (string, bool, error) {
	it, res := p.integration, &p.res
	ref := p.rem() + "/" + it.Branch
	tip, code := t.git(t.root, "rev-parse", "--verify", "--quiet", ref+"^{commit}")
	if code != 0 {
		if it.Assembled != "" {
			done, err := trainBrokeResult(res, fmt.Sprintf("%s is recorded but gone from %s; delete its record or name a new integration", it.Branch, p.rem()))
			return "", done, err
		}
		return p.baseSHA, false, nil
	}
	if it.Assembled == "" {
		return "", true, fail(exitcode.ExitRefused, fmt.Sprintf("%s exists on %s but rota has no record of it; name a new integration", it.Branch, p.rem()))
	}
	descends, err := t.isAncestor(t.root, it.Assembled, tip)
	if err != nil {
		return "", true, fail(exitcode.ExitUnavailable, fmt.Sprintf("could not compare %s with the tip rota assembled (%s): %v", it.Branch, strutil.ShortSHA(it.Assembled), err))
	}
	if !descends {
		return "", true, fail(exitcode.ExitRefused, fmt.Sprintf("%s at %s does not descend from the tip rota assembled (%s): it was rewritten", it.Branch, strutil.ShortSHA(tip), strutil.ShortSHA(it.Assembled)))
	}
	return tip, false, nil
}

// skipIntegrated drops the members whose pinned head the branch already
// holds; a member whose head moved since its merge stays and merges again.
func (t *trainRun) skipIntegrated(p *trainPlanning, start string) {
	res := &p.res
	var ms []landing.TrainMember
	var heads []string
	for i, m := range res.Members {
		// An unreadable pin counts as not integrated: the member merges again.
		if held, err := t.isAncestor(t.root, p.heads[i], start); err == nil && held {
			res.Notes = append(res.Notes, fmt.Sprintf("INTEGRATED %s — %s is already merged into %s", m.Target, strutil.ShortSHA(p.heads[i]), p.integration.Branch))
			continue
		}
		ms, heads = append(ms, m), append(heads, p.heads[i])
	}
	res.Members, p.heads = ms, heads
}

// assembleIntegration merges the base into the scratch tree after the
// members, pushes the tip to the integration branch and records it.
func (t *trainRun) assembleIntegration(p *trainPlanning) (bool, error) {
	e, ctx, o, res, it := t.e, t.ctx, t.o, &p.res, p.integration
	merges := append([]string{}, p.tips[1:]...)
	run := e.Git.In(ctx, p.scratch)
	before := p.tips[len(p.tips)-1]
	tip, err := land.LandLocal(land.LocalPorts{Git: run, Recover: land.RecoveryGit(ctx, e.Git, p.scratch)},
		land.LocalRequest{Head: p.baseSHA, Base: "scratch tree", Message: land.SyncSubject(o.Base, it.Branch)})
	if err != nil {
		if errors.As(err, new(*land.PostMergeError)) {
			return trainBrokeResult(res, err.Error())
		}
		res.Verdict = landing.GateMergeFailed
		res.Err, res.Hint = land.Classify(err).Refusal(land.Words{
			Failed:   fmt.Sprintf("TRAIN-FAIL integration — merging %s into %s in the scratch tree failed", o.Base, it.Branch),
			Conflict: fmt.Sprintf("TRAIN-FAIL integration — merging %s into %s conflicts in: {paths}", o.Base, it.Branch),
		})
		return true, nil
	}
	if tip != before {
		merges = append(merges, tip)
	}
	p.intTip = tip
	// A plain push: one that is not a fast-forward is refused by the remote,
	// so a fix pushed to the branch since this run started is never lost.
	if out, code := t.git(t.root, "push", "-q", p.rem(), tip+":refs/heads/"+it.Branch); code != 0 {
		res.Verdict = landing.GateBaseMoved
		res.Err = fmt.Sprintf("BASE-MOVED train — pushing %s to %s/%s failed: %s; nothing landed", strutil.ShortSHA(tip), p.rem(), it.Branch, strings.TrimSpace(out))
		res.Hint = "re-run the train: it starts from the branch's new tip"
		return true, nil
	}
	reg, err := LoadRegistry(t.root)
	if err != nil {
		return true, err
	}
	for i, m := range res.Members {
		im := landing.IntegrationMember{Target: m.Target, PR: m.PR, Branch: m.Branch, Head: p.heads[i], Issue: memberIssue(reg, m), Bundle: m.Bundle}
		if j := memberIndex(it.Members, m.Target); j >= 0 {
			it.Members[j] = im
		} else {
			it.Members = append(it.Members, im)
		}
	}
	for j, m := range it.Members {
		// An unreadable head leaves the member pending.
		if !m.Pending {
			continue
		}
		if held, err := t.isAncestor(t.root, m.Head, tip); err == nil && held {
			it.Members[j].Pending, it.Members[j].Conflicts = false, nil
		}
	}
	if it.Start == "" {
		it.Start = p.baseSHA
	}
	it.Assembled = tip
	it.RotaMerges = append(it.RotaMerges, merges...)
	it.VerifiedTip, it.VerifiedBase = "", ""
	if err := RecordIntegration(t.root, *it); err != nil {
		return true, err
	}
	rec := *it
	res.Integration = &rec
	t.phase("integration: pushed %s at %s", it.Branch, strutil.ShortSHA(tip))
	return false, nil
}

// memberIssue is the item a member PR closes: the one its check gate
// resolved (an external PR's comes from its branch name), else its slot's.
func memberIssue(reg Registry, m landing.TrainMember) string {
	if m.ResolvedIssue != "" {
		return m.ResolvedIssue
	}
	if gt, err := reg.GateTargetAny(m.Target); err == nil {
		return gt.Issue
	}
	return ""
}

func memberIndex(ms []landing.IntegrationMember, target string) int {
	for i, m := range ms {
		if m.Target == target {
			return i
		}
	}
	return -1
}

// integrationLand replaces land for an integration train: a verified tip is
// recorded, and nothing lands on the base.
func (t *trainRun) integrationLand(p trainPlan, result landing.TrainResult, prefix trainVerified) (landing.TrainResult, error) {
	res := cloneTrainResult(result)
	if prefix.passing < len(res.Members) {
		return res, nil
	}
	branch := p.integration.Branch
	// Only a verify that ran records the tip: a --no-verify run (or one with
	// an empty test.full) checked nothing, so the gate must verify it itself.
	if len(res.Verified) == 0 {
		res.Notes = append(res.Notes, fmt.Sprintf("INTEGRATION-UNVERIFIED %s — no test.full command ran; the gate verifies the final tip before it lands", branch))
	} else if err := UpdateIntegration(t.root, branch, func(it *landing.Integration) {
		it.VerifiedTip, it.VerifiedBase = p.intTip, p.baseSHA
	}); err != nil {
		return res, err
	}
	reg, err := LoadRegistry(t.root)
	if err != nil {
		return res, err
	}
	if rec, ok := reg.IntegrationByBranch(branch); ok {
		res.Integration = &rec
	}
	if res.Verdict == "" {
		res.Verdict = landing.GatePass
	}
	res.SHA = strutil.ShortSHA(p.intTip)
	return res, nil
}

// verifiedSuffix is the tail of every verdict key for the first k members, in
// the shape trainKey builds it (see verifyRun.key).
func (p trainPlan) verifiedSuffix(k int) string {
	if p.integration != nil {
		return "|" + p.tipOf(k) + "|"
	}
	return "|" + p.baseSHA + "|" + strings.Join(p.heads[:k], ",")
}

// tipOf is the commit verified for the first k members; for every member of
// an integration train it is the pushed tip, which carries the base merge.
func (p trainPlan) tipOf(k int) string {
	if p.integration != nil && k == len(p.heads) {
		return p.intTip
	}
	if k < len(p.tips) {
		return p.tips[k]
	}
	return ""
}

// integrationConflict handles a member that does not merge onto the branch:
// it is no culprit. The members before it are pushed as usual, the member is
// recorded as pending with the paths, and the train answers interaction, so
// the CLI files the item a worker resolves on the branch. Nothing is verified.
func (t *trainRun) integrationConflict(p *trainPlanning, failed int, paths []string) (bool, error) {
	res, it := &p.res, p.integration
	pending := res.Members[failed]
	pendingHead := p.heads[failed]
	res.Members, p.heads, p.tips = res.Members[:failed], p.heads[:failed], p.tips[:failed+1]
	if done, err := t.assembleIntegration(p); done || err != nil {
		return done, err
	}
	im := landing.IntegrationMember{Target: pending.Target, PR: pending.PR, Branch: pending.Branch, Head: pendingHead, Bundle: pending.Bundle, Pending: true, Conflicts: paths}
	reg, err := LoadRegistry(t.root)
	if err != nil {
		return true, err
	}
	im.Issue = memberIssue(reg, pending)
	if j := memberIndex(it.Members, im.Target); j >= 0 {
		it.Members[j] = im
	} else {
		it.Members = append(it.Members, im)
	}
	if err := RecordIntegration(t.root, *it); err != nil {
		return true, err
	}
	rec := *it
	res.Integration = &rec
	res.Interaction = append([]string{pending.Target}, t.touching(p, it.Members, pending.Target, paths)...)
	res.Verdict, res.Culprit = landing.GateInteraction, ""
	res.Err = fmt.Sprintf("TRAIN-INTERACTION %s — %s does not merge onto %s: conflict in %s; the members before it are pushed, nothing is verified or landed",
		strings.Join(res.Interaction, ", "), pending.Branch, it.Branch, land.ConflictList(paths))
	res.Hint = t.integrationInteractionHint(*it, res.Interaction)
	return true, nil
}

// integrationInteractionHint says where an integration branch's interaction
// or conflict is fixed: on the branch, through the interaction item the CLI
// files, never on a member branch, whose review would no longer hold.
func (t *trainRun) integrationInteractionHint(it landing.Integration, members []string) string {
	return fmt.Sprintf("bounce neither of %s and change no member branch: the fix goes on %s through the interaction item this train files (INTERACTION-ITEM); "+
		"assign it with `rota round assign <item>` (its slot is cut from %s and its PR targets it), land that PR with `rota worker gate <slot> --base %s`, then re-run `rota worker train %s %s`",
		strings.Join(members, ", "), it.Branch, it.Branch, it.Branch, strings.Join(t.o.Targets, " "), it.TrainFlags())
}

// touching names the merged members whose change touches one of paths, the
// members a conflicting member collides with.
func (t *trainRun) touching(p *trainPlanning, ms []landing.IntegrationMember, except string, paths []string) []string {
	var out []string
	for _, m := range ms {
		if m.Target == except || m.Pending {
			continue
		}
		// Both names of a rename: a member that moved a file away collides too.
		files, err := git.DiffFiles(t.ctx, t.e.Git, t.root, p.baseSHA+"..."+m.Head)
		if err != nil {
			continue
		}
		if slices.ContainsFunc(files, func(f string) bool { return slices.Contains(paths, f) }) {
			out = append(out, m.Target)
		}
	}
	return out
}
