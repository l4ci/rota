package worker

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/l4ci/rota/internal/change"
	"github.com/l4ci/rota/internal/config"
	"github.com/l4ci/rota/internal/git"
	"github.com/l4ci/rota/internal/harness"
	labeldefs "github.com/l4ci/rota/internal/labels"
	"github.com/l4ci/rota/internal/reviewpolicy"
	"github.com/l4ci/rota/internal/roundcfg"
	"github.com/l4ci/rota/internal/tracker"
	"github.com/l4ci/rota/internal/usagelimit"
)

// ReviewSources is where a branch's review depth is read from. The worker gate
// and `rota review depth` (so /rota-ship) both resolve through ResolveReviewDepth,
// so they pick the same depth and print the same reason.
type ReviewSources struct {
	Policy config.ReviewPolicy
	Git    git.Runner
	Dir    string
	Span   string   // base...head
	Labels []string // labels already known, added to the issue's own
	// Issue and Issues read the branch's issue for its labels and its declared
	// files. Issues is nil for a file source, which has none.
	Issue tracker.IssueKey
	// Members are the other issues of a bundled slot (Issue is the lead). Each is
	// read like the lead and the highest depth any of them requires wins.
	Members []tracker.IssueKey
	Issues  ReviewIssues
	// PRBody reads the PR description for its Door line; nil when there is no PR.
	PRBody func() (string, error)
	// Cross is the cross-harness review requirement's settings (#1612); its
	// zero value turns the requirement off. Author is the harness of the slot
	// holding the branch, "" when no slot does.
	Cross  roundcfg.CrossReview
	Author string
	// Pools reads the reviewer accounts with their meters (#3315). Nil is the
	// gate's static view: every account as unread, so the harness is settled by
	// configuration alone and the account by `rota review depth`.
	Pools func(context.Context) (CrossPools, error)
	// Lenses is review.lenses (#2064): the focused reviewers a branch triggers
	// by the files it touches and its issues' labels. Empty triggers none.
	Lenses config.Lenses
	// Change is change.* (#2348): the tier the diff falls in sets the depth.
	// The zero value has no docs paths and no small tier, so it never applies;
	// ChangeErr, a malformed change.*, classifies as full.
	Change    change.Policy
	ChangeErr error
}

// ReviewDepth is a resolved depth with the inputs it was read from.
type ReviewDepth struct {
	// HasSpec and Members identify the review set gathered by BuildReviewInputs.
	HasSpec bool
	Members []tracker.IssueKey
	reviewpolicy.Decision
	Changed int
	Labels  []string
	// Cross is the harness that must record a review-cross verdict, CrossNone
	// when the requirement is skipped, "" when it does not apply. CrossWhy says
	// which label and setting decided it.
	Cross, CrossWhy string
	// CrossAccount is the review.accounts or round.accounts login the review
	// runs on; nil when no account list decided it (round.harnesses alone).
	CrossAccount *CrossAccount
	// CrossAccepts are the harnesses whose review-cross verdict satisfies the
	// requirement when the account, not a label, picked the harness: headroom
	// moves between the review and the gate, so the gate takes any of them.
	CrossAccepts []string
	// Lenses are the review lenses the branch triggers, each with the path or
	// label that did it. None when the depth is none.
	Lenses []config.LensHit
	// Tier is the change tier the diff was put in.
	Tier change.Result
}

// CrossAccount is the login a cross-harness review runs on. Name "" is the
// harness's ambient login. Fallback says the review.accounts entries were not
// usable and a round.accounts one took over.
type CrossAccount struct {
	Kind, Name, Dir string
	Headroom        *float64
	Fallback        bool
}

// ReviewDepthError identifies a failed source setup or read. Guessing a depth
// could pass a risky branch as light, so every failed read is an error.
type ReviewDepthError struct {
	Stage string // "issue-source" setup, or "diff", "issue", "pr" reads
	Msg   string
	Err   error
}

func (e *ReviewDepthError) Error() string { return e.Msg }
func (e *ReviewDepthError) Unwrap() error { return e.Err }

// ResolveReviewDepth reads the diff, the issue and the PR body and applies the
// policy. The issue is read only when the policy can use it: for a label to
// match or for a declared file set to drift from.
func ResolveReviewDepth(ctx context.Context, s ReviewSources) (ReviewDepth, error) {
	changed, counted, err := git.ChangedLinesCounted(ctx, s.Git, s.Dir, s.Span)
	if err != nil {
		return ReviewDepth{}, &ReviewDepthError{"diff", fmt.Sprintf("could not diff %s to pick the review depth", s.Span), err}
	}
	if !counted {
		changed = -1 // an uncounted diff is never small
	}
	files, err := git.DiffFiles(ctx, s.Git, s.Dir, s.Span)
	if err != nil {
		return ReviewDepth{}, &ReviewDepthError{"diff", fmt.Sprintf("could not list the files of %s to pick the review depth", s.Span), err}
	}
	// The body stays unknown until an issue read fills it: "" must never stand
	// for "unread" in the policy (#3555).
	// Preserve raw spellings while collecting names; decisions use provenance below.
	containsName := func(names []string, want string) bool { return slices.Contains(names, want) }
	in := reviewpolicy.Input{Changed: changed, Files: files, Labels: slices.Clone(s.Labels), IssueBodyUnknown: true}
	// The PR body is read and parsed at most once, for the tier's Door line and
	// the policy's (#3927).
	doorRead := false
	readDoor := DoorLine(s.PRBody)
	if readDoor != nil {
		once := readDoor
		readDoor = func() (bool, error) { doorRead = true; return once() }
	}
	var tier change.Result
	if s.ChangeErr != nil || len(s.Change.DocsPaths) > 0 || len(s.Change.RiskyPaths) > 0 || s.Change.SmallBelow > 0 {
		tier = ClassifyChange(ctx, ChangeSources{Policy: s.Change, PolicyErr: s.ChangeErr, Git: s.Git, Dir: s.Dir, Span: s.Span, Door: readDoor})
		in.Tier, in.Risky = tier.Tier, tier.Risky
	}
	needsIssue := reviewpolicy.NeedsIssue(s.Policy, in.Tier)
	decide := func(in reviewpolicy.Input) reviewpolicy.Decision { return reviewpolicy.Decide(s.Policy, in) }
	// Each issue's own labels decide its cross requirement, as they do its
	// depth: one issue's review:none must not skip another's.
	type labelSet struct {
		names    []string
		hasLabel func([]string, string) bool
	}
	labelSets := []labelSet{{in.Labels, containsName}}
	if s.Issues != nil && s.Issue != "" && (needsIssue || s.Cross.Active() || s.Lenses.UsesLabels()) {
		keys := append([]tracker.IssueKey{s.Issue}, s.Members...)
		var got []tracker.Issue
		var bodies []string
		var readLabels []string
		for _, key := range keys {
			is, err := s.Issues.Get(ctx, key, false)
			if err != nil {
				return ReviewDepth{}, &ReviewDepthError{"issue", fmt.Sprintf("could not read %s for its labels and files to pick the review depth: %v", key.Ref(), err), err}
			}
			got = append(got, is)
			readLabels = append(readLabels, is.Labels...)
			bodies = append(bodies, is.Body)
			for _, l := range is.Labels {
				if !containsName(in.Labels, l) {
					in.Labels = append(in.Labels, l)
				}
			}
		}
		in.HasLabel = matchIssueLabels(s.Issues, readLabels)
		in.IssueBody, in.IssueBodyUnknown = strings.Join(bodies, "\n\n"), false
		labelSets = labelSets[:0]
		for _, is := range got {
			labelSets = append(labelSets, labelSet{
				names:    append(slices.Clone(s.Labels), is.Labels...),
				hasLabel: matchIssueLabels(s.Issues, is.Labels),
			})
		}
		if len(got) > 1 {
			// One decision per bundled issue, the highest wins: a union of
			// labels would let a `none` on one issue beat another's default.
			// The PR body is read below, once, for every decision.
			decide = func(in reviewpolicy.Input) reviewpolicy.Decision {
				var best reviewpolicy.Decision
				for i, is := range got {
					one := in
					one.HasLabel = labelSets[i].hasLabel
					one.Labels = slices.Clone(s.Labels)
					for _, l := range is.Labels {
						if !containsName(one.Labels, l) {
							one.Labels = append(one.Labels, l)
						}
					}
					if d := reviewpolicy.Decide(s.Policy, one); i == 0 || d.Depth.Outranks(best.Depth) {
						best = d
					}
				}
				return best
			}
		}
	}
	// A body read only for the tier failed closed there (tier full); only the
	// policy's own need for the Door line makes an unreadable body an error.
	if readDoor != nil && (s.Policy.MayBeBelowFull() || doorRead) {
		door, err := readDoor()
		if err != nil && !tracker.IsCLIMissing(err) && s.Policy.MayBeBelowFull() {
			return ReviewDepth{}, &ReviewDepthError{"pr", fmt.Sprintf("could not read the PR body for its Door line to pick the review depth: %v", err), err}
		}
		if err == nil {
			in.Door = door
		}
	}
	out := ReviewDepth{Decision: decide(in), Changed: changed, Labels: in.Labels, Tier: tier}
	if out.DriftUnchecked != "" {
		out.Why += "; " + out.DriftUnchecked
	}
	// A depth of none reviews nothing, so no lens runs either. in.Labels is the
	// union of the lead's and every member's, so any bundled issue can trigger.
	if out.Depth != config.DepthNone {
		out.Lenses = reviewpolicy.MatchLenses(s.Lenses, files, in.Labels, in.HasLabel)
	}
	authorLabels := slices.Clone(labelSets[0].names)
	for i, name := range authorLabels {
		for _, kind := range harness.Kinds() {
			known := harness.LabelPrefix + kind
			if labelSets[0].hasLabel([]string{name}, known) {
				authorLabels[i] = known
				break
			}
		}
	}
	author, _ := harness.ResolveAuthor(harness.AuthorSources{
		Slot: s.Author, Labels: authorLabels, Project: s.Cross.DefaultKind,
	})
	var pools *CrossPools
	for _, set := range labelSets {
		if pools == nil && s.Cross.Active() && len(s.Cross.Review) > 0 {
			p, err := readCrossPools(ctx, s)
			if err != nil {
				return ReviewDepth{}, &ReviewDepthError{"accounts", fmt.Sprintf("could not read the reviewer accounts to pick the cross-harness reviewer: %v", err), err}
			}
			pools = &p
		}
		if r := resolveCross(s.Cross, set.names, author, pools, set.hasLabel); crossRank(r.Harness) > crossRank(out.Cross) {
			out.Cross, out.CrossWhy, out.CrossAccount, out.CrossAccepts = r.Harness, r.Why, r.Account, r.Accepts
		}
	}
	return out, nil
}

// matchIssueLabels folds only names read from this issue. Supplied labels and
// another bundle member's labels do not gain that provenance.
func matchIssueLabels(source tracker.LabelSource, readLabels []string) func([]string, string) bool {
	matcher := tracker.LabelsFor(source)
	fromIssue := make(map[string]bool, len(readLabels))
	for _, name := range readLabels {
		fromIssue[name] = true
	}
	return func(names []string, want string) bool {
		for _, name := range names {
			if fromIssue[name] {
				if matcher.HasLabel([]string{name}, want) {
					return true
				}
			} else if name == want {
				return true
			}
		}
		return false
	}
}

// readCrossPools reads the reviewer accounts through s.Pools, or builds the
// static view (every account unread) when the caller has no meters.
func readCrossPools(ctx context.Context, s ReviewSources) (CrossPools, error) {
	if s.Pools != nil {
		return s.Pools(ctx)
	}
	return StaticCrossPools(s.Cross), nil
}

// StaticCrossPools is the reviewer pool with no meter readings: review.accounts
// entries, then the round.accounts entries of every allowed harness (the
// harness's ambient login when it has none). Rank is round.harnesses order.
func StaticCrossPools(c roundcfg.CrossReview) CrossPools {
	rank := func(kind string) int {
		if i := slices.Index(c.Harnesses, kind); i >= 0 {
			return i
		}
		return len(c.Harnesses)
	}
	entry := func(a config.Account, order int) PoolEntry {
		return PoolEntry{Kind: a.Kind, Name: a.Name, Rank: rank(a.Kind), Order: order,
			Meter: usagelimit.Meter{Name: a.Name, ConfigDir: a.Dir, Verdict: usagelimit.VerdictUnknown}}
	}
	var p CrossPools
	for i, a := range c.Review {
		p.Review = append(p.Review, entry(a, i))
	}
	kinds := c.Harnesses
	if len(kinds) == 0 {
		for _, a := range c.Main {
			if !slices.Contains(kinds, a.Kind) {
				kinds = append(kinds, a.Kind)
			}
		}
	}
	for _, k := range kinds {
		// A harness with only review accounts has no worker login to fall back to.
		if slices.ContainsFunc(c.Review, func(a config.Account) bool { return a.Kind == k }) && !slices.ContainsFunc(c.Main, func(a config.Account) bool { return a.Kind == k }) {
			continue
		}
		n := len(p.Main)
		for _, a := range c.Main {
			if a.Kind == k {
				p.Main = append(p.Main, entry(a, len(p.Main)))
			}
		}
		if len(p.Main) == n {
			p.Main = append(p.Main, entry(config.Account{Kind: k}, len(p.Main)))
		}
	}
	return p
}

// CrossSatisfiedBy reports whether a review-cross verdict recorded by harness
// meets the requirement: the harness it names, or any CrossAccepts one.
func (r ReviewDepth) CrossSatisfiedBy(harness string) bool {
	return harness == r.Cross || slices.Contains(r.CrossAccepts, harness)
}

// CrossNone is ReviewDepth.Cross when a PR that would need a cross-harness
// review gets none: review:none, or no other harness to run it.
const CrossNone = "none"

// crossWhyReviewNone is CrossWhy when the issue's review:none label skipped the cross review.
const crossWhyReviewNone = "label review:none"

// CrossOffByLabel reports whether the cross review is skipped because the
// issue carries review:none, the only reason that relaxes a stale cross FAIL.
func (r ReviewDepth) CrossOffByLabel() bool { return r.CrossWhy == crossWhyReviewNone }

// crossReviewer reports whether kind can run a cross-harness review.
func crossReviewer(kind string) bool {
	return harness.Valid(kind) && harness.ResolveReviewer(kind).CrossReviewer()
}

// crossRank orders cross results for a bundle: a harness beats none beats "".
func crossRank(c string) int {
	switch c {
	case "":
		return 0
	case CrossNone:
		return 1
	}
	return 2
}

// crossResult is one issue's cross-harness requirement.
type crossResult struct {
	Harness, Why string
	Account      *CrossAccount
	Accepts      []string
}

// resolveCross is one issue's cross-harness requirement (#1612): the reviewer
// harness, CrossNone, or "" when none applies. A label in review.crossLabels
// triggers it; review:none skips it and beats review:<harness>, which picks the
// reviewer; otherwise it is the first reviewer in round.harnesses that is not
// the author's harness. A review:<x> naming no reviewer is not a routing label.
// With review.accounts set (#3315, pools non-nil) the account list decides
// instead: see crossByAccount.
func resolveCross(c roundcfg.CrossReview, labels []string, author string, pools *CrossPools, matchers ...func([]string, string) bool) crossResult {
	hasLabel := func(names []string, want string) bool { return slices.Contains(names, want) }
	if len(matchers) > 0 && matchers[0] != nil {
		hasLabel = matchers[0]
	}
	if !c.Active() {
		return crossResult{}
	}
	routes := []string{CrossNone}
	for _, kind := range harness.Kinds() {
		if crossReviewer(kind) {
			routes = append(routes, kind)
		}
	}
	var trigger, route string
	for _, l := range labels {
		if trigger == "" {
			for _, want := range c.Labels {
				if hasLabel([]string{l}, want) {
					trigger = l
					break
				}
			}
		}
		for _, reviewer := range routes {
			if route != CrossNone && hasLabel([]string{l}, labeldefs.ReviewPrefix+reviewer) {
				route = reviewer
			}
		}
	}
	switch {
	case trigger == "" && route == "":
		return crossResult{}
	case trigger == "":
		return crossResult{Harness: CrossNone, Why: fmt.Sprintf("label review:%s, but the issue has no label in review.crossLabels (%s)", route, strings.Join(c.Labels, ", "))}
	case route == CrossNone:
		return crossResult{Harness: CrossNone, Why: crossWhyReviewNone}
	}
	if pools != nil {
		return crossByAccount(c, trigger, route, author, *pools)
	}
	if route != "" {
		return crossResult{Harness: route, Why: fmt.Sprintf("label %s; label review:%s", trigger, route)}
	}
	for _, k := range c.Harnesses {
		if k != author && crossReviewer(k) {
			return crossResult{Harness: k, Why: fmt.Sprintf("label %s; first of round.harnesses other than the author's %s", trigger, author)}
		}
	}
	return crossResult{Harness: CrossNone, Why: fmt.Sprintf("label %s, but round.harnesses lists no reviewer harness other than the author's %s", trigger, author)}
}

// crossByAccount is resolveCross when review.accounts is set: ChooseCross over
// the pools. A label-picked harness is fixed. Otherwise the account picks the
// harness, so the verdict of any eligible harness satisfies the gate (the
// headroom that decided it moves between the review and the gate).
func crossByAccount(c roundcfg.CrossReview, trigger, route, author string, pools CrossPools) crossResult {
	ch := ChooseCross(CrossRequest{Author: author, Kind: route, Pools: pools})
	how := "label " + trigger
	if route != "" {
		how += "; label review:" + route
	}
	if !ch.OK {
		return crossResult{Harness: CrossNone, Why: how + "; " + ch.Why}
	}
	e := ch.Account
	key := config.RoundAccountsKey
	if ch.Review {
		key = config.ReviewAccountsKey
	}
	why := fmt.Sprintf("%s; %s %s", how, key, accountName(e))
	if e.Meter.Headroom != nil {
		why += fmt.Sprintf(" (headroom %g%%)", *e.Meter.Headroom)
	}
	if ch.Why != "" {
		why += "; " + ch.Why
	}
	res := crossResult{Harness: e.Kind, Why: why,
		Account: &CrossAccount{Kind: e.Kind, Name: e.Name, Dir: e.Meter.ConfigDir, Headroom: e.Meter.Headroom, Fallback: ch.Fallback}}
	if route == "" {
		for _, p := range append(slices.Clone(pools.Review), pools.Main...) {
			if p.Kind != author && crossReviewer(p.Kind) && !slices.Contains(res.Accepts, p.Kind) {
				res.Accepts = append(res.Accepts, p.Kind)
			}
		}
	}
	return res
}

// DoorNote explains why a depth below full has not seen the PR's Door line: there
// was no PR to read, or no forge to read one from. It is empty when the line was
// read, when the depth is full, when a label mapped to none (final, so the line
// cannot change it) or when the policy cannot come out below full.
func DoorNote(policy config.ReviewPolicy, res ReviewDepth, prFound, noForge bool) string {
	labelNone := res.Signal == reviewpolicy.SignalLabel && res.Depth == config.DepthNone
	if prFound || res.Depth == config.DepthFull || labelNone || !policy.MayBeBelowFull() {
		return ""
	}
	if noForge {
		return "; no forge to read, so no Door line was read"
	}
	return "; no PR yet, so no Door line was read"
}
