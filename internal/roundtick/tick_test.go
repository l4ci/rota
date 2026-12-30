package roundtick

import (
	"context"
	"errors"
	"github.com/l4ci/rota/internal/blockedby"
	"github.com/l4ci/rota/internal/landing"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/l4ci/rota/internal/gate"
	"github.com/l4ci/rota/internal/round"
	"github.com/l4ci/rota/internal/roundcfg"
	"github.com/l4ci/rota/internal/worker"
)

// cand is a candidate that is ready, or not: an open PR on the item blocks it.
func cand(id string, ready bool) round.Candidate {
	c := round.Candidate{ID: id}
	if !ready {
		c.OpenPR = 1
	}
	return c
}

type fake struct {
	slots    []Slot
	queued   []string
	repaired []Finding
	drift    []Finding
	cands    []round.Candidate
	gated    []string
	trained  [][]string
	assigned []string
	audit    []string
	gateOut  func(target string) GateRun
	trainOut func(targets []string) TrainRun
	baseOf   func(target string) string
	assignFn func(id string) ([]string, error)
	// awaiting, when set, is the review-readiness answer per slot.
	awaiting func(s Slot) string
	// ahead lists the assign-ahead hand-overs as "id->slot"; aheadFn, when
	// set, can refuse one; noQueue leaves the slot's PR out of the queue.
	ahead   []string
	aheadFn func(slot, id string) error
	noQueue bool
}

// withAhead wires assign-ahead onto the fake as `round assign --agent` does
// it: the slot's PR joins the review queue and the slot works on the item.
func (f *fake) withAhead(e *Env) {
	e.AssignTo = func(_ context.Context, slot, id string, _ []string) ([]string, error) {
		if f.aheadFn != nil {
			if err := f.aheadFn(slot, id); err != nil {
				return nil, err
			}
		}
		f.ahead = append(f.ahead, id+"->"+slot)
		for i := range f.slots {
			if f.slots[i].Name != slot {
				continue
			}
			if f.slots[i].PR != "" && !f.noQueue {
				f.queued = append(f.queued, f.slots[i].PR)
			}
			f.slots[i] = Slot{Name: slot, State: "working", Issue: id}
		}
		return []string{slot}, nil
	}
}

func (f *fake) env() Env {
	return Env{
		MergeApproval: gate.MergeNone,
		Slots:         func() []Slot { return f.slots },
		Queued:        func() []string { return f.queued },
		Reconcile: func(context.Context) (Inspection, error) {
			return Inspection{Repaired: f.repaired, Drift: f.drift}, nil
		},
		Base: "main",
		Target: func(t string) (worker.GateTarget, error) {
			if f.baseOf != nil {
				return worker.GateTarget{Base: f.baseOf(t)}, nil
			}
			return worker.GateTarget{Base: "main"}, nil
		},
		RunGate: func(_ context.Context, t, base string) GateRun {
			f.gated = append(f.gated, base+":"+t)
			if f.gateOut != nil {
				return f.gateOut(t)
			}
			return GateRun{Result: landing.GateResult{Verdict: landing.GatePass}}
		},
		RunTrain: func(_ context.Context, t []string, base string) TrainRun {
			f.trained = append(f.trained, append([]string{base}, t...))
			if f.trainOut != nil {
				return f.trainOut(t)
			}
			return TrainRun{Result: landing.TrainResult{Verdict: landing.GatePass}}
		},
		Candidates: func(context.Context) ([]round.Candidate, error) { return f.cands, nil },
		Assign: func(_ context.Context, id string) ([]string, error) {
			if f.assignFn != nil {
				return f.assignFn(id)
			}
			f.assigned = append(f.assigned, id)
			return []string{"ben"}, nil
		},
		Audit: func(a Action) { f.audit = append(f.audit, a.Action+" "+a.Target) },
		AwaitingReview: func(_ context.Context, sl Slot, _ string) (string, string) {
			if f.awaiting == nil {
				return "", ""
			}
			why := f.awaiting(sl)
			kind := "awaiting-review"
			if strings.HasPrefix(why, "cannot confirm") {
				kind = KindReviewUnconfirmed
			}
			return why, kind
		},
	}
}

func TestAssignsReadyToIdleSlots(t *testing.T) {
	f := &fake{
		slots: []Slot{{Name: "ben", State: "idle"}, {Name: "dana", State: "idle"}, {Name: "nia", State: "working", Issue: "#3"}},
		cands: []round.Candidate{cand("#1", false), cand("#2", true), cand("#4", true), cand("#5", true)},
	}
	r, err := Run(context.Background(), f.env())
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"#2", "#4"}; !reflect.DeepEqual(f.assigned, want) {
		t.Fatalf("assigned %v, want %v (two idle slots, unready skipped)", f.assigned, want)
	}
	if len(r.NeedsYou) != 0 || len(f.audit) != 2 {
		t.Fatalf("%+v audit %v", r, f.audit)
	}
}

func TestTickNeverAssignsDrainingSlot(t *testing.T) {
	// ben is the round's only active slot and is busy; dana (draining) and
	// kit (parked outside the round) are idle but take nothing new.
	f := &fake{
		slots: []Slot{{Name: "ben", State: "working", Issue: "#3"}, {Name: "dana", State: "idle"}, {Name: "kit", State: "idle"}},
		cands: []round.Candidate{cand("#1", true), cand("#2", true)},
	}
	e := f.env()
	e.Active = func() []string { return []string{"ben"} }
	if _, err := Run(context.Background(), e); err != nil {
		t.Fatal(err)
	}
	if len(f.assigned) != 0 {
		t.Fatalf("assigned %v, want none: no active slot is idle", f.assigned)
	}
	// An idle active slot is the whole budget, whatever idles outside.
	f = &fake{
		slots: []Slot{{Name: "ben", State: "idle"}, {Name: "dana", State: "idle"}, {Name: "kit", State: "idle"}},
		cands: []round.Candidate{cand("#1", true), cand("#2", true)},
	}
	e = f.env()
	e.Active = func() []string { return []string{"ben"} }
	if _, err := Run(context.Background(), e); err != nil {
		t.Fatal(err)
	}
	if want := []string{"#1"}; !reflect.DeepEqual(f.assigned, want) {
		t.Fatalf("assigned %v, want %v", f.assigned, want)
	}
}

func TestCapLimitsAssignsAndMerges(t *testing.T) {
	f := &fake{
		slots: []Slot{{Name: "a", State: "idle"}, {Name: "b", State: "idle"}, {Name: "c", State: "done", PR: "#1"}, {Name: "d", State: "done", PR: "#2"}},
		cands: []round.Candidate{cand("#1", true), cand("#2", true), cand("#3", true)},
	}
	e := f.env()
	e.Cap = 1
	if _, err := Run(context.Background(), e); err != nil {
		t.Fatal(err)
	}
	if want := []string{"main:c"}; !reflect.DeepEqual(f.gated, want) || len(f.trained) != 0 {
		t.Fatalf("gated %v trained %v, want one gate", f.gated, f.trained)
	}
	if len(f.assigned) != 1 {
		t.Fatalf("assigned %v, want 1", f.assigned)
	}
}

func TestMergesDoneSlotsAndQueuedAsOneTrain(t *testing.T) {
	f := &fake{
		slots:  []Slot{{Name: "ben", State: "done", Issue: "#1", PR: "#10"}, {Name: "dana", State: "done", Issue: "#2"}},
		queued: []string{"#11"},
	}
	r, err := Run(context.Background(), f.env())
	if err != nil {
		t.Fatal(err)
	}
	if want := [][]string{{"main", "ben", "#11"}}; !reflect.DeepEqual(f.trained, want) || len(f.gated) != 0 {
		t.Fatalf("trained %v gated %v, want %v (done with no PR is not mergeable)", f.trained, f.gated, want)
	}
	if len(r.Did) != 2 {
		t.Fatalf("%+v", r.Did)
	}
}

func TestHumanMergePolicyMergesNothing(t *testing.T) {
	f := &fake{slots: []Slot{{Name: "ben", State: "done", PR: "#10"}}, queued: []string{"#11"}}
	e := f.env()
	e.MergeApproval = "all"
	r, err := Run(context.Background(), e)
	if err != nil {
		t.Fatal(err)
	}
	if len(f.gated)+len(f.trained) != 0 || len(r.NeedsYou) != 2 {
		t.Fatalf("gated %v trained %v needsYou %+v", f.gated, f.trained, r.NeedsYou)
	}
}

func TestUnsetMergeApprovalFailsClosed(t *testing.T) {
	f := &fake{slots: []Slot{{Name: "ben", State: "done", PR: "#10"}}, queued: []string{"#11"}}
	e := f.env()
	e.MergeApproval = ""
	r, err := Run(context.Background(), e)
	if err != nil {
		t.Fatal(err)
	}
	if len(f.gated)+len(f.trained) != 0 || len(r.NeedsYou) != 2 {
		t.Fatalf("gated %v trained %v needsYou %+v", f.gated, f.trained, r.NeedsYou)
	}
}

func TestEscalatesAttentionStatesAndDriftWithoutActing(t *testing.T) {
	f := &fake{
		slots: []Slot{
			{Name: "ben", State: "blocked", Issue: "#1"}, {Name: "dana", State: "needs-permission"},
			{Name: "nia", State: "limited"}, {Name: "kit", State: "dead"}},
		drift: []Finding{{"stalled", "kit"}},
	}
	r, err := Run(context.Background(), f.env())
	if err != nil {
		t.Fatal(err)
	}
	if len(r.NeedsYou) != 5 {
		t.Fatalf("needsYou %+v", r.NeedsYou)
	}
	if len(f.assigned) != 0 || len(f.gated)+len(f.trained) != 0 {
		t.Fatal("an attention state must not be answered, merged or reassigned")
	}
}

func TestFailedGateIsEscalatedAndVerifyFailureHeld(t *testing.T) {
	f := &fake{slots: []Slot{{Name: "ben", State: "done", PR: "#10"}, {Name: "dana", State: "done", PR: "#11"}}}
	f.baseOf = func(t string) string { return "base-" + t } // two gates, not a train
	f.gateOut = func(t string) GateRun {
		if t == "ben" {
			return GateRun{Result: landing.GateResult{Verdict: "verify-failed", Err: "tests red"}}
		}
		return GateRun{Result: landing.GateResult{Verdict: "stale", Err: "behind main"}}
	}
	r, err := Run(context.Background(), f.env())
	if err != nil {
		t.Fatal(err)
	}
	if len(r.NeedsYou) != 2 || r.Held["ben"] == "" || r.Held["dana"] != "" {
		t.Fatalf("needsYou %+v held %v", r.NeedsYou, r.Held)
	}
	// The next tick does not re-run a held gate, and keeps escalating it.
	f.gated = nil
	e := f.env()
	e.Held = r.Held
	r2, err := Run(context.Background(), e)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"base-dana:dana"}; !reflect.DeepEqual(f.gated, want) {
		t.Fatalf("second tick gated %v, want only dana", f.gated)
	}
	if r2.Held["ben"] == "" {
		t.Fatal("hold dropped while the slot is still done")
	}
	// Once the slot leaves done, the hold is forgotten.
	f.slots = []Slot{{Name: "ben", State: "working"}}
	e.Held = r2.Held
	r3, _ := Run(context.Background(), e)
	if len(r3.Held) != 0 {
		t.Fatalf("held %v after the slot moved on", r3.Held)
	}
}

func TestNewReportsEachItemOnce(t *testing.T) {
	f := &fake{slots: []Slot{{Name: "ben", State: "blocked", Issue: "#1"}}}
	r1, _ := Run(context.Background(), f.env())
	if len(r1.New) != 1 {
		t.Fatalf("first tick New %+v", r1.New)
	}
	e := f.env()
	e.Reported = r1.Reported
	r2, _ := Run(context.Background(), e)
	if len(r2.NeedsYou) != 1 || len(r2.New) != 0 {
		t.Fatalf("second tick must still list it but not wake: %+v", r2)
	}
}

func TestAssignRefusalSkipsToNextCandidate(t *testing.T) {
	f := &fake{slots: []Slot{{Name: "ben", State: "idle"}}, cands: []round.Candidate{cand("#1", true), cand("#2", true)}}
	f.assignFn = func(id string) ([]string, error) {
		if id == "#1" {
			return nil, &round.BlockedError{By: blockedby.NotReady, Msg: "overlap"}
		}
		f.assigned = append(f.assigned, id)
		return []string{"ben"}, nil
	}
	r, err := Run(context.Background(), f.env())
	if err != nil || !reflect.DeepEqual(f.assigned, []string{"#2"}) || len(r.NeedsYou) != 0 {
		t.Fatalf("%v %v %+v", err, f.assigned, r)
	}
}

// A slot the snapshot showed idle but a manual assign filled meanwhile: the
// assign refuses it as slot-busy and the tick moves on without erroring (#2070).
func TestSlotFilledMeanwhileSkipsToNextCandidate(t *testing.T) {
	f := &fake{slots: []Slot{{Name: "ben", State: "idle"}}, cands: []round.Candidate{cand("#1", true), cand("#2", true)}}
	f.assignFn = func(id string) ([]string, error) {
		if id == "#1" {
			return nil, &round.BlockedError{By: blockedby.SlotBusy, Msg: "slot ben was filled by another assign"}
		}
		f.assigned = append(f.assigned, id)
		return []string{"ben"}, nil
	}
	r, err := Run(context.Background(), f.env())
	if err != nil || !reflect.DeepEqual(f.assigned, []string{"#2"}) || len(r.NeedsYou) != 0 {
		t.Fatalf("%v %v %+v", err, f.assigned, r)
	}
}

func TestAssignFailureStopsTheTick(t *testing.T) {
	f := &fake{slots: []Slot{{Name: "ben", State: "idle"}}, cands: []round.Candidate{cand("#1", true)}}
	f.assignFn = func(string) ([]string, error) { return nil, errors.New("forge down") }
	if _, err := Run(context.Background(), f.env()); err == nil {
		t.Fatal("an unexpected assign failure must surface")
	}
}

func TestReconcileRepairsAreAudited(t *testing.T) {
	f := &fake{repaired: []Finding{{"pr-unrecorded", "ben"}}}
	r, _ := Run(context.Background(), f.env())
	if len(r.Did) != 1 || f.audit[0] != "reconcile pr-unrecorded ben" {
		t.Fatalf("%+v %v", r.Did, f.audit)
	}
}

// The #53 trigger runs inside the tick. The hook stands in for both triggers
// (threshold and idle-with-nothing-assignable): the tick's part is to audit the
// mint and assign what it minted ahead of the backlog, within the cap.
func TestReviewMintsAreAuditedAndAssignedFirst(t *testing.T) {
	for _, trigger := range []string{"threshold", "queue-empty"} {
		t.Run(trigger, func(t *testing.T) {
			f := &fake{
				slots: []Slot{{Name: "ben", State: "idle"}, {Name: "dana", State: "idle"}, {Name: "nia", State: "idle"}},
				cands: []round.Candidate{cand("#1", true), cand("#9", true)},
			}
			if trigger == "queue-empty" {
				f.cands = nil
			}
			e := f.env()
			e.Cap = 2
			e.Review = fakeReview{due: true, mint: func() ([]string, error) { return []string{"#9", "#10", "#11"}, nil }}
			r, err := Run(context.Background(), e)
			if err != nil {
				t.Fatal(err)
			}
			if want := []string{"#9", "#10"}; !reflect.DeepEqual(f.assigned, want) {
				t.Fatalf("assigned %v, want %v (minted first, cap 2)", f.assigned, want)
			}
			want := []string{"mint #9", "mint #10", "mint #11", "assign #9", "assign #10"}
			if !reflect.DeepEqual(f.audit, want) || len(r.Did) != len(want) {
				t.Fatalf("audit %v, want %v", f.audit, want)
			}
		})
	}
}

func TestNoReviewHookOrNothingDueMintsNothing(t *testing.T) {
	f := &fake{slots: []Slot{{Name: "ben", State: "idle"}}, cands: []round.Candidate{cand("#1", true)}}
	e := f.env()
	if _, err := Run(context.Background(), e); err != nil || !reflect.DeepEqual(f.audit, []string{"assign #1"}) {
		t.Fatalf("no hook: %v %v", f.audit, err)
	}
	f.audit, f.assigned = nil, nil
	e.Review = fakeReview{due: true, mint: func() ([]string, error) { return nil, nil }}
	if _, err := Run(context.Background(), e); err != nil || !reflect.DeepEqual(f.audit, []string{"assign #1"}) {
		t.Fatalf("nothing due: %v %v", f.audit, err)
	}
}

func TestReviewFailureIsEscalatedAndTickGoesOn(t *testing.T) {
	f := &fake{slots: []Slot{{Name: "ben", State: "idle"}}, cands: []round.Candidate{cand("#1", true)}}
	e := f.env()
	e.Review = fakeReview{due: true, mint: func() ([]string, error) { return nil, errors.New("tracker down\nmore") }}
	r, err := Run(context.Background(), e)
	if err != nil || !reflect.DeepEqual(f.assigned, []string{"#1"}) {
		t.Fatalf("tick should go on: %v %v", f.assigned, err)
	}
	if len(r.NeedsYou) != 1 || r.NeedsYou[0].Kind != "architecture-review" || r.NeedsYou[0].Why != "tracker down" {
		t.Fatalf("needsYou %+v", r.NeedsYou)
	}
}

// A failed facts read is not a failed mint: it escalates under its own target
// and says what could not be read.
func TestReviewFactsFailureIsNotReportedAsMintFailure(t *testing.T) {
	f := &fake{slots: []Slot{{Name: "ben", State: "idle"}}, cands: []round.Candidate{cand("#1", true)}}
	e := f.env()
	e.Review = fakeReview{due: true, factsErr: errors.New(""), mint: func() ([]string, error) { t.Fatal("minted after a facts failure"); return nil, nil }}
	r, err := Run(context.Background(), e)
	if err != nil || !reflect.DeepEqual(f.assigned, []string{"#1"}) {
		t.Fatalf("tick should go on: %v %v", f.assigned, err)
	}
	if len(r.NeedsYou) != 1 || r.NeedsYou[0].Target != "facts" || r.NeedsYou[0].Why != "the review facts could not be read" {
		t.Fatalf("needsYou %+v", r.NeedsYou)
	}
}

func TestReviewMintRefusedStaysForLaterTick(t *testing.T) {
	f := &fake{slots: []Slot{{Name: "ben", State: "idle"}}}
	f.assignFn = func(id string) ([]string, error) { return nil, &round.BlockedError{By: blockedby.NotReady, Msg: "no"} }
	e := f.env()
	e.Review = fakeReview{due: true, mint: func() ([]string, error) { return []string{"#9"}, nil }}
	r, err := Run(context.Background(), e)
	if err != nil || len(r.Did) != 1 || r.Did[0].Action != "mint" {
		t.Fatalf("%+v %v", r, err)
	}
}

func TestGroupsByBaseGateAloneTrainTogether(t *testing.T) {
	f := &fake{slots: []Slot{
		{Name: "a", State: "done", PR: "#1"}, {Name: "b", State: "done", PR: "#2"},
		{Name: "c", State: "done", PR: "#3"}, {Name: "d", State: "done", PR: "#4"}}}
	f.baseOf = func(t string) string {
		if t == "c" {
			return "cycle"
		}
		return "main"
	}
	e := f.env()
	e.Cap = 4
	if _, err := Run(context.Background(), e); err != nil {
		t.Fatal(err)
	}
	if want := []string{"cycle:c"}; !reflect.DeepEqual(f.gated, want) {
		t.Fatalf("gated %v, want %v", f.gated, want)
	}
	if want := [][]string{{"main", "a", "b", "d"}}; !reflect.DeepEqual(f.trained, want) {
		t.Fatalf("trained %v, want %v", f.trained, want)
	}
}

func TestTrainFailureLandsSkipsAndHolds(t *testing.T) {
	f := &fake{slots: []Slot{
		{Name: "a", State: "done", PR: "#1"}, {Name: "b", State: "done", PR: "#2"},
		{Name: "c", State: "done", PR: "#3"}}}
	f.trainOut = func([]string) TrainRun {
		return TrainRun{Result: landing.TrainResult{Members: []landing.TrainMember{{Target: "a", Landed: true}}, Culprit: "b", Verdict: "verify-failed", Err: "red"}}
	}
	r, err := Run(context.Background(), f.env())
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Did) != 1 || r.Did[0].Target != "a" || r.Did[0].Detail != "train into main" {
		t.Fatalf("did %+v", r.Did)
	}
	// c is a skipped bystander: no escalation, no hold. b is the culprit.
	if len(r.NeedsYou) != 1 || r.NeedsYou[0].Target != "b" || r.Held["b"] == "" || r.Held["c"] != "" {
		t.Fatalf("needsYou %+v held %v", r.NeedsYou, r.Held)
	}
}

// A member refused for its record or its merge order keeps its head, so it is
// due again on every tick: the others land without it in the same pass.
func TestTrainRefusedMemberLeavesTheRestToLand(t *testing.T) {
	for _, v := range []string{landing.GateVerdictBlocked, landing.GateOutcomeOpen, landing.GateOrder, landing.GateProvenanceFail} {
		t.Run(v, func(t *testing.T) {
			// b and d are refused; a and c pass.
			f := &fake{slots: []Slot{
				{Name: "a", State: "done", PR: "#1"}, {Name: "b", State: "done", PR: "#2"},
				{Name: "c", State: "done", PR: "#3"}, {Name: "d", State: "done", PR: "#4"}}}
			f.trainOut = refuseMembers(v, "b", "d")
			e := f.env()
			e.Cap = 4
			e.Head = func(_ context.Context, target string) (string, error) { return target + ":head", nil }
			r, err := Run(context.Background(), e)
			if err != nil {
				t.Fatal(err)
			}
			if got := mergedTargets(r); !slices.Equal(got, []string{"a", "c"}) {
				t.Fatalf("merged %v after trains %v, want a and c", got, f.trained)
			}
			if got := needs(r, "gate-failed"); len(got) != 2 || !strings.HasPrefix(got[0], "b:") || !strings.HasPrefix(got[1], "d:") {
				t.Fatalf("needsYou %+v, want b and d as gate-failed", r.NeedsYou)
			}
			if len(r.Held)+len(r.FailedHeads) != 0 {
				t.Fatalf("held %v failedHeads %v: a corrected record must land without a push", r.Held, r.FailedHeads)
			}
			if want := [][]string{{"main", "a", "b", "c", "d"}, {"main", "a", "c", "d"}, {"main", "a", "c"}}; !reflect.DeepEqual(f.trained, want) {
				t.Fatalf("trains %v, want %v", f.trained, want)
			}
		})
	}
}

// The last member left is gated alone, as a lone target always is.
func TestTrainRefusedMemberLeavesOneToTheGate(t *testing.T) {
	f := &fake{queued: []string{"#1", "#2"}}
	f.trainOut = refuseMembers(landing.GateOrder, "#1")
	r, err := Run(context.Background(), f.env())
	if err != nil || !slices.Equal(f.gated, []string{"main:#2"}) || !slices.Equal(mergedTargets(r), []string{"#2"}) {
		t.Fatalf("gated %v did %+v err %v, want #2 gated alone and merged", f.gated, r.Did, err)
	}
}

// Landing a branch built on the refused one would land the refused commits.
func TestTrainMemberBuiltOnTheRefusedOneStaysOut(t *testing.T) {
	f := &fake{queued: []string{"#1", "#2", "#3"}}
	refuse := refuseMembers(landing.GateVerdictBlocked, "#1")
	f.trainOut = func(ts []string) TrainRun {
		run := refuse(ts)
		run.BuiltOnCulprit = []string{"#2"}
		return run
	}
	r, err := Run(context.Background(), f.env())
	if err != nil || !slices.Equal(mergedTargets(r), []string{"#3"}) {
		t.Fatalf("did %+v err %v, want only #3 merged", r.Did, err)
	}
	if got := holdOf(r, "#2"); !strings.HasPrefix(got, "shares unlanded commits with #1, which was refused") {
		t.Fatalf("holds %+v, want #2 held because of #1", r.Holds)
	}
}

// A red verification costs a full verify, and its culprit is held at its head:
// the next tick trains the rest.
func TestTrainRedMemberIsNotRetrainedInTheSamePass(t *testing.T) {
	f := &fake{queued: []string{"#1", "#2", "#3"}}
	f.trainOut = refuseMembers(landing.GateVerifyFailed, "#1")
	r, err := Run(context.Background(), f.env())
	if err != nil || len(f.trained) != 1 || len(r.Did) != 0 {
		t.Fatalf("trains %v did %+v err %v, want one train and nothing landed", f.trained, r.Did, err)
	}
}

// A check that broke says nothing about its member, and the others would meet
// the same fault: the next tick tries the whole train again.
func TestTrainBrokenCheckIsNotRetriedInTheSamePass(t *testing.T) {
	f := &fake{queued: []string{"#1", "#2", "#3"}}
	f.trainOut = refuseMembers(landing.GateCheckBroke, "#1")
	r, err := Run(context.Background(), f.env())
	if err != nil || len(f.trained) != 1 || len(r.Did) != 0 {
		t.Fatalf("trains %v did %+v err %v, want one train and nothing landed", f.trained, r.Did, err)
	}
}

// A wind-down during the first attempt stops the second.
func TestTrainRestIsHeldAfterAStop(t *testing.T) {
	f := &fake{queued: []string{"#1", "#2", "#3"}}
	e := f.env()
	stopped := false
	e.Stop = func() error {
		if stopped {
			return StopError(true, "")
		}
		return nil
	}
	refuse := refuseMembers(landing.GateOrder, "#1")
	f.trainOut = func(ts []string) TrainRun { stopped = true; return refuse(ts) }
	r, err := Run(context.Background(), e)
	if err != nil || len(f.trained) != 1 || len(r.Did) != 0 || holdOf(r, "#2") != stopHold || holdOf(r, "#3") != stopHold {
		t.Fatalf("trains %v did %+v holds %+v err %v, want the rest held by the stop", f.trained, r.Did, r.Holds, err)
	}
}

// refuseMembers is a train that refuses the first of bad still in it, and
// passes without them.
func refuseMembers(verdict string, bad ...string) func([]string) TrainRun {
	return func(ts []string) TrainRun {
		for _, b := range bad {
			if slices.Contains(ts, b) {
				return TrainRun{Result: landing.TrainResult{Verdict: verdict, Culprit: b, Err: "refused"}}
			}
		}
		return TrainRun{Result: landing.TrainResult{Verdict: landing.GatePass}}
	}
}

func mergedTargets(r Result) []string {
	var out []string
	for _, a := range r.Did {
		if a.Action == ActionMerge {
			out = append(out, a.Target)
		}
	}
	return out
}

// A culprit whose name contains a bystander's name (w12 vs w1) must not
// swallow the bystander: w1 is skipped, never held or escalated.
func TestTrainCulpritMatchesExactTargetNotSubstring(t *testing.T) {
	f := &fake{slots: []Slot{
		{Name: "w1", State: "done", PR: "#1"}, {Name: "w12", State: "done", PR: "#2"}}}
	f.trainOut = func([]string) TrainRun {
		return TrainRun{Result: landing.TrainResult{Culprit: "w12", Verdict: "verify-failed", Err: "red"}}
	}
	r, err := Run(context.Background(), f.env())
	if err != nil {
		t.Fatal(err)
	}
	if r.Held["w12"] == "" {
		t.Fatalf("culprit w12 not held: %v", r.Held)
	}
	if r.Held["w1"] != "" {
		t.Fatalf("bystander w1 held: %v", r.Held)
	}
	for _, n := range r.NeedsYou {
		if n.Target == "w1" {
			t.Fatalf("bystander w1 escalated: %+v", r.NeedsYou)
		}
	}
	if len(r.NeedsYou) != 1 || r.NeedsYou[0].Target != "w12" {
		t.Fatalf("needsYou %+v", r.NeedsYou)
	}
}

func TestTrainExcludedMemberIsGateFailedNotMerged(t *testing.T) {
	f := &fake{slots: []Slot{
		{Name: "a", State: "done", PR: "#1"}, {Name: "b", State: "done", PR: "#2"}}}
	f.trainOut = func([]string) TrainRun {
		return TrainRun{Result: landing.TrainResult{
			Verdict: landing.GatePass,
			Members: []landing.TrainMember{{Target: "a", Landed: true}},
			Landed:  []string{"a"},
			Culprits: []landing.TrainCulprit{{Target: "b", PR: "#2", BlockedBy: "assumptions-missing",
				Gate: landing.GateResult{Verdict: "assumptions-missing", Err: "PR body lacks ## Assumptions"}}},
		}}
	}
	r, err := Run(context.Background(), f.env())
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Did) != 1 || r.Did[0].Target != "a" {
		t.Fatalf("did %+v, want only a merged", r.Did)
	}
	if len(r.NeedsYou) != 1 || r.NeedsYou[0].Kind != "gate-failed" || r.NeedsYou[0].Target != "b" || !strings.Contains(r.NeedsYou[0].Why, "assumptions-missing") {
		t.Fatalf("needsYou %+v", r.NeedsYou)
	}
}

func TestTrainCulpritWithoutVerdictIsAGateErrorAndHeld(t *testing.T) {
	f := &fake{slots: []Slot{
		{Name: "a", State: "done", PR: "#1"}, {Name: "b", State: "done", PR: "#2"}}}
	f.trainOut = func([]string) TrainRun {
		return TrainRun{Result: landing.TrainResult{
			Verdict: landing.GatePass,
			Members: []landing.TrainMember{{Target: "a", Landed: true}},
			Landed:  []string{"a"},
			Culprits: []landing.TrainCulprit{{Target: "b", PR: "#2",
				Gate: landing.GateResult{Verdict: "", Err: "boom"}}},
		}}
	}
	r, err := Run(context.Background(), f.env())
	if err != nil {
		t.Fatal(err)
	}
	if len(r.NeedsYou) != 1 || r.NeedsYou[0].Target != "b" || r.NeedsYou[0].Why != "gate-error: boom" {
		t.Fatalf("needsYou %+v, want b as gate-error: boom", r.NeedsYou)
	}
	if r.Held["b"] == "" {
		t.Fatalf("held %v: b is held like a gate-error", r.Held)
	}
}

func TestTrainBaseMovedSkipsEveryone(t *testing.T) {
	f := &fake{slots: []Slot{{Name: "a", State: "done", PR: "#1"}, {Name: "b", State: "done", PR: "#2"}}}
	f.trainOut = func([]string) TrainRun { return TrainRun{Result: landing.TrainResult{Verdict: "base-moved"}} }
	r, err := Run(context.Background(), f.env())
	if err != nil || len(r.Did) != 0 || len(r.NeedsYou) != 0 {
		t.Fatalf("%v %+v", err, r)
	}
}

func TestStaleAndProvenanceFailuresAreNotHeld(t *testing.T) {
	for _, v := range []string{landing.GateStale, landing.GateProvenanceFail, landing.GateBestOfUnpicked} {
		f := &fake{slots: []Slot{{Name: "a", State: "done", PR: "#1"}}}
		f.gateOut = func(string) GateRun { return GateRun{Result: landing.GateResult{Verdict: v, Err: "x"}} }
		r, _ := Run(context.Background(), f.env())
		if len(r.NeedsYou) != 1 || len(r.Held) != 0 {
			t.Fatalf("%s: needsYou %+v held %v", v, r.NeedsYou, r.Held)
		}
	}
}

func TestGateWithoutVerdictIsAGateErrorAndHeld(t *testing.T) {
	f := &fake{slots: []Slot{{Name: "a", State: "done", PR: "#1"}}}
	f.gateOut = func(string) GateRun { return GateRun{Err: errors.New("boom")} }
	r, _ := Run(context.Background(), f.env())
	if len(r.NeedsYou) != 1 || r.NeedsYou[0].Why != "gate-error: boom" || r.Held["a"] == "" {
		t.Fatalf("needsYou %+v held %v", r.NeedsYou, r.Held)
	}
}

func TestBestOfAssignNamesBothSlots(t *testing.T) {
	f := &fake{slots: []Slot{{Name: "ben", State: "idle"}, {Name: "dana", State: "idle"}}, cands: []round.Candidate{cand("#1", true)}}
	f.assignFn = func(string) ([]string, error) { return []string{"ben", "dana"}, nil }
	r, err := Run(context.Background(), f.env())
	if err != nil || len(r.Did) != 1 || r.Did[0].Detail != "to ben and dana" {
		t.Fatalf("%v %+v", err, r.Did)
	}
}

func TestBlockedByNoRoundIsAFailureNotARefusal(t *testing.T) {
	f := &fake{slots: []Slot{{Name: "ben", State: "idle"}}, cands: []round.Candidate{cand("#1", true)}}
	f.assignFn = func(string) ([]string, error) {
		return nil, &round.BlockedError{By: blockedby.NoRound, Msg: "no round"}
	}
	if _, err := Run(context.Background(), f.env()); err == nil {
		t.Fatal("no round must stop the tick")
	}
}

func TestHoldableSkipsAnUnpickedBestOf(t *testing.T) {
	if landing.ClassifyVerdict(landing.GateBestOfUnpicked).Hold || landing.ClassifyVerdict(landing.GateStale).Hold || !landing.ClassifyVerdict(landing.GateNotClosing).Hold {
		t.Error("only a verdict that needs a person is holdable")
	}
}

func TestCappedTickFillsNoSlotAndSaysWhy(t *testing.T) {
	f := &fake{
		slots: []Slot{{Name: "ben", State: "idle"}, {Name: "dana", State: "idle"}},
		cands: []round.Candidate{cand("#1", true), cand("#2", true)},
	}
	why := "every round.accounts account is cooling down; slots fill again at 13:00 UTC"
	e := f.env()
	e.Capped = func(context.Context) string { return why }
	minted := 0
	e.Review = fakeReview{due: true, mint: func() ([]string, error) { minted++; return []string{"#9"}, nil }}
	r, err := Run(context.Background(), e)
	if err != nil {
		t.Fatal(err)
	}
	if len(f.assigned) != 0 || minted != 0 || r.Capped != why {
		t.Fatalf("assigned %v minted %d capped %q", f.assigned, minted, r.Capped)
	}
	// The cap lifts at the reset: the next tick fills the slots.
	e.Capped = func(context.Context) string { return "" }
	r, err = Run(context.Background(), e)
	if err != nil || len(f.assigned) != 2 || r.Capped != "" {
		t.Fatalf("after the reset: %v assigned %v capped %q", err, f.assigned, r.Capped)
	}
}

func TestBatchFullTickAssignsNothingAndSaysSo(t *testing.T) {
	f := &fake{
		slots: []Slot{{Name: "ben", State: "idle"}, {Name: "dana", State: "idle"}},
		cands: []round.Candidate{cand("#1", true), cand("#2", true)},
	}
	e := f.env()
	open := 2
	e.Batch = 2
	e.OpenItems = func(context.Context) int { return open }
	minted := 0
	e.Review = fakeReview{due: true, mint: func() ([]string, error) { minted++; return []string{"#9"}, nil }}
	r, err := Run(context.Background(), e)
	if err != nil || !r.BatchFull || len(f.assigned) != 0 || minted != 0 {
		t.Fatalf("err %v batchFull %v assigned %v minted %d", err, r.BatchFull, f.assigned, minted)
	}
	open = 1
	if r, err = Run(context.Background(), e); err != nil || r.BatchFull || len(f.assigned) != 2 {
		t.Fatalf("below the cap: err %v batchFull %v assigned %v", err, r.BatchFull, f.assigned)
	}
}

// The batch fills inside a tick: Assign refuses the next candidate, and the
// tick stops trying instead of asking for every one.
func TestBatchRefusalMidTickStopsAssigning(t *testing.T) {
	f := &fake{
		slots: []Slot{{Name: "ben", State: "idle"}, {Name: "dana", State: "idle"}},
		cands: []round.Candidate{cand("#1", true), cand("#2", true), cand("#3", true)},
	}
	calls := 0
	f.assignFn = func(string) ([]string, error) {
		calls++
		return nil, &round.BlockedError{By: blockedby.Batch, Msg: "2 items are open and round.batch is 2"}
	}
	r, err := Run(context.Background(), f.env())
	if err != nil || !r.BatchFull || calls != 1 {
		t.Fatalf("err %v batchFull %v calls %d", err, r.BatchFull, calls)
	}
}

func TestNonQuotaRefusalDoesNotCap(t *testing.T) {
	f := &fake{slots: []Slot{{Name: "ben", State: "idle"}}, cands: []round.Candidate{cand("#1", true), cand("#2", true)}}
	f.assignFn = func(string) ([]string, error) {
		return nil, &round.BlockedError{By: blockedby.NotReady, Msg: "overlap"}
	}
	if r, err := Run(context.Background(), f.env()); err != nil || r.Capped != "" {
		t.Fatalf("err %v capped %q", err, r.Capped)
	}
}

func TestReviewNotDueMintsNothing(t *testing.T) {
	f := &fake{slots: []Slot{{Name: "ben", State: "idle"}}, cands: []round.Candidate{cand("#1", true)}}
	e := f.env()
	minted := 0
	e.Review = fakeReview{due: false, mint: func() ([]string, error) { minted++; return []string{"#9"}, nil }}
	r, err := Run(context.Background(), e)
	if err != nil || minted != 0 || len(f.assigned) != 1 || len(r.NeedsYou) != 0 {
		t.Fatalf("err %v minted %d assigned %v needsYou %v", err, minted, f.assigned, r.NeedsYou)
	}
}

func TestReviewDueErrorIsNeedsYou(t *testing.T) {
	f := &fake{slots: []Slot{{Name: "ben", State: "idle"}}, cands: []round.Candidate{cand("#1", true)}}
	e := f.env()
	e.Review = fakeReview{factsErr: errors.New("tracker down\nmore"), mint: func() ([]string, error) { t.Fatal("minted"); return nil, nil }}
	r, err := Run(context.Background(), e)
	if err != nil || len(r.NeedsYou) != 1 || r.NeedsYou[0].Why != "tracker down" {
		t.Fatalf("err %v needsYou %v", err, r.NeedsYou)
	}
}

func TestZeroCapIsTheDefault(t *testing.T) {
	if got := (Env{}).cap(); got != DefaultCap {
		t.Fatalf("cap %d, want %d", got, DefaultCap)
	}
	if got := (Env{Cap: 1}).cap(); got != 1 {
		t.Fatalf("cap %d, want 1", got)
	}
}

// fakeReview is a Reviewer over fixed facts: due picks facts at the threshold
// or well below it, so the decision itself runs in the tick.
type fakeReview struct {
	due      bool
	factsErr error
	facts    *round.Architecture
	ready    bool
	mint     func() ([]string, error)
}

func (f fakeReview) Facts(context.Context) (round.Architecture, bool, error) {
	if f.facts != nil {
		return *f.facts, f.ready, f.factsErr
	}
	a := round.Architecture{Every: 3, Count: 1}
	if f.due {
		a.Count = 3
	}
	return a, f.ready, f.factsErr
}

func (f fakeReview) Mint(context.Context, round.Architecture) ([]string, error) { return f.mint() }

// The tick owns the due call: the facts alone decide whether it mints.
func TestReviewDecisionIsMadeInTheTick(t *testing.T) {
	for _, tc := range []struct {
		name  string
		facts round.Architecture
		ready bool
		mints bool
	}{
		{"threshold", round.Architecture{Every: 3, Count: 3}, true, true},
		{"below threshold, work ready", round.Architecture{Every: 3, Count: 1, Idle: 1}, true, false},
		{"queue empty, idle slot", round.Architecture{Every: 3, Count: 1, Idle: 1}, false, true},
		{"queue empty, nothing closed", round.Architecture{Every: 3, Count: 0, Idle: 1}, false, false},
		{"review in flight", round.Architecture{Every: 3, Count: 5, Pending: []string{"#9"}}, false, false},
		{"count unavailable", round.Architecture{Every: 3, Count: -1}, false, false},
		{"off", round.Architecture{Every: 0, Count: 9}, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := &fake{slots: []Slot{{Name: "ben", State: "idle"}}}
			e := f.env()
			minted := 0
			facts := tc.facts
			e.Review = fakeReview{facts: &facts, ready: tc.ready, mint: func() ([]string, error) { minted++; return nil, nil }}
			if _, err := Run(context.Background(), e); err != nil {
				t.Fatal(err)
			}
			if (minted == 1) != tc.mints {
				t.Fatalf("minted %d times, want mint=%v", minted, tc.mints)
			}
		})
	}
}

func TestSupportRoleTickNeverGates(t *testing.T) {
	f := &fake{
		slots:  []Slot{{Name: "ben", State: "done", Issue: "#1", PR: "#10"}, {Name: "dana", State: "done", Issue: "#2", PR: "#12"}},
		queued: []string{"#11"},
		cands:  []round.Candidate{cand("#3", true)},
	}
	e := f.env()
	e.Role = roundcfg.RoleSupport
	r, err := Run(context.Background(), e)
	if err != nil {
		t.Fatal(err)
	}
	if len(f.gated) != 0 || len(f.trained) != 0 {
		t.Fatalf("a support-role tick gated %v trained %v", f.gated, f.trained)
	}
	if len(r.NeedsYou) != 0 {
		t.Errorf("a support-role tick reports merges: %+v", r.NeedsYou)
	}
}

func TestNotReadyCandidateIsNotAssigned(t *testing.T) {
	f := &fake{slots: []Slot{{Name: "ben", State: "idle"}}, cands: []round.Candidate{cand("#1", false), cand("#2", true)}}
	if _, err := Run(context.Background(), f.env()); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(f.assigned, []string{"#2"}) {
		t.Errorf("assigned %v, want [#2]", f.assigned)
	}
}

// A gate or train holding the land lock refuses every assign alike: the tick
// asks once, reports the assign as deferred and leaves the rest for the next.
func TestGateRunningRefusalDefersTheAssign(t *testing.T) {
	f := &fake{
		slots: []Slot{{Name: "ben", State: "idle"}, {Name: "dana", State: "idle"}},
		cands: []round.Candidate{cand("#1", true), cand("#2", true)},
	}
	calls := 0
	f.assignFn = func(string) ([]string, error) {
		calls++
		return nil, &round.BlockedError{By: landing.GateRunning, Msg: "a gate or train holds the land lock for #1900"}
	}
	r, err := Run(context.Background(), f.env())
	if err != nil || calls != 1 {
		t.Fatalf("err %v calls %d, want nil and one assign attempt", err, calls)
	}
	if want := "gate running, deferred: a gate or train holds the land lock for #1900"; r.Deferred != want {
		t.Errorf("Deferred = %q, want %q", r.Deferred, want)
	}
	if len(r.Did) != 0 || len(r.NeedsYou) != 0 {
		t.Errorf("a deferred assign did %v and needs-you %v, want neither", r.Did, r.NeedsYou)
	}
}

// #2570: a held candidate is never assigned; it is reported for a person and
// the next ready one takes the slot.
func TestTickSkipsAutopilotHolds(t *testing.T) {
	held := cand("#16", true)
	held.AutoHold = "an epic (its title says so): assign its child issues instead"
	f := &fake{
		slots: []Slot{{Name: "ben", State: "idle"}},
		cands: []round.Candidate{held, cand("#19", true)},
	}
	r, err := Run(context.Background(), f.env())
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"#19"}; !reflect.DeepEqual(f.assigned, want) {
		t.Fatalf("assigned %v, want %v", f.assigned, want)
	}
	if len(r.NeedsYou) != 1 || r.NeedsYou[0].Kind != "autopilot-hold" || r.NeedsYou[0].Target != "#16" {
		t.Fatalf("needs you %+v, want the held epic", r.NeedsYou)
	}
}

// An item its worker could not read keeps the slot idle until a person commits
// it, so the tick names it, as news once. Any other unready item stays silent.
func TestTickNamesAnItemTheBaseLacks(t *testing.T) {
	off := round.Candidate{ID: "B01", Readiness: round.Readiness{Checks: []round.Check{{Name: round.CheckOnBase, Detail: []string{"the backlog on main does not hold B01"}}}}}
	also := off
	also.ID, also.OpenPR = "B02", 7
	f := &fake{slots: []Slot{{Name: "ben", State: "idle"}}, cands: []round.Candidate{off, also, cand("B03", false)}}
	e := f.env()
	for i, news := range []int{1, 0} {
		r, err := Run(context.Background(), e)
		if err != nil {
			t.Fatal(err)
		}
		if len(f.assigned) != 0 || len(r.NeedsYou) != 1 || r.NeedsYou[0].Kind != "candidate-hold" || r.NeedsYou[0].Target != "B01" || !strings.Contains(r.NeedsYou[0].Why, "does not hold B01") {
			t.Fatalf("tick %d: assigned %v, needs you %+v, want B01 held and named", i+1, f.assigned, r.NeedsYou)
		}
		if len(r.New) != news {
			t.Errorf("tick %d: new %+v, want %d", i+1, r.New, news)
		}
		e.Reported = r.Reported
	}
}

// A tick that does not reach a step says nothing about that step's items: the
// next tick that does must not report them as new again.
func TestReportedItemsOutliveATickThatSkipsTheirStep(t *testing.T) {
	held := cand("#16", true)
	held.AutoHold = "an epic"
	idle, busy := []Slot{{Name: "ben", State: "idle"}}, []Slot{{Name: "ben", State: "working", Issue: "#19"}}
	noChange := func(*fake, *Env) {}
	for _, tc := range []struct {
		name  string
		skip  func(f *fake, e *Env)
		again []string // the kinds that are news on the third tick
	}{
		{name: "no idle slot", skip: func(f *fake, _ *Env) { f.slots = busy }},
		{name: "capped", skip: func(_ *fake, e *Env) { e.Capped = func(context.Context) string { return "cooling down" } }},
		{name: "batch full", skip: func(_ *fake, e *Env) { e.Batch, e.OpenItems = 1, func(context.Context) int { return 1 } }},
		{name: "queue unreadable", skip: func(_ *fake, e *Env) {
			e.Candidates = func(context.Context) ([]round.Candidate, error) { return nil, errors.New("forge: 502") }
		}},
		{name: "review facts unreadable", skip: func(_ *fake, e *Env) { e.Review = fakeReview{factsErr: errors.New("forge: 502")} }},
		{name: "follow-up poll fails", skip: func(_ *fake, e *Env) {
			e.FollowUp.List = func(context.Context) ([]FollowUp, []string, error) { return nil, nil, errors.New("forge: 502") }
		}},
		{name: "a gate stops the follow-ups part way", skip: func(_ *fake, e *Env) {
			e.FollowUp.Auto = true
			e.FollowUp.List = func(context.Context) ([]FollowUp, []string, error) {
				return []FollowUp{{Issue: "#29", PR: "#28"}, {Issue: "#30", PR: "#31"}}, nil, nil
			}
			e.FollowUp.Start = func(context.Context, FollowUp, string, bool) error {
				return &round.BlockedError{By: blockedby.GateRunning, Msg: "ben"}
			}
		}},
		// The steps ran and found nothing: the items are gone, and news when they return.
		{name: "items gone", skip: func(f *fake, e *Env) {
			f.cands, e.Review = nil, fakeReview{}
			e.FollowUp.List = func(context.Context) ([]FollowUp, []string, error) { return nil, nil, nil }
		}, again: []string{"architecture-review", "autopilot-hold", "followup"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var reported map[string]bool
			tick := func(change func(*fake, *Env)) Result {
				f := &fake{slots: idle, cands: []round.Candidate{held}}
				e := f.env()
				e.Review = fakeReview{due: true, mint: func() ([]string, error) { return nil, errors.New("tracker down") }}
				e.FollowUp = FollowUpSources{
					List: func(context.Context) ([]FollowUp, []string, error) {
						return []FollowUp{{Issue: "#30", PR: "#31"}}, nil, nil
					},
					Start: func(context.Context, FollowUp, string, bool) error { return nil },
				}
				e.Reported = reported
				change(f, &e)
				r, _ := Run(context.Background(), e)
				reported = r.Reported
				return r
			}
			if r := tick(noChange); len(r.New) != 3 {
				t.Fatalf("first tick New %+v, want the hold, the failed mint and the follow-up", r.New)
			}
			tick(tc.skip)
			r := tick(noChange)
			var again []string
			for _, it := range r.New {
				again = append(again, it.Kind)
			}
			if len(r.NeedsYou) != 3 || !slices.Equal(again, tc.again) {
				t.Fatalf("third tick needs you %+v, new %v, want all three listed and new %v", r.NeedsYou, again, tc.again)
			}
		})
	}
}

func TestStoppedRoundAssignsAndMergesNothing(t *testing.T) {
	f := &fake{
		slots:  []Slot{{Name: "ben", State: "done", PR: "#7"}, {Name: "dana", State: "idle"}},
		queued: []string{"#7"},
		cands:  []round.Candidate{cand("#2", true)},
	}
	e := f.env()
	e.Stop = func() error { return StopError(true, "") }
	r, err := Run(context.Background(), e)
	if !errors.Is(err, ErrStopped) {
		t.Fatalf("err = %v, want ErrStopped", err)
	}
	if len(f.assigned) != 0 || len(f.gated)+len(f.trained) != 0 || len(r.Did) != 0 {
		t.Fatalf("a stopped round acted: assigned=%v gated=%v trained=%v did=%v", f.assigned, f.gated, f.trained, r.Did)
	}
}

// The stop value is read again at each phase boundary: a wind-down that lands
// while a tick is in flight halts every phase after it, and the tick still
// reports what ran before it so its state is saved (#3413).
func TestStopFlippedMidTickHaltsLaterPhases(t *testing.T) {
	cases := []struct {
		name         string
		flipIn       string // the phase whose work sets the stop
		wantMerged   bool
		wantAssigned bool
	}{
		{"during reconcile", "reconcile", false, false},
		{"during merge", "merge", true, false},
		{"never", "", true, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := &fake{
				slots:  []Slot{{Name: "ben", State: "done", PR: "#7"}, {Name: "dana", State: "idle"}},
				queued: []string{"#7"},
				cands:  []round.Candidate{cand("#2", true)},
			}
			e := f.env()
			stopped := false
			e.Stop = func() error { return StopError(stopped, "") }
			if tc.flipIn == "reconcile" {
				e.Reconcile = func(context.Context) (Inspection, error) { stopped = true; return Inspection{}, nil }
			}
			if tc.flipIn == "merge" {
				gate := e.RunGate
				e.RunGate = func(ctx context.Context, tg, base string) GateRun { stopped = true; return gate(ctx, tg, base) }
				train := e.RunTrain
				e.RunTrain = func(ctx context.Context, ts []string, base string) TrainRun {
					stopped = true
					return train(ctx, ts, base)
				}
			}
			r, err := Run(context.Background(), e)
			if err != nil {
				t.Fatalf("a stop seen mid-tick is not an error: %v", err)
			}
			if tc.flipIn != "" && !errors.Is(r.Stopped, ErrStopped) {
				t.Fatalf("Result.Stopped = %v, want ErrStopped", r.Stopped)
			}
			if tc.flipIn == "" && r.Stopped != nil {
				t.Fatalf("Result.Stopped = %v on a running round", r.Stopped)
			}
			if merged := len(f.gated)+len(f.trained) > 0; merged != tc.wantMerged {
				t.Fatalf("merged = %v, want %v (gated=%v trained=%v)", merged, tc.wantMerged, f.gated, f.trained)
			}
			if tc.wantMerged != (len(r.Did) > 0) {
				t.Fatalf("Did = %+v: the merges that ran must be reported", r.Did)
			}
			if assigned := len(f.assigned) > 0; assigned != tc.wantAssigned {
				t.Fatalf("assigned = %v, want %v (%v)", assigned, tc.wantAssigned, f.assigned)
			}
		})
	}
}

// A stop between two landings holds the targets not yet reached, with the stop
// as the reason, and the state the earlier landing produced survives.
func TestStopBetweenLandingsHoldsTheRest(t *testing.T) {
	f := &fake{
		slots:  []Slot{{Name: "ben", State: "done", PR: "#7"}, {Name: "dana", State: "done", PR: "#8"}},
		baseOf: func(t string) string { return map[string]string{"ben": "main", "dana": "release"}[t] },
	}
	e := f.env()
	stopped := false
	e.Stop = func() error { return StopError(stopped, "") }
	gate := e.RunGate
	e.RunGate = func(ctx context.Context, tg, base string) GateRun { stopped = true; return gate(ctx, tg, base) }
	r, err := Run(context.Background(), e)
	if err != nil {
		t.Fatal(err)
	}
	if len(f.gated) != 1 || !errors.Is(r.Stopped, ErrStopped) {
		t.Fatalf("gated %v stopped %v: only the first base may land", f.gated, r.Stopped)
	}
	if len(r.Holds) != 1 || r.Holds[0].Target != "dana" || !strings.Contains(r.Holds[0].Why, "wind-down") {
		t.Fatalf("holds %+v, want dana held for the stop", r.Holds)
	}
}

func TestStopErrorPicksTheReason(t *testing.T) {
	if err := StopError(false, StopVerifyFailed); err != nil {
		t.Fatalf("a running round = %v", err)
	}
	if err := StopError(true, ""); !errors.Is(err, ErrStopped) || errors.Is(err, ErrBaseRed) {
		t.Fatalf("plain stop = %v", err)
	}
	if err := StopError(true, StopVerifyFailed); !errors.Is(err, ErrBaseRed) || !errors.Is(err, ErrStopped) {
		t.Fatalf("verify-failed stop = %v", err)
	}
	if !IsStopped(ErrNoLease) || !IsStopped(ErrBaseRed) || IsStopped(errors.New("x")) {
		t.Fatal("IsStopped misclassifies")
	}
}

func TestDriftKindSurvivesTheSeam(t *testing.T) {
	f := &fake{
		repaired: []Finding{{Kind: "dead-tab", Key: "ben"}},
		drift:    []Finding{{Kind: round.BranchNoPR, Key: "kit"}},
	}
	r, err := Run(context.Background(), f.env())
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Did) != 1 || r.Did[0].Drift != "dead-tab" || r.Did[0].Target != "dead-tab ben" {
		t.Fatalf("did %+v", r.Did)
	}
	if len(r.NeedsYou) != 1 || r.NeedsYou[0].Drift != round.BranchNoPR || r.NeedsYou[0].Target != round.BranchNoPR+" kit" {
		t.Fatalf("needsYou %+v", r.NeedsYou)
	}
}

// An interaction is the orchestrator's: both members are held at their heads
// and reported as train-interaction, never as a bounce; the bystander is
// retried (#3095).
func TestTickTrainInteraction(t *testing.T) {
	f := &fake{slots: []Slot{
		{Name: "a", State: "done", PR: "#1"}, {Name: "b", State: "done", PR: "#2"},
		{Name: "c", State: "done", PR: "#3"}}}
	f.trainOut = func([]string) TrainRun {
		return TrainRun{Result: landing.TrainResult{Verdict: landing.GateInteraction, Interaction: []string{"a", "c"},
			Members: []landing.TrainMember{{Target: "a"}, {Target: "b"}, {Target: "c"}}, Err: "TRAIN-INTERACTION a, c — red together"}}
	}
	e := f.env()
	e.Head = func(_ context.Context, target string) (string, error) { return target + ":head", nil }
	r, err := Run(context.Background(), e)
	if err != nil {
		t.Fatal(err)
	}
	const want = "interaction: fix on one of: a, c; bounce neither"
	check := func(r Result, when string) {
		t.Helper()
		var kinds []string
		for _, n := range r.NeedsYou {
			kinds = append(kinds, n.Kind+":"+n.Target)
			if n.Why != want {
				t.Errorf("%s: %s why %q, want %q", when, n.Target, n.Why, want)
			}
		}
		if strings.Join(kinds, ",") != "train-interaction:a,train-interaction:c" {
			t.Fatalf("%s: needsYou %v, want a and c as train-interaction", when, kinds)
		}
	}
	check(r, "first tick")
	if r.Held["a"] == "" || r.Held["c"] == "" || r.Held["b"] != "" || r.FailedHeads["a"].Head != "a:head" {
		t.Fatalf("held %v failedHeads %v: a and c are held at their heads, b is retried", r.Held, r.FailedHeads)
	}
	// The next tick reads the hold, not a new train, and says the same.
	e.Held, e.FailedHeads = r.Held, r.FailedHeads
	f.trainOut = func(ts []string) TrainRun {
		return TrainRun{Result: landing.TrainResult{Verdict: landing.GatePass, Members: []landing.TrainMember{{Target: ts[0], Landed: true}}}}
	}
	r2, err := Run(context.Background(), e)
	if err != nil {
		t.Fatal(err)
	}
	r2.NeedsYou = slices.DeleteFunc(r2.NeedsYou, func(n Item) bool { return n.Target == "b" })
	check(r2, "held tick")
}

// An unreproduced red is a flake: no member is held at its head or reported
// as a bounce, and every one is retried on the next tick (#3113).
func TestTickTrainUnreproducedRetriesEveryMember(t *testing.T) {
	f := &fake{slots: []Slot{{Name: "a", State: "done", PR: "#1"}, {Name: "b", State: "done", PR: "#2"}}}
	f.trainOut = func([]string) TrainRun {
		return TrainRun{Result: landing.TrainResult{Verdict: landing.GateVerifyFailed, Unreproduced: true,
			Members: []landing.TrainMember{{Target: "a"}, {Target: "b"}}, Err: "TRAIN-FAIL unreproduced — a flake"}}
	}
	e := f.env()
	e.Head = func(_ context.Context, target string) (string, error) { return target + ":head", nil }
	r, err := Run(context.Background(), e)
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Held) != 0 || len(r.FailedHeads) != 0 || len(r.NeedsYou) != 0 {
		t.Fatalf("held %v failedHeads %v needsYou %+v: a flake holds no member", r.Held, r.FailedHeads, r.NeedsYou)
	}
	e.Held, e.FailedHeads = r.Held, r.FailedHeads
	f.trained = nil
	if _, err := Run(context.Background(), e); err != nil {
		t.Fatal(err)
	}
	if len(f.trained) != 1 || strings.Join(f.trained[0][1:], ",") != "a,b" {
		t.Fatalf("trained %v on the next tick, want a,b retrained", f.trained)
	}
}

// holdOf is the hold line for target, "" when the tick named none.
func holdOf(r Result, target string) string {
	for _, h := range r.Holds {
		if h.Target == target {
			return h.Why
		}
	}
	return ""
}

func twoDone() *fake {
	return &fake{slots: []Slot{{Name: "a", State: "done", PR: "#1"}, {Name: "b", State: "done", PR: "#2"}}}
}

func TestTickStartsDueTrainAndHoldsNothing(t *testing.T) {
	f := twoDone()
	r, err := Run(context.Background(), f.env())
	if err != nil {
		t.Fatal(err)
	}
	if want := [][]string{{"main", "a", "b"}}; !reflect.DeepEqual(f.trained, want) {
		t.Fatalf("trained %v, want %v", f.trained, want)
	}
	if len(r.Holds) != 0 {
		t.Fatalf("a started train holds nothing: %+v", r.Holds)
	}
}

func TestTickNamesWhyItHoldsADueTrain(t *testing.T) {
	cases := []struct {
		name  string
		setup func(*fake, *Env)
		want  map[string]string // target -> substring of the hold reason
	}{
		{"support role", func(_ *fake, e *Env) { e.Role = roundcfg.RoleSupport }, map[string]string{"a": "support", "b": "support"}},
		{"over the cap", func(_ *fake, e *Env) { e.Cap = 1 }, map[string]string{"b": "round.autopilotCap"}},
		{"base moved", func(f *fake, _ *Env) {
			f.trainOut = func([]string) TrainRun { return TrainRun{Result: landing.TrainResult{Verdict: "base-moved"}} }
		}, map[string]string{"a": "base moved", "b": "base moved"}},
		{"flake", func(f *fake, _ *Env) {
			f.trainOut = func([]string) TrainRun {
				return TrainRun{Result: landing.TrainResult{Verdict: "verify-failed", Unreproduced: true}}
			}
		}, map[string]string{"a": "retrain", "b": "retrain"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := twoDone()
			e := f.env()
			tc.setup(f, &e)
			r, err := Run(context.Background(), e)
			if err != nil {
				t.Fatal(err)
			}
			for target, sub := range tc.want {
				if got := holdOf(r, target); !strings.Contains(got, sub) {
					t.Errorf("hold for %s = %q, want it to name %q", target, got, sub)
				}
			}
		})
	}
}

func TestObserveReportsTheSameHoldAsExecution(t *testing.T) {
	f := twoDone()
	e := f.env()
	e.Role = roundcfg.RoleSupport
	run, err := Run(context.Background(), e)
	if err != nil {
		t.Fatal(err)
	}
	e.Observe = true
	obs, err := Run(context.Background(), e)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(run.Holds, obs.Holds) || len(obs.Holds) == 0 {
		t.Fatalf("observe holds %+v, execution holds %+v", obs.Holds, run.Holds)
	}
}

// A train whose members all merged before it ran lands nothing: two ticks over
// one already-merged PR log no merge line and add no ledger merge row (#3308).
func TestTickAlreadyMergedPRLogsNoMerge(t *testing.T) {
	f := &fake{slots: []Slot{{Name: "a", State: "done", PR: "#1"}, {Name: "b", State: "done", PR: "#2"}}}
	f.trainOut = func([]string) TrainRun {
		return TrainRun{Result: landing.TrainResult{
			Verdict:       landing.GatePass,
			AlreadyMerged: []string{"a", "b"},
		}}
	}
	for i := 0; i < 2; i++ {
		r, err := Run(context.Background(), f.env())
		if err != nil {
			t.Fatal(err)
		}
		if len(r.Did) != 0 || len(r.NeedsYou) != 0 {
			t.Fatalf("tick %d: did %+v needsYou %+v, want neither for already-merged PRs", i, r.Did, r.NeedsYou)
		}
	}
	if len(f.audit) != 0 {
		t.Fatalf("audit (ledger) rows %v, want none", f.audit)
	}
}

// A lone gate that finds its PR merged is as silent as the train (#4443).
func TestTickGateAlreadyMergedPRIsSilent(t *testing.T) {
	f := &fake{slots: []Slot{{Name: "a", State: "done", PR: "#1"}}}
	f.gateOut = func(string) GateRun {
		return GateRun{Result: landing.GateResult{Verdict: landing.GateAlreadyMerged, Err: "ALREADY-MERGED a"}}
	}
	r, err := Run(context.Background(), f.env())
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Did) != 0 || len(r.NeedsYou) != 0 || len(f.audit) != 0 {
		t.Fatalf("did %+v needsYou %+v audit %v, want none", r.Did, r.NeedsYou, f.audit)
	}
}

// Only the member this train landed is a merge; the already-merged one is not.
func TestTickTrainLogsOnlyOwnLanding(t *testing.T) {
	f := &fake{slots: []Slot{{Name: "a", State: "done", PR: "#1"}, {Name: "b", State: "done", PR: "#2"}}}
	f.trainOut = func([]string) TrainRun {
		return TrainRun{Result: landing.TrainResult{
			Verdict:       landing.GatePass,
			Members:       []landing.TrainMember{{Target: "b", Landed: true}},
			Landed:        []string{"b"},
			AlreadyMerged: []string{"a"},
		}}
	}
	r, err := Run(context.Background(), f.env())
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Did) != 1 || r.Did[0].Target != "b" {
		t.Fatalf("did %+v, want only b merged", r.Did)
	}
}

// A tick that sees the stop mid-way still hands its state to SaveState: what
// it reported and held survives, and the stored stop is not undone.
func TestStopSeenMidTickStillSavesState(t *testing.T) {
	f := &fake{slots: []Slot{{Name: "kit", State: "blocked", Issue: "#5"}, {Name: "ben", State: "done", PR: "#7"}}, queued: []string{"#7"}}
	e := f.env()
	stopped := false
	e.Stop = func() error { return StopError(stopped, "") }
	gate := e.RunGate
	e.RunGate = func(ctx context.Context, tg, base string) GateRun { stopped = true; return gate(ctx, tg, base) }
	train := e.RunTrain
	e.RunTrain = func(ctx context.Context, ts []string, base string) TrainRun {
		stopped = true
		return train(ctx, ts, base)
	}
	r, err := Run(context.Background(), e)
	if err != nil || r.Stopped == nil {
		t.Fatalf("err %v stopped %v", err, r.Stopped)
	}
	cd := t.TempDir()
	if err := SetStop(cd, 3, true, ""); err != nil {
		t.Fatal(err)
	}
	if err := SaveState(cd, 3, r); err != nil {
		t.Fatal(err)
	}
	s := loadState(t, cd, 3)
	if len(s.Reported) == 0 || !s.Stopped {
		t.Fatalf("saved state %+v: want the reported items kept and the stop intact", s)
	}
}

// A phase after the merge that fails still hands back what the merge decided:
// the hold, the failed head and the reported keys. Without them the next tick
// gates the red head again and wakes the orchestrator with the same item.
func TestLaterPhaseFailureKeepsTheMergeState(t *testing.T) {
	f := &fake{slots: []Slot{{Name: "ben", State: "done", PR: "#10"}, {Name: "dana", State: "idle"}}}
	f.gateOut = func(string) GateRun {
		return GateRun{Result: landing.GateResult{Verdict: "verify-failed", Err: "tests red"}}
	}
	e := f.env()
	e.Head = func(_ context.Context, target string) (string, error) { return target + ":head", nil }
	e.Candidates = func(context.Context) ([]round.Candidate, error) { return nil, errors.New("tracker down") }
	r, err := Run(context.Background(), e)
	if err == nil {
		t.Fatal("the candidate failure must surface")
	}
	if r.Held["ben"] == "" || r.FailedHeads["ben"].Head == "" || len(r.Reported) == 0 {
		t.Fatalf("merge state lost: held %v failedHeads %v reported %v", r.Held, r.FailedHeads, r.Reported)
	}
	// The next tick, with the same failing phase, does not gate the head again.
	f.gated = nil
	e2 := f.env()
	e2.Head, e2.Candidates = e.Head, e.Candidates
	e2.Held, e2.FailedHeads = r.Held, r.FailedHeads
	for k := range r.Reported {
		if e2.Reported == nil {
			e2.Reported = map[string]bool{}
		}
		e2.Reported[k] = true
	}
	r2, _ := Run(context.Background(), e2)
	if len(f.gated) != 0 || len(r2.New) != 0 {
		t.Fatalf("second tick gated %v and woke %v", f.gated, r2.New)
	}
}

func TestTrainBaseDueIsHold(t *testing.T) {
	f := twoDone()
	f.trainOut = func([]string) TrainRun {
		return TrainRun{Refused: true, Result: landing.TrainResult{Verdict: "base-due", Err: "BASE-CHECK red", Members: []landing.TrainMember{{Target: "a"}, {Target: "b"}}}}
	}
	e := f.env()
	e.Head = func(_ context.Context, target string) (string, error) { return target + ":head", nil }
	r, err := Run(context.Background(), e)
	if err != nil {
		t.Fatal(err)
	}
	if len(r.FailedHeads) != 0 || len(r.NeedsYou) != 0 || holdOf(r, "a") == "" || holdOf(r, "b") == "" {
		t.Fatalf("base-due must hold without bouncing: failedHeads=%v needs=%+v holds=%+v", r.FailedHeads, r.NeedsYou, r.Holds)
	}
	e.Held, e.FailedHeads = r.Held, r.FailedHeads
	f.trained = nil
	if _, err := Run(context.Background(), e); err != nil {
		t.Fatal(err)
	}
	if len(f.trained) != 1 {
		t.Fatalf("base-due must retry without a new head: %v", f.trained)
	}
}

func TestGateBaseDueIsHold(t *testing.T) {
	f := &fake{slots: []Slot{{Name: "a", State: "done", PR: "#1"}}}
	f.gateOut = func(string) GateRun {
		return GateRun{Refused: true, Result: landing.GateResult{Verdict: "base-due", Err: "BASE-CHECK red"}}
	}
	e := f.env()
	e.Head = func(_ context.Context, target string) (string, error) { return target + ":head", nil }
	r, err := Run(context.Background(), e)
	if err != nil || len(r.NeedsYou) != 0 || len(r.FailedHeads) != 0 || holdOf(r, "a") == "" {
		t.Fatalf("base-due gate must hold without bounce: %+v err=%v", r, err)
	}
}
