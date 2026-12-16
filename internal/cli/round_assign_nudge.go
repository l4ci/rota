package cli

import (
	"fmt"

	"github.com/l4ci/rota/internal/jsonx"
	"github.com/l4ci/rota/internal/round"
	"github.com/l4ci/rota/internal/roundcfg"
	"github.com/l4ci/rota/internal/worker"
)

// assignNudge is the next assignable candidate, printed when a done slot with
// a PR returns while candidates are left: #29 frees the slot the moment its PR
// is open, so the orchestrator assigns it before it gates that PR.
type assignNudge struct {
	Slot, ID, Title string
}

// Command is the assignment to run.
func (n assignNudge) Command() string { return "rota round assign " + n.ID }

// First names the slot explicitly: a gate/train wake may have no returning slot.
func (n assignNudge) First() string {
	return "assign first: " + n.Command() + " --agent " + n.Slot
}

// Text is the nudge line `round wait` and `round watch` print.
func (n assignNudge) Text() string {
	return fmt.Sprintf("nudge\tassign\tassign before you gate: %s is done, next candidate %s %s\t%s",
		n.Slot, n.ID, n.Title, n.Command())
}

func (n assignNudge) data() *jsonx.Object {
	o := jsonx.NewObject()
	o.Set("slot", n.Slot)
	o.Set("issue", n.ID)
	o.Set("title", n.Title)
	o.Set("command", n.Command())
	return o
}

// nextReady is the first candidate that is ready to assign, in backlog order.
func nextReady(cs []round.Candidate) (round.Candidate, bool) {
	for _, c := range cs {
		if c.Ready() {
			return c, true
		}
	}
	return round.Candidate{}, false
}

// assignNudgeFor is the nudge for a returned slot: nil unless the slot is done
// with a PR and a candidate is ready. Tolerant like the train nudge: advice
// never fails the wait, so an unreadable config or backlog reads as no candidate.
func assignNudgeFor(c *Ctx, root, slot string) *assignNudge {
	s := worker.LoadRegistryTolerant(root).Slot(slot)
	if s == nil || s.PR() == "" || !worker.IsDone(s.State()) {
		return nil
	}
	set, ok := c.deps().tolerantRoundSettings(root)
	if !ok {
		return nil
	}
	return readyNudge(c, root, roundEnv(c, c.Context(), root), set, slot)
}

// freeSlotAssignment is advisory: unreadable settings, candidates or registry
// suppress the suggestion and never change a gate's verdict.
func freeSlotAssignment(c *Ctx, root string) *assignNudge {
	set, ok := c.deps().tolerantRoundSettings(root)
	if !ok {
		return nil
	}
	reg := worker.LoadRegistryTolerant(root)
	if len(reg.Slots()) == 0 {
		return nil
	}
	env := accountedRoundEnv(c, c.Context(), root)
	// Avoid reading the tracker when every slot is busy.
	slot, ok, warns := env.FreeSlot(c.Context(), root, reg, set)
	for _, w := range warns {
		c.Warn("%s", w)
	}
	if !ok {
		return nil
	}
	return readyNudge(c, root, env, set, slot)
}

// readyNudge is the shared tail of both nudge builders: it opens the backlog,
// lists the round candidates and names the first ready one for slot. Silent
// (nil) on any error or when no candidate is ready.
func readyNudge(c *Ctx, root string, env round.Env, set roundcfg.Settings, slot string) *assignNudge {
	be, err := openBacklog(c, root, false, "")
	if err != nil {
		return nil
	}
	cands, err := env.RoundCandidates(c.Context(), root, be, set, "")
	if err != nil {
		return nil
	}
	cd, ok := nextReady(cands)
	if !ok {
		return nil
	}
	return &assignNudge{Slot: slot, ID: cd.ID, Title: cd.Title}
}

func warnAssignFirst(c *Ctx, root string) {
	if n := freeSlotAssignment(c, root); n != nil {
		c.Warn("%s; slot %s can take ready candidate %s before the gate or train holds the land lock", n.First(), n.Slot, n.ID)
	}
}
