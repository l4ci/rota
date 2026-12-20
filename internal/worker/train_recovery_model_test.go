package worker

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/l4ci/rota/internal/git"
	"github.com/l4ci/rota/internal/landfreeze"
	"github.com/l4ci/rota/internal/landing"
)

// This is a bounded safety model, not a scheduler or a liveness proof. Two
// pre-admitted members (repair admission is outside the model), one cancellation,
// one recovery, and one possible landed failure are explored in fixed order.
// A/B distinguish the original and landed base; prefix distinguishes B's trees.
// Full verification can pass on two members, pass on prefix one, or pass on two
// followed by an e2e-only green prefix one. Commands, members and trees are pinned;
// remote drift, process death, IO errors, retries, caches, flakes, exclusions,
// manual clear/override and more than two members are deliberately excluded.
// A member merge is atomic (the real worker shields it); the entire train and
// recovery each own the SAME lock, including verification and freeze publication.
// Cancellation after both atomic member landings is outside the model: all
// requested work has completed. Maximum trace length is 10; no sleeps, random
// choices or map iteration order.
type recoveryModel struct {
	train, recovery                             string
	lock                                        string
	cancelled, success, culprit                 bool
	landed, passing, fullPrefix, verifiedPrefix int
	base                                        string
	freeze                                      bool
	failure                                     int
	snapshotBase                                string
	snapshotPrefix, snapshotFailure             int
}

func newRecoveryModel() recoveryModel {
	return recoveryModel{train: "queued", recovery: "queued", base: "A", freeze: true, failure: 1}
}

var recoveryModelActions = []string{
	"train.acquire", "cancel", "verify.full", "verify.prefix", "verify.e2e-prefix",
	"land.1", "land.2", "train.finish", "train.fail", "train.release",
	"recovery.acquire", "recovery.verify", "recovery.publish", "recovery.release",
}

// step describes the reference behavior without calling production predicates.
// Recovery takes its snapshot only after acquiring the landing lock. In
// particular, there is no legal publish of a snapshot from a previous lock hold.
func (s recoveryModel) step(a string) (recoveryModel, bool) {
	switch a {
	case "train.acquire":
		if s.train != "queued" || s.lock != "" {
			return s, false
		}
		s.lock = "train"
		s.train = "verifying"
	case "cancel":
		if s.cancelled || s.train == "done" || s.train == "settled" || s.landed == 2 {
			return s, false
		}
		s.cancelled = true
		s.culprit = false
		s.success = false
		s.train = "settled"
	case "verify.full", "verify.prefix", "verify.e2e-prefix":
		if s.train != "verifying" {
			return s, false
		}
		s.train = "landing"
		s.passing = 2
		s.fullPrefix = 2
		if a == "verify.prefix" {
			s.passing = 1
			s.fullPrefix = 1
			s.culprit = true
		}
		if a == "verify.e2e-prefix" {
			s.passing = 1
			s.culprit = true
		}
	case "land.1", "land.2":
		n := 1
		if a == "land.2" {
			n = 2
		}
		if s.train != "landing" || s.landed != n-1 || n > s.passing {
			return s, false
		}
		s.landed = n
		s.base = "B"
	case "train.finish", "train.fail":
		if s.train != "landing" || s.landed != s.passing {
			return s, false
		}
		s.train = "settled"
		if a == "train.fail" {
			s.freeze = true
			s.failure = 2
			break
		}
		if s.fullPrefix == s.landed {
			s.verifiedPrefix = s.landed
		}
		s.success = s.landed == 2
		if s.success {
			s.freeze = false
		}
	case "train.release":
		if s.train != "settled" {
			return s, false
		}
		s.train = "done"
		if s.lock == "train" {
			s.lock = ""
		}
	case "recovery.acquire":
		if s.recovery != "queued" || s.lock != "" {
			return s, false
		}
		s.lock = "recovery"
		s.recovery = "verifying"
		s.snapshotBase = s.base
		s.snapshotPrefix = s.landed
		s.snapshotFailure = s.failure
	case "recovery.verify":
		if s.recovery != "verifying" {
			return s, false
		}
		s.recovery = "verified"
	case "recovery.publish":
		if s.recovery != "verified" || s.lock != "recovery" {
			return s, false
		}
		s.freeze = false
		s.recovery = "settled"
	case "recovery.release":
		if s.recovery != "settled" {
			return s, false
		}
		s.lock = ""
		s.recovery = "done"
	default:
		return s, false
	}
	return s, true
}

// The oracle checks safety against the prior observation, separately from step.
// It intentionally has no repair or retry logic of its own.
func recoveryModelInvariant(before, after recoveryModel, action string) error {
	switch {
	case after.landed < before.landed:
		return fmt.Errorf("landed prefix lost")
	case after.cancelled && (after.culprit || after.success):
		return fmt.Errorf("cancelled attempt claimed blame or success")
	case after.cancelled && after.landed != before.landed:
		return fmt.Errorf("cancelled attempt landed unverified work")
	case after.verifiedPrefix != 0 && (after.verifiedPrefix != after.landed || after.fullPrefix != after.landed):
		return fmt.Errorf("verified base lacks exact full-prefix evidence")
	case strings.HasPrefix(action, "land.") && before.lock != "train":
		return fmt.Errorf("landing without shared lock")
	case action == "train.fail" && (!after.freeze || after.failure <= before.failure):
		return fmt.Errorf("new failure did not install a fresh freeze")
	case action == "recovery.publish" && before.lock != "recovery":
		return fmt.Errorf("recovery publication without shared lock")
	case action == "recovery.publish" && before.freeze && !after.freeze &&
		(before.snapshotBase != before.base || before.snapshotPrefix != before.landed || before.snapshotFailure != before.failure):
		return fmt.Errorf("stale recovery erased newer freeze")
	case after.lock == "recovery" && after.train != "queued" && after.train != "done" && !(after.cancelled && after.train == "settled"):
		return fmt.Errorf("train and recovery overlapped shared lock")
	}
	return nil
}

// replay accepts the exact space-separated trace printed on failure.
func replayRecoveryModel(trace string) (recoveryModel, error) {
	s := newRecoveryModel()
	for i, a := range strings.Fields(trace) {
		next, ok := s.step(a)
		if !ok {
			return s, fmt.Errorf("step %d %s disabled; observed=%+v", i, a, s)
		}
		if err := recoveryModelInvariant(s, next, a); err != nil {
			return next, fmt.Errorf("step %d %s: %w; observed=%+v", i, a, err, next)
		}
		s = next
	}
	return s, nil
}

func TestRecoveryModelSchedules(t *testing.T) {
	states := map[recoveryModel]bool{}
	terminals := 0
	maxDepth := 0
	coverage := map[string]bool{}
	var visit func(recoveryModel, []string)
	visit = func(s recoveryModel, trace []string) {
		states[s] = true
		if len(trace) > maxDepth {
			maxDepth = len(trace)
		}
		if len(trace) > 10 {
			t.Fatalf("bound exceeded: replay=%q observed=%+v", strings.Join(trace, " "), s)
		}
		if s.train == "done" && s.recovery == "done" {
			terminals++
			return
		}
		enabled := 0
		for _, a := range recoveryModelActions {
			next, ok := s.step(a)
			if !ok {
				continue
			}
			enabled++
			path := append(append([]string(nil), trace...), a)
			if err := recoveryModelInvariant(s, next, a); err != nil {
				t.Fatalf("%v; replay=%q observed=%+v", err, strings.Join(path, " "), next)
			}
			if a == "cancel" {
				coverage[fmt.Sprintf("cancel/%s/%d", s.train, s.landed)] = true
			}
			if a == "train.finish" {
				coverage[fmt.Sprintf("prefix/%d/%d", s.landed, s.fullPrefix)] = true
			}
			if a == "train.fail" {
				coverage["new-failure"] = true
			}
			visit(next, path)
		}
		if enabled == 0 {
			t.Fatalf("dead end: replay=%q observed=%+v", strings.Join(trace, " "), s)
		}
	}
	visit(newRecoveryModel(), nil)
	for _, key := range []string{"cancel/queued/0", "cancel/verifying/0", "cancel/landing/1", "prefix/1/1", "prefix/1/2", "prefix/2/2", "new-failure"} {
		if !coverage[key] {
			t.Errorf("missing required schedule %s", key)
		}
	}
	t.Logf("states=%d terminal-traces=%d max-steps=%d; two members, A/B bases, one cancel/recovery/failure; exclusions documented above recoveryModel", len(states), terminals, maxDepth)
}

func TestRecoveryModelRejectsWrongTransition(t *testing.T) {
	// A broken implementation reuses a completed recovery's result after taking
	// the lock again, without re-verifying the newer B freeze. The write owns the
	// lock, so the oracle must reject stale evidence rather than just overlap.
	trace := "recovery.acquire recovery.verify recovery.publish recovery.release train.acquire verify.full land.1 land.2 train.fail train.release"
	before, err := replayRecoveryModel(trace)
	if err != nil {
		t.Fatal(err)
	}
	before.lock = "recovery"
	if !before.freeze || before.failure <= before.snapshotFailure {
		t.Fatalf("expected a newer freeze: replay=%q observed=%+v", trace, before)
	}
	if err := recoveryModelInvariant(before, before, "recovery.publish"); err != nil {
		t.Fatalf("preserving the newer freeze must be safe: %v", err)
	}
	after := before
	after.freeze = false
	err = recoveryModelInvariant(before, after, "recovery.publish")
	if err == nil || !strings.Contains(err.Error(), "stale recovery") {
		t.Fatalf("mutation escaped: replay=%q observed=%+v err=%v", trace, after, err)
	}
	t.Logf("detected intentional stale-publish mutation: %v; replay=%q + reacquire/stale-publish; observed=%+v", err, trace, after)
	// The other two central properties must also reject small mutations.
	for _, tc := range []struct {
		trace  string
		mutate func(*recoveryModel)
	}{
		{"train.acquire verify.full land.1 cancel", func(s *recoveryModel) { s.success = true }},
		{"train.acquire verify.e2e-prefix land.1 train.finish", func(s *recoveryModel) { s.verifiedPrefix = 1 }},
	} {
		s, err := replayRecoveryModel(tc.trace)
		if err != nil {
			t.Fatal(err)
		}
		bad := s
		tc.mutate(&bad)
		if recoveryModelInvariant(s, bad, "mutation") == nil {
			t.Fatalf("mutation escaped: replay=%q observed=%+v", tc.trace, bad)
		}
	}
}

func assertRecoveryModelTrain(t *testing.T, trace string, res landing.TrainResult) {
	t.Helper()
	s, err := replayRecoveryModel(trace)
	if err != nil {
		t.Fatal(err)
	}
	blamed := res.Culprit != "" || len(res.Culprits) > 0
	for _, m := range res.Members {
		blamed = blamed || m.Culprit
	}
	success := landing.ClassifyVerdict(res.Verdict).Success
	if len(res.Landed) != s.landed || blamed != s.culprit || success != s.success || (res.Verdict == landing.GateCancelled) != s.cancelled || res.Changed != (s.landed > 0) {
		t.Fatalf("worker/model disagreement: replay=%q model=%+v observed=%+v", trace, s, res)
	}
}

// Cancel when the contended lock starts to wait on Done. Git discovery uses
// the underlying context so its subprocess cannot trigger this hook early.
type cancelOnLandWait struct {
	context.Context
	cancel context.CancelFunc
}

func (c cancelOnLandWait) Done() <-chan struct{} {
	c.cancel()
	return c.Context.Done()
}

func TestRecoveryModelWorkerCancellation(t *testing.T) {
	for _, point := range []string{"queued", "verifying", "landed-prefix"} {
		t.Run(point, func(t *testing.T) {
			w := trainWorld(t, "true", "b1", "b2")
			e := w.env(false).WithDefaults()
			ctx, cancel := context.WithCancel(bg)
			defer cancel()
			runCtx := ctx
			trace := "cancel train.release"
			fired := false
			switch point {
			case "queued":
				trace = "recovery.acquire cancel train.release"
				real := e.Git
				e.Git = func(_ context.Context, d string, args ...string) (git.Result, error) {
					return real(ctx, d, args...)
				}
				runCtx = cancelOnLandWait{ctx, cancel}
			case "verifying":
				trace = "train.acquire cancel train.release"
				shell := func(context.Context, string, string) (string, int) { fired = true; cancel(); return "cancelled", 127 }
				e.Shell = shell
				e.ShellEnv = func(c context.Context, d, cmd string, _ []string) (string, int) { return shell(c, d, cmd) }
			case "landed-prefix":
				trace = "train.acquire verify.full land.1 cancel train.release"
				real := e.Git
				e.Git = func(c context.Context, d string, args ...string) (git.Result, error) {
					if d == w.dir && len(args) > 0 && args[0] == "merge" {
						fired = true
						cancel()
					}
					return real(c, d, args...)
				}
			}
			var res landing.TrainResult
			var err error
			run := func() { res, err = e.Train(runCtx, w.dir, TrainOpts{Base: "main", Targets: []string{"b1", "b2"}}) }
			if point == "queued" {
				done := make(chan struct{})
				lockErr := e.withLandLock(bg, w.dir, unscopedLandHolder("recovery model"), func(bool) error {
					go func() { defer close(done); run() }()
					select {
					case <-done:
						fired = ctx.Err() == context.Canceled
					case <-time.After(10 * time.Second):
						t.Error("train did not return while recovery held the lock")
					}
					return nil
				})
				if lockErr != nil {
					t.Fatal(lockErr)
				}
				<-done
			} else {
				run()
			}
			if err != nil || !fired {
				t.Fatalf("cancel hook fired=%v err=%v observed=%+v", fired, err, res)
			}
			assertRecoveryModelTrain(t, trace, res)
			if w.onMain("b1.txt") != (len(res.Landed) > 0) || w.onMain("b2.txt") {
				t.Fatalf("landed files disagree: %+v", res)
			}
			assertNoVerifiedBase(t, w)
		})
	}
}

func TestRecoveryModelWorkerPrefixEvidence(t *testing.T) {
	for _, mode := range []string{"full", "prefix", "e2e-prefix"} {
		t.Run(mode, func(t *testing.T) {
			cmd := "true"
			if mode == "prefix" {
				cmd = "test ! -f b2.txt"
			}
			w := trainWorld(t, cmd, "b1", "b2")
			if mode == "e2e-prefix" {
				w.setConfig(`{"test":{"full":["true"],"e2e":["test ! -f b2.txt"]}}`)
			}
			trace := "train.acquire verify." + mode + " land.1 "
			if mode == "full" {
				trace += "land.2 "
			}
			trace += "train.finish train.release"
			s, err := replayRecoveryModel(trace)
			if err != nil {
				t.Fatal(err)
			}
			res, err := w.train(TrainOpts{Targets: []string{"b1", "b2"}, LandGreen: true})
			if err != nil {
				t.Fatal(err)
			}
			assertRecoveryModelTrain(t, trace, res)
			_, match, reason, err := MatchVerifiedBase(bg, git.Exec, w.dir, "main", []string{cmd})
			if err != nil || match != (s.verifiedPrefix > 0) {
				t.Fatalf("replay=%q model=%+v match=%v reason=%s err=%v result=%+v", trace, s, match, reason, err, res)
			}
		})
	}
}

func TestRecoveryModelFreezePolicy(t *testing.T) {
	// Cross-check every explored publication against the pure policy. Identity
	// freshness belongs to the lock/snapshot protocol, not this policy's API.
	var visit func(recoveryModel)
	seen := map[recoveryModel]bool{}
	visit = func(s recoveryModel) {
		if seen[s] {
			return
		}
		seen[s] = true
		for _, a := range recoveryModelActions {
			next, ok := s.step(a)
			if !ok {
				continue
			}
			if a == "recovery.publish" || a == "train.finish" && s.landed == 2 {
				// The real train calls clearLandedFreeze only after a whole-train
				// pass. Partial trains keep the freeze without consulting policy.
				rec := &landfreeze.Record{Base: "main", Active: s.freeze}
				kind := freezeVerified
				ev := landing.Evidence{}
				if a == "train.finish" {
					kind = freezeLanding
					ev = landing.Evidence{Tier: landing.FullTier, FullPassed: true}
				}
				got := automaticFreezeTransition(rec, "main", kind, ev)
				clears := got == freezeMarkCleared
				if clears != (s.freeze && !next.freeze) {
					t.Fatalf("policy/model disagreement: action=%s before=%+v after=%+v action=%v", a, s, next, got)
				}
			}
			visit(next)
		}
	}
	visit(newRecoveryModel())
}
