package round

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/l4ci/rota/internal/backlog"
	"github.com/l4ci/rota/internal/blockedby"
	"github.com/l4ci/rota/internal/git"
	"github.com/l4ci/rota/internal/labels"
	"github.com/l4ci/rota/internal/roundcfg"
	"github.com/l4ci/rota/internal/stamp"
	"github.com/l4ci/rota/internal/tracker"
	"github.com/l4ci/rota/internal/worker"
)

const StaleClaimKind = blockedby.StaleClaim

type StaleClaim struct {
	Issue, Holder string
	Last          time.Time
	Threshold     time.Duration
}

func staleThreshold(it backlog.Item, s roundcfg.Settings) time.Duration {
	minutes := s.ClaimStaleMinutes
	if it.Tag == "Major" {
		minutes = s.ClaimStaleMinutesMajor
	}
	return time.Duration(minutes) * time.Minute
}

// StaleClaims conservatively reads activity for claims outside this machine's
// registry. Unknown timestamps or failed activity reads never permit reclaim.
// A nil key set scans labelled open items; explicit keys read those items
// directly and include comment claims whose derived label is absent.
func (e Env) StaleClaims(ctx context.Context, root string, be Board, keys []tracker.IssueKey) ([]StaleClaim, []string) {
	if !e.forgeOn(be) || e.Round.ClaimStaleMinutes <= 0 && e.Round.ClaimStaleMinutesMajor <= 0 {
		return nil, nil
	}
	var items []backlog.Item
	var warnings []string
	if keys == nil {
		all, err := be.List(false)
		if err != nil {
			return nil, []string{fmt.Sprintf("stale claims: %v", err)}
		}
		items = e.claimedItems(all)
	} else {
		// Explicit checks must see authoritative comment claims even if their
		// derived label is absent, and need not list unrelated board items.
		for _, key := range keys {
			it, err := be.Get(key.String())
			if err != nil {
				warnings = append(warnings, fmt.Sprintf("stale claim %s: %v", key.Ref(), err))
				continue
			}
			if it != nil && !it.Closed {
				items = append(items, *it)
			}
		}
	}
	if len(items) == 0 {
		return nil, warnings
	}
	prs, err := e.Forge.OpenPRs(ctx)
	if err != nil {
		return nil, append(warnings, fmt.Sprintf("stale claims: %v", err))
	}
	claims, scanWarnings := e.staleClaims(ctx, root, be, items, prs)
	return claims, append(warnings, scanWarnings...)
}

func (e Env) hasClaimSignal(it backlog.Item) bool {
	label := e.Label
	if label == "" {
		label = labels.InProgress
	}
	return it.HasLabel(label) || len(it.LabelsWithPrefix(labels.ClaimPrefix)) > 0
}
func (e Env) claimedItems(items []backlog.Item) []backlog.Item {
	var out []backlog.Item
	for _, it := range items {
		if !it.Closed && e.hasClaimSignal(it) {
			out = append(out, it)
		}
	}
	return out
}

// staleClaims shares already-read items and PRs with candidates and status.
func (e Env) staleClaims(ctx context.Context, root string, be Board, items []backlog.Item, prs []tracker.PR) ([]StaleClaim, []string) {
	if !e.forgeOn(be) || e.Round.ClaimStaleMinutes <= 0 && e.Round.ClaimStaleMinutesMajor <= 0 {
		return nil, nil
	}
	activity := map[tracker.IssueKey]time.Time{}
	branches := map[tracker.IssueKey][]string{}
	for _, pr := range prs {
		for key := range e.issuesOfPRs([]tracker.PR{pr}, "") {
			if pr.UpdatedAt.After(activity[key]) {
				activity[key] = pr.UpdatedAt
			}
			branches[key] = append(branches[key], pr.Branch)
		}
	}
	held := heldIDs(root)
	now := e.now()
	var out []StaleClaim
	var warnings []string
	for _, it := range items {
		key := it.IssueKey()
		if held[worker.NormID(key.String())] {
			continue
		}
		threshold := staleThreshold(it, e.Round)
		if threshold <= 0 {
			continue
		}
		st, err := statusOf(be, key.String())
		if err != nil {
			warnings = append(warnings, fmt.Sprintf("stale claim %s: %v", key.Ref(), err))
			continue
		}
		if st == nil {
			continue
		}
		for _, holder := range openClaimsOf(st) {
			last := st.ClaimedAt[holder]
			if last.IsZero() {
				continue
			}
			if activity[key].After(last) {
				last = activity[key]
			}
			if now.Sub(last) <= threshold {
				continue
			}
			branchLast, err := e.claimBranchActivity(ctx, root, key, branches[key], now)
			if err != nil {
				warnings = append(warnings, fmt.Sprintf("stale claim %s (%s): %v", key.Ref(), holder, err))
				continue
			}
			if branchLast.After(last) {
				last = branchLast
			}
			if now.Sub(last) > threshold {
				out = append(out, StaleClaim{Issue: key.String(), Holder: holder, Last: last, Threshold: threshold})
			}
		}
	}
	return out, warnings
}

func (e Env) claimBranchActivity(ctx context.Context, root string, key tracker.IssueKey, prBranches []string, now time.Time) (time.Time, error) {
	run := e.Git
	if run == nil {
		run = git.Exec
	}
	remote, err := e.remote(root)
	if err != nil {
		return time.Time{}, err
	}
	args := []string{"ls-remote", "--heads", remote, "refs/heads/*/" + key.String() + "-*"}
	for _, branch := range prBranches {
		args = append(args, "refs/heads/"+branch)
	}
	res, err := run(ctx, root, args...)
	if err != nil {
		return time.Time{}, err
	}
	if res.ExitCode != 0 {
		return time.Time{}, fmt.Errorf("cannot read %s branches: %s", remote, strings.TrimSpace(res.Stderr))
	}
	var last time.Time
	for _, line := range strings.Split(res.Stdout, "\n") {
		fields := strings.Fields(line)
		if len(fields) != 2 {
			continue
		}
		branch := strings.TrimPrefix(fields[1], "refs/heads/")
		if branchKey, ok := worker.BranchIssue(branch); (!ok || branchKey != key) && !slices.Contains(prBranches, branch) {
			continue
		}
		if e.inspectReads {
			return time.Time{}, fmt.Errorf("remote stale-claim age unavailable during observation: dating %s requires fetching its commit", branch)
		}
		res, err = run(ctx, root, "fetch", "--no-tags", remote, fields[1])
		if err != nil {
			return time.Time{}, err
		}
		if res.ExitCode != 0 {
			return time.Time{}, fmt.Errorf("cannot fetch %s", branch)
		}
		// Read the exact advertised commit, never a local branch with unpushed work.
		res, err = run(ctx, root, "log", "-1", "--format=%cI", fields[0])
		if err != nil {
			return time.Time{}, err
		}
		if res.ExitCode != 0 {
			return time.Time{}, fmt.Errorf("cannot date %s", branch)
		}
		parsed := stamp.ParseISO(strings.TrimSpace(res.Stdout))
		if parsed == nil {
			return time.Time{}, fmt.Errorf("cannot read the commit date of %s: %q", branch, strings.TrimSpace(res.Stdout))
		}
		at := *parsed
		if at.After(now) {
			at = now
		}
		if at.After(last) {
			last = at
		}
	}
	return last, nil
}

// reclaimLeavesRoom refuses a --reclaim-stale whose claim would still lose to
// a live holder after the release: an open claim other than the stale one,
// this assign's own, another stale one (by the test status uses) and, under
// --take-over, the support machine's. Every assign needs all of the issue's
// holder places (one, or two for best-of:2). It runs before the release, so
// the refused assign leaves the stale claim open. Another stale claim does not
// refuse: it is released only by its own approved --reclaim-stale.
func (e Env) reclaimLeavesRoom(ctx context.Context, root string, be Board, key tracker.IssueKey, stale, mine string, takeOver bool) error {
	st, err := statusOf(be, key.String())
	if err != nil {
		return blocked(blockedby.NotStale, "cannot verify the claims on %s: %v", key.Ref(), err)
	}
	if st == nil {
		return nil
	}
	claims, warnings := e.StaleClaims(ctx, root, be, []tracker.IssueKey{key})
	support := e.Round.Support
	live := slices.DeleteFunc(slices.Clone(openClaimsOf(st)), func(c string) bool {
		return c == stale || c == mine || (takeOver && support != "" && strings.HasPrefix(c, support+"-")) ||
			slices.ContainsFunc(claims, func(s StaleClaim) bool { return s.Holder == c })
	})
	if len(live) == 0 {
		return nil
	}
	why := ""
	if len(warnings) > 0 {
		why = " (" + strings.Join(warnings, "; ") + ")"
	}
	return blocked(blockedby.Claimed, "%s is claimed by %s: releasing stale claim %s would not free it%s", key.Ref(), strings.Join(live, ", "), stale, why)
}

// checkStaleClaim is repeated at the mutation boundary, after any time spent
// obtaining approval or preparing the worker. It changes no remote state.
func (e Env) checkStaleClaim(ctx context.Context, root string, be Board, key tracker.IssueKey, holder string) error {
	st, err := statusOf(be, key.String())
	if err != nil {
		return blocked(blockedby.NotStale, "cannot verify claim %s on %s: %v", holder, key.Ref(), err)
	}
	// Judge the claim against every open claim, the set StaleClaims lists from:
	// a stale later claim (a re-taken or shared issue) is not the earliest one.
	var open []string
	if st != nil {
		open = openClaimsOf(st)
	}
	if !slices.Contains(open, holder) {
		current := "none"
		if len(open) > 0 {
			current = strings.Join(open, ", ")
		}
		return blocked(blockedby.NotStale, "claim %s is not an open claim of %s (open claims: %s)", holder, key.Ref(), current)
	}
	claims, warnings := e.StaleClaims(ctx, root, be, []tracker.IssueKey{key})
	for _, c := range claims {
		if c.Holder == holder {
			return nil
		}
	}
	return blocked(blockedby.NotStale, "claim %s on %s is not stale (or activity cannot be verified): %s", holder, key.Ref(), strings.Join(warnings, "; "))
}
