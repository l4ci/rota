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

	"github.com/l4ci/rota/internal/round"
)

// fu wires a follow-up step onto the fake: list is what waits, and a start
// marks the receiving slot working on the issue, as the transfer does.
type fu struct {
	list    []FollowUp
	reserve []string
	size    int
	manual  bool
	started []string
	refuse  map[string]error
	// unfit are the slots the receiver rule refuses.
	unfit map[string]error
	// failed lists the failed-gate starts as "pr->slot: why".
	failed []string
}

func (x *fu) wire(f *fake, e *Env) {
	e.FollowUp = FollowUpSources{
		List:    func(context.Context) ([]FollowUp, []string, error) { return x.list, nil, nil },
		Auto:    !x.manual,
		Reserve: func() []string { return x.reserve },
		Size:    x.size,
		Receives: func(_ context.Context, slot string, _ bool) error {
			return x.unfit[slot]
		},
		Start: func(_ context.Context, u FollowUp, slot string, reserve bool) error {
			if err := x.refuse[u.Issue]; err != nil {
				return err
			}
			tag := ""
			if reserve {
				tag = " reserve"
			}
			x.started = append(x.started, u.Issue+"->"+slot+tag)
			for i := range f.slots {
				if f.slots[i].Name == slot {
					f.slots[i].State, f.slots[i].Issue = "working", u.Issue
				}
			}
			return nil
		},
		StartFailed: func(_ context.Context, pr, why, slot string, reserve bool) error {
			if err := x.refuse[pr]; err != nil {
				return err
			}
			x.failed = append(x.failed, pr+"->"+slot+": "+why)
			for i := range f.slots {
				if f.slots[i].Name == slot {
					f.slots[i].State, f.slots[i].PR = "working", pr
				}
			}
			f.queued = slices.DeleteFunc(f.queued, func(q string) bool { return q == pr })
			return nil
		},
	}
}

func needs(r Result, kind string) []string {
	var out []string
	for _, it := range r.NeedsYou {
		if it.Kind == kind {
			out = append(out, it.Target+": "+it.Why)
		}
	}
	return out
}

// AC-2: a person's follow-up takes the idle active slot before a ready
// candidate does.
func TestFollowUpBeforeBacklog(t *testing.T) {
	f := &fake{
		slots: []Slot{{Name: "ben", State: "idle"}, {Name: "dana", State: "working", Issue: "#3"}},
		cands: []round.Candidate{cand("#5", true)},
	}
	x := &fu{list: []FollowUp{{Issue: "#7", PR: "#70", Who: "alice"}}}
	e := f.env()
	e.Active = func() []string { return []string{"ben", "dana"} }
	x.wire(f, &e)
	r, err := Run(context.Background(), e)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"#7->ben"}; !reflect.DeepEqual(x.started, want) {
		t.Fatalf("started %v, want %v", x.started, want)
	}
	if len(f.assigned) != 0 {
		t.Fatalf("assigned %v, want none: the follow-up took the only idle slot", f.assigned)
	}
	if !strings.Contains(strings.Join(f.audit, ","), "followup #7") {
		t.Fatalf("audit %v, want the follow-up start", f.audit)
	}
	if got := needs(r, "followup"); len(got) != 0 {
		t.Fatalf("followup items %v, want none", got)
	}
}

// AC-2: the follow-up and the backlog share the per-tick cap; backlog gets
// what the follow-ups leave.
func TestFollowUpSharesTheTickCap(t *testing.T) {
	f := &fake{
		slots: []Slot{{Name: "ben", State: "idle"}, {Name: "dana", State: "idle"}, {Name: "nia", State: "idle"}},
		cands: []round.Candidate{cand("#5", true), cand("#6", true)},
	}
	x := &fu{list: []FollowUp{{Issue: "#7", PR: "#70"}}}
	e := f.env()
	e.Cap = 2
	x.wire(f, &e)
	if _, err := Run(context.Background(), e); err != nil {
		t.Fatal(err)
	}
	if want := []string{"#7->ben"}; !reflect.DeepEqual(x.started, want) {
		t.Fatalf("started %v, want %v", x.started, want)
	}
	if want := []string{"#5"}; !reflect.DeepEqual(f.assigned, want) {
		t.Fatalf("assigned %v, want %v: the cap of 2 leaves one assign", f.assigned, want)
	}
}

// AC-3: with every active slot busy, an opted-in reserve slot takes the
// follow-up; backlog never goes there.
func TestFollowUpReserveWhenActiveFull(t *testing.T) {
	f := &fake{
		slots: []Slot{{Name: "ben", State: "working", Issue: "#3"}, {Name: "kit", State: "idle"}},
		cands: []round.Candidate{cand("#5", true)},
	}
	x := &fu{list: []FollowUp{{Issue: "#7", PR: "#70"}}, reserve: []string{"kit"}, size: 1}
	e := f.env()
	e.Active = func() []string { return []string{"ben"} }
	x.wire(f, &e)
	r, err := Run(context.Background(), e)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"#7->kit reserve"}; !reflect.DeepEqual(x.started, want) {
		t.Fatalf("started %v, want %v", x.started, want)
	}
	if len(f.assigned) != 0 {
		t.Fatalf("assigned %v: backlog must never take a reserve slot", f.assigned)
	}
	if got := needs(r, "followup"); len(got) != 0 {
		t.Fatalf("followup items %v, want none", got)
	}
	// A reserve slot with nothing waiting stays empty however much backlog is ready.
	f = &fake{
		slots: []Slot{{Name: "ben", State: "working", Issue: "#3"}, {Name: "kit", State: "idle"}},
		cands: []round.Candidate{cand("#5", true)},
	}
	x = &fu{reserve: []string{"kit"}, size: 1}
	e = f.env()
	e.Active = func() []string { return []string{"ben"} }
	x.wire(f, &e)
	if _, err := Run(context.Background(), e); err != nil {
		t.Fatal(err)
	}
	if len(f.assigned) != 0 || len(x.started) != 0 {
		t.Fatalf("assigned %v started %v, want nothing", f.assigned, x.started)
	}
}

// AC-3, AC-6: two follow-ups at once and one reserve slot: exactly one starts,
// the other stays pending and says the reserve is busy.
func TestFollowUpReserveIsBounded(t *testing.T) {
	f := &fake{slots: []Slot{{Name: "ben", State: "working", Issue: "#3"}, {Name: "kit", State: "idle"}, {Name: "nia", State: "idle"}}}
	x := &fu{list: []FollowUp{{Issue: "#7", PR: "#70"}, {Issue: "#8", PR: "#80"}}, reserve: []string{"kit"}, size: 1}
	e := f.env()
	e.Active = func() []string { return []string{"ben"} }
	x.wire(f, &e)
	r, err := Run(context.Background(), e)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"#7->kit reserve"}; !reflect.DeepEqual(x.started, want) {
		t.Fatalf("started %v, want %v (nia is outside the round and the reserve)", x.started, want)
	}
	got := needs(r, "followup")
	if len(got) != 1 || !strings.HasPrefix(got[0], "#8: ") || !strings.Contains(got[0], "reserve") {
		t.Fatalf("followup items %v, want #8 pending on the busy reserve", got)
	}
}

// AC-5: a reserve slot whose follow-up is done (its PR waits) takes the next
// one; the transfer queues the finished PR.
func TestFollowUpReuseDoneReserveSlot(t *testing.T) {
	f := &fake{slots: []Slot{{Name: "ben", State: "working", Issue: "#3"}, {Name: "kit", State: "done", Issue: "#7", PR: "#71"}}}
	x := &fu{list: []FollowUp{{Issue: "#8", PR: "#80"}}, reserve: []string{"kit"}, size: 1}
	e := f.env()
	e.Active = func() []string { return []string{"ben"} }
	e.MergeApproval = "" // no landing in this tick: the slot stays done
	x.wire(f, &e)
	if _, err := Run(context.Background(), e); err != nil {
		t.Fatal(err)
	}
	if want := []string{"#8->kit reserve"}; !reflect.DeepEqual(x.started, want) {
		t.Fatalf("started %v, want %v", x.started, want)
	}
}

// #4319: a done reserve slot the receiver rule refuses is passed over for a
// later one; with none left, its reason is reported.
func TestFollowUpSkipsReserveSlotTransferWouldRefuse(t *testing.T) {
	slots := []Slot{{Name: "ben", State: "working", Issue: "#3"}, {Name: "kit", State: "done", Issue: "#7", PR: "#71"}, {Name: "nia", State: "idle"}}
	unfit := map[string]error{"kit": &round.BlockedError{By: blockedby.SlotBusy, Msg: "slot kit has uncommitted changes"}}
	f := &fake{slots: slices.Clone(slots)}
	x := &fu{list: []FollowUp{{Issue: "#8", PR: "#80"}}, reserve: []string{"kit", "nia"}, size: 2, unfit: unfit}
	e := f.env()
	e.Active = func() []string { return []string{"ben"} }
	e.MergeApproval = ""
	x.wire(f, &e)
	if _, err := Run(context.Background(), e); err != nil {
		t.Fatal(err)
	}
	if want := []string{"#8->nia reserve"}; !reflect.DeepEqual(x.started, want) {
		t.Fatalf("started %v, want %v", x.started, want)
	}

	f = &fake{slots: slices.Clone(slots[:2])}
	x = &fu{list: []FollowUp{{Issue: "#8", PR: "#80"}}, reserve: []string{"kit"}, size: 1, unfit: unfit}
	e = f.env()
	e.Active = func() []string { return []string{"ben"} }
	e.MergeApproval = ""
	x.wire(f, &e)
	r, err := Run(context.Background(), e)
	if err != nil {
		t.Fatal(err)
	}
	if got := needs(r, "followup"); len(x.started) != 0 || len(got) != 1 || !strings.Contains(got[0], "uncommitted changes") {
		t.Fatalf("started %v, items %v, want one naming the refusal", x.started, got)
	}
}

// AC-4: a follow-up that cannot start is reported with the limiting resource.
func TestFollowUpPendingReasons(t *testing.T) {
	busy := []Slot{{Name: "ben", State: "working", Issue: "#3"}}
	cases := []struct {
		name  string
		slots []Slot
		x     fu
		want  string
	}{
		{"reserve off", busy, fu{}, "round.followupReserve is 0"},
		{"roster short", busy, fu{size: 2}, "roster"},
		{"manual loop", []Slot{{Name: "ben", State: "idle"}}, fu{manual: true}, "round.reviewLoop is manual"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := &fake{slots: append([]Slot(nil), c.slots...)}
			x := c.x
			x.list = []FollowUp{{Issue: "#7", PR: "#70"}}
			e := f.env()
			e.Active = func() []string { return []string{"ben"} }
			x.wire(f, &e)
			r, err := Run(context.Background(), e)
			if err != nil {
				t.Fatal(err)
			}
			if len(x.started) != 0 {
				t.Fatalf("started %v, want none", x.started)
			}
			got := needs(r, "followup")
			if len(got) != 1 || !strings.Contains(got[0], c.want) {
				t.Fatalf("followup items %v, want one naming %q", got, c.want)
			}
		})
	}
}

// AC-6: a support machine starts no follow-up: the queued PRs are main's.
func TestFollowUpSupportStartsNothing(t *testing.T) {
	f := &fake{slots: []Slot{{Name: "ben", State: "idle"}}}
	x := &fu{list: []FollowUp{{Issue: "#7", PR: "#70"}}}
	e := f.env()
	e.Role = "support"
	x.wire(f, &e)
	if _, err := Run(context.Background(), e); err != nil {
		t.Fatal(err)
	}
	if len(x.started) != 0 {
		t.Fatalf("started %v on a support machine", x.started)
	}
}

// failedQueued is a round whose queued PR #11 fails the gate with verdict v at
// head 11:abc, beside an idle dana.
func failedQueued(v, detail string) (*fake, Env, *fu) {
	f := &fake{
		slots:  []Slot{{Name: "dana", State: "idle"}},
		queued: []string{"#11"},
		gateOut: func(string) GateRun {
			return GateRun{Result: landing.GateResult{Verdict: v, Err: detail}}
		},
	}
	e := f.env()
	e.Head = func(context.Context, string) (string, error) { return "11:abc", nil }
	x := &fu{}
	x.wire(f, &e)
	return f, e, x
}

// #4247 AC-5: under round.reviewLoop auto, a queued PR whose head failed the
// gate with a content verdict goes to a free slot in the same tick, the
// verdict in its brief, and leaves "needs you".
func TestFailedQueuedHeadStartsFollowUp(t *testing.T) {
	for _, v := range []string{landing.GateStale, landing.GateProvenanceFail, landing.GateVerifyFailed, landing.GateVacuousTests} {
		t.Run(v, func(t *testing.T) {
			_, e, x := failedQueued(v, "the detail")
			r, err := Run(context.Background(), e)
			if err != nil {
				t.Fatal(err)
			}
			if want := []string{"#11->dana: " + v + ": the detail"}; !reflect.DeepEqual(x.failed, want) {
				t.Fatalf("failed starts %v, want %v", x.failed, want)
			}
			if got := needs(r, "gate-failed"); len(got) != 0 {
				t.Fatalf("needs you %v, want the routed PR gone", got)
			}
			if !slices.ContainsFunc(r.Did, func(a Action) bool { return a.Action == "followup" && a.Target == "#11" }) {
				t.Fatalf("did %+v, want the follow-up audited", r.Did)
			}
		})
	}
}

// A failure carried from an earlier tick (held at the same head) is routed
// too, once a slot is free.
func TestFailedQueuedHeadCarriedIsRouted(t *testing.T) {
	f, e, x := failedQueued(landing.GatePass, "")
	e.FailedHeads = map[string]FailedHead{"#11": {Head: "11:abc", Why: "stale: base moved"}}
	if _, err := Run(context.Background(), e); err != nil {
		t.Fatal(err)
	}
	if len(f.gated) != 0 {
		t.Fatalf("gated %v: a held head is not gated again", f.gated)
	}
	if want := []string{"#11->dana: stale: base moved"}; !reflect.DeepEqual(x.failed, want) {
		t.Fatalf("failed starts %v, want %v", x.failed, want)
	}
}

// AC-6: under a manual review loop the failed queued PR stays with a person.
func TestFailedQueuedHeadManualLoopNeedsYou(t *testing.T) {
	_, e, x := failedQueued(landing.GateStale, "conflict")
	e.FollowUp.Auto = false
	r, err := Run(context.Background(), e)
	if err != nil {
		t.Fatal(err)
	}
	if len(x.failed) != 0 {
		t.Fatalf("started %v under a manual loop", x.failed)
	}
	if got := needs(r, "gate-failed"); len(got) != 1 {
		t.Fatalf("needs you %+v, want #11 gate-failed", r.NeedsYou)
	}
}

// AC-6: an interaction is the orchestrator's to fix: no follow-up.
func TestFailedQueuedHeadInteractionNeedsYou(t *testing.T) {
	_, e, x := failedQueued(landing.GatePass, "")
	e.FailedHeads = map[string]FailedHead{"#11": {Head: "11:abc", Why: landing.GateInteraction + ": fix on one of: #11, #12"}}
	r, err := Run(context.Background(), e)
	if err != nil {
		t.Fatal(err)
	}
	if len(x.failed) != 0 {
		t.Fatalf("started %v for an interaction", x.failed)
	}
	if got := needs(r, "train-interaction"); len(got) != 1 {
		t.Fatalf("needs you %+v, want the interaction kept", r.NeedsYou)
	}
}

// With no free or reserve slot the failed PR stays with a person and its
// failure is kept, so the next tick tries again.
func TestFailedQueuedHeadNoSlotRetries(t *testing.T) {
	f, e, x := failedQueued(landing.GateStale, "conflict")
	f.slots = []Slot{{Name: "dana", State: "working", Issue: "#3"}}
	r, err := Run(context.Background(), e)
	if err != nil {
		t.Fatal(err)
	}
	if len(x.failed) != 0 {
		t.Fatalf("started %v with no slot", x.failed)
	}
	if got := needs(r, "gate-failed"); len(got) != 1 {
		t.Fatalf("needs you %+v, want #11 gate-failed", r.NeedsYou)
	}
	if got := needs(r, "followup"); len(got) != 1 || !strings.Contains(got[0], "no active slot is idle") {
		t.Fatalf("followup items %v, want one naming the missing slot", got)
	}
	if _, ok := r.FailedHeads["#11"]; !ok {
		t.Fatalf("failed heads %+v, want #11 kept for the next tick", r.FailedHeads)
	}
}

// A head that moved between the gate and the follow-up step starts nothing:
// the new head gets its own gate.
func TestFailedQueuedHeadMovedRefuses(t *testing.T) {
	_, e, x := failedQueued(landing.GateStale, "conflict")
	calls := 0
	e.Head = func(context.Context, string) (string, error) {
		calls++
		if calls == 1 {
			return "11:abc", nil
		}
		return "11:def", nil
	}
	if _, err := Run(context.Background(), e); err != nil {
		t.Fatal(err)
	}
	if len(x.failed) != 0 {
		t.Fatalf("started %v for a moved head", x.failed)
	}
}

// Relay 2, item 3: the moved-head check reads past the tick's read cache, so a
// push made during the gate starts nothing.
func TestFailedQueuedHeadReadsFreshHead(t *testing.T) {
	_, e, x := failedQueued(landing.GateStale, "conflict")
	e.FreshHead = func(context.Context, string) (string, error) { return "11:def", nil }
	if _, err := Run(context.Background(), e); err != nil {
		t.Fatal(err)
	}
	if len(x.failed) != 0 {
		t.Fatalf("started %v although the fresh head moved", x.failed)
	}
}

// Both kinds preserve their messages while sharing cap, receiver, observation
// and transfer-error behavior. Exercise the tick so later backlog work must
// respect the slots and cap a proposed or executed follow-up consumed.
func TestFollowUpStartOutcomes(t *testing.T) {
	for _, kind := range []string{"asked", "failed"} {
		for _, tc := range []struct {
			name     string
			observe  bool
			reserve  bool
			capped   bool
			startErr error
			pending  string
			deferred string
			fatal    bool
		}{
			{name: "start"},
			{name: "reserve", reserve: true},
			{name: "observe", observe: true},
			{name: "capped", capped: true, pending: "accounts cooling"},
			{name: "refused", startErr: &round.BlockedError{By: blockedby.Overlap, Msg: "receiver guard"}, pending: "the transfer to dana did not start: receiver guard"},
			{name: "error", startErr: errors.New("transfer failed\nmore detail"), pending: "the transfer to dana did not start: transfer failed"},
			{name: "no round", startErr: &round.BlockedError{By: blockedby.NoRound, Msg: "no round"}, fatal: true},
			{name: "gate running", startErr: &round.BlockedError{By: landing.GateRunning, Msg: "land lock held"}, pending: "the transfer to dana did not start: land lock held", deferred: "gate running, deferred: land lock held"},
		} {
			t.Run(kind+"/"+tc.name, func(t *testing.T) {
				f := &fake{slots: []Slot{{Name: "dana", State: "idle"}}, cands: []round.Candidate{cand("#5", true)}}
				x := &fu{refuse: map[string]error{}}
				e := f.env()
				e.Cap, e.Observe = 1, tc.observe
				if tc.observe {
					e.Cap = 2 // backlog has cap left, but must skip the proposed slot
				}
				target, suffix := "#7", ", asked by alice on #70"
				unchecked := "bounce cap, claim, overlap, account preflight and dispatch"
				pendingPrefix := "alice on #70 waits: "
				if kind == "asked" {
					x.list = []FollowUp{{Issue: "#7", PR: "#70", Who: "alice"}}
				} else {
					target, suffix = "#11", ", gate failed: stale: conflict"
					unchecked = "queued record, claim, overlap, account preflight and dispatch"
					pendingPrefix = "the gate failure on #11 waits: "
					f.queued = []string{"#11"}
					e.Head = func(context.Context, string) (string, error) { return "head", nil }
					e.FailedHeads = map[string]FailedHead{"#11": {Head: "head", Why: "stale: conflict"}}
				}
				x.refuse[target] = tc.startErr
				if tc.deferred != "" {
					// The held gate stops later follow-up starts in this loop and
					// (for asked input) the failed-follow-up loop after it.
					f.cands = nil
					f.queued = append(f.queued, "#12")
					e.Head = func(context.Context, string) (string, error) { return "head", nil }
					e.FailedHeads = map[string]FailedHead{
						"#11": {Head: "head", Why: "stale: conflict"},
						"#12": {Head: "head", Why: "stale: conflict"},
					}
					if kind == "asked" {
						x.list = append(x.list, FollowUp{Issue: "#8", PR: "#80"})
					}
				}
				if tc.reserve {
					e.Active = func() []string { return []string{"ben"} }
					x.reserve, x.size = []string{"dana"}, 1
				}
				if tc.capped {
					e.Capped = func(context.Context) string { return "accounts cooling" }
				}
				x.wire(f, &e)
				r, err := Run(context.Background(), e)
				if tc.fatal {
					if !errors.Is(err, tc.startErr) || !strings.Contains(err.Error(), "follow-up "+target) {
						t.Fatalf("error %v, want wrapped follow-up refusal %v", err, tc.startErr)
					}
					return
				}
				if err != nil {
					t.Fatal(err)
				}
				if r.Deferred != tc.deferred {
					t.Fatalf("deferred %q, want %q", r.Deferred, tc.deferred)
				}
				if tc.pending != "" {
					want := []string{target + ": " + pendingPrefix + tc.pending}
					if got := needs(r, "followup"); !reflect.DeepEqual(got, want) {
						t.Fatalf("pending %v, want %v", got, want)
					}
					if len(x.started)+len(x.failed) != 0 {
						t.Fatalf("started %v failed %v on a pending transfer", x.started, x.failed)
					}
					if tc.capped {
						if len(f.assigned) != 0 {
							t.Fatalf("assigned %v while capped", f.assigned)
						}
					} else if tc.deferred == "" && !reflect.DeepEqual(f.assigned, []string{"#5"}) {
						t.Fatalf("assigned %v, want #5: refused follow-up consumes no cap or slot", f.assigned)
					}
					return
				}
				detail := "to dana"
				if tc.reserve {
					detail += " (reserve)"
				}
				wantAction := Action{Action: "followup", Target: target, Detail: detail + suffix}
				if tc.observe {
					want := []Proposal{{Action: wantAction, Unchecked: []string{unchecked}}}
					if !reflect.DeepEqual(r.Proposed, want) || len(r.Did) != 0 || len(x.started)+len(x.failed) != 0 {
						t.Fatalf("proposals %+v did %+v starts %v %v, want only %+v", r.Proposed, r.Did, x.started, x.failed, want)
					}
				} else {
					if !slices.Contains(r.Did, wantAction) || len(x.started)+len(x.failed) != 1 {
						t.Fatalf("did %+v starts %v %v, want %v", r.Did, x.started, x.failed, wantAction)
					}
					if kind == "failed" && len(needs(r, "gate-failed")) != 0 {
						t.Fatalf("needs you %+v: started failure must leave needs you", r.NeedsYou)
					}
				}
				if len(f.assigned) != 0 {
					t.Fatalf("assigned %v after follow-up used the only slot/cap", f.assigned)
				}
			})
		}
	}
}

// A deferral from the earlier merge phase is reported without truncating the
// asked-input loop. Only a gate refusal from a follow-up stops that loop.
func TestFollowUpsPreserveEarlierDeferral(t *testing.T) {
	f := &fake{
		slots:  []Slot{{Name: "dana", State: "idle"}, {Name: "kit", State: "idle"}},
		queued: []string{"#50"},
		gateOut: func(string) GateRun {
			return GateRun{Result: landing.GateResult{Verdict: landing.GateRunning, Err: "earlier gate"}}
		},
	}
	x := &fu{list: []FollowUp{{Issue: "#7", PR: "#70"}, {Issue: "#8", PR: "#80"}}}
	e := f.env()
	x.wire(f, &e)
	r, err := Run(context.Background(), e)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"#7->dana", "#8->kit"}; !reflect.DeepEqual(x.started, want) {
		t.Fatalf("started %v, want %v despite the earlier merge deferral", x.started, want)
	}
	if r.Deferred != "gate running, deferred: earlier gate" {
		t.Fatalf("deferred %q, want the earlier gate reason preserved", r.Deferred)
	}
}

// Under round.reviewLoop auto a queued PR with a person's request on it does
// not merge, as a done slot with review input does not: the request waits for a
// slot. Under manual it is a report only.
func TestQueuedPRWithWaitingFollowUp(t *testing.T) {
	for _, tc := range []struct {
		name     string
		manual   bool
		listErr  error
		unread   []string // PRs whose review input could not be read
		idle     bool
		observe  bool
		landed   []string // the targets the gate or train got
		followup string   // the item that remains
	}{
		{name: "auto holds it", landed: []string{"#11"}, followup: "#3"},
		{name: "auto starts it", idle: true, landed: []string{"#11"}},
		{name: "auto proposes no merge of it", observe: true, landed: []string{"#11"}, followup: "#3"},
		{name: "auto with a failed poll holds every queued PR", listErr: errors.New("forge: 502"), followup: "poll"},
		{name: "auto holds only the PR it could not read", unread: []string{"#10"}, landed: []string{"#11"}},
		{name: "manual merges a PR it could not read", manual: true, unread: []string{"#10"}, landed: []string{"#10", "#11"}},
		{name: "manual merges it", manual: true, landed: []string{"#10", "#11"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := &fake{slots: []Slot{{Name: "ben", State: "working", Issue: "#4"}}, queued: []string{"#10", "#11"}}
			if tc.idle {
				f.slots = append(f.slots, Slot{Name: "dana", State: "idle"})
			}
			x := &fu{manual: tc.manual}
			e := f.env()
			e.Observe = tc.observe
			x.wire(f, &e)
			var landed []string
			reads := 0
			e.FollowUp.List = func(context.Context) ([]FollowUp, []string, error) {
				reads++
				if tc.listErr != nil || slices.Contains(landed, "#10") { // a merged PR is no follow-up
					return nil, nil, tc.listErr
				}
				if tc.unread != nil {
					return nil, tc.unread, nil
				}
				return []FollowUp{{Issue: "#3", PR: "#10", Who: "alice"}}, nil, nil
			}
			e.RunGate = func(_ context.Context, target, _ string) GateRun {
				landed = append(landed, target)
				return GateRun{Result: landing.GateResult{Verdict: landing.GatePass}}
			}
			e.RunTrain = func(_ context.Context, targets []string, _ string) TrainRun {
				landed = append(landed, targets...)
				return TrainRun{Result: landing.TrainResult{Verdict: landing.GatePass}}
			}
			r, err := Run(context.Background(), e)
			if err != nil {
				t.Fatal(err)
			}
			for _, p := range r.Proposed {
				if p.Action.Action == "gate" || p.Action.Action == "train" {
					landed = append(landed, strings.Split(p.Target, ",")...)
				}
			}
			if !slices.Equal(landed, tc.landed) {
				t.Errorf("merge targets %v, want %v", landed, tc.landed)
			}
			got := needs(r, "followup")
			if tc.followup == "" && len(got) != 0 || tc.followup != "" && (len(got) != 1 || !strings.HasPrefix(got[0], tc.followup+": ")) {
				t.Errorf("followup items %v, want %q", got, tc.followup)
			}
			if want := tc.idle; (len(x.started) == 1) != want {
				t.Errorf("started %v, want a start: %v", x.started, want)
			}
			if reads != 1 {
				t.Errorf("the follow-up list was read %d times, want once", reads)
			}
		})
	}
}

// A tick that holds a queued PR for its review input does not look at the PR's
// other items, so the next tick that does must not report them as new (#3324).
func TestHeldQueuedPRKeepsItsReportedItems(t *testing.T) {
	type list = func(context.Context) ([]FollowUp, []string, error)
	quiet := func(context.Context) ([]FollowUp, []string, error) { return nil, nil, nil }
	for name, hold := range map[string]list{
		"unreadable input": func(context.Context) ([]FollowUp, []string, error) { return nil, []string{"#10"}, nil },
		"failed poll":      func(context.Context) ([]FollowUp, []string, error) { return nil, nil, errors.New("forge: 502") },
		"waiting follow-up": func(context.Context) ([]FollowUp, []string, error) {
			return []FollowUp{{Issue: "#3", PR: "#10", Who: "alice"}}, nil, nil
		},
	} {
		t.Run(name, func(t *testing.T) {
			var last Result
			tick := func(queued []string, l list) []string {
				f := &fake{queued: queued}
				e := f.env()
				(&fu{}).wire(f, &e)
				e.FollowUp.List = l
				e.Head = func(context.Context, string) (string, error) { return "10:abc", nil }
				e.FailedHeads = map[string]FailedHead{"#10": {Head: "10:abc", Why: landing.GateInteraction + ": fix on one of: #10, #12"}}
				e.Reported = last.Reported
				r, err := Run(context.Background(), e)
				if err != nil {
					t.Fatal(err)
				}
				last = r
				var news []string
				for _, it := range r.New {
					news = append(news, it.Key())
				}
				return news
			}
			item := []string{"train-interaction #10"}
			if got := tick([]string{"#10"}, quiet); !slices.Equal(got, item) {
				t.Fatalf("first tick new %v, want %v", got, item)
			}
			if tick([]string{"#10"}, hold); len(needs(last, "train-interaction")) != 0 {
				t.Fatalf("needs you %+v, want the PR held for its input", last.NeedsYou)
			}
			if got := tick([]string{"#10"}, quiet); len(got) != 0 {
				t.Errorf("new after the hold %v, want none: it was reported before", got)
			}
			// Once the PR left the queue the item is gone, and news if it returns.
			tick(nil, quiet)
			if got := tick([]string{"#10"}, quiet); !slices.Equal(got, item) {
				t.Errorf("new after the PR came back %v, want %v", got, item)
			}
		})
	}
}
