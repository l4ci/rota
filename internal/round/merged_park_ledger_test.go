package round

import (
	"testing"

	"github.com/l4ci/rota/internal/ledger"
	"github.com/l4ci/rota/internal/worker"
)

// mergedRow is the summary row of issue 12 after Fold, and whether it counts as merged.
func mergedRow(t *testing.T, root string) bool {
	t.Helper()
	s := ledger.Fold(ledgerKinds(t, root), nil, 1)
	for _, r := range s.Issues {
		if r.Issue == "12" {
			return r.Merged
		}
	}
	t.Fatalf("no summary row for issue 12: %+v", s.Issues)
	return false
}

// A PR merged by hand and freed by `reconcile --apply` is a merged park, as
// wind-down writes it: the round summary counts it (#5252).
func TestReconcileApplyRecordsMergedParkInSummary(t *testing.T) {
	f, _ := milestoneFixture(t)
	if _, err := f.assign("12", "ben", nil); err != nil {
		t.Fatal(err)
	}
	if err := editSlot(f.root, "ben", func(s *worker.Slot) error {
		s.SetPR("https://github.com/o/r/pull/7")
		return s.MarkState("done", "")
	}); err != nil {
		t.Fatal(err)
	}
	f.be.states = map[int]string{7: "merged"}
	f.env.Forge = f.be.asForge()
	f.env.Board = f.be
	if _, err := f.env.Reconcile(bg, f.root, true); err != nil {
		t.Fatal(err)
	}
	if worker.LoadRegistryTolerant(f.root).Slot("ben").HeldID() != "" {
		t.Fatal("slot not freed")
	}
	if !mergedRow(t, f.root) {
		t.Error("summary shows MERGED no for a PR reconcile parked as merged")
	}
}

// Assign parks a slot whose PR merged without queueing it; that park is a
// merged one in the ledger too (#5252).
func TestAssignRecordsMergedParkInSummary(t *testing.T) {
	f := newMoveFx(t)
	f.forge.states = map[int]string{7: "merged"}
	f.finish(t, "ben", pr7)
	if _, err := f.assign("13", "ben"); err != nil {
		t.Fatal(err)
	}
	if !mergedRow(t, f.root) {
		t.Error("summary shows MERGED no for a PR the queue parked as merged")
	}
}
