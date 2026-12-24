package tracker

import (
	"context"
	"strings"
	"sync"
	"testing"

	"github.com/l4ci/rota/internal/proc"
)

type warmExec struct {
	mu    sync.Mutex
	reads int
	body  string
	fail  bool
}

func (w *warmExec) tracker(t *testing.T, opts ...Option) Adapter {
	t.Helper()
	x := func(_ context.Context, cmd proc.Cmd) (proc.Result, error) {
		w.mu.Lock()
		defer w.mu.Unlock()
		if !strings.Contains(strings.Join(cmd.Args, " "), "/comments") || strings.Contains(strings.Join(cmd.Args, " "), "POST") {
			return proc.Result{Stdout: `{"id":2}`}, nil
		}
		w.reads++
		if w.fail {
			return proc.Result{ExitCode: 1, Stderr: "HTTP 500: flaked"}, nil
		}
		return proc.Result{Stdout: `[{"id":1,"body":"` + w.body + `"}]`}, nil
	}
	tr, err := New(context.Background(), Settings{}, "github", t.TempDir(),
		append([]Option{WithExec(x, func(string) (string, error) { return "/fake", nil })}, opts...)...)
	if err != nil {
		t.Fatal(err)
	}
	return tr
}

// Warmed comments are served once, and a write through the same invocation
// drops them, so the next check sees what was written.
func TestWarmCommentsServesThenForgetsOnWrite(t *testing.T) {
	ctx := context.Background()
	w := &warmExec{body: "before"}
	tr := w.tracker(t, WithReadCache(NewReadCache()))
	WarmComments(ctx, tr, []IssueKey{NumKey(1)})
	cs, err := tr.Comments(ctx, NumKey(1))
	if err != nil || len(cs) != 1 || cs[0].Body != "before" || w.reads != 1 {
		t.Fatalf("warmed read = %v, %v after %d reads", cs, err, w.reads)
	}
	w.body = "after"
	if _, err := tr.AddComment(ctx, NumKey(1), "after"); err != nil {
		t.Fatal(err)
	}
	cs, err = tr.Comments(ctx, NumKey(1))
	if err != nil || len(cs) != 1 || cs[0].Body != "after" {
		t.Fatalf("read after a write = %v, %v", cs, err)
	}
}

func TestWarmCommentsKeepsNoFailure(t *testing.T) {
	ctx := context.Background()
	w := &warmExec{body: "ok", fail: true}
	tr := w.tracker(t, WithReadCache(NewReadCache()), noSleep)
	WarmComments(ctx, tr, []IssueKey{NumKey(1)})
	w.fail = false
	if cs, err := tr.Comments(ctx, NumKey(1)); err != nil || len(cs) != 1 {
		t.Fatalf("a failed warm read was kept: %v, %v", cs, err)
	}
}

// Without a cache a warm read would be thrown away, so none is made.
func TestWarmCommentsSkipsAnUncachedAdapter(t *testing.T) {
	w := &warmExec{}
	WarmComments(context.Background(), w.tracker(t), []IssueKey{NumKey(1), NumKey(2)})
	if w.reads != 0 {
		t.Errorf("%d reads made for nothing", w.reads)
	}
}
