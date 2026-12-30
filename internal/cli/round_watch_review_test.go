package cli

import (
	"testing"

	"github.com/l4ci/rota/internal/worker"
)

// A comment that lands while no watch runs is reported by the next one, once.
// After its relay, a batch of the same size from the same author is news again.
func TestRoundWatchReportsReviewInputFromBetweenWatches(t *testing.T) {
	dir := workerProject(t, ghCfg)
	doneSlot(t, dir)
	f := &reviewForge{comments: []string{"BLOCKER: this drops data"}}
	deps := useReviewForge(f)
	watch := func() []any {
		t.Helper()
		code, out, errOut := rotaInWith(t, deps, dir, "round", "watch", "--poll", "0.05", "--settle", "0", "--heartbeat", "0.2", "--forge-poll", "0.05", "--json")
		if code != 0 {
			t.Fatalf("round watch: %d %s", code, errOut)
		}
		changes, _ := data(t, out)["changes"].([]any)
		return changes
	}
	reported := func(when string, changes []any) {
		t.Helper()
		if len(changes) != 1 || changes[0].(map[string]any)["key"] != "review/nia" {
			t.Fatalf("%s: changes = %v, want review/nia", when, changes)
		}
	}
	quiet := func(when string, changes []any) {
		t.Helper()
		if len(changes) != 0 {
			t.Fatalf("%s: changes = %v, want none", when, changes)
		}
	}

	reported("comment before the watch", watch())
	quiet("the same comment again", watch())
	f.failReads = true
	quiet("failed read", watch())
	f.failReads = false
	quiet("after the failed read", watch())

	if err := worker.Update(dir, func(d *worker.Doc) { d.Slot("nia").SetReviewSeen("2026-10-08T10:00:00Z#n1") }); err != nil {
		t.Fatal(err)
	}
	quiet("relayed comment", watch())
	f.comments = append(f.comments, "and this one leaks")
	reported("a later comment", watch())
	quiet("the later comment again", watch())
}

// A forge that dates nothing still names the same batch the same way.
func TestRoundWatchReportsAnUndatedCommentOnce(t *testing.T) {
	dir := workerProject(t, ghCfg)
	doneSlot(t, dir)
	deps := useReviewForge(&reviewForge{comments: []string{"please rename x"}, undated: true})
	for i, want := range []string{"change", "heartbeat"} {
		_, out, errOut := rotaInWith(t, deps, dir, "round", "watch", "--poll", "0.05", "--settle", "0", "--heartbeat", "0.2", "--forge-poll", "0.05", "--json")
		if got := data(t, out)["reason"]; got != want {
			t.Fatalf("watch %d: reason %v, want %s (%s)", i+1, got, want, errOut)
		}
	}
}
