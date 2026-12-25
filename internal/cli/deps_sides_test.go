package cli

import (
	"context"
	"testing"

	"github.com/l4ci/rota/internal/tracker"
)

type labelledIssues struct{ tracker.IssueTracker }

func (labelledIssues) ListLabels(context.Context) ([]tracker.Label, error) {
	return []tracker.Label{{Name: "claimed:a@main"}}, nil
}
func (labelledIssues) PrefersOneClosedList() bool { return true }

// The closed-issue sweep reaches the issue side only through bothSides.
func TestBothSidesForwardsTheSweepReads(t *testing.T) {
	both := bothSides{IssueTracker: labelledIssues{}}
	got, err := both.ListLabels(context.Background())
	if err != nil || len(got) != 1 || !both.PrefersOneClosedList() {
		t.Errorf("labels = %v, %v; one list = %v", got, err, both.PrefersOneClosedList())
	}
	// issues.source file has no tracker, so no labels and no preference.
	none := bothSides{IssueTracker: tracker.NoIssues{}}
	if got, err := none.ListLabels(context.Background()); err != nil || len(got) != 0 || none.PrefersOneClosedList() {
		t.Errorf("no tracker: labels = %v, %v", got, err)
	}
}
