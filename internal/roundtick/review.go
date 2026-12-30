package roundtick

import (
	"context"
	"errors"
	"fmt"
	"github.com/l4ci/rota/internal/landing"
	"github.com/l4ci/rota/internal/verdict"
	"strings"
	"time"

	"github.com/l4ci/rota/internal/blockedby"
	"github.com/l4ci/rota/internal/exitcode"
	"github.com/l4ci/rota/internal/round"
	"github.com/l4ci/rota/internal/strutil"
	"github.com/l4ci/rota/internal/worker"
)

// RelayResult is what one relay of a slot's review input reported. AtCap is set
// when the item is at the bounce cap: the relay refused, and Items says how
// much input waits.
type RelayResult struct {
	Nothing bool
	AtCap   bool
	Items   int
	Bounces int
	Batch   string // worker.ReviewBatch.ID of the input
}

// ReviewSources is where the review loop reads from. The caller wires the
// forge, the registry and the config into it; the decision between manual and
// auto, and every hold, live in ReviewStep.
type ReviewSources struct {
	// Observe reads pending input without invoking Relay.
	Observe  bool
	Slot, PR string
	// Auto is round.reviewLoop auto; MaxBounces is the cap as text.
	Auto       bool
	MaxBounces string
	// SetupErr is a failure to build the sources; it counts as a failed poll.
	SetupErr error
	// Warn reports a failure that stays out of the tick items.
	Warn func(format string, args ...any)
	// Poll is the summary and the batch id of the review input waiting on the
	// slot's open PR (manual); "" when there is none, or the PR is not open.
	Poll func(ctx context.Context) (summary, batch string, err error)
	// Relay hands the input to the worker (auto). A relay that cannot go out
	// returns its error; at the cap it sets AtCap.
	Relay func(ctx context.Context) (RelayResult, error)
}

// ReviewStep is one pass of the review loop over a done slot with a PR: it
// looks for review input and, under auto, relays it to the worker. Under
// manual the input is only reported and the merge is not held: the
// orchestrator runs review-relay, the gate runs as before. Under auto a relay
// that cannot go out (the item is at the bounce cap, the host refused) or a
// poll that failed holds the slot, so the autopilot never merges over review
// input it could not hand back. A failed poll is a warning either way, never a
// silent pass and never a tick item.
func ReviewStep(ctx context.Context, s ReviewSources) ReviewOutcome {
	// The detail stays the same from pass to pass, or the watch would wake on it
	// every time; the error text goes to stderr.
	pollFailed := func(err error) ReviewOutcome {
		s.Warn("review poll of %s: %v", s.Slot, err)
		if s.Observe {
			return ReviewOutcome{Hold: s.Auto, Unknown: "review input could not be read: " + err.Error()}
		}
		return ReviewOutcome{Hold: s.Auto, Unread: true}
	}
	if s.SetupErr != nil {
		return pollFailed(s.SetupErr)
	}
	if !s.Auto || s.Observe {
		summary, batch, err := s.Poll(ctx)
		if err != nil {
			return pollFailed(err)
		}
		if summary == "" {
			return ReviewOutcome{}
		}
		if s.Auto {
			return ReviewOutcome{Proposed: true, Detail: summary}
		}
		return ReviewOutcome{Pending: true, Detail: summary, Batch: batch}
	}
	res, err := s.Relay(ctx)
	switch {
	case err == nil && res.Nothing:
		return ReviewOutcome{}
	case err == nil:
		return ReviewOutcome{Relayed: true, Detail: fmt.Sprintf("%d item(s), bounce %d of %s %s", res.Items, res.Bounces, s.MaxBounces, s.PR)}
	case res.AtCap:
		return ReviewOutcome{Pending: true, Hold: true, Batch: res.Batch, Detail: fmt.Sprintf("%d item(s) waiting on %s; the item is at the bounce cap", res.Items, s.PR)}
	case res.Items == 0: // the poll itself failed
		return pollFailed(err)
	}
	s.Warn("review poll of %s: %v", s.Slot, err)
	why := fmt.Sprintf("%d item(s) not relayed", res.Items)
	return ReviewOutcome{Pending: true, Hold: true, Batch: res.Batch, Detail: strings.TrimSpace(fmt.Sprintf("%s %s: run `rota round review-relay %s` for the error", why, s.PR, s.Slot))}
}

// PendingSummary resolves, in one call, whether slot s's PR is open on the
// forge and what review input waits on it: the "<n> from <authors> <pr>"
// summary and the batch id, "" when the slot is gone or has no PR, the PR is not
// open, or nothing waits. v is a FAIL verdict recorded for the slot's branch, nil for
// none.
func PendingSummary(ctx context.Context, f round.ReviewForge, s *worker.Slot, v *worker.ReviewVerdict, now time.Time) (summary, batch string, err error) {
	if s == nil {
		return "", "", nil
	}
	n, _ := worker.PRRefNumber(s.PR())
	info, err := f.PRView(ctx, n)
	if err != nil {
		return "", "", err
	}
	if !strings.EqualFold(info.State, "OPEN") {
		return "", "", nil
	}
	b, err := worker.PendingReview(ctx, f, s, v, info.HeadSHA, now)
	if err != nil || b.Empty() {
		return "", "", err
	}
	return reviewSummary(b), b.ID, nil
}

// reviewSummary is "<n> from <authors>", the value of a slot's review key.
func reviewSummary(b worker.ReviewBatch) string {
	n := len(b.Items)
	from := strings.Join(b.Authors(), ", ")
	if b.Verdict != "" {
		if n == 0 {
			return "review verdict FAIL " + b.PR
		}
		from += " and a FAIL verdict"
	}
	return fmt.Sprintf("%d from %s %s", n, from, b.PR)
}

// WaitingForReview is the tick line for a done slot whose head lacks review
// verdicts. gateErr is the gate's review-missing refusal ("GATE ben refused —
// <what is missing>; nothing landed"); no gate ran for the slot, so the line
// keeps only what is missing and says what to do.
func WaitingForReview(gateErr, branch string) string {
	line, _, _ := strings.Cut(gateErr, "\n")
	if _, rest, ok := strings.Cut(line, " — "); ok {
		line = rest
	}
	line = strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(line), "; nothing landed"))
	return fmt.Sprintf("waiting for review verdicts at head (%s); run /rota-review on %s", line, branch)
}

// KindReviewUnconfirmed is the needs-you kind of a done slot or queued PR whose
// review readiness could not be read. Unlike awaiting-review it claims nothing
// about missing verdicts.
const KindReviewUnconfirmed = "review-unconfirmed"

// KindReviewHeld is a known explicit hold, not a failed readiness probe.
const KindReviewHeld = "review-held"

// ReviewReadinessOf classifies the review-only gate probe of a done slot: why it
// still waits for required reviews, and whether its state must go straight to
// the real gate. The caller passes the gate's raw answer. An incomplete probe
// or a read error returns review-unconfirmed. A known explicit hold returns
// review-held; missing reviews return awaiting-review. The check-only probe
// never returns gate-running; the causes are a fetch or git failure, a forge
// read or missing forge config, a landing freeze and unreadable records.
func ReviewReadinessOf(r landing.GateResult, err error, slot string) (why string, gateNow bool, waitKind string) {
	var held *verdict.BlockedError
	if errors.As(err, &held) && held.Hold {
		return held.Error(), false, KindReviewHeld
	}
	if err != nil {
		return "cannot confirm review verdicts at head: " + strutil.FirstLine(err.Error()), false, KindReviewUnconfirmed
	}
	switch r.Verdict {
	case landing.GateStale, landing.GatePRMismatch, landing.GateAlreadyMerged, landing.GateMergedRemotely:
		// These describe the branch or PR, not missing review verdicts. The
		// real gate sends stale work back or handles the PR's current state.
		return "", true, ""
	case landing.GateReviewMissing:
		return WaitingForReview(r.Err, strutil.FirstNonEmpty(r.Branch, slot)), false, "awaiting-review"
	case landing.GateFresh:
		return "", false, ""
	}
	return "cannot confirm review verdicts at head: " + strutil.FirstNonEmpty(strutil.FirstLine(r.Err), r.Verdict), false, KindReviewUnconfirmed
}

// RelayResultOf maps a review relay's raw answer to the tick's: a refusal for
// the bounce cap (blockedby.MaxBounces) marks the item AtCap.
func RelayResultOf(r round.Relayed, err error) RelayResult {
	out := RelayResult{Nothing: r.Nothing, Items: r.Items, Bounces: r.Bounces, Batch: r.Batch}
	if bd, ok := exitcode.DataOf[worker.BlockData](err); ok && bd.BlockedBy == blockedby.MaxBounces {
		out.AtCap = true
	}
	return out
}
