package roundtick

import (
	"context"
	"github.com/l4ci/rota/internal/landing"

	"github.com/l4ci/rota/internal/postgate"
	"github.com/l4ci/rota/internal/strutil"
)

// GateRun is the gate result and the bookkeeping that followed it. Refused
// distinguishes an expected refusal from a run that died on an error.
type GateRun = postgate.GateRun

// TrainRun is the train result and any failed bookkeeping steps.
type TrainRun = postgate.TrainRun

// trainOutcome interprets a train run. Landed names the members that merged,
// Culprit the member that broke the train, if the train names one.
type trainOutcome struct {
	Landed []string
	// AlreadyMerged are members whose PR was on the base before this train ran.
	AlreadyMerged []string
	Culprit       string
	// BuiltOnCulprit are the members that cannot land without the culprit.
	BuiltOnCulprit []string
	Verdict        string
	Detail         string
	// Done is true when the whole train landed, with no member excluded.
	Done bool
	// Excluded are members the pre-filter dropped (a missing PR section):
	// the train passed without them and they did not merge.
	Excluded []landing.TrainCulprit
	// Interaction names the members that are red only together (#3095).
	Interaction []string
	// Unreproduced is a red that reproduced nowhere: a flake (#3113).
	Unreproduced bool
	// BaseDue waits for a base repair, without blaming a train member.
	BaseDue bool
}

// LandingBase is the base a PR lands on: the --base override, then the base
// recorded for it, then the project base. The tick and the train nudge both ask
// here (#5979).
func LandingBase(override, recorded, project string) string {
	return strutil.FirstNonEmpty(override, recorded, project)
}

// BaseMoved reports whether the forge shows a PR on another base than the one
// it lands on. A forge that names no base moved nothing.
func BaseMoved(forgeBase, landingBase string) bool {
	return forgeBase != "" && forgeBase != landingBase
}

func (e Env) targetBase(target string) string {
	recorded := ""
	// An override decides alone: skip the registry lookup.
	if e.BaseOverride == "" && e.Target != nil {
		if t, err := e.Target(target); err == nil {
			recorded = t.Base
		}
	}
	// The gate refuses a corrupt registry itself; this only picks its base.
	return LandingBase(e.BaseOverride, recorded, e.Base)
}

func (e Env) bounceCount(target string, err error) {
	if e.Say != nil {
		e.Say("BOUNCE-COUNT " + target + " — " + err.Error())
	}
}

// gate converts an individual gate run into the complete landing outcome.
// Keep the checked PR and head together: SHA may name a scratch merge commit.
func (e Env) gate(ctx context.Context, target, base string) Merged {
	run := e.RunGate(ctx, target, base)
	out := Merged{Target: target, PR: run.Result.PR, CheckedHead: run.Result.CheckedHead}
	if run.Err == nil && !run.Refused {
		if run.BookErr != nil {
			e.bounceCount(target, run.BookErr)
		}
		if run.Result.OK() {
			out.Landed, out.Detail = true, "into "+base
			return out
		}
		if run.Result.Succeeded() {
			out.AlreadyMerged = true // silent, as in a train
			return out
		}
	}
	out.Detail = failureDetail(run.Err, run.Result.Err)
	v := gateVerdict(failedVerdict(run.Result.Verdict, run.Err, run.Refused))
	if v == landing.GateBaseDue {
		out.Skip = true
		return out
	}
	if run.Err == nil && run.Result.Landed() {
		// The PR is merged, so there is no head to hold: the base needs the fix.
		out.Landed, out.Verdict, out.Detail = true, v, "into "+base+", but "+v+": "+out.Detail
		return out
	}
	out.Verdict, out.Hold = v, landing.ClassifyVerdict(v).Hold
	return out
}

func (e Env) trainTargets(ctx context.Context, targets []string, base string) trainOutcome {
	run := e.RunTrain(ctx, targets, base)
	r := run.Result
	for _, f := range run.Book {
		e.bounceCount(f.Target, f.Err)
	}
	if run.Err == nil && !run.Refused {
		if r.OK() {
			if len(r.Culprits) == 0 {
				return trainOutcome{Done: true, AlreadyMerged: r.AlreadyMerged}
			}
			return trainOutcome{Landed: r.Landed, Excluded: r.Culprits, AlreadyMerged: r.AlreadyMerged}
		}
	}
	out := trainOutcome{Verdict: failedVerdict(r.Verdict, run.Err, run.Refused), Detail: failureDetail(run.Err, r.Err)}
	for _, m := range r.Members {
		if m.Landed { // on the base however the train ended
			out.Landed = append(out.Landed, m.Target)
		}
	}
	if run.Err != nil && !run.Refused {
		return out // died on an error: nobody is blamed
	}
	out.BaseDue = r.Verdict == landing.GateBaseDue
	out.AlreadyMerged = r.AlreadyMerged
	out.Culprit, out.Interaction, out.Unreproduced = r.Culprit, r.Interaction, r.Unreproduced
	out.BuiltOnCulprit = run.BuiltOnCulprit
	return out
}

// refusedOne reports whether the train ended on one member's refusal that does
// not hold its head. That member is due again next tick, so waiting for the next
// train would wait on it again; a held one leaves the next train by itself. A
// check that broke judged no member, and the others would meet the same fault.
func (tr trainOutcome) refusedOne() bool {
	return tr.Culprit != "" && len(tr.Landed) == 0 && !tr.BaseDue &&
		tr.Verdict != landing.GateBaseMoved && tr.Verdict != landing.GateCheckBroke && !landing.ClassifyVerdict(tr.Verdict).HoldHead
}

// failedVerdict keeps a refusal's verdict, but drops a result from a run
// that died on an unexpected error.
func failedVerdict(verdict string, err error, refused bool) string {
	if err != nil && !refused {
		return ""
	}
	return verdict
}

func failureDetail(err error, msg string) string {
	if err != nil {
		return strutil.FirstLine(err.Error())
	}
	return strutil.FirstLine(msg)
}
