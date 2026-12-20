package backlog

import (
	"context"
	"errors"
	"sort"
	"strings"

	"github.com/l4ci/rota/internal/artifact"
	"github.com/l4ci/rota/internal/tracker"
)

// NoteTrust says whether a proof or acceptance note part counts: its author is
// the current user or has push access, the rule PR verdict reports follow. A
// nil NoteTrust counts every part (a source with no author to judge).
type NoteTrust func(c tracker.Comment) (bool, error)

// NoteTrustOf builds the note trust from src: the authenticated user's own
// parts count (by account id or login, tracker.ReportOwner), and so do parts
// whose author src's tracker.PushTrust says can push. A source with neither
// seam trusts no part: it cannot say who wrote one. A cancelled context is the
// lookup's error; any other lookup failure leaves that author untrusted.
func NoteTrustOf(ctx context.Context, src any) NoteTrust {
	return noteTrustWithPush(ctx, src, TrustOf(ctx, src))
}

func noteTrustWithPush(ctx context.Context, src any, push DecisionTrust) NoteTrust {
	trust, _ := noteTrustAndOwner(ctx, src, push)
	return trust
}

// noteTrustAndOwner shares the lazy owner lookup between trust selection and
// choosing the comments a rewrite can reuse without mixing authors.
func noteTrustAndOwner(ctx context.Context, src any, push DecisionTrust) (NoteTrust, func() (func(tracker.Comment) bool, error)) {
	var owner func(tracker.Comment) bool
	var ownerErr error
	resolved := false
	resolveOwner := func() (func(tracker.Comment) bool, error) {
		if !resolved {
			owner, ownerErr = tracker.ReportOwner(ctx, src)
			resolved = ctx.Err() == nil
		}
		return owner, ownerErr
	}
	return func(c tracker.Comment) (bool, error) {
		if owns, err := resolveOwner(); err == nil && owns != nil && owns(c) {
			return true, nil
		}
		if push == nil || c.Author == "" {
			return false, nil
		}
		ok, err := push(c.Author)
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return false, err
		}
		return ok, nil
	}, resolveOwner
}

// countedNoteKind is a note kind whose rows gate completion: proof and acceptance.
func countedNoteKind(kind string) bool { return artifact.CountedNoteKind(kind) }

// trustedNoteParts keeps the parts trust vouches for and names, sorted and
// without repeats, the authors of the parts it drops.
func trustedNoteParts(parts []notePart, trust NoteTrust) (kept []notePart, ignored []string, err error) {
	if trust == nil {
		return parts, nil, nil
	}
	seen := map[string]bool{}
	for _, p := range parts {
		ok, err := trust(p.c)
		if err != nil {
			return nil, nil, err
		}
		if ok {
			kept = append(kept, p)
			continue
		}
		who := p.c.Author
		if who == "" {
			who = "(unknown author)"
		}
		if !seen[who] {
			seen[who] = true
			ignored = append(ignored, who)
		}
	}
	sort.Strings(ignored)
	return kept, ignored, nil
}

// ignoredNoteSuffix is the refusal text naming the authors whose proof or
// acceptance notes did not count; empty when none were dropped.
func ignoredNoteSuffix(ignored []string) string {
	if len(ignored) == 0 {
		return ""
	}
	return " (ignored proof or acceptance notes from authors without push access: " + strings.Join(ignored, ", ") + ")"
}

// noteAuthorGroups preserves the first author's position and each author's
// part order. Parts within one author's sequence must remain byte-adjacent.
func noteAuthorGroups(parts []notePart) [][]notePart {
	// Match ReportOwner: display names can change or be shared on trackers
	// that supply an account ID. Other trackers identify authors by login.
	type author struct{ accountID, login string }
	var groups [][]notePart
	indexes := map[author]int{}
	for _, p := range parts {
		key := author{accountID: p.c.AuthorID}
		if key.accountID == "" {
			key.login = p.c.Author
		}
		i, ok := indexes[key]
		if !ok {
			i = len(groups)
			indexes[key] = i
			groups = append(groups, nil)
		}
		groups[i] = append(groups[i], p)
	}
	return groups
}
