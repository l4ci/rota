package cli

import (
	"errors"
	"flag"
	"fmt"
	"strings"

	"github.com/l4ci/rota/internal/backlog"
	"github.com/l4ci/rota/internal/blockedby"
	"github.com/l4ci/rota/internal/jsonx"
	"github.com/l4ci/rota/internal/ledger"
	"github.com/l4ci/rota/internal/worker"
)

// knHarvest lists the `learning` comments on the issues that merged in the
// round, minus the ones already marked. A support machine posts its learnings
// there instead of writing KNOWLEDGE.md; main folds each in and marks it with
// a `harvested` comment on the same issue naming the learning's comment id.
func knHarvest(fs *flag.FlagSet) RunFunc {
	var mark stringList
	fs.Var(&mark, "mark", "mark the learning comment `id` harvested (repeatable, or comma-separated)")
	markAll := fs.Bool("mark-all", false, "mark every learning comment the listing shows harvested")
	round := fs.Int("round", -1, "the round number; default is the live lease's round, else the registry's, else the highest in the ledger")
	return func(c *Ctx, args []string) (Result, error) {
		if err := noArgs(args); err != nil {
			return Result{}, err
		}
		root, err := c.Root()
		if err != nil {
			return Result{}, err
		}
		ids := markIDs(mark)
		if len(mark) > 0 && len(ids) == 0 {
			return Result{}, Usage("--mark needs at least one comment id")
		}
		if *markAll && len(ids) > 0 {
			return Result{}, Usage("--mark and --mark-all are mutually exclusive")
		}
		writes := len(ids) > 0 || *markAll
		if writes {
			if res, err := supportRefusal(c, root, "rota knowledge harvest --mark"); err != nil {
				return res, err
			}
		}
		if issue, err := c.issueBackend(root); err != nil {
			return Result{}, err
		} else if !issue {
			return refuseHarvest(writes, blockedby.Backend, Refused("rota knowledge harvest reads issue comments (issues.source is file)"))
		}
		entries, err := ledger.Load(root)
		if err != nil {
			return Result{}, err
		}
		n := *round
		if n < 0 {
			n = currentRound(c, root, entries)
		}
		issues := mergedIssues(entries, n)
		// A learning ends up in KNOWLEDGE.md, which agents read as instructions:
		// only a comment by someone with write access counts, and so does a mark.
		trust, err := c.deps().workerEnv().WriterTrust(root)
		if errors.Is(err, worker.ErrNoPushTrust) {
			return refuseHarvest(writes, blockedby.Forge, Refused("%s", err.Error()).WithHint("harvest needs GitHub: only GitHub can say whose learning comments to trust"))
		} else if err != nil {
			return Result{}, err
		}
		return withBackend(c, root, false, "", func(be backlog.Backend) (Result, error) {
			var rows []harvestRow
			var batch markBatch
			for _, issue := range issues {
				learnings, marks, err := learningsAndMarks(be, trust, issue)
				if err != nil {
					return Result{}, err
				}
				done := map[string]bool{}
				for _, m := range marks {
					for _, id := range markedIDs(m.Text) {
						done[id] = true
					}
				}
				var here []harvestRow
				for _, l := range learnings {
					here = append(here, harvestRow{issue: issue, comment: l, done: done[l.ID]})
				}
				if writes {
					if err := batch.markIssue(be, here, ids, *markAll); err != nil {
						return backlogFail(err)
					}
					// Stop reading once every wanted id has its issue.
					if !*markAll && batch.foundAll(ids) {
						break
					}
					continue
				}
				rows = append(rows, here...)
			}
			if writes {
				return batch.result(ids)
			}
			list := []any{}
			var lines []string
			for _, r := range rows {
				if r.done {
					continue
				}
				list = append(list, jsonx.Obj("issue", r.issue, "commentId", r.comment.ID, "who", r.comment.Who, "text", r.comment.Text))
				lines = append(lines, fmt.Sprintf("- #%s · comment %s · %s", r.issue, r.comment.ID, strings.ReplaceAll(r.comment.Text, "\n", "\n  ")))
			}
			text := strings.Join(lines, "\n")
			if len(lines) == 0 {
				text = fmt.Sprintf("no unharvested learnings on issues merged in round %d", n)
			}
			return Result{Data: jsonx.Obj("round", n, "learnings", list), Text: text}, nil
		})
	}
}

// refuseHarvest answers a refusal. The listing is read-only, so it exits 1 and
// its data carries no "changed"; --mark writes, so it keeps exit 4.
func refuseHarvest(writes bool, blockedBy string, e *Error) (Result, error) {
	if writes {
		return blockedRefusalErr(nil, blockedBy, e)
	}
	e.Exit = ExitFailed
	return Result{Data: jsonx.Obj("blockedBy", blockedBy)}, e
}

// learningsAndMarks reads the issue's comments once and splits the `learning`
// and `harvested` ones, keeping only authors the forge says can push.
func learningsAndMarks(be backlog.Backend, trust *worker.MarkerTrust, issue string) (learnings, marks []backlog.Comment, err error) {
	all, err := be.Comments(issue, "")
	if err != nil {
		return nil, nil, err
	}
	for _, cm := range all {
		if cm.Kind != "learning" && cm.Kind != "harvested" {
			continue
		}
		if ok, err := trust.Writer(cm.Who); err != nil {
			return nil, nil, err
		} else if !ok {
			continue
		}
		if cm.Kind == "learning" {
			learnings = append(learnings, cm)
		} else {
			marks = append(marks, cm)
		}
	}
	return learnings, marks, nil
}

type harvestRow struct {
	issue   string
	comment backlog.Comment
	done    bool
}

// markIDs flattens repeated and comma-separated --mark values into distinct ids.
func markIDs(vals []string) []string {
	var out []string
	seen := map[string]bool{}
	for _, v := range vals {
		for _, id := range markedIDs(v) {
			if !seen[id] {
				seen[id] = true
				out = append(out, id)
			}
		}
	}
	return out
}

// markedIDs is the comment ids a `harvested` comment names: one id (the
// single-mark form) or several separated by commas or whitespace.
func markedIDs(text string) []string {
	return strings.FieldsFunc(text, func(r rune) bool {
		return r == ',' || r == ' ' || r == '\t' || r == '\n' || r == '\r'
	})
}

// markBatch collects what a mark run did across issues.
type markBatch struct {
	marked  []harvestRow
	already []string
	// alreadyIssue is the issue of the last already-harvested id seen.
	alreadyIssue string
	found        map[string]bool
}

// markIssue marks the wanted learnings of one issue (all unharvested ones
// under markAll) with a single `harvested` comment listing every id.
func (b *markBatch) markIssue(be backlog.Backend, here []harvestRow, ids []string, markAll bool) error {
	if b.found == nil {
		b.found = map[string]bool{}
	}
	want := map[string]bool{}
	for _, id := range ids {
		want[id] = true
	}
	var todo []harvestRow
	for _, r := range here {
		if !markAll && !want[r.comment.ID] {
			continue
		}
		b.found[r.comment.ID] = true
		if r.done {
			if markAll {
				// --mark-all covers only what the plain listing shows.
				continue
			}
			b.already = append(b.already, r.comment.ID)
			b.alreadyIssue = r.issue
			continue
		}
		todo = append(todo, r)
	}
	if len(todo) == 0 {
		return nil
	}
	var names []string
	for _, r := range todo {
		names = append(names, r.comment.ID)
	}
	if _, err := be.AddComment(todo[0].issue, "harvested", strings.Join(names, ",")); err != nil {
		return err
	}
	b.marked = append(b.marked, todo...)
	return nil
}

func (b *markBatch) foundAll(ids []string) bool {
	for _, id := range ids {
		if !b.found[id] {
			return false
		}
	}
	return true
}

// result reports the run. An id no merged issue holds is a failure (exit 3)
// after the others are marked; an already-harvested id is skipped, not a failure,
// so a repeated single --mark stays idempotent.
func (b *markBatch) result(ids []string) (Result, error) {
	var marked, already, missing []any
	var lines []string
	for _, r := range b.marked {
		marked = append(marked, jsonx.Obj("issue", r.issue, "commentId", r.comment.ID))
		lines = append(lines, fmt.Sprintf("marked comment %s on #%s harvested", r.comment.ID, r.issue))
	}
	for _, id := range b.already {
		already = append(already, id)
		lines = append(lines, fmt.Sprintf("skipped comment %s: already harvested", id))
	}
	var missingIDs []string
	for _, id := range ids {
		if !b.found[id] {
			missing = append(missing, id)
			missingIDs = append(missingIDs, id)
		}
	}
	if len(ids) == 1 && b.found[ids[0]] {
		// AC-5: one id keeps the single-mark answer.
		issue := ""
		if len(b.marked) > 0 {
			issue = b.marked[0].issue
		} else {
			issue = b.alreadyIssue
		}
		return Result{Data: jsonx.Obj("issue", issue, "commentId", ids[0], "changed", len(b.marked) > 0), Text: fmt.Sprintf("marked comment %s on #%s harvested", ids[0], issue)}, nil
	}
	data := jsonx.Obj("changed", len(b.marked) > 0, "marked", marked, "alreadyHarvested", already, "unknown", missing)
	if len(missingIDs) > 0 {
		e := Resolution("no learning comment %s on an issue merged in this round", strings.Join(missingIDs, ", "))
		e.KeepData = true
		return Result{Data: data, Text: strings.Join(lines, "\n")}, e
	}
	text := strings.Join(lines, "\n")
	if text == "" {
		text = "no unharvested learnings to mark"
	}
	return Result{Data: data, Text: text}, nil
}

// mergedIssues is the distinct issues the round's ledger records as merged,
// in merge order.
func mergedIssues(entries []ledger.Entry, round int) []string {
	var out []string
	seen := map[string]bool{}
	for _, e := range entries {
		id := worker.NormID(e.Issue)
		if e.Kind != ledger.KindMerge || e.Round != round || id == "" || seen[id] {
			continue
		}
		seen[id] = true
		out = append(out, id)
	}
	return out
}

// currentRound is the round worker.CurrentRound names from the lease, the
// registry and the ledger, including supplied rounds identified in damaged events.
// The registry outranks the ledger on purpose (#3593): a round that was started
// but has no ledger rows yet, or a registry that moved past the ledger, is still
// the round the maintainer is in, so summary and harvest target it instead of
// falling back to the last round that happens to have rows.
func currentRound(c *Ctx, root string, entries []ledger.Entry, knownRounds ...int) int {
	var src worker.RoundSources
	src.Registry, src.HasRegistry = worker.LoadRegistryTolerant(root).Round()
	for _, e := range entries {
		src.LedgerRound = max(src.LedgerRound, e.Round)
	}
	for _, round := range knownRounds {
		src.LedgerRound = max(src.LedgerRound, round)
	}
	if l, st, err := c.deps().baseRoundEnv().ReadLease(c.Context(), root); err == nil {
		src.Lease, src.LeaseState = l, st
	}
	return worker.CurrentRound(src)
}
