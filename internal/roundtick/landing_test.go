package roundtick

import (
	"context"
	"fmt"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/l4ci/rota/internal/landing"
	"github.com/l4ci/rota/internal/postgate"
	"github.com/l4ci/rota/internal/rotatree"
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
	edit     func(*Env) // changes the env of every tick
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
	if b.edit != nil {
		b.edit(&e)
	}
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

// A push between planning and execution belongs to the gate result, including
// after the owner and the reporting tick have both exited.
func TestBackgroundLandingHoldsTheCheckedHead(t *testing.T) {
	for _, tc := range []struct{ name, afterCheck string }{
		{"unchanged B", "head-B"},
		{"push after checking", "head-C"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, pw, cd := passFixture(t, false)
			if err := os.WriteFile(rotatree.Workers(pw.root), []byte(`{"round":7,"slots":[{"name":"ben","state":"done","pr":"#10","branch":"ben/1-x"}]}`), 0o644); err != nil {
				t.Fatal(err)
			}
			w := &cleanupWorld{fakeWorld: pw.fakeWorld}
			w.info.State, w.info.Base, w.info.HeadSHA = "OPEN", "main", "head-A"
			p.World = func(State, bool) World { return w }
			p.Landings = ownerStore(cd)
			alive, spawned, verified := false, 0, 0
			p.Landings.Running = func(string, int, uint64) bool { return alive }
			p.Landings.Spawn = func(string) (int, error) { alive = true; spawned++; return 42, nil }
			p.Landings.Busy = func(context.Context) string { return "" }
			w.env.Runner = checkedHeadRunner{gate: func() landing.GateResult {
				verified++
				return landing.GateResult{PR: "https://github.com/o/r/pull/10", CheckedHead: w.info.HeadSHA,
					SHA: "scratch-merge", Verdict: landing.GateVerifyFailed, Err: "tests red"}
			}}
			tick := func() Result {
				t.Helper()
				r, err := RunPass(context.Background(), p)
				if err != nil {
					t.Fatal(err)
				}
				return r
			}
			r := tick()
			if r.Landing == nil || r.Landing.Targets()[0].Head != "10:head-A" {
				t.Fatalf("plan %+v, want head A", r.Landing)
			}
			w.info.HeadSHA = "head-B"
			if err := RunLanding(context.Background(), p, r.Landing.ID); err != nil {
				t.Fatal(err)
			}
			alive = false
			w.info.HeadSHA = tc.afterCheck // a push after checking must not rename the failure
			tick()
			if got := loadState(t, cd, 7).FailedHeads["ben"]; got.Head != "10:head-B" || got.Why != "verify-failed: tests red" {
				t.Fatalf("persisted failure %+v, want checked head B", got)
			}
			if tc.afterCheck == "head-B" {
				tick() // a fresh pass reloads the held head from disk
				if spawned != 1 || verified != 1 {
					t.Fatalf("unchanged B: spawned %d verified %d, want one attempt", spawned, verified)
				}
			}
			w.info.HeadSHA = "head-C"
			if r = tick(); r.Landing == nil || spawned != 2 {
				t.Fatalf("pushed C: landing %+v spawned %d, want another attempt", r.Landing, spawned)
			}
		})
	}
}

// Records written before checked identities existed retain their planned head;
// a record without even that head retains the conservative legacy hold.
func TestBackgroundLandingLegacyHeadFallback(t *testing.T) {
	for _, head := range []string{"head-ben", ""} {
		t.Run("planned-head="+head, func(t *testing.T) {
			b := newBG(t, &fake{slots: []Slot{{Name: "ben", State: "done", PR: "#10"}}})
			b.tick()
			rec, err := b.l.read()
			if err != nil {
				t.Fatal(err)
			}
			legacy := fmt.Sprintf(`{"id":%q,"round":0,"groups":[{"base":"main","targets":[{"target":"ben","pr":"#10","head":%q}]}],"results":[{"target":"ben","verdict":"verify-failed","detail":"red"}],"said":["owner output"],"warned":["owner warning"],"done":true}`, rec.ID, head)
			if err := os.WriteFile(b.l.path(), []byte(legacy), 0o600); err != nil {
				t.Fatal(err)
			}
			b.alive = false
			var said, warned []string
			var held map[string]string
			b.edit = func(e *Env) {
				e.Held = held
				e.Say = func(s string) { said = append(said, s) }
				e.warn = func(s string) { warned = append(warned, s) }
			}
			r := b.tick()
			if got := r.FailedHeads["ben"].Head; got != head || r.Held["ben"] != "verify-failed: red" {
				t.Fatalf("failed heads %v held %v, want legacy head %q", r.FailedHeads, r.Held, head)
			}
			held = r.Held
			if r = b.tick(); b.spawned != 1 || len(r.New) != 0 {
				t.Fatalf("spawned %d new %v, want legacy hold kept", b.spawned, r.New)
			}
			if !slices.Equal(said, []string{"owner output"}) || !slices.Equal(warned, []string{"owner warning"}) {
				t.Fatalf("said %v warned %v, want diagnostics replayed once", said, warned)
			}
		})
	}
}

type checkedHeadRunner struct {
	postgate.Runner
	gate func() landing.GateResult
}

func (r checkedHeadRunner) Gate(context.Context, string, postgate.GateOpts) (landing.GateResult, error) {
	return r.gate(), nil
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

// An owner that died after the forge merged has no result to report: the item
// says the PR may be merged, its log outlives the next landing, and the check
// that finds it merged adds no failure and no second merge.
func TestBackgroundLandingLostAfterTheMerge(t *testing.T) {
	b := newBG(t, &fake{slots: []Slot{{Name: "ben", State: "done", PR: "#10"}}})
	writeLog := func() string {
		t.Helper()
		rec, err := b.l.read()
		if err != nil || rec == nil {
			t.Fatalf("no landing: %v", err)
		}
		log := LandingLog(b.l.CommonDir, rec.ID)
		if err := os.WriteFile(log, []byte("out"), 0o600); err != nil {
			t.Fatal(err)
		}
		return log
	}
	now := int64(0)
	b.l.Now = func() time.Time { now++; return time.Unix(0, now) }
	b.tick()
	lost := writeLog()
	b.alive = false
	r := b.tick()
	wantKeys(t, "lost", newKeys(r), KindLandingLost+" ben")
	if why := r.New[0].Why; !strings.Contains(why, "may already be merged") || !strings.Contains(why, lost) {
		t.Fatalf("why %q, want the possible merge and the log %s", why, lost)
	}
	b.tick()
	next := writeLog()
	b.finish(Merged{Target: "ben", AlreadyMerged: true})
	if r = b.tick(); len(r.New)+len(r.NeedsYou)+len(r.Did) != 0 {
		t.Fatalf("new %v needs %v did %v, want a silent check", r.New, r.NeedsYou, r.Did)
	}
	if _, err := os.Stat(lost); err != nil {
		t.Fatalf("the lost landing's log is gone: %v", err)
	}
	if _, err := os.Stat(next); !os.IsNotExist(err) {
		t.Fatalf("a reported landing keeps no log: %v", err)
	}
}

// The owner is a pid and its start time: both reach every check, so a reused
// pid neither holds the ticks up nor gets the signal.
func TestLandingOwnerIsItsStartTimeToo(t *testing.T) {
	type owner struct {
		pid   int
		start uint64
	}
	want := owner{42, 777}
	alive := map[owner]bool{want: true}
	var stopped []owner
	l := &Landings{CommonDir: t.TempDir(), Now: time.Now,
		Identity: func(pid int) (string, uint64) { return "h", 777 },
		Running:  func(host string, pid int, start uint64) bool { return host == "h" && alive[owner{pid, start}] },
		Stop:     func(pid int, start uint64) error { stopped = append(stopped, owner{pid, start}); return nil },
		Spawn:    func(string) (int, error) { return 42, nil }}
	if _, err := l.start(7, []LandingGroup{{Base: "main", Targets: []LandingTarget{{Target: "ben"}}}}); err != nil {
		t.Fatal(err)
	}
	if _, running, err := l.Current(); err != nil || !running {
		t.Fatalf("running %v, %v", running, err)
	}
	if err := l.Cancel(); err != nil || !slices.Equal(stopped, []owner{want}) {
		t.Fatalf("signalled %v, %v, want %v", stopped, err, want)
	}
	alive = map[owner]bool{{42, 778}: true} // the pid now belongs to another process
	if _, running, err := l.Current(); err != nil || running {
		t.Fatalf("a reused pid reads as the owner: %v, %v", running, err)
	}
	if err := l.Cancel(); err != nil || len(stopped) != 1 {
		t.Fatalf("signalled %v, %v, want no signal to a reused pid", stopped, err)
	}
}

// A record replaced between the two reads of Current is judged by its own
// owner, not by the dead one of the record before it.
func TestCurrentJudgesTheRecordItReturns(t *testing.T) {
	l := ownerStore(t.TempDir())
	group := []LandingGroup{{Base: "main", Targets: []LandingTarget{{Target: "ben"}}}}
	first, err := l.start(7, group)
	if err != nil {
		t.Fatal(err)
	}
	var second *Landing
	l.Running = func(string, int, uint64) bool {
		if second != nil {
			return true
		}
		if _, err := l.take(first.ID); err != nil {
			t.Fatal(err)
		}
		if second, err = l.start(7, group); err != nil {
			t.Fatal(err)
		}
		return false
	}
	if rec, running, err := l.Current(); err != nil || !running || rec.ID != second.ID {
		t.Fatalf("got %+v running %v, %v, want the live second landing", rec, running, err)
	}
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

// ownerStore is the store an owner of round 7 sees.
func ownerStore(cd string) *Landings {
	return &Landings{CommonDir: cd, Now: time.Now, Identity: func(int) (string, uint64) { return "h", 1 },
		Running: func(string, int, uint64) bool { return true }, Spawn: func(string) (int, error) { return 42, nil },
		Round: func() (int, error) { return 7, nil }}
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
	p.Landings = ownerStore(cd)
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
	if err != nil || !got.Done || len(got.Results) != 2 || got.Results[1].Held != stopHold {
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

// The tick that reports a landing runs the follow-ups before the next landing:
// a done reserve slot that takes one there must not have that PR landed.
func TestLandingLeavesASlotThatTookAFollowUp(t *testing.T) {
	f := &fake{queued: []string{"#11"}, slots: []Slot{{Name: "ben", State: "done", PR: "#10"}, {Name: "kit", State: "working"}}}
	b := newBG(t, f)
	b.edit = func(e *Env) {
		e.Slots = func() []Slot { return slices.Clone(f.slots) } // a fresh read, as the registry gives
		e.Active = func() []string { return []string{"ben"} }
		e.FollowUp = FollowUpSources{Auto: true, Size: 1, Reserve: func() []string { return []string{"kit"} },
			List: func(context.Context) ([]FollowUp, []string, error) {
				if b.spawned == 0 || !slices.Contains(f.queued, "#11") {
					return nil, nil, nil
				}
				return []FollowUp{{Issue: "#5", PR: "#11"}}, nil, nil
			},
			Start: func(_ context.Context, u FollowUp, slot string, _ bool) error {
				f.queued = []string{"#12"}
				f.slots[1] = Slot{Name: slot, State: "working", Issue: u.Issue, PR: u.PR}
				return nil
			}}
	}
	f.queued = nil
	b.tick()
	f.queued = []string{"#11"}
	f.slots[0] = Slot{Name: "ben", State: "working"}
	f.slots[1] = Slot{Name: "kit", State: "done", PR: "#12"}
	b.finish(Merged{Target: "ben", Landed: true})
	r := b.tick()
	if !slices.ContainsFunc(r.Did, func(a Action) bool { return a.Action == "followup" }) {
		t.Fatalf("did %+v, want the follow-up on the reserve slot", r.Did)
	}
	if r.Landing != nil {
		t.Fatalf("landing %+v holds the PR that was just handed out for fixes", r.Landing.Groups)
	}
}

// endingWorld reads the stored stop, and its first gate outlasts a clean
// wind-down: the stop is set, the lease released and the state cleared.
type endingWorld struct {
	*passWorld
	cd    string
	round int
}

func (w *endingWorld) Stop() (bool, string, error) { return StopPort{}.Load(w.cd, 7) }

func (w *endingWorld) Landing(ctx context.Context, req postgate.Request) (postgate.Env, postgate.Request, error) {
	if err := SetStop(w.cd, 7, true, ""); err != nil {
		return postgate.Env{}, req, err
	}
	w.round = 0
	if err := ClearState(w.cd); err != nil {
		return postgate.Env{}, req, err
	}
	return w.passWorld.Landing(ctx, req)
}

// A finished wind-down clears the stop it set: the end of the round itself
// must hold the groups that are left.
func TestRunLandingHoldsGroupsAfterTheRoundEnded(t *testing.T) {
	p, pw, cd := passFixture(t, false)
	w := &endingWorld{passWorld: pw, cd: cd, round: 7}
	p.World = func(State, bool) World { return w }
	p.Landings = ownerStore(cd)
	p.Landings.Round = func() (int, error) { return w.round, nil }
	rec, err := p.Landings.start(7, []LandingGroup{
		{Base: "main", Targets: []LandingTarget{{Target: "#10"}}}, {Base: "dev", Targets: []LandingTarget{{Target: "#11"}}}})
	if err != nil {
		t.Fatal(err)
	}
	if err := RunLanding(context.Background(), p, rec.ID); err != nil {
		t.Fatal(err)
	}
	got, _, err := p.Landings.Current()
	if err != nil || !reflect.DeepEqual(w.gated, []string{"main:#10"}) || got.Results[1].Held != "round 7 has ended" {
		t.Fatalf("gated %v record %+v, %v", w.gated, got, err)
	}
}

// The owner lands the PR the tick judged. A slot that holds another one by the
// time its group starts is held, and the rest of the group still lands.
func TestRunLandingHoldsAReplacedPR(t *testing.T) {
	p, w, cd := passFixture(t, false)
	if err := os.WriteFile(rotatree.Workers(w.root), []byte(`{"round":1,"slots":[{"name":"ben","state":"done","pr":"#12","branch":"ben/2-x"}],"prs":[{"pr":"#11","branch":"kit/3-y","from":"kit"}]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	p.Landings = ownerStore(cd)
	rec, err := p.Landings.start(7, []LandingGroup{{Base: "main", Targets: []LandingTarget{{Target: "ben", PR: "#10"}, {Target: "#11", PR: "#11"}}}})
	if err != nil {
		t.Fatal(err)
	}
	if err := RunLanding(context.Background(), p, rec.ID); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(w.gated, []string{"main:#11"}) {
		t.Fatalf("gated %v, want only the PR that is still the planned one", w.gated)
	}
	r, err := SettleLanding(p)
	if err != nil || !slices.ContainsFunc(r.Holds, func(i Item) bool {
		return i.Target == "ben" && strings.Contains(i.Why, "#10") && strings.Contains(i.Why, "#12")
	}) {
		t.Fatalf("holds %+v, %v, want ben held with both PRs", r.Holds, err)
	}
}
