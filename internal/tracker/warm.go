package tracker

import (
	"context"
	"sync"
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

// WarmComments reads the comments of keys together into the ReadCache, so the
// checks that then read them one by one do not each wait for the forge. It
// answers nothing: a failed read is not cached, and the check that needs it
// reads again and reports the error. An adapter without a cache is left alone,
// as warming it would only add calls.
func WarmComments(ctx context.Context, t CommentSource, keys []IssueKey) {
	if c, ok := t.(commentCacher); !ok || !c.cachesComments() {
		return
	}
	Concurrently(len(keys), func(i int) {
		_, _ = t.Comments(ctx, keys[i])
	})
}
