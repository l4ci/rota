package hook

import (
	"fmt"
	"github.com/l4ci/rota/internal/keepstate"
	"strings"
	"time"

	"github.com/l4ci/rota/internal/stamp"
)

// StopIn is the Stop payload's relevant fields.
type StopIn struct {
	StopHookActive bool
	// Supervised is whether a live `rota keepalive run` would restart the
	// orchestrator (D4); without one a usage block would strand it.
	Supervised bool
	// HoldUntil is the end of the supervisor's switch hold, zero for none.
	HoldUntil time.Time
	// AutoCompact is whether the harness compacts the session by itself, so a
	// context block need not send the maintainer to do it (AutoCompactOn).
	AutoCompact bool
}

// StopDecision is what the Stop hook does. Block false means print nothing.
type StopDecision struct {
	Block   bool
	Reason  string
	State   State // the state to persist; Persist says whether it changed
	Persist bool
}

// DecideStop applies the contract's Stop rules to an orchestrator session's
// state. The caller has already established that the session is the
// orchestrator and found a readable state file (st). handoffPath only
// appears in the block reason.
func DecideStop(in StopIn, st State, set Settings, ho keepstate.Handoff, handoffPath string, now time.Time) StopDecision {
	d := StopDecision{State: st}
	if !freshReading(st, set, now) {
		return d // a stale reading is not acted on
	}
	if st.ContextPct != nil && *st.ContextPct < float64(set.Threshold) && st.OrchestratorHandoff != (HandoffState{}) {
		d.State.OrchestratorHandoff = HandoffState{}
		d.Persist = true
	}
	ctxTrip := set.ContextGuard != "off" && st.ContextPct != nil && *st.ContextPct >= float64(set.Threshold)
	var usage *keepstate.UsageHandoff
	if set.SwitchOnUsage && in.Supervised && !now.Before(in.HoldUntil) {
		if w, p, r, ok := UsageOf(st.RateLimits); ok && p >= float64(set.UsageThreshold) {
			usage = &keepstate.UsageHandoff{Window: w, UsedPct: p, ResetsAt: r, At: stamp.Format(now)}
		}
	}
	// A spent usage budget asks for nothing more, so the context rule decides.
	usageSpent := usage != nil && d.State.OrchestratorUsageHandoff.HandoffFailed
	if usageSpent {
		usage = nil
	}
	if !ctxTrip && usage == nil {
		return d
	}
	contextOnly := usage == nil
	budget := &d.State.OrchestratorHandoff
	if !contextOnly {
		budget = &d.State.OrchestratorUsageHandoff
	}
	if budget.HandoffFailed || (contextOnly && budget.HandoffWritten) {
		return d
	}
	rule := handoffRule{reentered: in.StopHookActive, countAll: contextOnly, requestedOnly: contextOnly}
	if !holdForHandoff(&d, budget, set, ho, now, rule) {
		if contextOnly && !budget.HandoffFailed {
			budget.HandoffWritten = true
			d.Persist = true
		}
		return d
	}
	if usage != nil {
		d.State.UsageHandoff = usage
		d.Reason = usageReason(*usage, set.UsageThreshold, handoffPath)
	} else {
		if !usageSpent { // still over the threshold: an exit must still switch accounts
			d.State.UsageHandoff = nil
		}
		d.Reason = blockReason(*st.ContextPct, set.Threshold, handoffPath, in.AutoCompact)
	}
	return d
}

// handoffRule is where the two Stop deciders differ in the shared block step.
type handoffRule struct {
	// reentered is a Stop re-entered after a block (stop_hook_active): a
	// handoff newer than the last block passes even once it has aged, and the
	// block is counted.
	reentered bool
	// countAll counts every block, so a first stop is held no more than a
	// re-entered one (the context guard).
	countAll bool
	// requestedOnly requires a request in this crossing, then accepts a
	// handoff written since that block even after its freshness window.
	requestedOnly bool
}

// holdForHandoff is the block rule both Stop deciders share, run once their
// own trip condition has fired. It passes when the handoff is written, latches
// HandoffFailed at the cap, and otherwise stamps the owned budget and returns
// true; the caller then sets Reason. d.Persist is set whenever d.State changed.
func holdForHandoff(d *StopDecision, budget *HandoffState, set Settings, ho keepstate.Handoff, now time.Time, r handoffRule) bool {
	var blockedAt time.Time
	if budget.BlockedAt != "" {
		blockedAt, _ = stamp.Parse(budget.BlockedAt)
	}
	if ho.Exists && (!r.requestedOnly || !blockedAt.IsZero()) {
		newer := !ho.ModTime.Before(blockedAt)
		fresh := ho.Fresh(time.Duration(set.HandoffMaxAge)*time.Second, now)
		if newer && (r.reentered || fresh || r.requestedOnly) {
			return false // the requested handoff is written
		}
	}
	if r.reentered || r.countAll {
		if budget.HandoffBlocks >= set.HandoffMaxBlks {
			budget.HandoffFailed = true
			d.Persist = true
			return false
		}
		budget.HandoffBlocks++
	}
	budget.BlockedAt = stamp.Format(now)
	d.Persist = true
	d.Block = true
	return true
}

// mergeStop carries only the orchestrator's counters and usage handoff.
func mergeStop(cur, decided State) State {
	cur.OrchestratorHandoff = decided.OrchestratorHandoff
	cur.OrchestratorUsageHandoff = decided.OrchestratorUsageHandoff
	cur.UsageHandoff = decided.UsageHandoff
	return cur
}

func blockReason(pct float64, threshold int, path string, autoCompact bool) string {
	closing := closeContext
	if autoCompact {
		closing = closeAutoCompact
	}
	return contextThresholdReason(pct, threshold) + handoffInstruction("the next orchestrator session", path, closing)
}

func contextThresholdReason(pct float64, threshold int) string {
	return fmt.Sprintf("Context is at %s%%, at or above the handoff threshold of %d%%. ",
		trimPct(pct), threshold)
}

// closeContext ends a context block: the process stays up, so the maintainer
// clears or compacts. closeAutoCompact replaces it when the harness compacts by
// itself, so the round goes on without the maintainer. closeUsage ends a usage
// block: only an exit lets the keepalive supervisor restart under another
// account.
const (
	closeContext     = "Ask the maintainer to /clear or /compact and then run /rota-orchestrate."
	closeAutoCompact = "Then go on with the round: Claude Code compacts this session by itself, so do not ask the maintainer to clear or compact it. After that compaction, read the handoff again, rename it to the same path with .consumed added, and continue as orchestrator."
	closeUsage       = "Then run /exit."
)

func handoffInstruction(recipient, path, closing string) string {
	return fmt.Sprintf("Write the handoff for %s to %s now: first line %q, "+
		"second line \"<!-- written <UTC timestamp, YYYY-MM-DDTHH:MM:SSZ> -->\", then the body from "+
		"references/handoff-template.md with a \"## Round state\" section (slots, who holds what, merges pending, escalations open). "+
		"Commit nothing you do not own. %s",
		recipient, path, HandoffMarker, closing)
}

func trimPct(p float64) string {
	s := fmt.Sprintf("%.1f", p)
	return strings.TrimSuffix(s, ".0")
}

// StopOutput is the JSON the hook prints for a block.
func StopOutput(reason string) map[string]string {
	return map[string]string{"decision": "block", "reason": reason}
}
