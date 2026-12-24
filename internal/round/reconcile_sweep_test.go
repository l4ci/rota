package round

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/l4ci/rota/internal/backlog/trackertest"
	"github.com/l4ci/rota/internal/host"
	"github.com/l4ci/rota/internal/tracker"
)

type sweepRemote struct {
	claimLabelRemote
	mu       *sync.Mutex
	lists    *[]tracker.ListFilter
	labelErr error
}

func (r sweepRemote) List(ctx context.Context, f tracker.ListFilter) ([]tracker.Issue, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	*r.lists = append(*r.lists, f)
	return r.claimLabelRemote.List(ctx, f)
}

func (r sweepRemote) ListLabels(ctx context.Context) ([]tracker.Label, error) {
	if r.labelErr != nil {
		return nil, r.labelErr
	}
	return r.claimLabelRemote.ListLabels(ctx)
}

func newSweepRemote(issues []tracker.Issue) sweepRemote {
	return sweepRemote{claimLabelRemote: claimLabelRemote{&trackertest.Fake{Issues: issues}}, mu: &sync.Mutex{}, lists: &[]tracker.ListFilter{}}
}

// The sweep asks for closed issues by label, so its cost does not grow with
// the number of closed issues, and still finds claim and workflow labels
// (#5966 AC-4).
func TestReconcileSweepNeverListsAllClosedIssues(t *testing.T) {
	issues := []tracker.Issue{
		{Key: tracker.NumKey(1), Title: "claim", State: "closed", Labels: []string{"claimed:ben@main"}},
		{Key: tracker.NumKey(2), Title: "parked", State: "closed", Labels: []string{"needs-human", "claimed:ben@main"}},
		{Key: tracker.NumKey(3), Title: "plain", State: "closed", Labels: []string{"type:bug"}},
		{Key: tracker.NumKey(4), Title: "live", State: "open", Labels: []string{"claimed:kit@main"}},
	}
	remote := newSweepRemote(issues)
	e := env([]host.Agent{}, remote)
	e.Label, e.NeedsHuman, e.SweepClosedClaims = "in-progress", "needs-human", true
	out, err := e.Reconcile(bg, newRepo(t, nil), false)
	if err != nil {
		t.Fatal(err)
	}
	var stale []string
	for _, f := range out.Drift {
		if f.Kind == LabelStale {
			stale = append(stale, f.Issue)
		}
	}
	slices.Sort(stale)
	if !slices.Equal(stale, []string{"1", "2"}) {
		t.Errorf("label-stale = %v, want [1 2]", stale)
	}
	for _, l := range *remote.lists {
		if l.State == "closed" && len(l.Labels) == 0 {
			t.Errorf("listed every closed issue: %+v", l)
		}
	}
}

func TestReconcileSweepWarnsWhenLabelsCannotBeListed(t *testing.T) {
	remote := newSweepRemote(nil)
	remote.labelErr = errors.New("labels flaked")
	e := env([]host.Agent{}, remote)
	e.Label, e.SweepClosedClaims = "in-progress", true
	out, err := e.Reconcile(bg, newRepo(t, nil), false)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(out.Report.Warnings, func(w string) bool {
		return strings.Contains(w, "closed claim-label sweep skipped") && strings.Contains(w, "labels flaked")
	}) {
		t.Errorf("warnings = %v", out.Report.Warnings)
	}
}

type oneListRemote struct{ sweepRemote }

func (oneListRemote) PrefersOneClosedList() bool { return true }

// A tracker that cannot narrow a list cheaply by label is swept with one.
func TestReconcileSweepUsesOneListWhereLabelsCostMore(t *testing.T) {
	inner := newSweepRemote([]tracker.Issue{{Key: tracker.NumKey(1), Title: "claim", State: "closed", Labels: []string{"claimed:ben@main"}}})
	e := env([]host.Agent{}, oneListRemote{inner})
	e.Label, e.SweepClosedClaims = "in-progress", true
	out, err := e.Reconcile(bg, newRepo(t, nil), false)
	if err != nil {
		t.Fatal(err)
	}
	var unfiltered int
	for _, l := range *inner.lists {
		if l.State == "closed" && len(l.Labels) == 0 {
			unfiltered++
		}
	}
	if unfiltered != 1 || !slices.ContainsFunc(out.Drift, func(f Finding) bool { return f.Kind == LabelStale && f.Issue == "1" }) {
		t.Errorf("unfiltered closed lists = %d, drift = %+v", unfiltered, out.Drift)
	}
}
