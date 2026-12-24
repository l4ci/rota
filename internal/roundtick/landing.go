package roundtick

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/l4ci/rota/internal/fsio"
	"github.com/l4ci/rota/internal/rotastate"
	"github.com/l4ci/rota/internal/roundcfg"
	"github.com/l4ci/rota/internal/stamp"
	"github.com/l4ci/rota/internal/strutil"
	"github.com/l4ci/rota/internal/worker"
)

// A background landing (#5946). The watch exits to wake the orchestrator, so a
// landing that must survive that exit runs in its own process, the owner. The
// tick decides what lands (merge) and stores the plan in a record; the owner
// runs it (RunLanding) and stores each result; the first tick that sees the
// record finished removes it and reports the results (settle). While the owner
// runs, ticks only report. The record says whether to wait. It never permits a
// merge: the land lock is what keeps two landings apart.

const (
	// LandingFile is the record of the background landing, beside StateFile.
	LandingFile = "round-landing.json"
	// KindLandingLost is a target whose landing process ended without a result.
	KindLandingLost = "landing-lost"
)

// LandingLog is the output of landing id's owner. Each landing has its own, so
// the log of a lost one is still there after the next has started; the tick
// that reports a landing with every result removes it.
func LandingLog(commonDir, id string) string {
	return rotastate.File(commonDir, "round-landing-"+id+".log")
}

// LostWhy says what a target without a result means.
const LostWhy = "the landing process ended without a result, so the PR may already be merged"

// LandingTarget is one planned merge target and the PR and head it named when
// the tick planned it.
type LandingTarget struct {
	Target string `json:"target"`
	PR     string `json:"pr,omitempty"`
	Head   string `json:"head,omitempty"`
}

// LandingGroup is one gate (a lone target) or train.
type LandingGroup struct {
	Base    string          `json:"base"`
	Targets []LandingTarget `json:"targets"`
}

func (g LandingGroup) names() []string {
	out := make([]string, len(g.Targets))
	for i, t := range g.Targets {
		out[i] = t.Target
	}
	return out
}

// Landing is the record: the plan, the process that owns it and its results.
type Landing struct {
	ID        string         `json:"id"`
	Round     int            `json:"round"`
	PID       int            `json:"pid"`
	Start     uint64         `json:"start,omitempty"`
	Host      string         `json:"host,omitempty"`
	StartedAt string         `json:"startedAt"`
	Groups    []LandingGroup `json:"groups"`
	Results   []Merged       `json:"results,omitempty"`
	// Said and Warned are the owner's diagnostics, repeated by the tick that
	// reports the landing.
	Said   []string `json:"said,omitempty"`
	Warned []string `json:"warned,omitempty"`
	Done   bool     `json:"done"`
}

// Targets lists every planned target.
func (l *Landing) Targets() []LandingTarget {
	var out []LandingTarget
	for _, g := range l.Groups {
		out = append(out, g.Targets...)
	}
	return out
}

// has reports whether the plan holds a merge target.
func (l *Landing) has(target string) bool {
	return slices.ContainsFunc(l.Targets(), func(t LandingTarget) bool {
		return t.Target == target || t.PR != "" && samePR(t.PR, target)
	})
}

// Lost lists the targets without a result, once the owner is gone.
func (l *Landing) Lost() []LandingTarget {
	var out []LandingTarget
	for _, t := range l.Targets() {
		if !slices.ContainsFunc(l.Results, func(m Merged) bool { return m.Target == t.Target }) {
			out = append(out, t)
		}
	}
	return out
}

// hasSlot reports whether the plan lands the PR slot s holds now. A slot that
// took new work since the plan was made is not in it.
func (l *Landing) hasSlot(s Slot) bool {
	return slices.ContainsFunc(l.Targets(), func(t LandingTarget) bool {
		if t.PR == "" {
			return t.Target == s.Name
		}
		return samePR(t.PR, s.PR)
	})
}

// errLandingRecorded is a start that found another landing's record.
var errLandingRecorded = errors.New("another landing is recorded")

// Landings is the store of the background landing and its process seams.
type Landings struct {
	CommonDir string
	Now       func() time.Time
	// Identity and Running tell the owner from a later process with its pid.
	Identity func(pid int) (host string, start uint64)
	Running  func(host string, pid int, start uint64) bool
	// Stop asks the owner to end, as an interrupt would.
	Stop func(pid int, start uint64) error
	// Spawn starts the owner of landing id and returns its pid. Nil lands in
	// the tick itself; a landing another process started is still seen.
	Spawn func(id string) (int, error)
	// Round reads the round the lease is for, 0 when there is none. Only the
	// owner asks.
	Round func() (int, error)
	// Busy names what holds the land lock, "" when it is free.
	Busy func(ctx context.Context) string
}

func (l *Landings) path() string { return rotastate.File(l.CommonDir, LandingFile) }

func (l *Landings) read() (*Landing, error) {
	rec, found, err := fsio.ReadJSON[Landing](l.path())
	if err != nil {
		return nil, fmt.Errorf("landing record: %w", err)
	}
	if !found {
		return nil, nil
	}
	return &rec, nil
}

// Current reads the landing: nil when there is none, and whether its owner
// still works on it. Not running means finished, or lost when Done is false.
func (l *Landings) Current() (rec *Landing, running bool, err error) {
	if l == nil {
		return nil, false, nil
	}
	for {
		rec, err = l.read()
		if err != nil || rec == nil || rec.Done {
			return rec, false, err
		}
		if l.Running(rec.Host, rec.PID, rec.Start) {
			return rec, true, nil
		}
		// It may have stored its last result and exited since the read. Another
		// landing's record says nothing about this owner: look again.
		again, err := l.read()
		if err != nil || again == nil || again.ID == rec.ID {
			return again, false, err
		}
	}
}

func (l *Landings) locked(fn func() error) error {
	if err := os.MkdirAll(filepath.Dir(l.path()), 0o777); err != nil {
		return err
	}
	return fsio.Locked(l.path(), fsio.LockTimeout, fn)
}

// start records the plan and starts its owner. Both happen under the record's
// lock, which the owner takes first (claim): it cannot run a plan that was not
// stored, and a tick that dies in between leaves an owner that does nothing.
func (l *Landings) start(round int, groups []LandingGroup) (*Landing, error) {
	now := l.Now()
	rec := &Landing{ID: fmt.Sprintf("%d-%d", os.Getpid(), now.UnixNano()), Round: round, StartedAt: stamp.Format(now), Groups: groups}
	err := l.locked(func() error {
		if cur, err := l.read(); err != nil {
			return err
		} else if cur != nil {
			return errLandingRecorded
		}
		pid, err := l.Spawn(rec.ID)
		if err != nil {
			return fmt.Errorf("start the landing process: %w", err)
		}
		rec.PID = pid
		rec.Host, rec.Start = l.Identity(pid)
		return fsio.WriteJSONAtomic(l.path(), rec)
	})
	if err != nil {
		return nil, err
	}
	return rec, nil
}

// update changes the record of landing id under its lock.
func (l *Landings) update(id string, fn func(*Landing)) (*Landing, error) {
	var out *Landing
	err := l.locked(func() error {
		rec, err := l.read()
		if err != nil {
			return err
		}
		if rec == nil || rec.ID != id {
			return fmt.Errorf("landing %s is not recorded", id)
		}
		fn(rec)
		out = rec
		return fsio.WriteJSONAtomic(l.path(), rec)
	})
	return out, err
}

// take removes the record of landing id and returns it, nil when another tick
// took it first. Removing it is what makes its report happen once.
func (l *Landings) take(id string) (*Landing, error) {
	var out *Landing
	err := l.locked(func() error {
		rec, err := l.read()
		if err != nil || rec == nil || rec.ID != id {
			return err
		}
		if err := os.Remove(l.path()); err != nil {
			return err
		}
		out = rec
		return nil
	})
	return out, err
}

// Cancel asks a running owner to stop. A landing that already ended is fine.
func (l *Landings) Cancel() error {
	rec, running, err := l.Current()
	if err != nil || !running {
		return err
	}
	return l.Stop(rec.PID, rec.Start)
}

// notesWorld collects what a landing says, for the tick that reports it.
type notesWorld struct {
	World
	said, warned []string
}

func (w *notesWorld) Say(line string)     { w.said = append(w.said, line) }
func (w *notesWorld) Warn(message string) { w.warned = append(w.warned, message) }

// RunLanding is the owner: it runs the plan of landing id, group by group, and
// stores each group's results as they come. A stop, or the end of the round,
// holds the groups it has not reached; so does a slot that has taken other work
// for that slot's PR.
func RunLanding(ctx context.Context, p Pass, id string) error {
	rec, err := p.Landings.update(id, func(*Landing) {})
	if err != nil {
		return err
	}
	state, err := LoadState(p.CommonDir, rec.Round)
	if err != nil {
		return err
	}
	w := &notesWorld{World: p.World(state, false)}
	e := NewEnv(w, p.Config)
	for i, g := range rec.Groups {
		over := p.Landings.over(e, rec.Round)
		var ms []Merged
		var due []string
		for _, t := range g.Targets {
			why := over
			if why == "" {
				why = e.replaced(t)
			}
			if why != "" {
				ms = append(ms, Merged{Target: t.Target, Held: why})
			} else {
				due = append(due, t.Target)
			}
		}
		if len(due) > 0 {
			ms = append(ms, e.land(ctx, &Result{}, due, g.Base)...)
		}
		if _, err := p.Landings.update(id, func(l *Landing) {
			l.Results = append(l.Results, ms...)
			l.Said, l.Warned = w.said, w.warned
			l.Done = i == len(rec.Groups)-1
		}); err != nil {
			return err
		}
	}
	return nil
}

// over says why the owner may start nothing more for round, "" while it may.
// A finished wind-down releases the lease and only then clears the stop, so the
// stop is read first: one of the two always shows.
func (l *Landings) over(e Env, round int) string {
	if e.stopped() != nil {
		return stopHold
	}
	cur, err := l.Round()
	if err != nil {
		return "the round lease cannot be read: " + err.Error()
	}
	if cur != round {
		return fmt.Sprintf("round %d has ended", round)
	}
	return ""
}

// replaced says why target t no longer stands for the PR the tick planned, ""
// while it does. A slot name is resolved when its group starts, which can be
// long after the plan.
func (e Env) replaced(t LandingTarget) string {
	if t.PR == "" {
		return ""
	}
	now, err := e.Target(t.Target)
	if err != nil {
		return "cannot confirm that it still stands for " + t.PR + ": " + err.Error()
	}
	if !samePR(now.PR, t.PR) {
		return fmt.Sprintf("planned with %s, holds %s now; not landed", t.PR, strutil.FirstNonEmpty(now.PR, "no PR"))
	}
	return ""
}

// SettleLanding reports a finished landing without a tick: what a watch that
// stops does with the landing it waited out. No record is an empty result. The
// round's saved memory is updated only while it is still that round's.
func SettleLanding(p Pass) (Result, error) {
	r := Result{Held: map[string]string{}, Reported: map[string]bool{}}
	rec, running, err := p.Landings.Current()
	if err != nil || rec == nil || running {
		return r, err
	}
	state, err := LoadState(p.CommonDir, rec.Round)
	if err != nil {
		return r, err
	}
	w := p.World(state, false)
	e := NewEnv(w, p.Config)
	e.landings, e.warn = p.Landings, w.Warn
	state.Apply(&e)
	r = e.newResult()
	for k, why := range e.Held {
		r.Held[k] = why
	}
	for k := range e.Reported {
		r.Reported[k] = true
	}
	r.Filling = e.Filling
	if _, err := e.takeLanding(&r, rec); err != nil {
		return r, err
	}
	e.finish(&r, nil)
	return r, saveIfCurrent(p.CommonDir, rec.Round, r)
}

// takeLanding claims the finished record and reports its results as the merge
// step does. nil means another process reported it.
func (e Env) takeLanding(r *Result, rec *Landing) (*Landing, error) {
	rec, err := e.landings.take(rec.ID)
	if err != nil || rec == nil {
		return nil, err
	}
	for _, line := range rec.Said {
		if e.Say != nil {
			e.Say(line)
		}
	}
	for _, m := range rec.Warned {
		if e.warn != nil {
			e.warn(m)
		}
	}
	heads := map[string]string{}
	for _, t := range rec.Targets() {
		heads[t.Target] = t.Head
	}
	log := LandingLog(e.landings.CommonDir, rec.ID)
	lost := rec.Lost()
	for _, t := range lost {
		r.NeedsYou = append(r.NeedsYou, Item{Kind: KindLandingLost, Target: t.Target,
			Why: LostWhy + "; the next tick checks it again (log: " + log + ")"})
	}
	if len(lost) == 0 {
		_ = os.Remove(log)
	}
	e.settle(r, rec.Results, heads)
	return rec, nil
}

// startLanding hands the due targets to an owner process. It only plans: the
// owner takes the land lock, and a lock that is already busy defers as an
// inline gate does.
func (e Env) startLanding(ctx context.Context, r *Result, due []string, heads map[string]string) error {
	var groups []LandingGroup
	e.mergeAll(ctx, r, due, func(ts []string, base string) []Merged {
		g := LandingGroup{Base: base}
		for _, t := range ts {
			lt := LandingTarget{Target: t, Head: heads[t]}
			if gt, err := e.Target(t); err == nil {
				lt.PR = gt.PR
			}
			g.Targets = append(g.Targets, lt)
		}
		groups = append(groups, g)
		return nil
	})
	if len(groups) == 0 || ctx.Err() != nil {
		return nil
	}
	if holder := e.landings.Busy(ctx); holder != "" {
		r.Deferred = "gate running, deferred: the land lock is held for " + holder
		return nil
	}
	rec, err := e.landings.start(e.round, groups)
	if errors.Is(err, errLandingRecorded) {
		r.Deferred = "gate running, deferred: another tick started a landing"
		return nil
	}
	r.Landing = rec
	return err
}

// report is the tick while a landing runs: slots that need attention and done
// slots that wait for review. It repairs, assigns and lands nothing, as when
// the landing ran inside the tick. A repair would race the owner's own
// bookkeeping for the slot it has just merged.
func (e Env) report(ctx context.Context, r *Result, rec *Landing) {
	r.Landing = rec
	slots := e.Slots()
	targets := e.slotItems(ctx, r, slots, rec)
	looked := map[string]bool{}
	for _, s := range slots {
		looked[s.Name] = !rec.hasSlot(s) && !slices.Contains(targets, s.Name)
	}
	for k, why := range e.Held {
		r.Held[k] = why
	}
	r.Filling = e.Filling
	e.keepReported(r, func(kind, target string) bool { return !looked[target] || !slotItemKind(kind) })
	e.finish(r, slots)
}

// slotItemKind is an item kind slotItems raises.
func slotItemKind(kind string) bool {
	switch kind {
	case "review", "awaiting-review", KindReviewUnconfirmed:
		return true
	}
	return worker.NeedsAttention(kind)
}

// afterLanding is an item kind only the steps after a landing raise.
func afterLanding(kind string) bool {
	switch kind {
	case "followup", "architecture-review", "autopilot-hold", "candidate-hold":
		return true
	}
	return false
}

// keepReported carries the reported keys of what this tick did not look at.
// Dropping one would make the same item new again on a later tick (#3324).
func (e Env) keepReported(r *Result, keep func(kind, target string) bool) {
	for k := range e.Reported {
		if kind, target, _ := strings.Cut(k, " "); keep(kind, target) {
			r.Reported[k] = true
		}
	}
}

// background reports whether this tick hands its landing to an owner.
func (e Env) background() bool {
	return e.landings != nil && e.landings.Spawn != nil && !e.Observe && e.Role != roundcfg.RoleSupport
}
