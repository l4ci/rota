package roundwatch

import (
	"context"
	"testing"
	"time"
)

// Review input that arrives between two watches is already there at the first
// forge read. It wakes one watch: the next one is quiet about it, a poll that
// misses it is no news, and a later batch wakes again.
func TestRunReportsReviewInputThatArrivedBetweenWatches(t *testing.T) {
	const first, second = "1 from bob u/9 (batch 1)", "1 from bob u/9 (batch 2)"
	store := NewSeenStore(t.TempDir())
	watch := func(forge ...Snapshot) Result {
		t.Helper()
		fc := &fakeClock{now: time.Unix(0, 0)}
		reads := 0
		env := fc.env(func(time.Duration) (*SlotNews, error) { return nil, nil }, empty, func() Snapshot {
			s := forge[min(reads, len(forge)-1)]
			reads++
			return s
		})
		env.Seen, env.Mark = store.Seen, store.Mark
		res, err := Run(context.Background(), env, Opts{Heartbeat: 100 * time.Second, Poll: 30 * time.Second, ForgeEvery: 30 * time.Second})
		if err != nil {
			t.Fatal(err)
		}
		return res
	}
	pending := func(v string) Snapshot { return Snapshot{ReviewKey("dana"): v} }
	reports := func(res Result, v string) {
		t.Helper()
		if res.Reason != ReasonChange || len(res.Changes) != 1 || res.Changes[0].Key != ReviewKey("dana") || res.Changes[0].To != v {
			t.Fatalf("want review/dana %q, got %+v", v, res)
		}
	}
	quiet := func(why string, res Result) {
		t.Helper()
		if res.Reason != ReasonHeartbeat {
			t.Fatalf("%s must not wake the watch: %+v", why, res)
		}
	}

	res := watch(pending(first))
	reports(res, first)
	if res.Waited != 0 {
		t.Errorf("waited %v, want the first forge read to report it", res.Waited)
	}
	quiet("a returned batch", watch(pending(first)))
	quiet("a failed read and its recovery", watch(pending(first), empty(), pending(first)))
	quiet("a relayed batch", watch(empty()))
	reports(watch(pending(second)), second)
	quiet("the later batch, once returned", watch(pending(second)))
	reports(watch(empty(), pending(first)), first)
}
