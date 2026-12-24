package cli

import (
	"context"
	"flag"
	"fmt"
	"strings"

	"github.com/l4ci/rota/internal/blockedby"
	"github.com/l4ci/rota/internal/bugreport"
	"github.com/l4ci/rota/internal/gate"
	"github.com/l4ci/rota/internal/jsonx"
	"github.com/l4ci/rota/internal/ledger"
	"github.com/l4ci/rota/internal/receipt"
	"github.com/l4ci/rota/internal/round"
	"github.com/l4ci/rota/internal/roundlease"
)

// The C3 verb `rota round wind-down`; the steps are round.Env.WindDown.

func slotOutcomeList(slots []round.SlotOutcome) []any {
	out := make([]any, 0, len(slots))
	for _, s := range slots {
		d := jsonx.NewObject()
		d.Set("name", s.Name)
		d.Set("outcome", s.Outcome)
		setIf(d, "issue", s.Issue)
		setIf(d, "pr", s.PR)
		if s.Merged != nil {
			d.Set("merged", *s.Merged)
		}
		if len(s.Dirty) > 0 {
			d.Set("dirty", jsonx.Strings(s.Dirty))
		}
		if len(s.Unmerged) > 0 {
			d.Set("unmerged", jsonx.Strings(s.Unmerged))
		}
		out = append(out, d)
	}
	return out
}

// windDownSummary folds the closed round's ledger into the same table
// `rota round summary` prints. ok is false when there is no ledger or nothing
// for that round, so wind-down adds nothing.
func windDownSummary(root string, rnd int) (obj *jsonx.Object, text string, ok bool) {
	source := ledger.LoadForSummary(root)
	if !source.HasRound(rnd) {
		return nil, "", false
	}
	audit, err := gate.ReadAudit(root)
	s := source.Fold(audit, rnd)
	s.ReadFlakes(root)
	return s.Object(), auditNote(err) + s.Text(), true
}

// auditNote is the line a summary opens with when the gate audit could not be
// read: its gate rows are then missing, which the table would not say itself.
// `round summary` and wind-down share it, and both go on with the ledger alone.
func auditNote(err error) string {
	if err == nil {
		return ""
	}
	return fmt.Sprintf("gate audit unreadable (%v): gate rows are missing from this summary\n", err)
}

func roundWindDown(fs *flag.FlagSet) RunFunc {
	reverify := fs.Bool("reverify", false, "run test.full even when the base was already verified")
	noVerify := fs.Bool("no-verify", false, "skip the re-verify of the base")
	prune := fs.Bool("prune", false, "also delete the worktree and branch of a released adopted slot")
	return holderPIDFlag(fs, "orchestrator pid, when its ancestry cannot be read", func(c *Ctx, args []string) (Result, error) {
		if err := noArgs(args); err != nil {
			return Result{}, err
		}
		if *noVerify && *reverify {
			return Result{}, Usage("--no-verify and --reverify contradict each other: pass one")
		}
		root, err := c.Root()
		if err != nil {
			return Result{}, err
		}
		set, err := c.roundSettings(root, roundConfigUsage)
		if err != nil {
			return Result{}, err
		}
		ctx, stop := c.workerContext()
		defer stop()
		board, boardErr := claimBoard(c, root, nil)
		env := roundEnv(c, ctx, root)
		env.AwaitLanding = func(ctx context.Context, cd string) (string, error) { return awaitLanding(ctx, c, root, cd) }
		res, err := env.WindDown(ctx, root, board, round.WindDownOpts{
			NoVerify: *noVerify, Reverify: *reverify, Prune: *prune, Settings: set, BoardErr: boardErr,
		})
		verifyRed := res.Verdict == round.VerdictVerifyFailed
		stoppedLine := "autopilot\tstays stopped; fix the base, then run `rota round wind-down` again (plain `rota round watch` still works)"
		// Warnings first: a refusal must not hide the buffered-hits fold command.
		for _, w := range res.Warnings {
			c.Warn("%s", w)
		}
		if err != nil {
			if verifyRed && res.StopErr == nil {
				c.Warn("%s", strings.Replace(stoppedLine, "\t", " ", 1))
			}
			return Result{}, err
		}
		if res.Over() { // the round is over: no retry can reach its receipts
			if perr := receipt.Prune(root); perr != nil {
				c.Warn("receipts not pruned: %v", perr)
			}
		}
		d := jsonx.NewObject()
		if res.Retained && res.Verdict == round.VerdictHoldsWork {
			d.Set("blockedBy", blockedby.SlotHoldsWork)
		}
		d.Set("round", res.Round)
		d.Set("base", res.Base)
		d.Set("verdict", res.Verdict)
		d.Set("slots", slotOutcomeList(res.Slots))
		d.Set("verified", jsonx.Strings(res.Verified))
		d.Set("verifySkipped", res.VerifySkipped)
		if res.VerifyReused != nil {
			d.Set("verifyReused", res.VerifyReused)
		}
		d.Set("drift", res.Drift)
		if res.Lease != nil {
			d.Set("lease", leaseData(*res.Lease, roundlease.Live))
		}
		d.Set("changed", res.Changed)
		var lines []string
		for _, s := range res.Slots {
			lines = append(lines, fmt.Sprintf("%s\t%s\t%s", s.Name, s.Outcome, dash(s.Issue)))
		}
		lines = append(lines, "verdict\t"+res.Verdict)
		if verifyRed && res.StopErr == nil {
			d.Set("autopilotStopped", true)
			lines = append(lines, stoppedLine)
		}
		if sum, text, ok := windDownSummary(root, res.Round); ok {
			d.Set("summary", sum)
			lines = append(lines, "", text)
		}
		if open, _ := bugreport.Open(c.Context(), c.deps().Git, root); len(open) > 0 {
			d.Set("bugreports", len(open))
			lines = append(lines, "", bugreportOffer(open))
		}
		out := Result{Data: d, Text: strings.Join(lines, "\n")}
		switch res.Verdict {
		case round.VerdictVerifyFailed:
			if res.VerifyLog != "" {
				c.Warn("verify output (tail):\n%s", res.VerifyLog)
			}
			return out, Failed("the base does not pass verification; the lease is kept")
		case round.VerdictHoldsWork:
			return out, Refused("a slot still holds work; the others are parked and the lease is kept")
		}
		return out, nil
	})
}
