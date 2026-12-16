package roundtick

import (
	"errors"
	"fmt"
	"github.com/l4ci/rota/internal/config"
	"github.com/l4ci/rota/internal/roundcfg"
	"time"

	"github.com/l4ci/rota/internal/stamp"
	"github.com/l4ci/rota/internal/strutil"
	"github.com/l4ci/rota/internal/verdict"
	"github.com/l4ci/rota/internal/worker"
)

// ReadinessInput is everything the merge-readiness rule reads for one PR: the
// branch head, the autopilot state, the bounce record and the branch's
// recorded verdicts. The caller resolves them; the rule lives in ReadinessOf.
type ReadinessInput struct {
	// Head is the branch's current commit; "" when it cannot be resolved.
	Head string
	// PR is the PR ref and Names the registry names it is held under.
	PR    string
	Names []string
	State State
	// BounceHead is the head the item was last sent back at, "" for none.
	BounceHead string
	// ReviewOff is a fill-enabled round whose review depth is none.
	ReviewOff bool
	// DoneAt is when the slot finished; it dates readiness under ReviewOff.
	DoneAt time.Time
	// Records are the branch's recorded verdicts.
	Records []verdict.Record
	// CrossNone reports whether the PR's resolved review depth skips the cross
	// review because of review:none. Nil reads as false. It is asked only when
	// a review-cross FAIL at another commit is what blocks, since resolving the
	// depth reads the issue.
	CrossNone func() bool
}

// Readiness is the verdict of the rule: Ready when the PR may join a train,
// Since the current-head review time (zero when unknown), Immediate when it
// is ready with no usable time and must skip the fill wait.
type Readiness struct {
	Ready     bool
	Since     time.Time
	Immediate bool
}

// ReadinessOf is the one merge-readiness rule. The tick reads it through
// Waiting and the train nudge through the same call, so advice cannot call a
// PR ready while the tick disagrees. A PR is ready when no hold or bounce
// stands on its head, no recorded verdict blocks it, and (unless review is
// off) a review is recorded at the head.
func ReadinessOf(in ReadinessInput) Readiness {
	if in.Head == "" {
		return Readiness{}
	}
	if n, ok := worker.PRRefNumber(in.PR); ok {
		names := append(append([]string{}, in.Names...), in.PR, fmt.Sprintf("#%d", n), fmt.Sprint(n))
		for _, name := range names {
			if _, held := HoldReason(in.State.Held, in.State.FailedHeads, name, fmt.Sprintf("%d:%s", n, in.Head)); held {
				return Readiness{}
			}
		}
	}
	if strutil.SameSHA(in.BounceHead, in.Head) {
		return Readiness{} // sent back and not yet pushed to
	}
	blocked := trainBlocked(in)
	if in.ReviewOff {
		ready := !blocked
		return Readiness{Ready: ready, Since: in.DoneAt, Immediate: ready && in.DoneAt.IsZero()}
	}
	ready := len(verdict.Recorded(in.Records, in.Head)) > 0 && !blocked
	return Readiness{Ready: ready, Since: reviewReadySince(in.Records, in.Head)}
}

// trainBlocked uses the gate's rule, including its stale-cross relaxation.
// Resolve review:none only when the shared decision asks for it.
func trainBlocked(in ReadinessInput) bool {
	var resolve func() (bool, error)
	if in.CrossNone != nil {
		resolve = func() (bool, error) { return in.CrossNone(), nil }
	}
	d, _ := verdict.BlockingGateResolving(in.Records, in.Head, resolve)
	return d.Blocked
}

// reviewReadySince uses the last current-head review prerequisite, so an old
// PR or a review of a previous head cannot make a fresh review expire early.
func reviewReadySince(records []verdict.Record, head string) time.Time {
	var since time.Time
	for _, r := range verdict.ReadinessReviewsAtHead(records, head) {
		if at, err := stamp.Parse(r.RecordedAt); err == nil && at.After(since) {
			since = at
		}
	}
	return since
}

// ReadinessReads is the project-wide reads every PR's readiness depends on,
// each with its read error. A failed read never falls back to its zero value
// silently: Of holds the PR and reports the error, since the zero policy, fill
// or store could let a PR merge that the real value would have held.
type ReadinessReads struct {
	Policy    config.ReviewPolicy
	PolicyErr error
	Fill      roundcfg.TrainFill
	FillErr   error
	Store     worker.BounceStore
	StoreErr  error
}

// ReadReadiness reads the three inputs from the merged config and the bounce
// store opener.
func ReadReadiness(cfg any, openStore func() (worker.BounceStore, error)) ReadinessReads {
	var r ReadinessReads
	r.Policy, r.PolicyErr = config.ReviewPolicyOf(cfg)
	r.Fill, r.FillErr = roundcfg.TrainFillFromConfig(cfg)
	r.Store, r.StoreErr = openStore()
	return r
}

// Err joins the failed project-wide reads, nil when all three read.
func (r ReadinessReads) Err() error {
	var errs []error
	if r.PolicyErr != nil {
		errs = append(errs, fmt.Errorf("review policy: %w", r.PolicyErr))
	}
	if r.FillErr != nil {
		errs = append(errs, fmt.Errorf("train fill: %w", r.FillErr))
	}
	if r.StoreErr != nil {
		errs = append(errs, fmt.Errorf("bounce store: %w", r.StoreErr))
	}
	return errors.Join(errs...)
}

// ReadinessPR is what the caller resolves per PR: the branch head ("" when it
// cannot be resolved), the autopilot state, the recorded verdicts and a lazy
// review-depth resolver.
type ReadinessPR struct {
	Head, PR, Target, Issue string
	State                   State
	DoneAt                  time.Time
	Records                 []verdict.Record
	Depth                   func() (worker.ReviewDepth, error)
}

// Of assembles the ReadinessOf input for one PR. A failed policy, fill, store
// or bounce-count read returns a not-ready verdict and the error.
func (r ReadinessReads) Of(p ReadinessPR) (Readiness, error) {
	if p.Head == "" {
		return Readiness{}, nil
	}
	if err := r.Err(); err != nil {
		return Readiness{}, err
	}
	bounceHead := ""
	if p.Issue != "" && r.Store != nil {
		_, head, err := r.Store.Count(p.Issue)
		if err != nil {
			return Readiness{}, fmt.Errorf("bounce count for %s: %w", p.Issue, err)
		}
		bounceHead = head
	}
	// Keep the done clock for disabled project reviews even if an optional
	// review was recorded. Missing reviews need the branch's resolved depth.
	reviewOff := r.Fill.Enabled() && r.Policy.Default == config.DepthNone
	if r.Fill.Enabled() && len(verdict.Recorded(p.Records, p.Head)) == 0 {
		res, err := p.Depth()
		if err != nil {
			return Readiness{}, fmt.Errorf("review depth: %w", err)
		}
		reviewOff = res.Depth == config.DepthNone
	}
	return ReadinessOf(ReadinessInput{
		Head: p.Head, PR: p.PR, Names: []string{p.Target}, State: p.State,
		BounceHead: bounceHead, ReviewOff: reviewOff, DoneAt: p.DoneAt,
		Records: p.Records, CrossNone: func() bool {
			res, err := p.Depth()
			return err == nil && res.CrossOffByLabel()
		},
	}), nil
}
