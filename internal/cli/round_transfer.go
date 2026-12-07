package cli

import (
	"flag"
	"fmt"

	"github.com/l4ci/rota/internal/harness"
	"github.com/l4ci/rota/internal/jsonx"
	"github.com/l4ci/rota/internal/round"
)

func roundTransfer(fs *flag.FlagSet) RunFunc {
	to := fs.String("to", "", "a roster slot, or human")
	note := fs.String("note-file", "", "what is done and what is next, or the criteria audit at the bounce cap (- for stdin)")
	body := fs.String("settled-file", "", "settled answers, passed verbatim to the receiver; default: the ones the original assign recorded (- for stdin)")
	fs.StringVar(body, "body-file", "", "deprecated alias for --settled-file")
	tier := fs.String("tier", "", "receiver's tier: light, standard or heavy (default round.tier)")
	tierReason := fs.String("tier-reason", "", "one line on why; required above the default tier")
	kind := fs.String("kind", "", "receiver's harness kind: "+harness.KindList()+" (default the issue's harness: label, then round.harnesses, then slot kind, else claude)")
	model := fs.String("model", "", "receiver's model id (default the issue's model: label, then the tier map, then the harness default)")
	capReason := fs.String("cap-reason", "", "why an item at the bounce cap moves: ambiguous-criteria (with --to human) or tier (with --to <slot>)")
	accept := fs.Bool("accept-overlap", false, "skip the file and scope overlap checks")
	return holderPIDFlag(fs, "orchestrator pid, when its ancestry cannot be read", func(c *Ctx, args []string) (Result, error) {
		if len(args) != 1 {
			return Result{}, Usage("round transfer takes one item ID")
		}
		workerFlags := false
		fs.Visit(func(f *flag.Flag) { workerFlags = workerFlags || f.Name == "kind" || f.Name == "model" })
		if *to == round.HumanTarget && workerFlags {
			return Result{}, Usage("--kind and --model require --to <slot>, not --to human")
		}
		if err := round.CheckWorkerFlags(*model, *kind); err != nil {
			return backlogFail(err)
		}
		root, err := c.Root()
		if err != nil {
			return Result{}, err
		}
		if *to == "" {
			return Result{}, Usage("--to is required: a roster slot or human")
		}
		text, err := roundNote(c, "note-file", *note)
		if err != nil {
			return Result{}, err
		}
		var decisions string
		if *body != "" {
			if decisions, err = readBodyText(c, "settled-file", *body, ExitUsage); err != nil {
				return Result{}, err
			}
		}
		env, be, err := moveEnv(c, root)
		if err != nil {
			return Result{}, err
		}
		id, _, err := resolveItem(be, args[0])
		if err != nil {
			return backlogFail(err)
		}
		res, err := env.Transfer(c.Context(), root, be, round.TransferOpts{
			Issue: id, To: *to, Note: text, Decisions: decisions, AcceptOverlap: *accept,
			Tier: *tier, TierReason: *tierReason, Kind: *kind, Model: *model, CapReason: *capReason,
			ResumeDispatch: invocationReceipt(c.Context()).ResumedFrom == "dispatch",
		})
		if err != nil {
			r, ferr := moveFailure(err, res.Changed)
			if res.Changed && r.Data != nil { // the move happened before the dispatch failed
				r.Data = transferData(res)
			}
			return r, ferr
		}
		for _, w := range res.Warnings {
			c.Warn("%s", w)
		}
		return Result{Data: transferData(res), Text: fmt.Sprintf("transferred %s from %s to %s on %s", res.Issue, res.From, res.To, res.Branch)}, nil
	})
}

func transferData(res round.Transferred) *jsonx.Object {
	d := jsonx.NewObject()
	d.Set("issue", res.Issue)
	d.Set("from", res.From)
	d.Set("to", res.To)
	d.Set("branch", res.Branch)
	d.Set("head", sha7(res.Head))
	d.Set("salvaged", res.Salvaged)
	setIf(d, "claimId", res.ClaimID)
	if res.Host != "" { // solo: the brief comes back instead of going to a pane
		d.Set("host", res.Host.String())
		d.Set("brief", res.Brief)
		d.Set("worktree", res.Worktree)
	}
	d.Set("dispatched", res.Dispatched)
	d.Set("changed", res.Changed)
	return d
}
