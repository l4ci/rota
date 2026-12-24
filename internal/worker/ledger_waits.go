package worker

import (
	"fmt"
	"slices"
	"time"

	"github.com/l4ci/rota/internal/jsonx"
	"github.com/l4ci/rota/internal/landing"
	"github.com/l4ci/rota/internal/ledger"
	"github.com/l4ci/rota/internal/stamp"
	"github.com/l4ci/rota/internal/strutil"
	"github.com/l4ci/rota/internal/tracker"
	"github.com/l4ci/rota/internal/verdict"
)

// The ledger facts behind `rota round summary`'s waits and bounce causes. All
// of it is best effort: a fact that cannot be read is left out, and no verb
// fails over it.

// branchRecords are the review verdicts recorded for branch, under the key the
// gate reads: repo is the sub-repo in an umbrella, else "".
func (e Env) branchRecords(root, repo, branch string) []verdict.Record {
	if branch == "" {
		return nil
	}
	return verdict.Load(root).Branch(repo, branch)
}

// BounceFacts is why branch's PR is sent back at head: cause as given, and the
// worst finding of the review verdicts at head. An empty cause is derived:
// a failing verdict at head, else the orchestrator's own call.
func (e Env) BounceFacts(root, repo, branch, head, cause string) ledger.BounceFacts {
	e = e.WithDefaults()
	f := ledger.BounceFacts{Cause: cause, Head: head}
	if head == "" {
		f.Cause = strutil.FirstNonEmpty(cause, ledger.CauseOrchestrator)
		return f
	}
	list := e.branchRecords(root, repo, branch)
	failing := verdict.BounceFailing(list, head)
	if f.Cause == "" {
		f.Cause = ledger.CauseOrchestrator
		if len(failing) > 0 {
			f.Cause = ledger.CauseReviewVerdict
		}
	}
	records := failing
	if len(records) == 0 {
		records = verdict.BounceReviewsAtHead(list, head)
	}
	rank := []string{"info", "minor", "major", "blocker"}
	worst := -1
	for _, r := range records {
		if f.Kind == "" {
			f.Kind = r.Kind
		}
		for _, x := range r.Findings {
			if at := slices.Index(rank, x.Severity); at > worst {
				worst, f.Severity, f.Kind = at, x.Severity, r.Kind
			}
		}
	}
	return f
}

// samePRRef matches two spellings of one PR: the URL, "#7" or "7".
func samePRRef(a, b string) bool {
	x, okx := tracker.PRNumber(a)
	y, oky := tracker.PRNumber(b)
	return okx && oky && x == y
}

// NoteReviewStart records that the review of head started, when branch is the
// PR branch of a slot or a queued PR. Any other commit is not a PR review.
func (e Env) NoteReviewStart(root, branch, head string) {
	e = e.WithDefaults()
	reg := LoadRegistryTolerant(root)
	entry := ledger.Entry{Kind: ledger.KindReview, Detail: ledger.ReviewDetail(head)}
	for _, s := range reg.Slots() {
		if s.Branch() == branch {
			entry.Slot, entry.PR, entry.Issue = s.Name(), s.PR(), HeldID(s.Task(), s.Branch(), s.Name())
		}
	}
	if entry.Slot == "" {
		i := slices.IndexFunc(reg.PRs(), func(q QueuedPR) bool { return q.Branch == branch })
		if i < 0 {
			return
		}
		q := reg.PRs()[i]
		entry.Issue, entry.PR = q.Issue, q.PR
	}
	e.Ledger().Note(root, entry)
}

// HoldNoter returns the recorder of declined landings: note says that a due
// landing of target (a slot or PR ref) was declined for reason. A declined
// landing is retried every tick, so one row per PR and reason stands until the
// PR merges. The registry and ledger are read once, on the first note, so make
// one noter per tick or landing attempt.
func (e Env) HoldNoter(root string) (note func(target, reason string)) {
	e = e.WithDefaults()
	var reg Registry
	var es []ledger.Entry
	var loadErr error
	loaded := false
	return func(target, reason string) {
		if !loaded {
			loaded, reg = true, LoadRegistryTolerant(root)
			if es, loadErr = ledger.Load(root); loadErr != nil {
				fmt.Fprintf(e.Stderr, "rota: landing hold not recorded: %v\n", loadErr)
			}
		}
		if loadErr != nil {
			return
		}
		t, err := reg.GateTarget(target)
		if err != nil || t.PR == "" || slices.Contains(heldSince(es, t.PR), reason) {
			return
		}
		row := ledger.Entry{Kind: ledger.KindHold, Issue: t.Issue, Slot: t.Name, PR: t.PR, Detail: ledger.HoldDetail(reason)}
		es = append(es, row)
		e.Ledger().Note(root, row)
	}
}

// heldSince are the reasons recorded for pr since it last merged. A refused
// gate keeps them: the PR still waits.
func heldSince(es []ledger.Entry, pr string) []string {
	var out []string
	for _, x := range es {
		if !samePRRef(x.PR, pr) {
			continue
		}
		switch x.Kind {
		case ledger.KindMerge:
			out = nil
		case ledger.KindHold:
			if !slices.Contains(out, x.HoldReason()) {
				out = append(out, x.HoldReason())
			}
		}
	}
	return out
}

// landingFacts are the facts of a landing of pr that started at started: why
// it waited, and when it became ready. Ready is the latest review verdict at
// head, else (no review on record) the worker's latest done.
func (e Env) landingFacts(root, repo, branch, pr, head string, started time.Time, waitedLock bool) ledger.LandingFacts {
	f := ledger.LandingFacts{StartedAt: started}
	es, err := ledger.Load(root)
	if err != nil {
		fmt.Fprintf(e.Stderr, "rota: landing history not read: %v\n", err)
	}
	f.Waited = heldSince(es, pr)
	if waitedLock && !slices.Contains(f.Waited, ledger.WaitLandLock) {
		f.Waited = append(f.Waited, ledger.WaitLandLock)
	}
	if head != "" {
		for _, r := range verdict.ReadinessReviewsAtHead(e.branchRecords(root, repo, branch), head) {
			if at, err := stamp.Parse(r.RecordedAt); err == nil && at.After(f.ReadyAt) {
				f.ReadyAt = at
			}
		}
	}
	if f.ReadyAt.IsZero() {
		for _, x := range es {
			if x.Kind == ledger.KindDone && samePRRef(x.PR, pr) && x.TS.After(f.ReadyAt) {
				f.ReadyAt = x.TS
			}
		}
	}
	return f
}

// addTrainLanding writes the train row's landing facts. A member that landed
// already has them on its gate row, which closed its holds; the others are
// measured here.
func (e Env) addTrainLanding(detail *jsonx.Object, root string, o TrainOpts, members []landing.TrainMember) {
	es, err := ledger.Load(root)
	if err != nil {
		fmt.Fprintf(e.Stderr, "rota: landing history not read: %v\n", err)
	}
	readyAt := map[string]time.Time{}
	var waited []string
	for _, m := range members {
		if m.PR == "" {
			continue
		}
		var facts ledger.LandingFacts
		i := slices.IndexFunc(es, func(x ledger.Entry) bool {
			at, ok := x.StartedAt()
			return ok && x.Kind == ledger.KindGate && samePRRef(x.PR, m.PR) && stamp.Format(at) == stamp.Format(o.LandStarted)
		})
		if i >= 0 {
			facts.ReadyAt, _ = es[i].ReadyAt()
			facts.Waited = es[i].Waited()
		} else {
			facts = e.landingFacts(root, o.VerdictRepo, m.Branch, m.PR, m.CheckedHead, o.LandStarted, o.LandQueued)
		}
		if !facts.ReadyAt.IsZero() {
			readyAt[m.PR] = facts.ReadyAt
		}
		for _, w := range facts.Waited {
			if !slices.Contains(waited, w) {
				waited = append(waited, w)
			}
		}
	}
	ledger.AddTrainLanding(detail, o.LandStarted, readyAt, waited)
}
