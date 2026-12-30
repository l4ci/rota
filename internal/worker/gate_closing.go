package worker

import (
	"context"
	"fmt"
	"github.com/l4ci/rota/internal/landing"
	"slices"
	"strings"

	"github.com/l4ci/rota/internal/backlog"
	"github.com/l4ci/rota/internal/proof"
	"github.com/l4ci/rota/internal/tracker"
)

// The closing, claim-fence and claim-release steps of the gate. Each judges
// through a small input struct and returns a stepOutcome, so a closing rule
// changes here and is tested without a gate fixture. The gate methods at the
// bottom only feed them from the gate and apply the outcome.

// stepOutcome is what a closing-family check decided. The zero value passes.
// Verdict (with Msg and Hint) refuses the PR; Broke reports a check that could
// not run; Notes are non-fatal and kept whichever way the step ends.
type stepOutcome struct {
	Verdict string
	Msg     string
	Hint    string
	Broke   string
	Notes   []string
}

func (o stepOutcome) stops() bool { return o.Verdict != "" || o.Broke != "" }

// closesInput is what the closing check reads: the PR, the issues it must
// close and, when the forge can say so, what it closes by its own reckoning.
type closesInput struct {
	Slot       string
	PR         string
	Keys       []tracker.IssueKey // the lead issue, then its bundle members
	Source     tracker.ClosingSource
	FinalSlice bool
	Issues     Issues
	Forge      Forge // nil when there is no forge
	// ForgeNumbers: the forge's issue numbers are keys of Issues (Env.issueSide).
	ForgeNumbers bool
}

// checkCloses refuses a PR whose body does not close the slot's issue (a
// closing keyword: `Closes #N`, `Fixes #N`, ...; a key-based tracker: the key in
// the branch or PR title), unless that issue is labelled PartialSliceLabel.
// Without it the merge leaves the issue open with its claim and in-progress
// label, which reconcile reports as drift. A slot holding no issue has nothing
// to check.
func checkCloses(ctx context.Context, in closesInput) stepOutcome {
	if len(in.Keys) == 0 {
		return stepOutcome{}
	}
	out := checkClosingItems(ctx, in)
	if out.stops() {
		return out
	}
	// A bundled slot's PR closes the lead and every member: collect each one the
	// body leaves open, so one refusal names them all.
	var open []tracker.IssueKey
	for _, key := range in.Keys {
		if in.Issues.ClosesIssue(key, in.Source) {
			continue
		}
		is, err := in.Issues.Get(ctx, key, false)
		if err != nil {
			return stepOutcome{Broke: fmt.Sprintf("could not read %s to check for the %s label: %v", key.Ref(), PartialSliceLabel, err), Notes: out.Notes}
		}
		// an issue closed since the assign (a member, or a lead whose number only
		// matched the branch) has nothing left for the body to close
		if is.State == "closed" {
			continue
		}
		if !tracker.HasLabel(in.Issues, is.Labels, PartialSliceLabel) {
			open = append(open, key)
		}
	}
	if len(open) == 0 {
		return out
	}
	refs := refList(open)
	it, them := "it", "them"
	if len(open) == 1 {
		them = it
	}
	if _, numbered := open[0].Number(); numbered {
		lines := "a line `Closes " + open[0].Ref() + "`"
		if len(open) > 1 {
			var each []string
			for _, k := range open {
				each = append(each, "`Closes "+k.Ref()+"`")
			}
			lines = "the lines " + strings.Join(each, ", ")
		}
		return stepOutcome{Verdict: landing.GateNotClosing, Notes: out.Notes,
			Msg:  fmt.Sprintf("GATE %s refused — the body of %s does not close %s, so the merge would leave %s open and claimed; nothing landed", in.Slot, in.PR, refs, them),
			Hint: fmt.Sprintf("add %s to the PR body, or label %s %s if this PR lands only part of %s", lines, refs, PartialSliceLabel, them)}
	}
	return stepOutcome{Verdict: landing.GateNotClosing, Notes: out.Notes,
		Msg:  fmt.Sprintf("GATE %s refused — the branch and title of %s do not name %s, so the merge would leave %s open and claimed; nothing landed", in.Slot, in.PR, refs, them),
		Hint: fmt.Sprintf("put %s in the PR title or branch, or label %s %s if this PR lands only part of %s", refs, refs, PartialSliceLabel, them)}
}

// checkClosingItems refuses closing an item with unmet acceptance or a
// partial-slice parent with slices to come. The forge's closing list includes
// issues beyond the slot's own; it counts only when its numbers name issues of
// this source. FinalSlice exempts only the partial-slice rule;
// when the forge cannot report closing refs, acceptance still checks the
// slot's own items under the tracker's closing convention.
func checkClosingItems(ctx context.Context, in closesInput) stepOutcome {
	var nums []int
	known := false
	var closingErr error
	if in.Forge != nil {
		n, ok := PRRefNumber(in.PR)
		if !ok {
			return stepOutcome{Broke: fmt.Sprintf("cannot read a PR number from '%s' to ask what it closes", in.PR)}
		}
		var err error
		if nums, known, err = in.Forge.ClosingRefs(ctx, n); err != nil {
			// A forge that cannot answer the query is the same as one without the
			// capability: only a positive answer refuses, or every gate dies with it.
			nums, known = nil, false
			closingErr = err
		}
		if !in.ForgeNumbers {
			nums = nil
		}
	}
	// Judge the slot's keys plus the forge's refs. A milestone merge closes the
	// slot's items explicitly even when the forge reports no auto-close refs.
	// The partial-slice rule still follows only the forge's list when known.
	cands := slices.Clone(in.Keys)
	if known {
		for _, n := range nums {
			key := tracker.NumKey(n)
			if !slices.Contains(cands, key) {
				cands = append(cands, key)
			}
		}
	}
	var leaks []tracker.IssueKey
	partial := false
	for _, key := range cands {
		number, numbered := key.Number()
		forgeCloses := known && numbered && slices.Contains(nums, number)
		is, err := in.Issues.Get(ctx, key, false)
		if err != nil {
			if !known {
				continue // preserve the existing optional-read fallback without forge refs
			}
			return stepOutcome{Broke: fmt.Sprintf("could not read %s to check for the %s label: %v", key.Ref(), PartialSliceLabel, err)}
		}
		if is.State != "closed" && (forgeCloses || in.Issues.ClosesIssue(key, in.Source)) && backlog.HasAcceptanceIDs(is.Body) {
			is, err = in.Issues.Get(ctx, key, true)
			if err != nil {
				return stepOutcome{Broke: fmt.Sprintf("could not read acceptance notes on %s: %v", key.Ref(), err)}
			}
			unmet, ignored, err := backlog.UnmetAcceptance(key.Ref(), is.Body, is.Comments, proof.Lookup, backlog.TrustOf(ctx, in.Issues), backlog.NoteTrustOf(ctx, in.Issues))
			if err != nil {
				return stepOutcome{Broke: fmt.Sprintf("could not read acceptance on %s: %v", key.Ref(), err)}
			}
			if len(unmet) > 0 {
				refusal := backlog.AcceptanceRefusalIgnoring(key.String(), unmet, ignored)
				return stepOutcome{Verdict: landing.GateUnmetAcceptance, Msg: fmt.Sprintf("GATE %s refused — %s; nothing landed", in.Slot, refusal.Msg), Hint: refusal.Hint}
			}
		}
		if numbered && (!known || forgeCloses) && !in.FinalSlice && tracker.HasLabel(in.Issues, is.Labels, PartialSliceLabel) {
			partial = true
			leaks = append(leaks, key)
		}
	}
	if !known {
		// An unsupported capability stays optional, but a failed query must be
		// visible even when none of the slot's own items is a partial slice.
		if !partial {
			if closingErr != nil {
				return stepOutcome{Notes: []string{fmt.Sprintf("CLOSING-REFS-UNKNOWN %s — the forge could not report (%v) what %s closes; only slot items were checked for acceptance", in.Slot, closingErr, in.PR)}}
			}
			return stepOutcome{}
		}
		why := "the forge cannot report"
		if closingErr != nil {
			why = fmt.Sprintf("the forge could not report (%v)", closingErr)
		}
		return stepOutcome{Notes: []string{fmt.Sprintf("CLOSING-REFS-UNKNOWN %s — %s what %s closes; the %s check is skipped", in.Slot, why, in.PR, PartialSliceLabel)}}
	}
	if len(leaks) == 0 {
		return stepOutcome{}
	}
	refs := refList(leaks)
	return stepOutcome{Verdict: landing.GateNotClosing,
		Msg:  fmt.Sprintf("GATE %s refused — the forge says %s closes %s, a %s issue with slices still to come; nothing landed", in.Slot, in.PR, refs, PartialSliceLabel),
		Hint: fmt.Sprintf("drop the closing keyword for %s from the PR body (use `Refs`), or, if this is the last slice, remove the %s label from %s or pass --final-slice (train: `--final-slice %s`)", refs, PartialSliceLabel, refs, in.Slot)}
}

// claimInput is what the claim fence reads: the claim the slot holds on each
// issue it works.
type claimInput struct {
	Slot    string
	ClaimID string
	Keys    []tracker.IssueKey
	Issues  Issues
}

// checkClaim fences a PR after another machine reclaimed its issue. A recorded
// claim must still be open; a target with no recorded claim has no fence.
// Unknown claims pass with a note, like other optional forge reads.
func checkClaim(ctx context.Context, in claimInput) stepOutcome {
	var out stepOutcome
	if in.ClaimID == "" {
		return out
	}
	for _, key := range in.Keys {
		held, err := tracker.HeldClaims(ctx, in.Issues, key)
		if err != nil {
			out.Notes = append(out.Notes, fmt.Sprintf("CLAIMS-UNKNOWN %s — could not read claims on %s: %v; the claim check is skipped", in.Slot, key.Ref(), err))
			continue
		}
		if len(held) == 0 || slices.Contains(held, in.ClaimID) {
			continue
		}
		out.Verdict = landing.GateClaimLost
		out.Msg = fmt.Sprintf("GATE %s refused — claim %s no longer holds %s; %s does; nothing landed", in.Slot, in.ClaimID, key.Ref(), strings.Join(held, ", "))
		out.Hint = "the issue was reclaimed: stop the old holder and use the current holder's PR"
		return out
	}
	return out
}

// releaseInput is what the claim release reads: the labels to drop and the
// issues a merged PR closed.
type releaseInput struct {
	Slot   string
	Labels []string // labels.ClosedDrop: the workflow-state set
	Keys   []tracker.IssueKey
	Issues Issues
}

// releaseClaimLabels drops the workflow-state labels (labels.ClosedDrop) and
// claimed:<agent>@<machine> labels from every issue the merged PR closed. The
// forge closes them but leaves the labels, so a label would stop meaning "being
// worked on". An issue still open (the PR landed on a branch other than the
// default, or the forge has not closed it yet) keeps its labels. Best effort: the PR is already merged, so a
// failure is a note, and `rota round reconcile --apply` clears whatever this
// missed.
func releaseClaimLabels(ctx context.Context, in releaseInput) (notes []string) {
	if len(in.Labels) == 0 {
		return nil
	}
	for _, key := range in.Keys {
		if n := releaseClaimLabel(ctx, in, key); n != "" {
			notes = append(notes, n)
		}
	}
	return notes
}

// releaseClaimLabel asks backlog to release a closed issue's workflow labels.
// A failed write leaves a diagnostic; the merge has already landed.
func releaseClaimLabel(ctx context.Context, in releaseInput, key tracker.IssueKey) string {
	drop, err := backlog.CleanupClosedIssueLabels(ctx, in.Issues, key, in.Labels)
	if err == nil {
		return ""
	}
	if len(drop) == 0 {
		return fmt.Sprintf("LABEL-KEPT %s — cannot read %s to release %s: %v", in.Slot, key.Ref(), strings.Join(in.Labels, ", "), err)
	}
	return fmt.Sprintf("LABEL-KEPT %s — cannot remove %s from %s: %v", in.Slot, strings.Join(drop, ", "), key.Ref(), err)
}

// stepCloses runs checkCloses on the slot's PR. It runs under CheckOnly too,
// so a train member is refused before anything merges. A slot with no PR, or
// holding no numeric issue (file backend), has nothing to check.
func (runner gateRun) stepCloses(result landing.GateResult, target GateTarget, forged gateForgeResult, headRef string) (struct{}, landing.GateResult, bool, error) {
	g := runner.operation(result, target, forged)
	g.headRef = headRef
	finish := func(done bool, err error) (struct{}, landing.GateResult, bool, error) {
		return struct{}{}, *g.res, done, err
	}

	keys := g.bundleKeys()
	if g.pr == "" || g.issues == nil || len(keys) == 0 {
		return finish(false, nil)
	}
	info, err := g.prView()
	if err != nil {
		if tracker.IsCLIMissing(err) {
			return finish(false, nil)
		}
		return finish(g.broke(fmt.Sprintf("could not read %s to check it closes %s: %v", g.pr, refList(keys), err)))
	}
	in := closesInput{Slot: g.o.Slot, PR: g.pr, Keys: keys, FinalSlice: g.o.FinalSlice, Issues: g.issues, ForgeNumbers: g.forgeNumbers,
		Source: tracker.ClosingSource{Body: info.Body, Title: info.Title, Branch: info.Head}}
	in.Forge = g.forge
	out := checkCloses(g.ctx, in)
	if out.Verdict == landing.GateNotClosing {
		g.res.SHA, _ = g.git(g.root, "rev-parse", "--short=7", g.headRef)
	}
	if out.Verdict == landing.GateUnmetAcceptance {
		g.res.Notes = append(g.res.Notes, out.Notes...)
		g.gap(out.Verdict, out.Msg, out.Hint)
		return finish(false, nil)
	}
	return finish(g.apply(out))
}

// stepClaim runs checkClaim on the slot's recorded claim.
func (runner gateRun) stepClaim(result landing.GateResult, target GateTarget, forged gateForgeResult, remote bool) (struct{}, landing.GateResult, bool, error) {
	g := runner.operation(result, target, forged)
	g.remote = remote
	finish := func(done bool, err error) (struct{}, landing.GateResult, bool, error) {
		return struct{}{}, *g.res, done, err
	}

	if !g.remote || g.issues == nil || g.target.ClaimID == "" {
		return finish(false, nil)
	}
	return finish(g.apply(checkClaim(g.ctx, claimInput{Slot: g.o.Slot, ClaimID: g.target.ClaimID, Keys: g.bundleKeys(), Issues: g.issues})))
}

// apply records a step outcome on the gate result and reports whether the gate
// stops.
func (g *gateRun) apply(out stepOutcome) (bool, error) {
	g.res.Notes = append(g.res.Notes, out.Notes...)
	switch {
	case out.Broke != "":
		return g.broke(out.Broke)
	case out.Verdict != "":
		g.verdict(out.Verdict, out.Msg, out.Hint)
		return true, nil
	}
	return false, nil
}

// endedKeys is the issues this landing ends: the target's issue and bundle
// members the PR closes by the issue source's convention, the numbers its body
// closes on the forge's own tracker, and the key issues of an integration PR's
// members.
func (g *gateRun) endedKeys(src tracker.ClosingSource) []tracker.IssueKey {
	if g.issues == nil {
		return nil
	}
	keys := slices.DeleteFunc(g.bundleKeys(), func(key tracker.IssueKey) bool { return !g.issues.ClosesIssue(key, src) })
	for _, key := range slices.Concat(g.forgeClosedKeys(src.Body), g.landedMemberKeys()) {
		if !slices.Contains(keys, key) {
			keys = append(keys, key)
		}
	}
	return keys
}

// landedMemberKeys is the key issues of the integration members whose head the
// landed PR holds. The merge is the proof, so the PR need not name them; a
// numbered issue is closed by its `Closes` line in the body instead.
func (g *gateRun) landedMemberKeys() (keys []tracker.IssueKey) {
	if g.o.Integration == nil {
		return nil
	}
	for _, m := range g.o.Integration.Members {
		key, ok := tracker.ParseKey(m.Issue)
		if _, numbered := key.Number(); !ok || numbered {
			continue
		}
		if held, err := g.isAncestor(g.root, m.Head, g.verified); err != nil || !held {
			g.res.Warnings = append(g.res.Warnings, fmt.Sprintf("ISSUE-OPEN %s — %s merged, but it is not proven to hold member %s, so %s stays open", g.o.Slot, g.pr, m.Target, key.Ref()))
			continue
		}
		keys = append(keys, key)
	}
	return keys
}

// forgeClosedKeys is the issues a PR body closes by the forge's keywords, as
// keys of the issue source: none when the source is another tracker, where the
// forge's numbers name nothing or an unrelated issue.
func (g *gateRun) forgeClosedKeys(body string) (keys []tracker.IssueKey) {
	if !g.forgeNumbers {
		return nil
	}
	for _, n := range g.forge.ClosedNumbers(body) {
		keys = append(keys, tracker.NumKey(n))
	}
	return keys
}

// bundleKeys is the lead issue followed by its bundle members, as keys: nil
// when the lead is no issue, unparsable and duplicate members skipped.
func bundleKeys(leadID string, bundle []string) []tracker.IssueKey {
	lead, ok := tracker.ParseKey(leadID)
	if !ok {
		return nil
	}
	keys := []tracker.IssueKey{lead}
	for _, id := range bundle {
		if k, ok := tracker.ParseKey(id); ok && !slices.Contains(keys, k) {
			keys = append(keys, k)
		}
	}
	return keys
}

// bundleKeys is the target's lead issue and bundle members as keys.
func (g *gateRun) bundleKeys() []tracker.IssueKey {
	return bundleKeys(g.target.Issue, g.target.Bundle)
}
