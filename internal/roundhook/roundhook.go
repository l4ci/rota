// Package roundhook is the orchestrator-facing view of a round that the Stop
// and prompt hooks read: the prompt line, the exit digest and the Stop
// block. The watcher loop lives in roundwatch and its marker beside the lease; this package
// reads that marker (roundlease.Armed) and the registry, nothing else of the
// loop.
package roundhook

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/l4ci/rota/internal/escalation"
	"github.com/l4ci/rota/internal/landfreeze"
	"github.com/l4ci/rota/internal/rotastate"
	"github.com/l4ci/rota/internal/roundlease"
	"github.com/l4ci/rota/internal/worker"
)

// PromptIn names the orchestrator's round for its prompt hook.
type PromptIn struct {
	Root, CommonDir string
	Round           int
	// DefaultHeartbeat is the wait-line interval when no armed watch records one.
	DefaultHeartbeat time.Duration
	// WaitLine is the maintainer-wait snapshot line for that interval, "" when
	// absent or stale. Nil means none.
	WaitLine func(interval time.Duration) string
}

// Prompt is the prompt hook's whole decision: the line to print, or false for
// silence. A landing freeze or a maintainer wait line always speaks; otherwise
// only a round that wants a watch does. The registry and the freeze are read
// once each.
func Prompt(we worker.Env, env roundlease.Env, in PromptIn) (string, bool) {
	we = we.WithDefaults()
	marker, armed := roundlease.Armed(env, in.CommonDir)
	interval := in.DefaultHeartbeat
	if armed && marker.Heartbeat > 0 {
		interval = time.Duration(marker.Heartbeat) * time.Second
	}
	wait := ""
	if in.WaitLine != nil {
		wait = in.WaitLine(interval)
	}
	reg := we.Registry(in.Root)
	v := viewOf(reg)
	ask, _ := v.watchWanted(reg)
	freeze := freezeLine(we, in.Root)
	if freeze == "" && wait == "" && !ask {
		return "", false
	}
	line := roundState(freeze, v, in.Round)
	switch {
	case armed:
		line += ". Watch armed."
	case ask:
		line += ". NO WATCH ARMED: run `rota round watch` in the background now."
	}
	if wait != "" {
		line += " " + wait + "."
	}
	return line, true
}

// ExitDigest describes the round as its watch returns and must be re-armed.
func ExitDigest(we worker.Env, root string, round int) string {
	we = we.WithDefaults()
	// Tolerant: a hook digest cannot refuse; a corrupt registry reads as no slots.
	v := viewOf(we.Registry(root))
	return roundState(freezeLine(we, root), v, round) + ". Watch exiting; re-arm `rota round watch`."
}

// freezeLine is the landing freeze as the digest shows it, "" when nothing
// freezes. An unreadable freeze must not look like a clear one; outside a repo
// there is none.
func freezeLine(we worker.Env, root string) string {
	frozen, err := landfreeze.Load(we.Ctx, we.Git, root)
	switch {
	case errors.Is(err, rotastate.ErrNotRepo):
		return ""
	case err != nil:
		return landfreeze.UnreadableLine(err)
	case frozen != nil && frozen.Active:
		return frozen.Line()
	}
	return ""
}

// activeSlot is a slot the round is still waiting on.
type activeSlot struct {
	slot  *worker.Slot
	state string
	// wake: the slot needs the orchestrator (a done slot whose PR is not merged).
	wake bool
}

// roundView is the one walk over the registry that the digest and the Stop
// hook both read: the slots that are not idle and the escalations still open.
type roundView struct {
	active []activeSlot
	open   int
}

func viewOf(reg worker.Registry) roundView {
	var v roundView
	for _, s := range reg.Slots() {
		st := strings.ToLower(s.State())
		if worker.IsIdle(st) {
			continue
		}
		v.active = append(v.active, activeSlot{slot: s, state: st, wake: worker.NeedsWake(st) && !s.PRMerged()})
	}
	v.open = len(escalation.Open(escalation.FromRegistry(reg)))
	return v
}

// watchWanted is the one watch rule of the Stop and prompt hooks: a round with
// something to wait on, and not on the solo host, which has no panes to watch
// (`rota round watch` refuses it). attn names the slots already waiting.
func (v roundView) watchWanted(reg worker.Registry) (bool, []string) {
	if worker.IsSoloHost(reg.Host()) {
		return false, nil
	}
	return v.needsWatch()
}

// needsWatch: anything a watch would wake the orchestrator for, and the slots
// already waiting on it.
func (v roundView) needsWatch() (bool, []string) {
	var attn []string
	for _, a := range v.active {
		if a.wake {
			attn = append(attn, a.slot.Name()+" "+a.state)
		}
	}
	return len(v.active) > 0 || v.open > 0, attn
}

func roundState(freeze string, v roundView, round int) string {
	var parts []string
	if freeze != "" {
		parts = append(parts, freeze)
	}
	for _, a := range v.active {
		s, st := a.slot, a.state
		p := s.Name() + " " + st
		if lv := worker.JudgeLiveness(worker.LivenessEvidence{State: st, Reason: s.Reason()}); lv.State == worker.LivenessUnverifiable && s.Reason() != "" {
			p += ":" + s.Reason()
		}
		is := s.Issue()
		if is == "" {
			is = s.HeldID()
		}
		if is != "" {
			p += " #" + strings.TrimPrefix(is, "#")
		}
		if pr := s.PR(); pr != "" {
			p += " " + pr
		}
		if a.wake {
			p += " (needs you)"
		}
		parts = append(parts, p)
	}
	if v.open > 0 {
		parts = append(parts, fmt.Sprintf("%d escalation(s) pending", v.open))
	}
	line := "rota round"
	if round > 0 {
		line += fmt.Sprintf(" %d", round)
	}
	if len(parts) == 0 {
		line += ": no active slots"
	} else {
		line += ": " + strings.Join(parts, "; ")
	}
	return line
}

// StopBlock refuses an idle orchestrator with active workers and no live
// watch: nothing would wake it when a worker finishes. The caller has
// established that this is the orchestrator and that this is the first stop in
// the turn, so a refused watch cannot loop.
func StopBlock(we worker.Env, env roundlease.Env, root, commonDir string) (reason string, block bool) {
	reg := we.WithDefaults().Registry(root)
	need, attn := viewOf(reg).watchWanted(reg)
	if !need {
		return "", false
	}
	if _, armed := roundlease.Armed(env, commonDir); armed {
		return "", false
	}
	reason = "No `rota round watch` is running, and workers are active: nothing would wake you when one finishes. " +
		"Start `rota round watch` as a background command now (one at a time; it exits with JSON when a slot, PR or escalation changes, or at its heartbeat), then stop."
	if len(attn) > 0 {
		reason += " Waiting on you already: " + strings.Join(attn, ", ") + "."
	}
	return reason, true
}
