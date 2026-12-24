package roundtick

import (
	"os"
	"path/filepath"
	"sort"

	"github.com/l4ci/rota/internal/fsio"
	"github.com/l4ci/rota/internal/rotastate"
)

// StateFile is the autopilot's memory between ticks, next to the round lease.
const StateFile = "round-autopilot.json"

// State is what one tick hands the next: the merges held for a person, and the
// attention items already reported, so the watch wakes once per item. It
// belongs to one round; another round's state is discarded.
type State struct {
	Round int `json:"round"`
	// Stopped is set while the round winds down: no tick assigns or merges.
	Stopped bool `json:"stopped,omitempty"`
	// StoppedReason is StopVerifyFailed when a wind-down verify went red: the
	// stop then outlives that call, until a wind-down verifies green.
	StoppedReason string                `json:"stoppedReason,omitempty"`
	Held          map[string]string     `json:"held,omitempty"`
	Reported      []string              `json:"reported,omitempty"`
	FailedHeads   map[string]FailedHead `json:"failedHeads,omitempty"`
	// Filling stores base/count/maximum keys, never rendered elapsed time.
	Filling map[string]string `json:"filling,omitempty"`
}

func statePath(commonDir string) string { return rotastate.File(commonDir, StateFile) }

// LoadState reads the state; a missing or foreign-round file is the empty
// state. An unreadable file is an error, so a stored stop cannot fail open.
func LoadState(commonDir string, round int) (State, error) {
	s := State{Round: round}
	cur, found, err := fsio.ReadJSON[State](statePath(commonDir))
	if err != nil {
		return State{}, err
	}
	if !found || cur.Round != round {
		return s, nil
	}
	return cur, nil
}

// Apply loads the state into an env.
func (s State) Apply(e *Env) {
	e.Held = s.Held
	e.FailedHeads = s.FailedHeads
	e.Filling = s.Filling
	e.Reported = map[string]bool{}
	for _, k := range s.Reported {
		e.Reported[k] = true
	}
}

// update reads the state under its lock, applies fn and writes it back, so a
// tick saving its memory cannot undo a wind-down's stop.
func update(commonDir string, round int, fn func(*State)) error {
	p := statePath(commonDir)
	if err := os.MkdirAll(filepath.Dir(p), 0o777); err != nil {
		return err
	}
	return fsio.Locked(p, fsio.LockTimeout, func() error {
		s, err := LoadState(commonDir, round)
		if err != nil {
			return err
		}
		fn(&s)
		return fsio.WriteJSONAtomic(p, s)
	})
}

// SaveState writes what a tick leaves behind.
func SaveState(commonDir string, round int, r Result) error {
	return update(commonDir, round, func(s *State) { s.remember(r) })
}

func (s *State) remember(r Result) {
	s.Held, s.Reported = r.Held, nil
	s.FailedHeads = r.FailedHeads
	s.Filling = r.Filling
	for k := range r.Reported {
		s.Reported = append(s.Reported, k)
	}
	sort.Strings(s.Reported)
}

// saveIfCurrent is SaveState for a report that may outlive its round: it
// leaves a cleared state cleared and another round's state alone.
func saveIfCurrent(commonDir string, round int, r Result) error {
	p := statePath(commonDir)
	if _, err := os.Stat(p); os.IsNotExist(err) {
		return nil
	}
	return fsio.Locked(p, fsio.LockTimeout, func() error {
		cur, found, err := fsio.ReadJSON[State](p)
		if err != nil || !found || cur.Round != round {
			return err
		}
		cur.remember(r)
		return fsio.WriteJSONAtomic(p, cur)
	})
}

// SetStop stops or resumes the autopilot of a round: wind-down stops it before
// it re-verifies, keeps it stopped after a red verify (with the reason,
// StopVerifyFailed or empty), and otherwise restores or resumes it when the
// lease is kept. A resume passes no reason.
func SetStop(commonDir string, round int, stopped bool, reason string) error {
	if !stopped {
		reason = ""
	}
	return update(commonDir, round, func(s *State) { s.Stopped, s.StoppedReason = stopped, reason })
}

// ClearState removes the state when the round is over; a missing file is fine.
func ClearState(commonDir string) error {
	if err := os.Remove(statePath(commonDir)); err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}
