package cli

import (
	"errors"
	"flag"
	"fmt"
	"strings"

	"github.com/l4ci/rota/internal/blockedby"
	"github.com/l4ci/rota/internal/jsonx"
	"github.com/l4ci/rota/internal/repos"
	"github.com/l4ci/rota/internal/round"
	"github.com/l4ci/rota/internal/roundcfg"
	"github.com/l4ci/rota/internal/tracker"
	"github.com/l4ci/rota/internal/verdict"
	"github.com/l4ci/rota/internal/worker"
)

// roundBounce is the orchestrator's count of a review bounce (SKILL §7): the
// merge gate counts no stale or provenance refusal, this counts the ones
// the orchestrator sends back by hand. It refuses once the item sits at
// round.maxBounces, so a further bounce is never the answer: the item goes to a
// higher tier or the human instead.
func roundBounce(fs *flag.FlagSet) RunFunc {
	head := fs.String("head", "", "PR head sha being bounced; the same head twice counts once")
	slot := fs.String("slot", "", "slot holding the bounced PR; names the ledger row of a best-of attempt")
	force := fs.Bool("force", false, "count the bounce although the PR's current review verdicts hold no blocking finding")
	return func(c *Ctx, args []string) (Result, error) {
		if len(args) != 1 {
			return Result{}, Usage("round bounce takes one item ID")
		}
		root, err := c.Root()
		if err != nil {
			return Result{}, err
		}
		set, err := c.deps().roundSettings(root, roundConfigBounce)
		if err != nil {
			return Result{}, err
		}
		issue := worker.NormID(args[0])
		if slotName, lead := bundleHolder(root, issue); lead != "" {
			d := jsonx.NewObject()
			d.Set("issue", issue)
			return blockedRefusal(d, blockedby.Bundle,
				fmt.Sprintf("%s is bundled under %s (slot %s): a bundle bounces once, on its lead", tracker.RefOf(issue), tracker.RefOf(lead), slotName),
				fmt.Sprintf("run `rota round bounce %s`", lead), "lead", lead)
		}
		// One strict lookup for the guard, the post, the hint and the store, so
		// all of them read the same branch; a registry the strict reader
		// refuses stops the bounce.
		reg, err := worker.LoadRegistry(root)
		if err != nil {
			return Result{}, err
		}
		target := resolveBounced(reg, issue, *slot)
		resolvedHead := *head
		if resolvedHead == "" && target.Branch != "" {
			if out, err := reviewGit(c.Context(), c.deps(), root, "rev-parse", "--short", target.Branch); err == nil {
				resolvedHead = strings.TrimSpace(out)
			}
		}
		if !*force {
			if refused := noBlockingFindings(c, root, issue, target, resolvedHead); refused != nil {
				d := jsonx.NewObject()
				d.Set("issue", issue)
				return blockedRefusalErr(d, blockedby.NoBlockingFinds, refused)
			}
		}
		env := c.deps().workerEnv()
		store, err := checkedBounceStore(env, root, reg, *slot)
		if err != nil {
			return Result{}, err
		}
		// Idempotent per head, so a head the store deduped posts too: a failed
		// post whose undo failed leaves the head counted, and the retry must
		// still reach the support worker.
		var posted bool
		var pr string
		why := env.BounceFacts(root, repos.VerdictRepo(c.deps().Git, root, root, c.Repo), target.Branch, resolvedHead, "")
		why.Forced = *force
		res, err := worker.Bounce(store, nil, issue, *slot, why, set.MaxBounces, func(worker.BounceRecord) (err error) {
			posted, pr, err = postSupportBounce(c, env, root, target, resolvedHead)
			return err
		})
		if err != nil {
			return Result{}, err
		}
		n, capped := res.N, res.Capped
		var noPR *worker.NoSupportPRError
		if errors.As(res.NotifyErr, &noPR) {
			if res.UndoErr != nil {
				return Result{}, res.Err()
			}
			slotName := target.Slot
			d := jsonx.NewObject()
			d.Set("issue", issue)
			d.Set("branch", noPR.Branch)
			d.Set("slot", slotName)
			return blockedRefusal(d, blockedby.NoPRRecorded, fmt.Sprintf("%s is the support machine's PR but the slot records none, so the bounce has no PR to land on (nothing counted)", noPR.Branch),
				noPRHint(issue, slotName, resolvedHead, *force))
		}
		if res.NotifyErr != nil {
			return Result{}, res.Err()
		}
		if posted {
			postSupportPointer(c, root, issue, "bounce", pr)
		}
		d := jsonx.NewObject()
		d.Set("issue", issue)
		d.Set("bounces", n)
		d.Set("max", set.MaxBounces)
		d.Set("changed", !capped)
		if capped {
			return Result{Data: d}, &Error{Exit: ExitRefused, Message: fmt.Sprintf("%s was already sent back %d time(s) (round.maxBounces is %d)", issue, n, set.MaxBounces),
				Hint: round.CapHint(issue)}
		}
		return Result{Data: d, Text: fmt.Sprintf("bounce %d of %s for %s", n, maxText(set.MaxBounces), issue)}, nil
	}
}

// bundleHolder is the slot (or the queued PR's origin slot) and the lead of the
// bundle that holds issue as a member; lead is "" when issue is no member.
func bundleHolder(root, issue string) (slot, lead string) {
	s, q := worker.LoadRegistryTolerant(root).BundleHolder(issue, worker.HolderOpts{})
	switch {
	case s != nil:
		return s.Name(), s.HeldID()
	case q != nil:
		return q.From, q.Issue
	}
	return "", ""
}

// noBlockingFindings is the refusal of a bounce when the verdicts recorded at
// the PR's current head judged it and none of their findings blocks: a nit does
// not cost a bounce (#963). The branch is the resolved target's. Without a branch, a head, or a review verdict at that head
// the bounce is not a verdict-driven one and counts as before. A FAIL record,
// or one with an item FAIL, always counts as blocking, findings or not. The
// store is read under the sub-repo key, as the gate reads it.
func noBlockingFindings(c *Ctx, root, issue string, target bouncedPR, head string) error {
	branch := target.Branch
	if branch == "" || head == "" {
		return nil
	}
	list := branchVerdicts(c, root, branch)
	if len(verdict.BounceFailing(list, head)) > 0 {
		return nil
	}
	if len(verdict.BounceReviewsAtHead(list, head)) == 0 {
		return nil
	}
	return &Error{Exit: ExitRefused, Message: fmt.Sprintf("%s has no blocking finding in its current review verdicts: a bounce would relay only nits", issue),
		Hint: "record CONCERNS with `rota verdict add --hold` and relay the fix without counting a bounce; file deferred findings with --file-deferred, or pass --force to bounce anyway"}
}

// bouncedPR is where a bounced item's PR lives: the slot holding it (empty
// when only a queued record does), its branch and its PR ref.
type bouncedPR struct{ Slot, Branch, PR string }

// resolveBounced is the one lookup of "issue or named slot to branch and PR"
// that round bounce's nit guard, post and no-PR hint share. The slot is the
// named one, else the one whose HeldID is the issue (a bundle lead; a member
// never reaches here, bundleHolder refuses it first). With no slot named and
// none holding the issue, the queued record of a PR whose slot was reused
// stands in. A zero result means nothing holds the issue.
func resolveBounced(reg worker.Registry, issue, slot string) bouncedPR {
	for _, s := range reg.Slots() {
		if (slot != "" && s.Name() == slot) || (slot == "" && s.Holds(issue)) {
			return bouncedPR{Slot: s.Name(), Branch: s.Branch(), PR: s.PR()}
		}
	}
	if q := reg.QueuedIssue(issue); slot == "" && q != nil {
		return bouncedPR{Branch: q.Branch, PR: q.PR}
	}
	return bouncedPR{Slot: slot}
}

// checkedBounceStore is the bounce store, after refusing a slot that is not in
// the pool before anything is written.
func checkedBounceStore(env worker.Env, root string, reg worker.Registry, slot string) (worker.BounceStore, error) {
	if slot != "" && reg.Slot(slot) == nil {
		return nil, &Error{Exit: ExitRefused, Message: fmt.Sprintf("unknown slot %q: not in the worker pool", slot),
			Hint: "see `rota worker pool list` for the slot names"}
	}
	return env.BounceStore(root)
}

// postSupportBounce posts a counted bounce on the PR when the support machine
// built it (#1598 AC-8), with the open findings of the branch's review verdict
// as the reason. The PR is the named slot's, else the one of the slot or the
// queued record holding the issue; any other PR posts nothing.
func postSupportBounce(c *Ctx, env worker.Env, root string, target bouncedPR, head string) (posted bool, pr string, err error) {
	branch, pr := target.Branch, target.PR
	why := "The orchestrator sent the PR back after review: read the review on this PR."
	if fs := openFindings(branchVerdicts(c, root, branch)); len(fs) > 0 {
		why = "Open findings:\n- " + strings.Join(fs, "\n- ")
	}
	posted, err = env.PostReviewBounce(root, branch, pr, head, why)
	return posted, pr, err
}

// noPRHint is the remedy of a bounce refused as "no PR recorded": reconcile
// records the open PR of the slot's branch under any round host, and the retry
// repeats the flags of this run with the slot filled in.
func noPRHint(issue, slot, head string, force bool) string {
	retry := "rota round bounce " + issue
	if head != "" {
		retry += " --head " + head
	}
	if slot != "" {
		retry += " --slot " + slot
	}
	if force {
		retry += " --force"
	}
	return fmt.Sprintf("run `rota round reconcile --apply` to record the branch's open PR on the slot, then `%s`", retry)
}

// postSupportPointer leaves the pointer comment on the issue after a post on
// its PR (#1827), with the support split active only. The post on the PR
// already went out, so a failure here is a warning.
func postSupportPointer(c *Ctx, root, issue, kind, url string) {
	if roundcfg.SupportName(c.projectConfig(root)) == "" {
		return
	}
	env, be, err := moveEnv(c, root)
	if err == nil {
		_, err = env.PostPointer(c.Context(), be, issue, kind, url)
	}
	if err != nil {
		c.Warn("pointer comment on %s not posted: %v", tracker.RefOf(issue), err)
	}
}

func maxText(max int) string {
	if max == 0 {
		return "unlimited"
	}
	return fmt.Sprint(max)
}
