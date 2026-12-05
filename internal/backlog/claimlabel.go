package backlog

import (
	"context"
	"regexp"
	"slices"
	"strings"

	"github.com/l4ci/rota/internal/config"
	"github.com/l4ci/rota/internal/labels"
	"github.com/l4ci/rota/internal/roundcfg"
	"github.com/l4ci/rota/internal/tracker"
)

const claimLabelPrefix = labels.ClaimPrefix

// IsClaimLabel reports whether label is a visible, derived claim marker.
// It recognizes the prefix only; it does not validate the agent or machine.
func IsClaimLabel(label string, matchers ...tracker.LabelMatcher) bool {
	var matcher tracker.LabelMatcher
	if len(matchers) > 0 {
		matcher = matchers[0]
	}
	_, ok := matcher.CutPrefix(label, claimLabelPrefix)
	return ok
}

// HasClaimLabel reports whether labels contains a claim marker.
func HasClaimLabel(labels []string, matchers ...tracker.LabelMatcher) bool {
	return slices.ContainsFunc(labels, func(label string) bool { return IsClaimLabel(label, matchers...) })
}

var claimLabelID = regexp.MustCompile(`^([a-z][a-z0-9-]*)@[0-9]+$`)

// ClaimLabel maps a round claim to its agent and machine. Support slots carry
// the committed round.support prefix; all other slots belong to main. Legacy
// claim ids and labels exceeding the tracker's 50-character limit are skipped.
func ClaimLabel(cfg any, claimID string) (string, bool) {
	m := claimLabelID.FindStringSubmatch(claimID)
	if m == nil {
		return "", false
	}
	agent, machine := m[1], "main"
	if support := roundcfg.SupportName(cfg); support != "" && strings.HasPrefix(agent, support+"-") {
		agent, machine = strings.TrimPrefix(agent, support+"-"), support
		if !claimLabelID.MatchString(agent + "@0") {
			return "", false
		}
	}
	label := claimLabelPrefix + agent + "@" + machine
	if len(label) > 50 {
		return "", false
	}
	return label, true
}

// ClaimLabelDrift compares labels with open claims, never the worker registry.
// Closed issues drop workflow-state and claim labels, even if comment claims remain.
func (b *Issues) ClaimLabelDrift(ref string) (add, remove []string, err error) {
	if _, err = b.tracker(); err != nil {
		return
	}
	is, _, err := b.require(ref)
	if err != nil {
		return nil, nil, err
	}
	if is.State == "closed" {
		remove = closeDropLabels(is, config.ClosedIssueLabels(b.Cfg), tracker.LabelsFor(b.Tracker))
		slices.Sort(remove)
		return nil, remove, nil
	}
	want := map[string]bool{}
	if is.State == "open" {
		held, err := b.heldClaims(is.Key)
		if err != nil {
			return nil, nil, err
		}
		for _, id := range held {
			if label, ok := ClaimLabel(b.Cfg, id); ok {
				want[label] = true
			}
		}
	}
	for label := range want {
		if !tracker.HasLabel(b.Tracker, is.Labels, label) {
			add = append(add, label)
		}
	}
	expected := make([]string, 0, len(want))
	for label := range want {
		expected = append(expected, label)
	}
	for _, label := range is.Labels {
		if IsClaimLabel(label, tracker.LabelsFor(b.Tracker)) && !tracker.HasLabel(b.Tracker, expected, label) {
			remove = append(remove, label)
		}
	}
	slices.Sort(add)
	slices.Sort(remove)
	return add, remove, nil
}

// SyncClaimLabels re-reads the claims and repairs their labels. Errors are
// returned so reconcile can leave drift visible and report a failed repair.
func (b *Issues) SyncClaimLabels(ref string) (changed bool, err error) {
	add, remove, err := b.ClaimLabelDrift(ref)
	if err != nil || len(add)+len(remove) == 0 {
		return false, err
	}
	is, _, err := b.require(ref)
	if err != nil {
		return false, err
	}
	if len(add) > 0 {
		if err := b.Tracker.AddLabels(b.ctx(), is.Key, add, b.AutoCreate()); err != nil {
			return false, err
		}
		changed = true
	}
	if len(remove) > 0 {
		if err := b.Tracker.RemoveLabels(b.ctx(), is.Key, remove); err != nil {
			return changed, err
		}
		changed = true
	}
	return changed, nil
}

// ClaimLabelTracker is the tracker surface needed to clean up a closed issue.
type ClaimLabelTracker interface {
	tracker.LabelSource
	tracker.ClaimReader
	RemoveLabels(context.Context, tracker.IssueKey, []string) error
}

// CleanupClosedIssueLabels re-reads the issue and removes the workflow labels
// (see labels.ClosedDrop) and every claim label only when it is closed. Other
// labels survive.
// On a write error, drop still names the labels attempted; on a read error it is
// nil. Callers choose whether to warn (after landing) or leave a repair pending.
func CleanupClosedIssueLabels(ctx context.Context, tr ClaimLabelTracker, key tracker.IssueKey, workflow []string) (drop []string, err error) {
	is, err := tr.Get(ctx, key, false)
	if err != nil {
		return nil, err
	}
	if is.State != "closed" {
		return nil, nil
	}
	drop = closeDropLabels(is, workflow, tracker.LabelsFor(tr))
	if len(drop) == 0 {
		return nil, nil
	}
	return drop, tr.RemoveLabels(ctx, key, drop)
}

// closeDropLabels is the shared rule for the labels an issue loses at close:
// Complete applies it as it closes, cleanup and drift once it is closed. Keep
// input order for removal diagnostics; drift sorts its result for a stable
// comparison.
func closeDropLabels(is tracker.Issue, workflow []string, matcher tracker.LabelMatcher) (drop []string) {
	for _, label := range is.Labels {
		if IsClaimLabel(label, matcher) || matcher.HasLabel(workflow, label) {
			drop = append(drop, label)
		}
	}
	return drop
}
