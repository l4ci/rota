package roundtick

import (
	"context"
	"os"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/l4ci/rota/internal/landing"
	"github.com/l4ci/rota/internal/round"
	"github.com/l4ci/rota/internal/worker"
)

// bgFixture is a round whose ticks hand their landings to an owner the test
// plays: alive says whether the owner runs, finish stores its results.
type bgFixture struct {
	*fake
	t        *testing.T
	l        *Landings
	alive    bool
	busy     string
	spawned  int
	repairs  int
	reported map[string]bool
	failed   map[string]FailedHead
}

func newBG(t *testing.T, f *fake) *bgFixture {
	b := &bgFixture{fake: f, t: t}
	b.l = &Landings{
		CommonDir: t.TempDir(), Now: func() time.Time { return time.Unix(0, 0) },
		Identity: func(int) (string, uint64) { return "h", 1 },
		Running:  func(string, int, uint64) bool { return b.alive },
		Spawn:    func(string) (int, error) { b.spawned++; b.alive = true; return 42, nil },
		Busy:     func(context.Context) string { return b.busy },
	}
	return b
}

func (b *bgFixture) tick() Result {
	b.t.Helper()
	e := b.fake.env()
	e.landings, e.Reported, e.FailedHeads = b.l, b.reported, b.failed
	e.Target = func(t string) (worker.GateTarget, error) {
		for _, s := range b.slots {
			if s.Name == t {
				return worker.GateTarget{Base: "main", PR: s.PR}, nil
			}
		}
		return worker.GateTarget{Base: "main", PR: t}, nil
	}
	e.Head = func(_ context.Context, t string) (string, error) { return "head-" + t, nil }
	reconcile := e.Reconcile
	e.Reconcile = func(ctx context.Context) (Inspection, error) { b.repairs++; return reconcile(ctx) }
	r, err := Run(context.Background(), e)
	if err != nil {
		b.t.Fatal(err)
	}
	if len(b.gated)+len(b.trained) != 0 {
		b.t.Fatalf("the tick landed by itself: %v %v", b.gated, b.trained)
	}
	b.reported, b.failed = r.Reported, r.FailedHeads
	return r
}

func (b *bgFixture) finish(ms ...Merged) {
	b.t.Helper()
	rec, err := b.l.read()
	if err != nil || rec == nil {
		b.t.Fatalf("no landing to finish: %v", err)
	}
	if _, err := b.l.update(rec.ID, func(l *Landing) { l.Results, l.Done = ms, true }); err != nil {
		b.t.Fatal(err)
	}
	b.alive = false
}

func newKeys(r Result) []string {
	var out []string
	for _, it := range r.New {
		out = append(out, it.Key())
	}
	return out
}

func wantKeys(t *testing.T, what string, got []string, want ...string) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Fatalf("%s: new items %q, want %q", what, got, want)
	}
}

// awaitingUnless is a review probe that misses verdicts for every slot but one.
func awaitingUnless(reviewed string) func(Slot) string {
	return func(s Slot) string {
		if s.Name == reviewed {
			return ""
		}
		return "needs verdicts"
	}
}

// AC-1, AC-2, AC-3: both the item known when the landing starts and the one
// that arrives while it runs are reported, and one landing serves all ticks.
func TestBackgroundLandingReportsWhileItRuns(t *testing.T) {
	b := newBG(t, &fake{awaiting: awaitingUnless("ben"), slots: []Slot{
		{Name: "ben", State: "done", PR: "#10"}, {Name: "dana", State: "done", PR: "#11"}, {Name: "nia", State: "working"}, {Name: "kit", State: "idle"}},
		cands: []round.Candidate{cand("#1", true)}})
	r := b.tick()
	wantKeys(t, "start", newKeys(r), "awaiting-review dana")
	if r.Landing == nil || !r.Landing.has("ben") || len(b.assigned) != 0 {
		t.Fatalf("landing %+v assigned %v: the idle assign waits for the landed base", r.Landing, b.assigned)
	}
	b.slots[2] = Slot{Name: "nia", State: "done", PR: "#12"}
	wantKeys(t, "done report", newKeys(b.tick()), "awaiting-review nia")
	wantKeys(t, "re-armed", newKeys(b.tick()))
	if b.spawned != 1 || b.repairs != 1 || len(b.assigned) != 0 {
		t.Fatalf("spawned %d repairs %d assigned %v, want one landing and nothing beside it", b.spawned, b.repairs, b.assigned)
	}
}

// AC-4: the outcome comes from the first tick after the landing, once, and that
// tick runs the steps that waited for it.
func TestBackgroundLandingOutcomeIsReportedOnce(t *testing.T) {
	b := newBG(t, &fake{slots: []Slot{{Name: "ben", State: "done", PR: "#10"}, {Name: "kit", State: "idle"}}, cands: []round.Candidate{cand("#1", true)}})
	b.tick()
	b.slots[0] = Slot{Name: "ben", State: "working"}
	b.finish(Merged{Target: "ben", Landed: true, Detail: "into main"})
	r := b.tick()
	if len(r.Did) != 2 || r.Did[0].Action != ActionMerge || r.Did[0].Target != "ben" || r.Did[1].Action != "assign" {
		t.Fatalf("did %+v, want the merge and then the assign", r.Did)
	}
	if r = b.tick(); slices.ContainsFunc(r.Did, func(a Action) bool { return a.Action == ActionMerge }) {
		t.Fatalf("merge reported twice: %+v", r.Did)
	}
}

// A target that did not land is retried by the next tick, not by the one that
// reports it, and a refusal that repeats is news only once.
func TestBackgroundLandingRetriesNextTick(t *testing.T) {
	b := newBG(t, &fake{slots: []Slot{{Name: "ben", State: "done", PR: "#10"}}})
	refusal := Merged{Target: "ben", Verdict: landing.GateProvenanceFail}
	b.tick()
	b.finish(refusal)
	wantKeys(t, "first refusal", newKeys(b.tick()), "gate-failed ben")
	if b.spawned != 1 {
		t.Fatalf("spawned %d, want no retry in the reporting tick", b.spawned)
	}
	wantKeys(t, "retry", newKeys(b.tick()))
	if b.spawned != 2 {
		t.Fatalf("spawned %d, want the retry", b.spawned)
	}
	b.finish(refusal)
	wantKeys(t, "second refusal", newKeys(b.tick()))
}

// A failure stays held at the head the plan judged.
func TestBackgroundLandingHoldsTheJudgedHead(t *testing.T) {
	b := newBG(t, &fake{slots: []Slot{{Name: "ben", State: "done", PR: "#10"}}})
	b.tick()
	b.finish(Merged{Target: "ben", Verdict: landing.GateVerifyFailed, Detail: "red"})
	r := b.tick()
	if got := r.FailedHeads["ben"]; got.Head != "head-ben" {
		t.Fatalf("failed head %+v", got)
	}
	if r = b.tick(); b.spawned != 1 || len(r.New) != 0 {
		t.Fatalf("spawned %d new %v, want the head held", b.spawned, r.New)
	}
}

// An owner that died keeps the results it stored; the rest is reported as
// lost, each time, and is due again on the next tick.
func TestBackgroundLandingLostOwner(t *testing.T) {
	f := &fake{slots: []Slot{{Name: "ben", State: "done", PR: "#10"}, {Name: "dana", State: "done", PR: "#11"}}}
	f.baseOf = nil
	b := newBG(t, f)
	b.tick()
	rec, _ := b.l.read()
	if _, err := b.l.update(rec.ID, func(l *Landing) { l.Results = []Merged{{Target: "ben", Landed: true}} }); err != nil {
		t.Fatal(err)
	}
	b.alive = false
	b.slots[0] = Slot{Name: "ben", State: "working"}
	r := b.tick()
	wantKeys(t, "lost", newKeys(r), KindLandingLost+" dana")
	if len(r.Did) != 1 || r.Did[0].Target != "ben" || b.spawned != 1 {
		t.Fatalf("did %+v spawned %d", r.Did, b.spawned)
	}
	b.tick()
	b.alive = false
	wantKeys(t, "lost again", newKeys(b.tick()), KindLandingLost+" dana")
}

// The land lock is the guard: a held one defers without starting an owner.
func TestBackgroundLandingDefersToTheLandLock(t *testing.T) {
	b := newBG(t, &fake{slots: []Slot{{Name: "ben", State: "done", PR: "#10"}}})
	b.busy = "#99"
	if r := b.tick(); r.Deferred == "" || r.Landing != nil || b.spawned != 0 {
		t.Fatalf("deferred %q landing %+v spawned %d", r.Deferred, r.Landing, b.spawned)
	}
}

// A slot that took new work since the plan was made is not part of it.
func TestLandingHoldsThePRNotTheSlot(t *testing.T) {
	l := &Landing{Groups: []LandingGroup{{Base: "main", Targets: []LandingTarget{{Target: "ben", PR: "#10"}}}}}
	if !l.hasSlot(Slot{Name: "ben", PR: "https://github.com/o/r/pull/10"}) || l.hasSlot(Slot{Name: "ben", PR: "#12"}) {
		t.Fatal("hasSlot must follow the PR")
	}
}

type stopWorld struct {
	*passWorld
	stops []bool // one answer per read; the last repeats
}

func (w *stopWorld) Stop() (bool, string, error) {
	s := w.stops[0]
	if len(w.stops) > 1 {
		w.stops = w.stops[1:]
	}
	return s, "", nil
}

// AC-5: a wind-down during a landing lets the running group end and holds the
// rest, as it does inside a tick.
func TestRunLandingHoldsGroupsAfterAStop(t *testing.T) {
	p, pw, cd := passFixture(t, false)
	w := &stopWorld{passWorld: pw, stops: []bool{false, true}}
	p.World = func(State, bool) World { return w }
	p.Landings = &Landings{CommonDir: cd, Now: time.Now, Identity: func(int) (string, uint64) { return "h", 1 },
		Running: func(string, int, uint64) bool { return true }, Spawn: func(string) (int, error) { return 42, nil }}
	rec, err := p.Landings.start(7, []LandingGroup{
		{Base: "main", Targets: []LandingTarget{{Target: "#10"}}}, {Base: "dev", Targets: []LandingTarget{{Target: "#11"}}}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.Landings.start(7, nil); err == nil {
		t.Fatal("a second landing must not replace a recorded one")
	}
	if err := RunLanding(context.Background(), p, "other"); err == nil {
		t.Fatal("an owner must refuse a plan that is not recorded")
	}
	if err := RunLanding(context.Background(), p, rec.ID); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(w.gated, []string{"main:#10"}) {
		t.Fatalf("gated %v, want only the group before the stop", w.gated)
	}
	got, _, err := p.Landings.Current()
	if err != nil || !got.Done || len(got.Results) != 2 || !got.Results[1].Stopped {
		t.Fatalf("record %+v, %v", got, err)
	}

	// The report needs no state file, and must not bring back a cleared one.
	r, err := SettleLanding(p)
	if err != nil || len(r.Holds) != 1 || r.Holds[0].Target != "#11" {
		t.Fatalf("settled %+v, %v", r, err)
	}
	if _, err := os.Stat(statePath(cd)); !os.IsNotExist(err) {
		t.Fatalf("a finished round's state came back: %v", err)
	}
	if r, err = SettleLanding(p); err != nil || len(r.Holds)+len(r.NeedsYou)+len(r.Did) != 0 {
		t.Fatalf("settled twice: %+v, %v", r, err)
	}
}

// A late report leaves the state of the round that runs now alone.
func TestSaveIfCurrentKeepsAnotherRound(t *testing.T) {
	cd := t.TempDir()
	if err := SetStop(cd, 8, true, ""); err != nil {
		t.Fatal(err)
	}
	if err := saveIfCurrent(cd, 7, Result{Reported: map[string]bool{"x y": true}}); err != nil {
		t.Fatal(err)
	}
	if s, err := LoadState(cd, 8); err != nil || !s.Stopped || len(s.Reported) != 0 {
		t.Fatalf("state %+v, %v", s, err)
	}
	if err := saveIfCurrent(cd, 8, Result{Reported: map[string]bool{"x y": true}}); err != nil {
		t.Fatal(err)
	}
	if s, _ := LoadState(cd, 8); !s.Stopped || len(s.Reported) != 1 {
		t.Fatalf("state %+v, want the report saved and the stop kept", s)
	}
}
