// Package limits is the logic behind `rota limit watch` (D3, #67): a loop that
// keeps a round from stalling on a 5-hour or weekly usage limit. It notices
// the limit in the orchestrator's or a worker's pane, then either sleeps until
// the reset and types a resume prompt, or moves a worker's issue to an idle
// slot on another account. Every transition is recorded in the top-level
// `limits` list of .rota/workers.json, under the registry lock.
//
// Everything outside its own memory is injected (clock, panes, the account
// meter, transfer, send, escalation, notification), so tests need no real
// herdr, tmux, forge or Claude.
package limits

import (
	"strconv"
	"strings"
	"time"

	"github.com/l4ci/rota/internal/stamp"
	"github.com/l4ci/rota/internal/usagelimit"
	"github.com/l4ci/rota/internal/worker"
)

// Entry statuses.
const (
	StatusWaiting  = "waiting"
	StatusResumed  = "resumed"
	StatusSwitched = "switched"
	StatusFailed   = "failed"
)

// Actions.
const (
	ActionSleep  = "sleep"
	ActionSwitch = "switch"
	// ActionRestart is a same-account restart of the orchestrator after a
	// usage handoff that found no account to move to (D4).
	ActionRestart = "restart"
)

// Sources of the reset time.
const (
	SourceData = "data"
	SourceText = "text"
)

// Windows.
const (
	WindowFiveHour = usagelimit.WindowFiveHour
	WindowSevenDay = usagelimit.WindowSevenDay
	WindowUnknown  = "unknown"
)

// Orchestrator is the session name of the orchestrator's own pane; a worker's
// session is its slot name.
const Orchestrator = "orchestrator"

// Time renders t as a registry stamp (stamp.Format).
func Time(t time.Time) string { return stamp.Format(t) }

// Load reads the limits list; a missing or malformed list reads as empty. It
// tolerates a corrupt registry: it feeds display and the tick's passive reads,
// and the verbs that write the list refuse a corrupt registry themselves.
func Load(root string) []Entry { return FromRegistry(worker.LoadRegistryTolerant(root)) }

// LoadStrict reads the limits list for a caller that acts on it: a missing
// registry is an empty list, an unreadable one an error.
func LoadStrict(root string) ([]Entry, error) {
	reg, err := worker.LoadRegistry(root)
	if err != nil {
		return nil, err
	}
	return FromRegistry(reg), nil
}

// Waiting are the entries still waiting, in list order.
func Waiting(list []Entry) []Entry {
	var out []Entry
	for _, e := range list {
		if e.Status == StatusWaiting {
			out = append(out, e)
		}
	}
	return out
}

// NextID is l<N>, N one more than the highest in the list.
func NextID(list []Entry) string {
	highest := 0
	for _, e := range list {
		if n, err := strconv.Atoi(strings.TrimPrefix(e.ID, "l")); err == nil && n > highest {
			highest = n
		}
	}
	return "l" + strconv.Itoa(highest+1)
}

// Append adds the entry under the registry lock, numbering it from the list
// as it is at that moment, and returns it with its id.
func Append(root string, e Entry) (Entry, error) {
	err := Section.Update(root, func(list []Entry) []Entry {
		e.ID = NextID(list)
		return append(list, e)
	})
	return e, err
}

// Save rewrites the entry with the same id under the registry lock.
func Save(root string, e Entry) error {
	return Section.Update(root, func(list []Entry) []Entry {
		for i := range list {
			if list[i].ID == e.ID {
				list[i] = e
			}
		}
		return list
	})
}

// UsageDecision is the orchestrator's usage handoff outcome as keepalive
// reports it: what it did (ActionSwitch or ActionRestart) and the handoff
// marker's facts.
type UsageDecision struct {
	Action     string
	Window     string
	DetectedAt string
	ResetsAt   string
	From       string
	Note       string
}

// RecordUsage writes a usage decision to the limits log: a switch is
// StatusSwitched, a same-account restart StatusResumed. It returns the stored
// entry with its id.
func RecordUsage(root string, now time.Time, d UsageDecision) (Entry, error) {
	status := StatusSwitched
	if d.Action == ActionRestart {
		status = StatusResumed
	}
	return Append(root, Entry{
		Session: Orchestrator, Window: d.Window, Source: SourceData,
		DetectedAt: d.DetectedAt, ResetsAt: d.ResetsAt, Action: d.Action,
		Account: d.From, Status: status, ResolvedAt: Time(now), Note: d.Note,
	})
}
