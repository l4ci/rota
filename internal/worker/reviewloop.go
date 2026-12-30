package worker

import (
	"context"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/l4ci/rota/internal/jsonx"
	"github.com/l4ci/rota/internal/marker"
	"github.com/l4ci/rota/internal/stamp"
	"github.com/l4ci/rota/internal/strutil"
	"github.com/l4ci/rota/internal/tracker"
)

// ReviewForge is the part of the tracker adapter the review poll reads.
type ReviewForge interface {
	MRNotes(ctx context.Context, number int) ([]tracker.Comment, error)
	Reviews(ctx context.Context, number int) ([]tracker.Review, error)
}

// ReviewVerdict is a FAIL verdict recorded for the slot's branch.
type ReviewVerdict struct {
	At   time.Time
	Text string
	// Shas are the heads the failing reviews were recorded at; empty when unknown.
	Shas []string
}

// atHead reports whether some failing review was recorded at head. An unknown
// head on either side keeps the verdict, so a forge that reports no head changes
// nothing.
func (v *ReviewVerdict) atHead(head string) bool {
	if v == nil || head == "" || len(v.Shas) == 0 {
		return true
	}
	return slices.ContainsFunc(v.Shas, func(sha string) bool { return strutil.SameSHA(head, sha) })
}

// ReviewBatch is the review input waiting on a done slot's PR.
type ReviewBatch struct {
	Slot, PR string
	Items    []tracker.Review
	Verdict  string
	// ID names the batch: the same input has the same ID on every poll.
	ID string
	// Cursor is what Slot.SetReviewSeen takes once the batch is consumed.
	Cursor string
}

// Empty reports whether nothing is waiting.
func (b ReviewBatch) Empty() bool { return len(b.Items) == 0 && b.Verdict == "" }

// PendingReview reads the review input of a slot's PR that is newer than the
// slot's cursor: PR conversation comments, submitted reviews and inline diff
// comments, plus the FAIL verdict v when it is newer. It drops what is not
// review input:
//
//   - comments carrying a rota marker (the worker's `worker reply`, escalation
//     comments, claim and feedback notes). The marker, not the author, tells the
//     worker's voice apart: a solo maintainer runs the worker and reviews under
//     one forge login. The one marked comment kept is main's bounce of a
//     support PR (`rota:review-bounce`, #1598): it is review input for the
//     support slot that built the PR, and main's own echo on the adopted
//     (external) slot, which has no worker to relay it to;
//   - approvals, and entries with no text.
//
// It reads and never writes: the cursor moves only when the batch is consumed
// (SetReviewSeen), so every poll returns an unrelayed batch again, with the
// same ID; the watch's seen record keeps it from waking twice.
// A slot with no PR has nothing to read.
// head is the PR head the caller read, "" when unknown: a verdict recorded only
// at heads the PR has moved past is not review input (#3162).
// now stamps the cursor when the forge dates nothing.
func PendingReview(ctx context.Context, f ReviewForge, s *Slot, v *ReviewVerdict, head string, now time.Time) (ReviewBatch, error) {
	if !v.atHead(head) {
		v = nil
	}
	return PendingReviewBefore(ctx, f, s, v, now, time.Time{})
}

// PendingReviewBefore is PendingReview limited to input dated before until
// (zero: no limit). A relay sent by hand carries what the orchestrator read at
// some moment; input that landed after it has not reached the worker and stays
// pending. A forge that dates nothing cannot be bounded, so undated input stays
// pending too.
func PendingReviewBefore(ctx context.Context, f ReviewForge, s *Slot, v *ReviewVerdict, now, until time.Time) (ReviewBatch, error) {
	b := ReviewBatch{Slot: s.Name(), PR: s.PR()}
	n, ok := PRRefNumber(s.PR())
	if !ok {
		return b, nil
	}
	after, seen := parseCursor(s.ReviewSeen())
	notes, err := f.MRNotes(ctx, n)
	if err != nil {
		return b, err
	}
	reviews, err := f.Reviews(ctx, n)
	if err != nil {
		return b, err
	}
	type entry struct {
		r   tracker.Review
		key string // names the item within its kind: the kinds draw ids from separate sequences
	}
	all := make([]entry, 0, len(notes)+len(reviews))
	for _, c := range notes {
		all = append(all, entry{tracker.Review{Comment: c, State: tracker.ReviewCommented}, "n" + c.ID})
	}
	for _, r := range reviews {
		k := "r" + r.ID
		if r.Inline {
			k = "i" + r.ID
		}
		all = append(all, entry{r, k})
	}
	sort.SliceStable(all, func(i, j int) bool { return all[i].r.CreatedAt.Before(all[j].r.CreatedAt) })
	var newest time.Time
	var keys []string // the consumed keys created at newest
	take := func(at time.Time, key string) {
		switch {
		case at.After(newest):
			newest, keys = at, nil
			fallthrough
		case at.Equal(newest) && key != "":
			keys = append(keys, key)
		}
	}
	trust := NewMarkerTrust(ctx, f)
	for _, e := range all {
		r := e.r
		// Main's bounce of a support PR is review input, from an author with
		// write access only; any other marker comment is rota's own post.
		bounced := isReviewBounce(r.Body) && !s.IsExternal()
		if bounced {
			w, err := trust.Writer(r.Author)
			if err != nil {
				return b, err
			}
			bounced = w
		}
		bodyless := strings.TrimSpace(r.Body) == ""
		switch {
		case r.State == tracker.ReviewApproved, marker.Has(r.Body) && !bounced:
			continue
		case bodyless && r.State != tracker.ReviewChangesRequested:
			continue
		case !after.IsZero() && r.CreatedAt.Before(after):
			continue
		case !after.IsZero() && r.CreatedAt.Equal(after) && slices.Contains(seen, e.key):
			continue
		case r.CreatedAt.IsZero() && (!after.IsZero() || !until.IsZero()):
			continue
		case !until.IsZero() && !r.CreatedAt.Before(until):
			continue
		}
		b.Items = append(b.Items, r)
		take(r.CreatedAt, e.key)
	}
	if v != nil && v.Text != "" && (after.IsZero() || v.At.After(after)) && (until.IsZero() || (!v.At.IsZero() && v.At.Before(until))) {
		b.Verdict = v.Text
		take(v.At, "")
	}
	if !b.Empty() {
		b.ID = formatCursor(newest, keys)
		if newest.IsZero() { // a forge that dates nothing: from now on is new
			newest = now
		}
		// An item at exactly the old cursor time that was already consumed stays consumed.
		if newest.Equal(after) {
			keys = append(slices.Clone(seen), keys...)
		}
		b.Cursor = formatCursor(newest, keys)
	}
	return b, nil
}

// The cursor is the newest consumed item's time, then "#" and the keys of the
// consumed items created at exactly that time. A forge dates to the second, so
// the time alone would drop an item that lands in the same second as the last
// consumed one.
func parseCursor(c string) (time.Time, []string) {
	ts, keys, _ := strings.Cut(c, "#")
	t := stamp.ParseNano(ts)
	if keys == "" {
		return t, nil
	}
	return t, strings.Split(keys, ",")
}

func formatCursor(newest time.Time, keys []string) string {
	c := stamp.FormatNano(newest)
	if len(keys) > 0 {
		c += "#" + strings.Join(keys, ",")
	}
	return c
}

// Authors lists who the batch's items came from, first appearance first.
func (b ReviewBatch) Authors() []string {
	var out []string
	for _, it := range b.Items {
		if it.Author != "" && !slices.Contains(out, it.Author) {
			out = append(out, it.Author)
		}
	}
	return out
}

// ReviewSeen is the cursor of the review poll: the time of the newest review
// input already relayed to the worker ("" when none was).
func (s *Slot) ReviewSeen() string { return jsonx.Str(s.o, "reviewSeen") }

// SetReviewSeen moves the cursor; "" clears it.
func (s *Slot) SetReviewSeen(c string) {
	if c == "" {
		s.o.Delete("reviewSeen")
		return
	}
	s.o.Set("reviewSeen", c)
}

// BaselineReview starts the review cursor at now when the slot hands its PR
// back and has none: whatever the PR collected before (bot posts, comments on
// an earlier push) is not review input. The second after now is skipped too,
// since a forge dates to the second. A slot that already has a cursor (a relay
// moved it) keeps it, so input that arrived while the worker reworked stays new.
func (s *Slot) BaselineReview(now time.Time) {
	if s.ReviewSeen() == "" {
		s.SetReviewSeen(ReviewBaseline(now))
	}
}

// ReviewBaseline is the cursor that starts at now: only input after the next
// second is new.
func ReviewBaseline(now time.Time) string {
	return formatCursor(now.Truncate(time.Second).Add(time.Second), nil)
}

// ReviewSlot is a queued PR seen as the slot that held it, for the review
// poll: its origin slot's name, the PR and the record's cursor.
func (q QueuedPR) ReviewSlot() *Slot {
	s := NewSlot(q.From, q.Branch, "", q.Base, "")
	s.SetPR(q.PR)
	s.SetReviewSeen(q.ReviewSeen)
	return s
}

// isReviewBounce reports whether body is main's bounce of a support PR.
func isReviewBounce(body string) bool {
	kind, _, _, ok := marker.ParseBounce(body)
	return ok && kind == marker.KindReviewBounce
}
