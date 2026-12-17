package round

import (
	"context"
	"fmt"

	"github.com/l4ci/rota/internal/backlog"
	"github.com/l4ci/rota/internal/tracker"
)

// deferredCheck names the deferred-PR hold in assign's check list.
const deferredCheck = "deferred finding"

// The holds keep an otherwise ready item back: a label a person or triage put
// on it, or the open PR a deferred finding was filed from. This is the one
// spelling of them; candidates and assign both read it.

// hold is one hold on an item, as the failed check that reports it.
type hold struct {
	Check
	hides bool // candidates leave the item out rather than list it as not ready
	pr    int  // the open source PR of a deferred finding, 0 for a label hold
}

// holds is the open issues each label hold keeps back, listed once.
type holds struct {
	needsHuman, onHold         string // the configured labels
	handed, waiting, needsInfo map[tracker.IssueKey]bool
}

func (e Env) readHolds(ctx context.Context, be backlog.Backend) (h holds, err error) {
	h.needsHuman, h.onHold = e.NeedsHuman, e.OnHold
	if h.handed, err = e.handedToHuman(ctx, be); err != nil {
		return h, err
	}
	if h.waiting, err = e.labelled(ctx, be, e.OnHold); err != nil {
		return h, err
	}
	h.needsInfo, err = e.labelled(ctx, be, NeedsInfoLabel)
	return h, err
}

// of is every hold on it; open is the numbers of the open PRs.
func (h holds) of(be backlog.Backend, it backlog.Item, open map[int]bool) []hold {
	var out []hold
	key := it.IssueKey()
	if h.handed[key] {
		out = append(out, hold{hides: true, Check: Check{Name: h.needsHuman, Detail: []string{
			fmt.Sprintf("handed to the human: rota round transfer %s --to <slot> takes it back, or a person removes %s", it.ID, h.needsHuman)}}})
	}
	if h.waiting[key] {
		out = append(out, hold{hides: true, Check: Check{Name: h.onHold, Detail: []string{"on hold: a person must remove " + h.onHold + " before work starts"}}})
	}
	if h.needsInfo[key] {
		out = append(out, hold{Check: Check{Name: NeedsInfoLabel, Detail: []string{"labelled " + NeedsInfoLabel + ": triage found it unclear, so it waits for the reporter"}}})
	}
	switch n, err := deferredDependency(be, it, open); {
	case err != nil:
		out = append(out, hold{Check: Check{Name: deferredCheck, Detail: []string{fmt.Sprintf("cannot read the issue to tell whether it waits on an open PR: %v", err)}}})
	case n != 0:
		out = append(out, hold{pr: n, Check: Check{Name: deferredCheck, Detail: []string{dependsOnPRText(n)}}})
	}
	return out
}

// carriesNeedsHuman says whether it carries the needs-human label on a round
// with an issue tracker: a slot that takes it clears the label (#4528).
func (e Env) carriesNeedsHuman(be backlog.Backend, it backlog.Item) bool {
	return e.NeedsHuman != "" && e.forgeOn(be) && it.HasLabel(e.NeedsHuman)
}

// overridable says whether --accept-needs-human releases the hold named
// check: every hold but on-hold, which only a person lifts.
func (e Env) overridable(check string) bool {
	return check == e.NeedsHuman || check == NeedsInfoLabel || check == deferredCheck
}

// overrideHint is what a refusal adds when the flag would lift the holds r
// failed on, "" when it failed on none of them or is also on hold.
func (e Env) overrideHint(r Readiness) string {
	hint := ""
	for _, c := range r.Checks {
		switch {
		case c.OK:
		case c.Name == e.OnHold:
			return ""
		case e.overridable(c.Name):
			hint = "; --accept-needs-human assigns it anyway"
		}
	}
	return hint
}

// dependsOnPRText is how candidates and assign word the deferred-PR hold.
func dependsOnPRText(n int) string { return fmt.Sprintf("depends on PR #%d", n) }

func openNumbers(prs []tracker.PR) map[int]bool {
	out := map[int]bool{}
	for _, p := range prs {
		out[p.Number] = true
	}
	return out
}
