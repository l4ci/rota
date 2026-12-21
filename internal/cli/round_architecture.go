package cli

import (
	"errors"
	"flag"
	"fmt"
	"strings"

	"github.com/l4ci/rota/internal/jsonx"
	"github.com/l4ci/rota/internal/round"
	"github.com/l4ci/rota/internal/roundcfg"
)

// `rota round architecture` (#53): where the round stands against its next
// architecture review and, when one is due, mint and assign it. The counter
// and triggers live in internal/round/architecture.go.

func architectureData(a round.Architecture) *jsonx.Object {
	d := jsonx.NewObject()
	d.Set("every", a.Every)
	d.Set("count", a.Count)
	d.Set("until", a.Until)
	d.Set("due", a.Due)
	setIf(d, "trigger", a.Trigger)
	setIf(d, "since", a.Since)
	setIf(d, "skipAt", a.SkipAt)
	setIf(d, "skipNote", a.SkipNote)
	setIf(d, "unavailable", a.Unavailable)
	d.Set("idle", a.Idle)
	d.Set("pending", jsonx.Strings(a.Pending))
	d.Set("areas", jsonx.Strings(a.Areas))
	return d
}

// architectureFor reads the counter against the round's current candidates.
func architectureFor(c *Ctx, root string, set roundcfg.Settings, env round.Env) (round.Architecture, error) {
	ctx := c.Context()
	be, err := openBacklog(c, root, false, "")
	if err != nil {
		return round.Architecture{}, err
	}
	cands, err := env.RoundCandidates(ctx, root, be, set, "")
	if err != nil {
		return round.Architecture{}, err
	}
	return env.Architecture(ctx, root, be, set, cands)
}

func roundArchitecture(fs *flag.FlagSet) RunFunc {
	check := fs.Bool("check", false, "report the counter and whether a review is due; mint nothing")
	skip := fs.Bool("skip", false, "skip the review: restart the counter and record --note")
	note := fs.String("note", "", "why the review is skipped (required with --skip)")
	return holderPIDFlag(fs, "orchestrator pid, when its ancestry cannot be read", func(c *Ctx, args []string) (Result, error) {
		if err := noArgs(args); err != nil {
			return Result{}, err
		}
		if *skip && strings.TrimSpace(*note) == "" {
			return Result{}, Usage("--skip needs --note <text> saying why the review is skipped")
		}
		if *skip && *check {
			return Result{}, Usage("--skip and --check cannot be combined")
		}
		if *note != "" && !*skip {
			return Result{}, Usage("--note applies only with --skip")
		}
		root, err := c.Root()
		if err != nil {
			return Result{}, err
		}
		set, err := c.deps().roundSettings(root, roundConfigUsage)
		if err != nil {
			return Result{}, err
		}
		if *skip {
			ctx, stop := c.workerContext()
			defer stop()
			be, err := openBacklog(c, root, false, "")
			if err != nil {
				return backlogFail(err)
			}
			if err := accountedRoundEnv(c, ctx, root).SkipReview(ctx, root, be, strings.TrimSpace(*note)); err != nil {
				return backlogFail(err)
			}
		}
		a, err := architectureFor(c, root, set, roundEnv(c, c.Context(), root))
		if err != nil {
			return backlogFail(err)
		}
		d := architectureData(a)
		line := a.Line()
		if line == "" {
			line = "architecture review is off (round.architectureEvery is 0)"
		}
		if sl := a.SkipLine(); sl != "" {
			line += "\n" + sl
		}
		if *skip {
			d.Set("skipped", true)
		}
		if *check || !a.Due {
			d.Set("minted", []any{})
			d.Set("changed", false)
			return Result{Data: d, Text: line}, nil
		}

		ctx, stop := c.workerContext()
		defer stop()
		be, err := openBacklog(c, root, false, "")
		if err != nil {
			return backlogFail(err)
		}
		env := accountedRoundEnv(c, ctx, root)
		ids, err := env.MintReview(ctx, root, be, a, env.CurrentRound(ctx, root))
		if err != nil {
			_, ferr := backlogFail(err)
			d.Set("minted", jsonx.Strings(ids))
			d.Set("changed", len(ids) > 0)
			return Result{Data: d}, ferr
		}
		if len(ids) == 0 {
			// Another run or the autopilot tick minted between our read and the
			// lock: the review is in flight, and assigning again would double it.
			d.Set("minted", []any{})
			d.Set("changed", false)
			pending := round.PendingReviews(root, be)
			d.Set("pending", jsonx.Strings(pending))
			text := "architecture review already in flight"
			if len(pending) > 0 {
				text += " (" + strings.Join(pending, ", ") + ")"
			}
			return Result{Data: d, Text: text}, nil
		}
		d.Set("minted", jsonx.Strings(ids))
		d.Set("changed", true)

		// One review item per idle slot; the rest stay candidates.
		var assigned []any
		var left []string
		lines := []string{fmt.Sprintf("minted %s (%s)", strings.Join(ids, ", "), a.Trigger)}
		for i, id := range ids {
			if i >= a.Idle {
				left = append(left, id)
				continue
			}
			res, err := env.Assign(ctx, root, be, round.AssignOpts{
				ID: id,
			})
			var blk *round.BlockedError
			if errors.As(err, &blk) {
				left = append(left, id)
				c.Warn("%s not assigned: %s", id, blk.Msg)
				continue
			}
			if err != nil {
				_, ferr := backlogFail(err)
				e := *asError(ferr)
				e.KeepData = true
				d.Set("assigned", assigned)
				return Result{Data: d, Text: strings.Join(lines, "\n")}, &e
			}
			o := jsonx.NewObject()
			o.Set("id", id)
			o.Set("agent", res.Agent)
			o.Set("branch", res.Branch)
			if res.Host != "" { // solo: the brief goes to a subagent the orchestrator launches
				o.Set("brief", res.Brief)
				o.Set("worktree", res.Worktree)
			}
			assigned = append(assigned, o)
			lines = append(lines, fmt.Sprintf("assigned %s to %s on %s", id, res.Agent, res.Branch))
		}
		d.Set("assigned", assigned)
		d.Set("unassigned", jsonx.Strings(left))
		return Result{Data: d, Text: strings.Join(lines, "\n")}, nil
	})
}
