package cli

import (
	"errors"
	"flag"
	"fmt"
	"strings"

	"github.com/l4ci/rota/internal/backlog"
	"github.com/l4ci/rota/internal/blockedby"
	"github.com/l4ci/rota/internal/config"
	"github.com/l4ci/rota/internal/cycle"
	"github.com/l4ci/rota/internal/jsonx"
	"github.com/l4ci/rota/internal/proof"
	"github.com/l4ci/rota/internal/repos"
	"github.com/l4ci/rota/internal/rotatree"
	"github.com/l4ci/rota/internal/status"
	"github.com/l4ci/rota/internal/verdict"
)

const (
	finishedReason = "already finished"
	learnNudge     = "Capture learnings before context fades? Run `/rota-learn` — this cycle has the fresh session context."
)

// shipFinish is the bookkeeping tail of /rota-ship (Steps 7 to 9.5): drop the
// branch's status entry and handoff, complete the referenced items, and
// evaluate the post-cycle trigger gate. It never dispatches a skill.
func shipFinish(fs *flag.FlagSet) RunFunc {
	commitFlag := fs.String("commit", "", "merge commit to read the cycle from, even if the branch remains; default HEAD once gone")
	return func(c *Ctx, args []string) (Result, error) {
		if len(args) > 1 {
			return Result{}, Usage("ship finish takes at most one branch")
		}
		if c.WorkerSlot() != "" {
			return workerRefusal("ship finish is the maintainer's bookkeeping: a round worker (ROTA_SLOT set) does not run it", "")
		}
		dir, err := gitDir(c)
		if err != nil {
			return Result{}, err
		}
		root, err := c.Root()
		if err != nil {
			return Result{}, err
		}
		if repos.Umbrella(root) {
			return shipBlocked(blockedby.Umbrella, "ship finish does not run in an umbrella project")
		}
		ctx := c.Context()
		base, err := shipBase(c, dir)
		if err != nil {
			return Result{}, err
		}
		r := c.deps().Repo(dir)
		branch := ""
		if len(args) == 1 {
			branch = args[0]
		}
		if branch == "" {
			if branch, err = r.CurrentBranch(ctx); err != nil {
				return Result{}, gitErr(err)
			}
			if branch == "" {
				return Result{}, Resolution("no branch given and HEAD is not on a branch")
			}
		}
		if branch == base {
			return Result{}, Usage("name the finished branch: %s is the base branch", base)
		}

		// An explicit merge commit owns the cycle even if its branch remains
		// at a later tip. Otherwise use the branch, or HEAD once it is gone.
		t := reviewSpan{branchTarget: branchTarget{Dir: dir, Branch: branch, Base: base, CorpusRoot: root}}
		if t.Name, _, err = splitRemote(c, dir, branch); err != nil {
			return Result{}, err
		}
		commit := ""
		exists, err := r.Verify(ctx, branch+"^{commit}")
		if err != nil {
			return Result{}, gitErr(err)
		}
		if exists && *commitFlag == "" {
			// A PR into a milestone branch is measured against that branch.
			openPRBase(c, &t)
			base = t.Base
			commit, err = finishRev(c, dir, "--short", branch)
		} else {
			m := *commitFlag
			if m == "" {
				m = "HEAD"
			}
			if ok, e := r.Verify(ctx, m+"^2^{commit}"); e != nil {
				return Result{}, gitErr(e)
			} else if !ok {
				if exists {
					return Result{}, Resolution("%s is not a merge commit", m)
				}
				return Result{}, Resolution("branch '%s' is gone and %s is not a merge commit", branch, m)
			}
			if t.Base, err = finishRev(c, dir, m+"^1"); err == nil {
				if t.Branch, err = finishRev(c, dir, m+"^2"); err == nil {
					commit, err = finishRev(c, dir, "--short", m)
				}
			}
		}
		if err != nil {
			return Result{}, err
		}
		t.Head = t.Branch
		info, err := reviewScan(c, t)
		if err != nil {
			return Result{}, err
		}

		// Status: the entry and the handoff note.
		removed, err := status.Remove(root, branch, "")
		if err != nil {
			return backlogFail(err)
		}
		swept, err := status.RemoveHandoff(root, branch, "")
		if err != nil {
			return backlogFail(err)
		}

		// Before the landing, the branch may hold the close already.
		var closed map[string]bool
		if exists && *commitFlag == "" {
			if closed, err = closedAt(c, root, t.Head); err != nil {
				return Result{}, err
			}
		}
		items, unproven, leftOpen, err := finishItems(c, root, info.IDs, commit, closed, t.PRPending)
		if err != nil {
			return backlogFail(err)
		}
		completed, _ := items.Get("completed")
		done := removed > 0 || swept || len(completed.([]string)) > 0

		cycles, err := finishDebugCycles(c, root, info.IDs)
		if err != nil {
			return Result{}, err
		}
		sig := cycle.Signals{Items: len(info.IDs), Files: len(info.Files), DebugCycles: cycles}
		cfg := c.projectConfig(root)
		learn := finishGate(cycle.Gate(sig), done)
		learnObj := jsonx.NewObject()
		learnObj.Set("action", learn.Action)
		learnObj.Set("reason", learn.Reason)
		nudge := ""
		if learn.Action == "fire" {
			nudge = learnNudge
		}
		learnObj.Set("nudge", nudge)

		docs := learn
		if on, e := config.Bool(cfg, "docs.afterWork"); e != nil {
			return Result{}, &Error{Exit: ExitInternal, Message: e.Error()}
		} else if !on && done {
			docs = cycle.Decision{Action: "skip", Reason: "docs.afterWork off"}
		}
		docsObj := jsonx.NewObject()
		docsObj.Set("action", docs.Action)
		docsObj.Set("reason", docs.Reason)

		relObj, err := finishRelease(c, dir, done)
		if err != nil {
			return Result{}, err
		}

		st := jsonx.NewObject()
		st.Set("removed", removed)
		st.Set("handoffRemoved", swept)
		sg := jsonx.NewObject()
		sg.Set("items", sig.Items)
		sg.Set("files", sig.Files)
		sg.Set("debugCycles", sig.DebugCycles)
		autonomy := config.String(cfg, config.AutonomyLevelKey)

		data := jsonx.Obj("branch", branch, "base", base, "commit", commit, "status", st, "items", items, "signals", sg,
			"learn", learnObj, "docs", docsObj, "release", relObj, "autonomy", autonomy, "changed", done)
		text := fmt.Sprintf("finished %s at %s: %d items, %d files; learn %s, docs %s, release %s",
			branch, commit, sig.Items, sig.Files, learn.Action, docs.Action, finishAction(relObj))
		if len(leftOpen) > 0 {
			text += fmt.Sprintf("\nleft open until the PR lands: %s (then: rota item complete <ID> --commit <merge sha>)", strings.Join(leftOpen, ", "))
		}
		if len(unproven) > 0 {
			data.Set("blockedBy", blockedby.ProofMissing)
			return Result{Data: data, Text: text}, Refused("no proof row for %s", strings.Join(unproven, ", ")).
				WithHint("record proof with `rota proof add`, then run `rota ship finish` again")
		}
		return Result{Data: data, Text: text}, nil
	}
}

// finishGate is the gate's decision, or skip once the bookkeeping had nothing to do.
func finishGate(d cycle.Decision, done bool) cycle.Decision {
	if !done {
		return cycle.Decision{Action: "skip", Reason: finishedReason}
	}
	return d
}

func finishAction(o *jsonx.Object) string {
	v, _ := o.Get("action")
	s, _ := v.(string)
	return s
}

// finishRev is `git rev-parse` of the last argument, with any flags before it.
func finishRev(c *Ctx, dir string, args ...string) (string, error) {
	out, err := reviewGit(c.Context(), c.deps(), dir, append([]string{"rev-parse"}, args...)...)
	return strings.TrimSpace(out), err
}

// closedAt is the items that the backlog committed at rev holds as closed.
func closedAt(c *Ctx, root, rev string) (map[string]bool, error) {
	var texts []string
	for _, name := range rotatree.DoneSources() {
		// "./" reads the path from the project root, wherever that is in the repository.
		text, _, err := c.deps().Repo(root).Output(c.Context(), "show", rev+":./"+rotatree.Rel(name))
		if err != nil {
			return nil, gitErr(err)
		}
		texts = append(texts, text)
	}
	return backlog.ClosedIDs(texts[0], texts[1]), nil
}

// finishItems completes the referenced items on the file backend, continuing
// past each; unproven lists the ones with no proof row. closed is the items the
// unmerged branch closed: its landing brings their done line, and a second one
// here would conflict with it. While the PR is pending, the other items stay
// open (leftOpen), since a close here would claim code that has not landed.
func finishItems(c *Ctx, root string, ids []string, commit string, closed map[string]bool, pending bool) (o *jsonx.Object, unproven, leftOpen []string, err error) {
	completed, already, unknown := []string{}, []string{}, []string{}
	unproven, leftOpen = []string{}, []string{}
	o = jsonx.NewObject()
	set := func(skipped any) {
		o.Set("referenced", append([]string{}, ids...))
		o.Set("completed", completed)
		o.Set("alreadyDone", already)
		o.Set("leftOpen", leftOpen)
		o.Set("unproven", unproven)
		o.Set("unknown", unknown)
		o.Set("skipped", skipped)
	}
	issue, err := c.issueBackend(root)
	if err != nil {
		return nil, nil, nil, err
	}
	if issue {
		set("issue backend")
		return o, nil, nil, nil
	}
	be, err := openBacklog(c, root, false, "")
	if err != nil {
		return nil, nil, nil, err
	}
	for _, id := range ids {
		if closed[id] {
			already = append(already, id)
			continue
		}
		if pending {
			it, err := be.Get(id)
			if errors.Is(err, backlog.ErrNotFound) {
				unknown = append(unknown, id)
				continue
			} else if err != nil {
				return nil, nil, nil, err
			}
			text, _, err := backlog.ProofText(root, id)
			switch {
			case err != nil:
				return nil, nil, nil, err
			case it.Closed:
				already = append(already, id)
			case proof.CountRows(text) == 0:
				unproven = append(unproven, id)
			default:
				leftOpen = append(leftOpen, id)
			}
			continue
		}
		changed, err := be.Complete(id, backlog.CompleteInput{Commit: commit, Date: todayDate(c), Reason: "done"})
		switch {
		case errors.Is(err, backlog.ErrProofMissing):
			unproven = append(unproven, id)
		case errors.Is(err, backlog.ErrNotFound):
			unknown = append(unknown, id)
		case err != nil:
			return nil, nil, nil, err
		case changed:
			completed = append(completed, id)
		default:
			already = append(already, id)
		}
	}
	set(nil)
	return o, unproven, leftOpen, nil
}

// finishDebugCycles is the most failed debug verdicts recorded for any one of
// ids. The verdict store outlives the session /rota-debug clears before ship.
// A debug-reset does not hide earlier failures: they happened.
func finishDebugCycles(c *Ctx, root string, ids []string) (int, error) {
	issue, err := c.issueBackend(root)
	if err != nil {
		return 0, err
	}
	s := verdict.Load(root)
	if issue {
		verdict.Canonicalize(&s, debugKeys(root))
	}
	most := 0
	for _, id := range ids {
		// A tracker ref is "#9"; the store key is "9".
		if issue {
			if keys := debugKeys(root)(id); len(keys) == 1 {
				id = keys[0]
			}
		}
		most = max(most, verdict.DebugFails(s.Items[id]))
	}
	return most, nil
}

// finishRelease is the release nudge: fires when `rota release pending` has
// shouldNudge and a lastTag.
func finishRelease(c *Ctx, dir string, done bool) (*jsonx.Object, error) {
	o := jsonx.NewObject()
	action, reason, msg := "skip", finishedReason, ""
	if done {
		p, err := releasePendingState(c, dir)
		if err != nil {
			return nil, err
		}
		reason = p.Reason
		if p.ShouldNudge && p.LastTag != "" {
			action, msg = "fire", p.Message
		} else if reason == "" {
			reason = "no release due"
		}
	}
	o.Set("action", action)
	o.Set("reason", reason)
	o.Set("message", msg)
	return o, nil
}
