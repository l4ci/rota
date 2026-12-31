// Package roundtick is one pass of the round autopilot (#93): the mechanical
// steps of a round, done without the orchestrator spending a turn on them.
// A tick repairs safe drift, merges finished PRs behind the gate, and hands
// ready candidates to idle slots. It never decides anything a person would
// notice: a blocked worker, a failed gate, a merge policy that asks for a
// human, drift it cannot repair all come back in NeedsYou for the orchestrator.
//
// Everything a tick touches comes in through Env, so the tests need no host,
// forge or git. The CLI (`rota round tick`, `rota round watch --autopilot`)
// wires the real verbs.
package roundtick

import (
	"context"
	"fmt"
	"github.com/l4ci/rota/internal/gate"
	"github.com/l4ci/rota/internal/landing"
	"github.com/l4ci/rota/internal/ledger"
	"github.com/l4ci/rota/internal/round"
	"github.com/l4ci/rota/internal/roundcfg"
	"github.com/l4ci/rota/internal/strutil"
	"github.com/l4ci/rota/internal/worker"
	"maps"
	"slices"
	"sort"
	"strings"
	"time"
)

// DefaultCap is round.autopilotCap: the most assigns, and the most merges, one
// tick does.
const DefaultCap = 3

// Slot is the registry's view of one roster slot.
type Slot struct{ Name, State, Issue, PR string }

// Merged is what the merge step reports for one target.
type Merged struct {
	Target string `json:"target"`
	// PR and CheckedHead identify what an individual gate actually checked.
	// Older records, train outcomes and early refusals may omit them; settlement
	// then falls back to the planned head, never to a later forge read or SHA.
	PR          string `json:"pr,omitempty"`
	CheckedHead string `json:"checkedHead,omitempty"`
	Landed      bool   `json:"landed,omitempty"`
	// Hold is set for a failure only a person can clear, so the next tick does
	// not re-run the checks on it. A stale or provenance refusal is not held:
	// the worker fixes it and the PR comes back.
	Hold bool `json:"hold,omitempty"`
	// Skip is a member that did not land through no fault of its own (a train
	// stopped at another member): the next tick tries it again.
	Skip bool `json:"skip,omitempty"`
	// Held says why a landing process never started the target.
	Held string `json:"held,omitempty"`
	// AlreadyMerged is a target whose PR was on the base before this run: it
	// landed nothing, so it is neither logged as a merge nor a failure.
	AlreadyMerged bool   `json:"alreadyMerged,omitempty"`
	Verdict       string `json:"verdict,omitempty"`
	Detail        string `json:"detail,omitempty"`
}

// ReviewOutcome is what the review loop did for one done slot. The zero value
// means no review input was waiting. Relayed means the input went back to the
// worker, which is busy again; Pending means it waits on the orchestrator (the
// loop is manual, the item is at the bounce cap, or the relay failed), with
// Detail saying why.
type ReviewOutcome struct {
	Relayed, Pending bool
	// Proposed is review input that observation would relay, without sending it.
	Proposed bool
	Unknown  string
	// Hold keeps the slot from merging this tick: a Pending outcome under
	// round.reviewLoop auto (the item is at the cap, the relay or the poll
	// failed). Under manual a Pending outcome is a report only; the gate runs.
	// Hold without Pending holds the slot silently: the poll failed, and the
	// caller has already warned.
	Hold   bool
	Detail string
	// Batch names a Pending outcome's input, which Detail only counts.
	Batch string
	// Unread is a failed poll: what waits is unknown, not gone.
	Unread bool
}

// Reviewer is the adapter behind the architecture review. Facts reads the
// counter, the pending items, the idle slots, and whether any candidate is
// ready, and decides nothing; Mint creates the review items for the facts the
// tick decided on and returns their ids.
type Reviewer interface {
	Facts(ctx context.Context) (a round.Architecture, ready bool, err error)
	Mint(ctx context.Context, a round.Architecture) (minted []string, err error)
}

// Env is the outside world of a tick.
type Env struct {
	// Stop reads the round's stop value afresh: nil while the round runs, else
	// the reason (see stop.go). Run calls it at entry and before each phase
	// that acts, so a wind-down that lands mid-tick halts the later phases.
	// Nil means never stopped.
	Stop func() error
	// Observe runs the same pass over a read-only world: Reconcile,
	// ReviewLoop, AwaitingReview and Review.Facts inspect without writing, and
	// every action is proposed instead of taken. NewEnv derives this from World
	// and guards execution adapters at that seam. The adapters that execute
	// (RunGate, RunTrain, Assign, Review.Mint, FollowUp.Start, Audit) are
	// never called.
	Observe bool
	// BaseOverride wins over a recorded target base; Base is the fallback
	// when the target has none or its registry lookup fails.
	Base, BaseOverride string
	// Target reads a registry target without choosing its base.
	Target func(string) (worker.GateTarget, error)
	// Head reads the current PR identity and head SHA. An unreadable head
	// cannot authorize a retry of a failed attempt.
	Head func(context.Context, string) (string, error)
	// FreshHead is Head past the tick's read cache: a step after the merge
	// that must see a push made during the gate reads it. Nil falls back to
	// Head.
	FreshHead func(context.Context, string) (string, error)
	// RunGate and RunTrain execute the shared gate/train runs, including
	// bookkeeping; the tick interprets their results and reports diagnostics.
	RunGate  func(context.Context, string, string) GateRun
	RunTrain func(context.Context, []string, string) TrainRun
	// Say writes a bookkeeping diagnostic, without a trailing newline.
	Say func(string)
	// Cap bounds assigns and merges per tick; <= 0 means DefaultCap.
	Cap int
	// NoteHold records that a due landing was declined, for the ledger's
	// landing row; nil records nothing.
	NoteHold func(target, reason string)
	// TrainFill holds automatic merges until the count or age rule fires.
	// ReadySince reads the current-head review time; unknown times cannot
	// trigger the age rule. Now defaults to time.Now.
	TrainFill roundcfg.TrainFill
	// TrainReady excludes PRs that are no longer reviewed and ready from
	// configured fill decisions. Nil accepts the already selected targets.
	TrainReady func(string) bool
	// TrainUnconfirmed is why a target's readiness could not be read ("" when it
	// could). A target that is not TrainReady for that reason is reported as
	// review-unconfirmed, not awaiting-review.
	TrainUnconfirmed func(string) string
	ReadySince       func(string) time.Time
	// FillBypass sends known PR-state refusals and ready PRs without a usable
	// review-disabled clock to an individual gate instead of waiting for fill.
	FillBypass func(string) bool
	Now        func() time.Time
	// MergeApproval is ship.mergeApproval: any mode but none (empty
	// included) asks for a person, and the autopilot then merges nothing.
	MergeApproval string
	// Role is round.role. A support machine merges nothing and calls neither
	// RunGate nor RunTrain: the queued PRs are main's.
	Role string
	// Slots lists the roster from the registry; Queued the PR refs waiting in
	// its review queue.
	Slots  func() []Slot
	Queued func() []string
	// Active names the round's active slots (round.Members). Only they count
	// toward the idle budget; nil counts every registered slot.
	Active func() []string
	// assignSnapshot reads slots and active membership together for one assign
	// budget. Nil uses Slots and Active; other phases keep their fresh reads.
	assignSnapshot func() ([]Slot, []string)
	// Reconcile applies the safe repairs and returns what it repaired and the
	// drift it leaves. Over a read-only world (Observe) it repairs nothing and
	// returns the repairs it would make as Proposed.
	Reconcile func(ctx context.Context) (Inspection, error)
	// Candidates are the assignable items in backlog order.
	Candidates func(ctx context.Context) ([]round.Candidate, error)
	// Assign hands an item to the first idle slot and returns the slot names
	// (two for a best-of:2 issue). A *round.BlockedError (not ready after all,
	// no slot) is a refusal, not a failure; "no round" is a failure.
	Assign func(ctx context.Context, id string) (agents []string, err error)
	// AutoBundle is round.autoBundle and BundleMax round.bundleMax: with it on
	// and AssignBundle set, the assign step hands strictly related candidates
	// (round.PlanBundles) to one slot as a bundle.
	AutoBundle bool
	BundleMax  int
	// AssignBundle is Assign for a lead and its members: one slot, one branch.
	AssignBundle func(ctx context.Context, lead string, members []string) (agents []string, err error)
	// AssignTo hands an item (with its bundle members, if any) to the named
	// slot: `round assign --agent`. On a done slot it queues the slot's PR
	// before it dispatches. The assign-ahead step uses it; nil means none.
	AssignTo func(ctx context.Context, slot, lead string, members []string) (agents []string, err error)
	// Review supplies the architecture review (#53): the facts the decision
	// rests on, and the mint. The tick decides with round.DecideReview, at the
	// round.architectureEvery threshold or because a slot is idle with nothing
	// assignable, then mints. nil means the round has no review. The minted
	// items are assigned first, within the same cap.
	Review Reviewer
	// TestAudit reads the due test-maintenance reasons (the read-only
	// `rota test-audit --check`). Nil means the round has none. The tick only
	// reports a due suggestion; it never acts on it, and a failed read raises
	// nothing.
	TestAudit func(ctx context.Context) ([]string, error)
	// ReviewLoop checks a done slot's PR for review input (round.reviewLoop);
	// nil means the round has no review loop. A slot it relays, or holds, is not
	// merged this tick; one it only reports (manual) is gated as before.
	ReviewLoop func(ctx context.Context, s Slot) ReviewOutcome
	// AwaitingReview says why a done slot's head still lacks the review
	// verdicts ship.review needs, "" when it has them (or needs none). Such a
	// slot is not gated: the gate checks freshness first, so a fresh done with
	// no verdicts would read as stale. nil means no such check.
	// waitKind distinguishes awaiting-review, a known review-held decision and
	// a review-unconfirmed probe failure.
	AwaitingReview func(ctx context.Context, s Slot, base string) (why string, waitKind string)
	// Capped returns why the round may not fill slots now (every account is
	// cooling down), "" when it may. nil means no quota cap. A capped tick
	// mints and assigns nothing and says why in Result.Capped; it merges and
	// repairs as usual, and fills again once Capped returns "".
	Capped func(ctx context.Context) string
	// Batch is round.batch: once that many items are open (OpenItems), nothing
	// is minted or assigned. <= 0 means no limit. Merges and repairs run as usual.
	Batch     int
	OpenItems func(ctx context.Context) int
	// FollowUp is the follow-up step (#2580): queued PRs a person asked to
	// continue start before backlog work. The zero value has none.
	FollowUp FollowUpSources
	// Audit records one action in the audit log.
	Audit func(Action)
	// Held is the targets a previous tick's merge failed on and a person has
	// not cleared; Remember stores the new set and the keys reported so far.
	Held     map[string]string
	Reported map[string]bool
	// Filling is the last base/count/max key, for changed-only output.
	Filling map[string]string
	// FailedHeads remembers attempted failures across worker state changes.
	// Unlike legacy Held entries, these clear only when the PR head changes.
	FailedHeads map[string]FailedHead
	// landings is the background landing (see landing.go), nil when the pass
	// has none; round and warn serve its record.
	landings *Landings
	round    int
	warn     func(string)
}

// FailedHead binds a failed attempt to the PR identity and head it judged.
type FailedHead struct {
	Head string `json:"head"`
	Why  string `json:"why"`
}

// ActionMerge is the Action of a PR the tick landed; the watch wakes on it
// under train fill.
const ActionMerge = "merge"

// Action is something the tick did.
type Action struct {
	Action, Target, Detail string
	// Drift is the reconcile finding kind behind the action, "" for other actions.
	Drift DriftKind
}

// Item is something the orchestrator has to look at.
type Item struct {
	Kind, Target, Why string
	// Drift is the reconcile finding kind of a drift item, "" for other items.
	Drift DriftKind
	// Batch names the input a review item counts, "" for other items.
	Batch string
}

// Key identifies an item across ticks.
func (i Item) Key() string { return i.Kind + " " + i.Target }

// Result is a tick's outcome. New are the NeedsYou items not reported by an
// earlier tick: the watch wakes the orchestrator for those, not for the same
// blocked slot every pass.
type Result struct {
	Observed bool
	// merged is set once the merge phase finished: RunPass then saves the
	// merge state even when a later phase failed.
	merged   bool
	Proposed []Proposal
	Unknown  []Item
	Did      []Action
	// Holding contains changed, non-actionable train fill status lines.
	Holding []string
	// FillStatus is the current rendered progress, including observed time.
	// It is available for status and heartbeats without being a wake reason.
	FillStatus []string
	Filling    map[string]string
	// HoldEnds is the earliest time a base on hold becomes due by age, zero
	// when none will. The autopilot watch ticks then.
	HoldEnds time.Time
	// Capped is why the tick filled no slot: the quota cap (Env.Capped).
	Capped string
	// BatchFull is true when round.batch items are open: the tick assigned
	// nothing more, and minted no review.
	BatchFull bool
	// Deferred says why a merge or assign yielded to running or queued landing
	// work. The next tick retries; the reason names the holder when known.
	Deferred string
	// Landing is the background landing that runs as the tick ends, nil when
	// none does.
	Landing *Landing
	// Holds are due PRs the tick did not start, one line each with the reason:
	// the autopilot says why it holds instead of leaving the train nudge
	// unanswered. Not attention items: they never wake the watch.
	Holds    []Item
	NeedsYou []Item
	New      []Item
	// Stopped is the stop seen after the tick began (ErrStopped or ErrBaseRed):
	// the phases after it did not act, and what ran before it is in Did and the
	// state below. Nil when the round ran the whole tick.
	Stopped error
	// Held and Reported are the state the next tick starts from.
	Held        map[string]string
	Reported    map[string]bool
	FailedHeads map[string]FailedHead
	// gateFailed is every target this tick's merge refused with a verdict, at
	// the head it judged: the follow-up step routes a queued PR's (#4247).
	gateFailed map[string]FailedHead
	// unread are the item kinds of the steps after the merge that have not
	// looked this tick. A step takes its kinds out once it has.
	unread map[string]bool
}

func (e Env) cap() int {
	if e.Cap <= 0 {
		return DefaultCap
	}
	return e.Cap
}

// humanMerge is true when the merge policy asks for a person. An unset policy
// counts as asking: only an explicit none lets the autopilot merge.
func (e Env) humanMerge() bool {
	return e.MergeApproval != gate.MergeNone
}

func (e Env) batchFull(ctx context.Context) bool {
	return e.Batch > 0 && e.OpenItems != nil && e.OpenItems(ctx) >= e.Batch
}

// stopped re-reads the stop value: the error to return, nil while running.
func (e Env) stopped() error {
	if e.Stop == nil {
		return nil
	}
	return e.Stop()
}

func (e Env) audit(r *Result, a Action) {
	r.Did = append(r.Did, a)
	if e.Audit != nil {
		e.Audit(a)
	}
}

// newResult is the empty result a tick starts from.
func (e Env) newResult() Result {
	r := Result{Observed: e.Observe, Held: map[string]string{}, Reported: map[string]bool{}, FailedHeads: maps.Clone(e.FailedHeads), Filling: map[string]string{},
		unread: map[string]bool{"followup": true, "architecture-review": true, "autopilot-hold": true, "candidate-hold": true}}
	if r.FailedHeads == nil {
		r.FailedHeads = map[string]FailedHead{}
	}
	if e.Head != nil {
		// Older ticks persisted every refusal, including temporary conditions.
		// Do not keep such entries pinned to an otherwise unchanged head.
		for target, prev := range r.FailedHeads {
			v, _, _ := strings.Cut(prev.Why, ":")
			if !landing.ClassifyVerdict(v).HoldHead {
				delete(r.FailedHeads, target)
			}
		}
	}
	return r
}

// Run does one tick: reconcile, assign-ahead, merge, follow-ups, review,
// assign.
//
// With a background landing (landing.go) the same order spreads over ticks:
// one starts the landing and ends there, the ones beside it only report, and
// the first after it reports the outcome, runs the steps after the merge and
// then starts what is due next.
//
// The idle assign comes after the merge so its assignment branches from the
// gated base (rota-orchestrate, section 6), not from before the merge. Only a
// done slot whose PR is a merge target is filled before it (assign-ahead): its
// new branch starts on the base before the train lands, and a later conflict
// shows as stale at its own gate.
func Run(ctx context.Context, e Env) (Result, error) {
	if err := e.stopped(); err != nil {
		return Result{}, err
	}
	r := e.newResult()
	bg, running, err := e.landings.Current()
	if err != nil {
		return r, err
	}
	if running {
		e.report(ctx, &r, bg)
		return r, nil
	}

	inspection, err := e.Reconcile(ctx)
	if err != nil {
		return r, err
	}
	if e.Observe {
		r.Unknown = append(r.Unknown, inspection.Unknown...)
	}
	for _, f := range inspection.Proposed {
		r.propose(Action{Action: "reconcile", Target: f.String(), Detail: "safe repair selected", Drift: f.Kind}, "repair prerequisites and result")
	}
	repaired, drift := inspection.Repaired, inspection.Drift
	for _, f := range repaired {
		e.audit(&r, Action{Action: "reconcile", Target: f.String(), Detail: "repaired", Drift: f.Kind})
	}
	if e.TestAudit != nil {
		if reasons, err := e.TestAudit(ctx); err == nil && len(reasons) > 0 {
			r.NeedsYou = append(r.NeedsYou, Item{Kind: "test-audit", Target: "round", Why: "test maintenance is due: " + strings.Join(reasons, "; ")})
		}
	}
	for _, f := range drift {
		r.NeedsYou = append(r.NeedsYou, Item{Kind: "drift", Target: f.String(), Why: "drift the autopilot does not repair", Drift: f.Kind})
	}

	var landed *Landing // the background landing this tick reports
	if bg != nil {
		if e.Observe {
			r.Unknown = append(r.Unknown, Item{Kind: "landing", Target: "round", Why: "a finished landing waits to be reported; execution applies its results first"})
		} else if landed, err = e.takeLanding(&r, bg); err != nil {
			return r, err
		}
		// The record is gone: whatever fails below, its report is saved.
		r.merged = landed != nil
	}

	slots := e.Slots()
	targets := e.slotItems(ctx, &r, slots, nil)
	if e.Queued != nil {
		targets = append(targets, e.queuedTargets(ctx, &r)...)
	}

	// A stop seen after entry halts the phases that act; the tail below still
	// runs, so the caller saves the state of the work already done. A done
	// slot whose PR is a merge target takes new work before the merge, so its
	// worker does not wait for the gate (#4247); what it took stays taken
	// whatever the merge then does.
	var ahead aheadOutcome
	var phaseErr error
	if r.Stopped = e.stopped(); r.Stopped == nil {
		if ahead, err = e.assignAhead(ctx, &r, slots, targets); err != nil && !r.merged {
			return r, err
		}
		phaseErr = err
		targets = ahead.targets
		if len(ahead.alias) > 0 && e.FillBypass != nil {
			bypass := e.FillBypass
			e.FillBypass = func(t string) bool { return bypass(t) || ahead.alias[t] != "" && bypass(ahead.alias[t]) }
		}
	}
	merge := func() {
		if phaseErr != nil || r.Stopped != nil {
			return
		}
		if r.Stopped = e.stopped(); r.Stopped == nil {
			phaseErr = e.merge(ctx, &r, targets)
			r.merged = true
		}
	}
	later := func() {
		if phaseErr != nil || r.Stopped != nil {
			return
		}
		if r.Stopped = e.stopped(); r.Stopped != nil {
			return
		}
		if e.Capped != nil {
			r.Capped = e.Capped(ctx)
		}
		if e.batchFull(ctx) {
			r.BatchFull = true
		}
		// A follow-up reopens no item, so a full batch does not hold it. A
		// failure here still runs the tail below: the merge's holds, failed
		// heads and reported keys are saved, or the next tick would gate the
		// same red head again (#4988).
		phaseErr = e.laterPhases(ctx, &r, ahead)
	}
	if landed != nil {
		// The base is as fresh as this landing left it: assign from it before
		// the next one starts. What did not land waits a tick for its retry.
		later()
		targets = e.stillDue(targets, slots, landed)
		merge()
	} else {
		merge()
		if r.Landing == nil {
			later()
		}
	}
	e.keepReported(&r, func(kind, target string) bool {
		return r.unread[kind] || r.Landing != nil && r.Landing.has(target)
	})
	e.finish(&r, slots)
	return r, phaseErr
}

// stillDue drops the targets the reported landing already tried, the queued
// PRs a follow-up has taken since the targets were read, and the slots of was
// that hold other work now: a follow-up can take a done reserve slot.
func (e Env) stillDue(targets []string, was []Slot, landed *Landing) []string {
	now := e.Slots()
	moved := func(t string) bool {
		i := slices.IndexFunc(was, func(s Slot) bool { return s.Name == t })
		return i >= 0 && !slices.Contains(now, was[i])
	}
	var queued []string
	if e.Queued != nil {
		queued = e.Queued()
	}
	var out []string
	for _, t := range targets {
		if _, isPR := worker.PRRefNumber(t); landed.has(t) || moved(t) || isPR && !slices.ContainsFunc(queued, func(q string) bool { return samePR(q, t) }) {
			continue
		}
		out = append(out, t)
	}
	return out
}

// finish sorts the items and works out which of them no earlier tick reported.
func (e Env) finish(r *Result, slots []Slot) {
	sort.SliceStable(r.NeedsYou, func(i, j int) bool { return r.NeedsYou[i].Key() < r.NeedsYou[j].Key() })
	for _, it := range r.NeedsYou {
		if it.Kind == KindLandingLost {
			r.New = append(r.New, it) // each loss is news, a repeated one above all
			continue
		}
		key := it.Key()
		if it.Drift == round.BranchNoPR {
			name := strings.TrimPrefix(it.Target, string(it.Drift)+" ")
			// A missing PR is news again when its slot changes state or
			// takes another issue, even while the finding stays present.
			for _, s := range slots {
				if s.Name == name {
					key += " " + s.State + " " + s.Issue
					break
				}
			}
		}
		if it.Batch != "" {
			key += " " + it.Batch // a later batch is news while the first still waits
		}
		r.Reported[key] = true
		if !e.Reported[key] {
			r.New = append(r.New, it)
		}
	}
	if e.Observe {
		r.Held, r.FailedHeads, r.Reported, r.Filling = maps.Clone(e.Held), maps.Clone(e.FailedHeads), maps.Clone(e.Reported), maps.Clone(e.Filling)
		r.New = nil
		if len(r.Proposed) > 0 {
			r.Unknown = append(r.Unknown, Item{Kind: "downstream", Target: "round", Why: "later proposals use the current snapshot; repairs, relays, landings and minted items may change or enable later actions"})
		}
	}
}

// slotItems reports the slots that need attention and the done slots whose PR
// is not ready, and returns the ones that are: the merge targets. A slot whose
// PR the running landing holds is left to it.
func (e Env) slotItems(ctx context.Context, r *Result, slots []Slot, running *Landing) []string {
	var targets []string
	for _, s := range slots {
		switch {
		case worker.NeedsAttention(s.State):
			why := s.State
			if s.Issue != "" {
				why += " on " + s.Issue
			}
			r.NeedsYou = append(r.NeedsYou, Item{Kind: s.State, Target: s.Name, Why: why})
		case worker.IsDone(s.State) && s.PR != "" && (running == nil || !running.hasSlot(s)):
			if e.ReviewLoop != nil {
				out := e.ReviewLoop(ctx, s)
				if out.Unknown != "" {
					r.Unknown = append(r.Unknown, Item{Kind: "review", Target: s.Name, Why: out.Unknown})
				}
				if out.Unread {
					e.keepReported(r, func(kind, target string) bool { return kind == "review" && target == s.Name })
				}
				switch {
				case out.Proposed:
					r.propose(Action{Action: "review-relay", Target: s.Name, Detail: out.Detail}, "bounce cap, relay authorization and delivery")
					continue
				case out.Relayed:
					e.audit(r, Action{Action: "review-relay", Target: s.Name, Detail: out.Detail})
					continue
				case out.Pending:
					r.NeedsYou = append(r.NeedsYou, Item{Kind: "review", Target: s.Name, Why: out.Detail, Batch: out.Batch})
					if out.Hold {
						continue
					}
				case out.Hold: // a failed poll: held without an item, the caller warned
					// The slot is unchanged, so what the last tick reported for it
					// stays reported: dropping it made the same item new on the
					// next tick and woke the watch again (#3324).
					for k := range e.Reported {
						if strings.HasSuffix(k, " "+s.Name) {
							r.Reported[k] = true
						}
					}
					continue
				}
			}
			if e.AwaitingReview != nil {
				if e.Observe {
					r.Unknown = append(r.Unknown, Item{Kind: "awaiting-review", Target: s.Name, Why: "review verdicts read from local records and last-fetched refs; execution fetches and recovers PR verdict reports, so an assign proposed for this slot is held (awaiting-review, or review-unconfirmed when the probe fails) if the fetched head lacks verdicts"})
				}
				if why, kind := e.AwaitingReview(ctx, s, e.targetBase(s.Name)); why != "" {
					if kind == "" {
						kind = "awaiting-review"
					}
					r.NeedsYou = append(r.NeedsYou, Item{Kind: kind, Target: s.Name, Why: why})
					continue
				}
			}
			targets = append(targets, s.Name)
		}
	}
	return targets
}

// laterPhases runs the phases after the merge: follow-ups, review and assign.
func (e Env) laterPhases(ctx context.Context, r *Result, ahead aheadOutcome) error {
	started, taken, err := e.followUps(ctx, r, ahead.used, ahead.taken)
	if err != nil {
		return err
	}
	if r.Capped != "" || r.BatchFull { // capped: a slot filled now would park at once
		return nil
	}
	if r.Stopped = e.stopped(); r.Stopped != nil {
		return nil
	}
	minted := e.review(ctx, r)
	return e.assign(ctx, r, minted, started, taken, ahead.given)
}

func (e Env) merge(ctx context.Context, r *Result, targets []string) error {
	if len(targets) == 0 {
		return nil
	}
	if e.Role == roundcfg.RoleSupport {
		for _, t := range targets {
			r.hold(t, "support role: the main orchestrator lands it")
		}
		return nil
	}
	if e.humanMerge() {
		for _, t := range targets {
			r.NeedsYou = append(r.NeedsYou, Item{Kind: "merge", Target: t, Why: "ship.mergeApproval asks for a person; the autopilot merges nothing"})
		}
		return nil
	}
	var run []string
	heads := map[string]string{}
	for _, t := range targets {
		a := e.targetDue(ctx, r.FailedHeads, t)
		if head := a.head; head != "" {
			heads[t] = head
			if prev, ok := r.FailedHeads[t]; ok && prev.Head != head {
				delete(r.FailedHeads, t)
			}
			if a.held {
				for old, prev := range r.FailedHeads {
					if old != t && prev.Head == head {
						delete(r.FailedHeads, old)
					}
				}
				r.FailedHeads[t] = FailedHead{Head: head, Why: a.why}
			}
		}
		if a.held {
			r.Held[t] = a.why
		}
		if !a.due() {
			r.NeedsYou = append(r.NeedsYou, a.blocked)
			continue
		}
		if e.TrainFill.Enabled() || len(run) < e.cap() {
			run = append(run, t)
		} else {
			e.holdAtCap(r, t)
		}
	}
	if len(run) == 0 {
		return nil
	}
	if e.background() {
		return e.startLanding(ctx, r, run, heads)
	}
	ms := e.mergeAll(ctx, r, run, func(ts []string, base string) []Merged { return e.land(ctx, r, ts, base) })
	e.settle(r, ms, heads)
	return nil
}

const stopHold = "round stopped by wind-down; next tick after it resumes"

// settle reports what a landing did with each target. heads are planning
// snapshots, used only when the outcome has no complete checked identity.
func (e Env) settle(r *Result, ms []Merged, heads map[string]string) {
	for _, m := range ms {
		switch {
		case m.Held != "":
			r.hold(m.Target, m.Held)
		case m.AlreadyMerged:
		case m.Skip:
			r.hold(m.Target, strutil.FirstNonEmpty(m.Detail, "did not land through no fault of its own")+"; retried next tick")
		case m.Verdict == landing.GateRunning:
			r.Deferred = "gate running, deferred: " + m.Detail
		case m.Landed:
			e.audit(r, Action{Action: ActionMerge, Target: m.Target, Detail: m.Detail})
			if m.Verdict != "" { // the gate failed after the merge
				r.NeedsYou = append(r.NeedsYou, Item{Kind: "gate-failed", Target: m.Target, Why: "landed " + m.Detail})
			}
		case m.Verdict == "":
			r.NeedsYou = append(r.NeedsYou, Item{Kind: "gate-failed", Target: m.Target, Why: strutil.FirstNonEmpty(m.Detail, "the gate did not pass")})
		default:
			why := m.Verdict
			if m.Detail != "" {
				why += ": " + m.Detail
			}
			head := heads[m.Target]
			if n, ok := worker.PRRefNumber(m.PR); ok && m.CheckedHead != "" {
				head = fmt.Sprintf("%d:%s", n, m.CheckedHead)
			}
			if head != "" {
				if r.gateFailed == nil {
					r.gateFailed = map[string]FailedHead{}
				}
				r.gateFailed[m.Target] = FailedHead{Head: head, Why: why}
			}
			if e.Head != nil && landing.ClassifyVerdict(m.Verdict).HoldHead || e.Head == nil && m.Hold {
				r.Held[m.Target] = why
				if head != "" {
					r.FailedHeads[m.Target] = FailedHead{Head: head, Why: why}
				}
			}
			r.NeedsYou = append(r.NeedsYou, heldItem(m.Target, why, e.Head != nil && landing.ClassifyVerdict(m.Verdict).HoldHead))
		}
	}
}

func capHold(n int) string {
	return fmt.Sprintf("over round.autopilotCap (%d) merges this tick; next tick", n)
}

// hold records why a due target was not started this tick.
func (r *Result) hold(target, why string) {
	r.Holds = append(r.Holds, Item{Kind: "train-hold", Target: target, Why: why})
}

const heldHeadHint = "; held at PR head; push a new head to retry"

// heldItem reports a target the gate or train refused; why starts with the
// verdict. An interaction is the orchestrator's to fix, not a bounce: its why
// already says what to do, so it carries no push-a-new-head hint.
func heldItem(target, why string, atHead bool) Item {
	if v, _, _ := strings.Cut(why, ":"); v == landing.GateInteraction {
		return Item{Kind: "train-interaction", Target: target, Why: why}
	}
	if atHead {
		why += heldHeadHint
	}
	return Item{Kind: "gate-failed", Target: target, Why: why}
}

// mergeAll groups the targets by the base each merges into, in first-seen
// order: a lone target is a gate, several a train. A target that did not land
// is reported with its verdict. With head tracking, stale, verify-failed,
// vacuous-tests and interaction stay held at that head; provenance failures
// retry next tick. Under round.reviewLoop auto, routable queued failures go
// to worker follow-ups; interactions remain the orchestrator's to fix.
//
// do lands one group: at once, or by planning it for an owner process.
func (e Env) mergeAll(ctx context.Context, r *Result, targets []string, do func(ts []string, base string) []Merged) []Merged {
	prs := make([]roundcfg.FillPR, len(targets))
	for i, t := range targets {
		prs[i] = roundcfg.FillPR{ID: t, Base: e.targetBase(t), Bypass: e.TrainFill.Enabled() && e.FillBypass != nil && e.FillBypass(t)}
		if e.TrainFill.Enabled() && e.ReadySince != nil {
			prs[i].Ready = e.ReadySince(t)
		}
	}
	groups := e.TrainFill.Group(prs)
	var out []Merged
	remaining := e.cap()
	// land re-reads the stop before each landing: a wind-down mid-merge holds
	// the targets it did not reach, with the stop as the reason.
	land := func(ts []string, base string) []Merged {
		if r.Stopped == nil {
			r.Stopped = e.stopped()
		}
		if r.Stopped != nil {
			for _, t := range ts {
				r.hold(t, stopHold)
			}
			return nil
		}
		return do(ts, base)
	}
	for i, g := range groups {
		b := g.Base
		ts := g.All
		if e.TrainFill.Enabled() {
			for j, target := range g.Bypass {
				out = append(out, land([]string{target}, b)...)
				remaining--
				if remaining == 0 {
					e.holdUnreached(r, groups[i+1:], slices.Concat(g.Bypass[j+1:], fillIDs(g.Fill)))
					return out
				}
			}
			if len(g.Fill) == 0 {
				continue
			}
			ts = fillIDs(g.Fill)
			now := time.Now()
			if e.Now != nil {
				now = e.Now()
			}
			d := e.TrainFill.Decide(b, g.Fill, remaining, now)
			if len(d.Land) == 0 {
				key := fmt.Sprintf("%s:%d/%d", b, len(ts), e.TrainFill.Max)
				for _, t := range ts {
					e.noteHold(t, ledger.WaitTrainFill)
				}
				r.FillStatus = append(r.FillStatus, d.Holding)
				if !d.HoldEnds.IsZero() && (r.HoldEnds.IsZero() || d.HoldEnds.Before(r.HoldEnds)) {
					r.HoldEnds = d.HoldEnds
				}
				r.Filling[b] = key
				if e.Filling[b] != key {
					r.Holding = append(r.Holding, d.Holding)
				}
				continue
			}
			e.noteLeftOut(r, ts, d.Land, remaining)
			ts = d.Land
		}
		out = append(out, land(ts, b)...)
		remaining -= len(ts)
		if remaining == 0 {
			e.holdUnreached(r, groups[i+1:], nil)
			break
		}
	}
	return out
}

func fillIDs(cs []roundcfg.FillCandidate) []string {
	ids := make([]string, len(cs))
	for i, c := range cs {
		ids[i] = c.ID
	}
	return ids
}

// noteLeftOut records why a due candidate is not in this landing: the tick cap
// when it was tighter than round.trainMax, else the train was full.
func (e Env) noteLeftOut(r *Result, due, landing []string, remaining int) {
	for _, t := range due {
		switch {
		case slices.Contains(landing, t):
		case e.TrainFill.Max == 0 || remaining < e.TrainFill.Max:
			e.holdAtCap(r, t)
		default:
			e.noteHold(t, ledger.WaitTrainFill)
		}
	}
}

// holdAtCap holds a due target over round.autopilotCap, on the tick result and
// in the ledger.
func (e Env) holdAtCap(r *Result, target string) {
	r.hold(target, capHold(e.cap()))
	e.noteHold(target, ledger.WaitCap)
}

func (e Env) noteHold(target, reason string) {
	if e.NoteHold != nil {
		e.NoteHold(target, reason)
	}
}

// holdUnreached names the cap as the reason for the targets the merge step ran
// out of room before: the rest of the current group, then every later base.
func (e Env) holdUnreached(r *Result, later []roundcfg.FillGroup, rest []string) {
	for _, t := range rest {
		e.holdAtCap(r, t)
	}
	for _, g := range later {
		for _, t := range g.All {
			e.holdAtCap(r, t)
		}
	}
}

// gateVerdict names an empty gate verdict "gate-error", so merge() holds it
// at its head instead of re-gating the PR every tick. The gate path and the
// train's excluded members both go through it.
func gateVerdict(v string) string {
	if v == "" {
		return "gate-error"
	}
	return v
}

func excludedIdx(cs []landing.TrainCulprit, target string) int {
	return slices.IndexFunc(cs, func(c landing.TrainCulprit) bool { return c.Target == target })
}

func (e Env) train(ctx context.Context, targets []string, base string) []Merged {
	tr := e.trainTargets(ctx, targets, base)
	if tr.refusedOne() && slices.Contains(targets, tr.Culprit) {
		return e.landWithoutCulprit(ctx, targets, base, tr)
	}
	out := make([]Merged, 0, len(targets))
	if tr.Done {
		for _, t := range targets {
			if slices.Contains(tr.AlreadyMerged, t) {
				out = append(out, Merged{Target: t, AlreadyMerged: true})
				continue
			}
			out = append(out, Merged{Target: t, Landed: true, Detail: "train into " + base})
		}
		return out
	}
	v := tr.Verdict
	if v == "" {
		v = "train-error"
	}
	for _, t := range targets {
		m := Merged{Target: t}
		switch {
		case slices.Contains(tr.AlreadyMerged, t):
			m.AlreadyMerged = true
		case excludedIdx(tr.Excluded, t) >= 0:
			c := tr.Excluded[excludedIdx(tr.Excluded, t)]
			cv := gateVerdict(c.Gate.Verdict)
			m.Verdict, m.Hold, m.Detail = cv, landing.ClassifyVerdict(cv).Hold, strutil.FirstLine(c.Gate.Err)
		case slices.Contains(tr.Landed, t):
			m.Landed, m.Detail = true, "train into "+base
		case v == "base-moved":
			m.Skip, m.Detail = true, "base moved under the train, nothing landed"
		case tr.BaseDue:
			m.Skip, m.Detail = true, tr.Detail
		case tr.Unreproduced:
			m.Skip, m.Detail = true, "train red did not reproduce (flake); will retrain"
		case tr.Culprit != "" && t != tr.Culprit:
			m.Skip, m.Detail = true, "train broke on "+tr.Culprit+"; retried without it"
		case len(tr.Interaction) > 0 && !slices.Contains(tr.Interaction, t):
			m.Skip, m.Detail = true, "bystander of an interaction among "+strings.Join(tr.Interaction, ", ")+"; retried without it"
		case len(tr.Interaction) > 0:
			m.Verdict, m.Hold = v, landing.ClassifyVerdict(v).Hold
			m.Detail = "fix on one of: " + strings.Join(tr.Interaction, ", ") + "; bounce neither"
		default:
			m.Verdict, m.Hold, m.Detail = v, landing.ClassifyVerdict(v).Hold, tr.Detail
		}
		out = append(out, m)
	}
	// With every member on the base, no unlanded one carries the failure: the
	// last landing reports it, as a gate that failed after its merge does.
	onBase := func(m Merged) bool { return m.Landed || m.AlreadyMerged }
	if n := len(tr.Landed); n > 0 && !slices.ContainsFunc(out, func(m Merged) bool { return !onBase(m) }) {
		last := &out[slices.Index(targets, tr.Landed[n-1])]
		last.Verdict, last.Detail = v, last.Detail+", but "+v+": "+tr.Detail
	}
	return out
}

// landWithoutCulprit reports the refused member and lands the others in the same
// pass. Each call drops one member, so a member is refused at most once.
func (e Env) landWithoutCulprit(ctx context.Context, targets []string, base string, tr trainOutcome) []Merged {
	stopped := e.stopped() != nil
	var out []Merged
	var rest []string
	for _, t := range targets {
		switch {
		case t == tr.Culprit:
			out = append(out, Merged{Target: t, Verdict: tr.Verdict, Hold: landing.ClassifyVerdict(tr.Verdict).Hold, Detail: tr.Detail})
		case slices.Contains(tr.BuiltOnCulprit, t):
			out = append(out, Merged{Target: t, Skip: true, Detail: "shares unlanded commits with " + tr.Culprit + ", which was refused"})
		case stopped:
			out = append(out, Merged{Target: t, Held: stopHold})
		default:
			rest = append(rest, t)
		}
	}
	if len(rest) == 0 {
		return out
	}
	return append(out, e.landMembers(ctx, rest, base)...)
}

// review mints the due architecture reviews. A failed facts read or mint is
// the orchestrator's to look at, not a reason to stop the tick's other steps.
func (e Env) review(ctx context.Context, r *Result) []string {
	if e.Review == nil {
		return nil
	}
	a, ready, err := e.Review.Facts(ctx)
	if err != nil {
		r.NeedsYou = append(r.NeedsYou, Item{Kind: "architecture-review", Target: "facts", Why: strutil.FirstNonEmpty(strutil.FirstLine(err.Error()), "the review facts could not be read")})
		return nil
	}
	delete(r.unread, "architecture-review")
	if a.Count < 0 && e.Observe {
		r.Unknown = append(r.Unknown, Item{Kind: "architecture-review", Target: "round", Why: a.Unavailable})
	}
	a = round.DecideReview(a, ready)
	if !a.Due {
		return nil
	}
	r.propose(Action{Action: "mint", Target: strings.Join(a.Areas, ","), Detail: "architecture review: " + a.Trigger}, "item creation and minted IDs")
	if e.Observe {
		r.Unknown = append(r.Unknown, Item{Kind: "assign", Target: "minted reviews", Why: "new review IDs and priority assignments depend on successful minting"})
		return nil
	}
	ids, err := e.Review.Mint(ctx, a)
	if err != nil {
		r.NeedsYou = append(r.NeedsYou, Item{Kind: "architecture-review", Target: "mint", Why: strutil.FirstNonEmpty(strutil.FirstLine(err.Error()), "the review could not be minted")})
	}
	for _, id := range ids {
		e.audit(r, Action{Action: "mint", Target: id, Detail: "architecture review"})
	}
	return ids
}

// assign hands ready candidates to idle active slots, within the cap less
// what this tick already used (assign-ahead and follow-ups), and never onto a
// slot those took or a candidate assign-ahead gave (observation leaves the
// registry as it was, so Slots still shows them as before).
func (e Env) assign(ctx context.Context, r *Result, minted []string, used int, taken, given []string) error {
	var slots []Slot
	var active []string
	filterActive := e.Active != nil
	if e.assignSnapshot != nil {
		slots, active = e.assignSnapshot()
	} else {
		slots = e.Slots()
		if filterActive {
			active = e.Active()
		}
	}
	members := make(map[string]bool, len(active))
	for _, name := range active {
		members[name] = true
	}
	idle := 0
	for _, s := range slots {
		if filterActive && !members[s.Name] || slices.Contains(taken, s.Name) {
			continue
		}
		if worker.IsIdle(s.State) || s.State == "" {
			if s.Issue == "" {
				idle++
			}
		}
	}
	n := idle
	if c := e.cap() - used; n > c {
		n = c
	}
	if n <= 0 {
		return nil
	}
	q, err := e.pickQueue(ctx, r, minted, given, true)
	if err != nil {
		return err
	}
	for i := 0; i < len(q.ids); i++ {
		id := q.ids[i]
		if n == 0 {
			break
		}
		if q.members[id] {
			continue
		}
		b, bundled := q.bundles[id]
		detail := "ready candidate; active idle slot available"
		if bundled {
			detail = bundleDetail(b)
		}
		r.propose(Action{Action: "assign", Target: id, Detail: detail}, "claim, slot selection, branch creation and dispatch preflight")
		if e.Observe {
			n--
			continue
		}
		var agents []string
		var err error
		if bundled {
			agents, err = e.AssignBundle(ctx, id, b.Members)
			if isRefusal(err) {
				// The bundle cannot be built as planned (a member claimed, the
				// limit changed): its members go back to the queue as singles,
				// and the lead is tried alone below.
				q.unbundle(b, i)
				bundled = false
				agents, err = e.Assign(ctx, id)
			}
		} else {
			agents, err = e.Assign(ctx, id)
		}
		switch {
		case err == nil:
			d := "to " + strings.Join(agents, " and ")
			if bundled {
				d += "; " + bundleDetail(b)
			}
			e.audit(r, Action{Action: "assign", Target: id, Detail: d})
			n--
		case isRefusal(err):
			// Not ready after all, or every slot filled meanwhile: try the next.
			if e.fillStops(r, err) {
				return nil
			}
		default:
			return fmt.Errorf("assign %s: %w", id, err)
		}
	}
	return nil
}

// fillStops reads an assign refusal for what it means to the rest of the
// tick's fill and records why. true stops every later assign.
func (e Env) fillStops(r *Result, err error) bool {
	scope, blk := scopeOf(err)
	switch scope {
	case scopeQuota:
		if r.Capped == "" {
			r.Capped = blk.Msg
		}
	case scopeGate:
		r.Deferred = "gate running, deferred: " + blk.Msg
		return true
	case scopeBatch:
		r.BatchFull = true
		return true
	}
	return false
}

// pickQueue is the order both assign steps hand items out in: the minted
// reviews first (they are the reason the tick minted them; one refused stays
// a candidate for a later tick), then the ready candidates in backlog order.
// Under round.autoBundle a bundle's members ride with their lead.
type pickQueue struct {
	ids     []string
	bundles map[string]round.Bundle
	members map[string]bool
}

// pickQueue reads the candidates once. given are items this tick already
// handed out, left out. report adds the candidates a person must look at
// (an autopilot hold; one the base lacks; under observation, any not ready) to NeedsYou: the
// step that reports them is the idle assign, so assign-ahead passes false.
func (e Env) pickQueue(ctx context.Context, r *Result, minted, given []string, report bool) (*pickQueue, error) {
	q := &pickQueue{bundles: map[string]round.Bundle{}, members: map[string]bool{}}
	for _, id := range minted {
		if !slices.Contains(given, id) {
			q.ids = append(q.ids, id)
		}
	}
	cands, err := e.Candidates(ctx)
	if err != nil {
		return nil, err
	}
	if report {
		delete(r.unread, "autopilot-hold")
		delete(r.unread, "candidate-hold")
	}
	var eligible []round.Candidate
	for _, c := range cands {
		if slices.Contains(given, c.ID) {
			continue
		}
		if !c.Ready() || slices.Contains(minted, c.ID) {
			// Observation lists every unready item; a tick only the one that
			// waits for a commit, which no later tick can make.
			if report && !c.Ready() && (e.Observe || c.OnlyOffBase()) {
				r.NeedsYou = append(r.NeedsYou, Item{Kind: "candidate-hold", Target: c.ID, Why: "candidate is not ready: " + candidateHold(c)})
			}
			continue
		}
		// An epic or an unplanned Major item waits for a person (#2570).
		if c.AutoHold != "" {
			if report {
				r.NeedsYou = append(r.NeedsYou, Item{Kind: "autopilot-hold", Target: c.ID, Why: c.AutoHold})
			}
			continue
		}
		q.ids = append(q.ids, c.ID)
		eligible = append(eligible, c)
	}
	// round.autoBundle: strictly related small items go to one slot. Every
	// member rides with its lead, so it leaves the queue as a single item.
	if e.AutoBundle && e.AssignBundle != nil {
		for _, b := range round.PlanBundles(eligible, e.BundleMax) {
			q.bundles[b.Lead] = b
			for _, m := range b.Members {
				q.members[m] = true
			}
		}
	}
	return q, nil
}

// unbundle returns b's members to the queue as singles; one already passed
// over (before position i) goes to the end.
func (q *pickQueue) unbundle(b round.Bundle, i int) {
	for _, m := range b.Members {
		delete(q.members, m)
		if j := slices.Index(q.ids, m); j >= 0 && j < i {
			q.ids = append(q.ids, m)
		}
	}
}

// bundleDetail names a bundle and the declared Touches that justified it.
func bundleDetail(b round.Bundle) string {
	return "bundle (+" + strings.Join(b.Members, ", +") + ") sharing " + strings.Join(b.Shared, ", ")
}
