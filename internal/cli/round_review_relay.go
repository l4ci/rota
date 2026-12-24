package cli

import (
	"context"
	"flag"
	"fmt"
	"github.com/l4ci/rota/internal/repos"
	"github.com/l4ci/rota/internal/stamp"
	"slices"
	"strings"
	"time"

	"github.com/l4ci/rota/internal/escalation"
	"github.com/l4ci/rota/internal/exitcode"
	"github.com/l4ci/rota/internal/jsonx"
	"github.com/l4ci/rota/internal/round"
	"github.com/l4ci/rota/internal/roundcfg"
	"github.com/l4ci/rota/internal/strutil"
	"github.com/l4ci/rota/internal/verdict"
	"github.com/l4ci/rota/internal/worker"
)

// roundReviewRelay is `rota round review-relay <slot>`: what the orchestrator
// did by hand when a reviewer commented on a finished worker's PR. It relays the
// new review input to the worker as a counted bounce, or escalates at
// round.maxBounces. It never gates or merges.
func roundReviewRelay(fs *flag.FlagSet) RunFunc {
	return func(c *Ctx, args []string) (Result, error) {
		slot, err := oneArg(args, "slot")
		if err != nil {
			return Result{}, err
		}
		root, err := c.Root()
		if err != nil {
			return Result{}, err
		}
		ctx, stop := c.workerContext()
		defer stop()
		c.ctx = ctx
		// One load: Env.Round is the verb's settings. The env's own load maps a
		// bad key to usage; this verb's contract says resolution (exit 3).
		base := roundEnv(c, ctx, root)
		if base.RoundErr != nil {
			return Result{}, &Error{Exit: ExitResolution, Message: base.RoundErr.Error()}
		}
		set := base.Round
		o, err := reviewOpts(c, root, set, slot)
		if err != nil {
			return Result{}, err
		}
		res, err := reviewEnvFrom(base, o).ReviewRelay(ctx, root, o)
		if res.PointerErr != "" {
			c.Warn("pointer comment not posted: %s", res.PointerErr)
		}
		return reviewRelayResult(res, set, err)
	}
}

// reviewOpts wires ReviewRelay to the project's forge, verdict store and
// escalation path.
func reviewOpts(c *Ctx, root string, set roundcfg.Settings, slot string) (round.ReviewOpts, error) {
	ctx := c.Context()
	cfg := c.projectConfig(root)
	fg, err := c.deps().forge(ctx, cfg, "", root)
	if err != nil {
		return round.ReviewOpts{}, trackerErr(err)
	}
	o := round.ReviewOpts{Slot: slot, Forge: fg, MaxBounces: set.MaxBounces, FreshAt: set.FreshAt}
	reg, err := worker.LoadRegistry(root)
	if err != nil {
		return round.ReviewOpts{}, err
	}
	if s := reg.Slot(slot); s != nil {
		list := branchVerdicts(c, root, s.Branch())
		if slices.ContainsFunc(list, func(r verdict.Record) bool { return r.FromReport }) {
			// Use the forge head, as the gate does: local branches and remote
			// refs can lag a pushed PR. Unknown heads cannot authorize a report.
			var head string
			if n, ok := worker.PRRefNumber(s.PR()); ok {
				pr, err := fg.PRView(ctx, n)
				if err != nil {
					return round.ReviewOpts{}, trackerErr(err)
				}
				head = pr.HeadSHA
			}
			list = verdict.ForHead(list, head)
		}
		o.VerdictRepo = repos.VerdictRepo(c.deps().Git, root, root, c.Repo)
		o.Verdict = failVerdict(list)
		o.OpenFindings = openFindings(list)
	}
	if set.FreshAt > 0 || set.Support != "" {
		// The backlog is only opened when a fresh transfer can happen or the
		// support split wants its pointer comment; one that cannot be opened
		// leaves the relay to resume the worker in place without either.
		if _, be, err := moveEnv(c, root); err == nil {
			o.Board = be
		} else {
			c.Warn("round.freshAt and the support pointer skipped: %v", err)
		}
	}
	o.Escalate = func(ctx context.Context, number int, slot, title, body string) error {
		env := c.deps().escalationEnv()
		_, err := escalation.Send(ctx, env, root, escalation.SendOpts{Number: number, PR: true, Slot: slot, Title: title, Body: body})
		return err
	}
	return o, nil
}

// reviewEnv is the env ReviewRelay runs in: the round env with the meter reader
// but no account picking, and the backlog a fresh transfer moves the claim on.
func reviewEnv(c *Ctx, ctx context.Context, root string, o round.ReviewOpts) round.Env {
	return reviewEnvFrom(roundEnv(c, ctx, root), o)
}

// reviewEnvFrom is reviewEnv over a round env the caller already built.
func reviewEnvFrom(env round.Env, o round.ReviewOpts) round.Env {
	if o.Board != nil {
		env.Board = o.Board
	}
	return env
}

// findingLine is one review finding as a relay or brief line.
func findingLine(f verdict.Finding) string {
	line := fmt.Sprintf("[%s] %s", f.Severity, f.Title)
	if f.File != "" {
		line += fmt.Sprintf(" (%s", f.File)
		if f.Line > 0 {
			line += fmt.Sprintf(":%d", f.Line)
		}
		line += ")"
	}
	return line
}

// branchVerdicts loads the store once and returns branch's records under the
// sub-repo key the gate reads them by.
func branchVerdicts(c *Ctx, root, branch string) []verdict.Record {
	return verdict.Load(root).Branch(repos.VerdictRepo(c.deps().Git, root, root, c.Repo), branch)
}

// failRecords are branch's FAIL verdicts a relay carries: the failing core
// reviews at the effective review's sha, cross (#1612) and each lens (#2064).
func failRecords(list []verdict.Record) []verdict.Record {
	return verdict.RelayFailing(list)
}

// openFindings are the findings of branch's FAIL reviews: after a re-review
// those are the NOT ADDRESSED ones plus any the fix introduced
// (skills/rota-review/re-review.md). Nil when there are none.
func openFindings(list []verdict.Record) []string {
	var out []string
	for _, r := range failRecords(list) {
		for _, f := range r.Findings {
			out = append(out, findingLine(f))
		}
	}
	return out
}

// failVerdict is branch's FAIL reviews as relay input, stamped with the newest
// one's time; nil when there is none.
func failVerdict(list []verdict.Record) *worker.ReviewVerdict {
	var sb strings.Builder
	var at time.Time
	var shas []string
	for i, r := range failRecords(list) {
		shas = append(shas, r.Sha)
		t, err := stamp.Parse(r.RecordedAt)
		if err != nil {
			return nil
		}
		if t.After(at) {
			at = t
		}
		if i > 0 {
			sb.WriteString("\n")
		}
		fmt.Fprintf(&sb, "%s FAIL at %s", r.Kind, strutil.ShortSHA(r.Sha))
		if r.Harness != "" {
			fmt.Fprintf(&sb, " (%s)", strings.TrimSpace(r.Harness+" "+r.Model))
		}
		if r.Summary != "" {
			sb.WriteString(": " + r.Summary)
		}
		for _, f := range r.Findings {
			sb.WriteString("\n  - " + findingLine(f))
		}
	}
	if sb.Len() == 0 {
		return nil
	}
	return &worker.ReviewVerdict{At: at, Text: sb.String(), Shas: shas}
}

func reviewRelayResult(res round.Relayed, set roundcfg.Settings, err error) (Result, error) {
	d := jsonx.NewObject()
	d.Set("slot", res.Slot)
	setIf(d, "pr", res.PR)
	d.Set("items", res.Items)
	d.Set("bounces", res.Bounces)
	d.Set("max", set.MaxBounces)
	setIf(d, "fresh", res.Fresh)
	setIf(d, "freshSkipped", res.FreshSkipped)
	if err != nil {
		d.Set("escalated", res.Escalated)
		d.Set("changed", res.Escalated)
		if _, ok := exitcode.DataOf[worker.BlockData](err); ok {
			return Result{Data: d}, err // failWith folds blockedBy
		}
		return Result{}, err
	}
	if res.Nothing {
		d.Set("changed", false)
		return Result{Data: d, Text: "nothing to relay"}, nil
	}
	d.Set("changed", true)
	if res.Fresh != "" {
		return Result{Data: d, Text: fmt.Sprintf("transferred to %s with a fresh context: bounce %d of %s (round.freshAt)", res.Fresh, res.Bounces, maxText(set.MaxBounces))}, nil
	}
	text := fmt.Sprintf("relayed %d item(s) to %s: bounce %d of %s", res.Items, res.Slot, res.Bounces, maxText(set.MaxBounces))
	if res.FreshSkipped != "" {
		text += fmt.Sprintf("\nround.freshAt: not transferred, relayed in place: %s", res.FreshSkipped)
	}
	return Result{Data: d, Text: text}, nil
}
