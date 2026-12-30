package cli

import (
	"context"
	"strings"
	"testing"

	"github.com/l4ci/rota/internal/proc"
	"github.com/l4ci/rota/internal/tracker"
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

// Under the autopilot the tick is what returns review input. A second batch on
// a slot whose first still waits is returned once, and the first never twice.
func TestAutopilotWatchReturnsEachPendingReviewBatchOnce(t *testing.T) {
	fx := newScopeFx(t, "warn", "")
	autopilotOn(t, fx.root)
	if err := worker.Update(fx.root, func(d *worker.Doc) {
		s := d.Slot("ben")
		s.SetPR(prURL)
		s.MarkState("done", "")
		d.SetSlots([]*worker.Slot{s})
	}); err != nil {
		t.Fatal(err)
	}
	f := &reviewForge{comments: []string{"please rename x"}}
	fx.deps.TrackerOptions = []tracker.Option{tracker.WithExec(func(ctx context.Context, cmd proc.Cmd) (proc.Result, error) {
		res, err := f.exec(ctx, cmd)
		if strings.HasPrefix(res.Stderr, "unexpected call") {
			return proc.Result{Stdout: "[]"}, nil
		}
		return res, err
	}, func(n string) (string, error) { return "/fake/" + n, nil })}
	watch := func() (reason any, news []string) {
		t.Helper()
		code, out, errOut := rotaInWith(t, fx.deps, fx.root, "--json", "round", "watch", "--autopilot", "--holder-pid", "4242", "--heartbeat", "1", "--poll", "0.05", "--forge-poll", "0.05", "--settle", "0")
		if code != 0 {
			t.Fatalf("watch: %d %s %s", code, out, errOut)
		}
		d := data(t, out)
		tick, _ := d["autopilot"].(map[string]any)
		items, _ := tick["new"].([]any)
		for _, it := range items {
			if m := it.(map[string]any); m["kind"] == "review" {
				news = append(news, m["why"].(string))
			}
		}
		return d["reason"], news
	}
	for i, want := range []string{"1 from rev " + prURL, "", "2 from rev " + prURL, ""} {
		if i == 2 {
			f.comments = append(f.comments, "BLOCKER: this drops data")
		}
		reason, news := watch()
		if want == "" {
			if reason != "heartbeat" || len(news) != 0 {
				t.Fatalf("watch %d: %v %q, want a quiet heartbeat", i+1, reason, news)
			}
			continue
		}
		if reason != "change" || len(news) != 1 || news[0] != want {
			t.Fatalf("watch %d: %v %q, want %q", i+1, reason, news, want)
		}
	}
}
