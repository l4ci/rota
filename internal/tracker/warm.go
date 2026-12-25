package tracker

import (
	"context"
	"sync"
	"sync/atomic"
)

// readsAtOnce bounds the forge calls Concurrently runs together: enough to
// hide the round trips of a round's items, few enough to stay clear of a
// forge's burst limits.
const readsAtOnce = 4

// Concurrently runs fn(0) to fn(n-1), at most readsAtOnce at a time, and
// returns when all have finished. fn reports through its own index.
func Concurrently(n int, fn func(i int)) {
	var wg sync.WaitGroup
	slots := make(chan struct{}, readsAtOnce)
	for i := range n {
		slots <- struct{}{}
		wg.Add(1)
		go func() {
			defer func() { <-slots; wg.Done() }()
			fn(i)
		}()
	}
	wg.Wait()
}

// commentCacher is an adapter whose comment reads are served again from the
// invocation's ReadCache.
type commentCacher interface{ cachesComments() bool }

func (g *GitHub) cachesComments() bool { return g.cli.Cache != nil }
func (g *GitLab) cachesComments() bool { return g.cli.Cache != nil }

// CommentSource is what WarmComments reads through.
type CommentSource interface {
	Comments(context.Context, IssueKey) ([]Comment, error)
}

// OneClosedList is an issue tracker for which one list per label costs more
// than one list of every closed issue: Jira reads its labels off its issues,
// and It's a Plan filters by label after reading them all.
type OneClosedList interface{ PrefersOneClosedList() bool }

var (
	_ OneClosedList = (*Jira)(nil)
	_ OneClosedList = (*Itsaplan)(nil)

	_ LabelLister = (*GitHub)(nil)
	_ LabelLister = (*GitLab)(nil)
	_ LabelLister = (*Jira)(nil)
	_ LabelLister = (*Linear)(nil)
	_ LabelLister = (*Itsaplan)(nil)
)

// WarmComments reads the comments of keys together into the ReadCache, so the
// checks that then read them one by one do not each wait for the forge. It
// answers nothing: a failed read is not cached, and the check that needs it
// reads again and reports the error. A forge that is rate limiting or cannot be
// reached gets no further calls from here. An adapter without a cache is left alone,
// as warming it would only add calls.
func WarmComments(ctx context.Context, t CommentSource, keys []IssueKey) {
	if c, ok := t.(commentCacher); !ok || !c.cachesComments() {
		return
	}
	var stop atomic.Bool
	Concurrently(len(keys), func(i int) {
		if stop.Load() {
			return
		}
		if _, err := t.Comments(ctx, keys[i]); IsKind(err, KindRateLimited) || IsKind(err, KindUnavailable) {
			stop.Store(true)
		}
	})
}
