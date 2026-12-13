package hook

import "time"

// Action selects the session rule to apply after the CLI has resolved identity
// and the configured context guard mode.
type Action int

const (
	StopHandoff Action = iota
	GuardStop
	GuardPrompt
)

// SessionIn holds the resolved inputs for a session hook. Now is read after
// loading state, just as it is for the statusline-backed rules.
type SessionIn struct {
	Action                            Action
	CommonDir, SessionID, HandoffPath string
	Settings                          Settings
	Stop                              StopIn
	Now                               func() time.Time
}

// SessionDecision includes the stop result or the prompt's warning line.
type SessionDecision struct {
	StopDecision
	Line string
}

// ApplySession decides and persists under the session lock, merging only the
// rule's owned fields. An empty HandoffPath means the session has nowhere to
// file a note, so no rule asks for one: all
// actions pass and leave the state untouched. That case, like an invalid,
// missing or unreadable session, fails open (ok is false); a write failure does not suppress a decision.
func ApplySession(in SessionIn) (d SessionDecision, ok bool) {
	if in.HandoffPath == "" || in.Action < StopHandoff || in.Action > GuardPrompt {
		return d, false
	}
	path, err := StatePath(in.CommonDir, in.SessionID)
	if err != nil {
		return d, false
	}
	// Retain a readable snapshot for fail-open decisions if locking fails.
	// Successful transactions decide from the state reloaded under the lock.
	st, found, err := ReadState(path)
	if err != nil || !found {
		return d, false
	}
	now := in.Now()
	decide := func(cur State) State {
		switch in.Action {
		case StopHandoff:
			d.StopDecision = DecideStop(in.Stop, cur, in.Settings, StatHandoff(in.HandoffPath), in.HandoffPath, now)
			return mergeStop(cur, d.State)
		case GuardStop:
			d.StopDecision = DecideGuardStop(cur, in.Settings, StatHandoff(in.HandoffPath), now)
			return mergeGuardStop(cur, d.State)
		case GuardPrompt:
			p := DecideGuardPrompt(cur, in.Settings, now)
			d.State, d.Persist, d.Line = p.State, p.Persist, p.Line
			return mergeGuardWarned(cur, d.State)
		}
		return cur
	}
	err = updateState(path, func(cur State, found bool) (State, bool) {
		if !found {
			return cur, false
		}
		ok = true
		next := decide(cur)
		return next, d.Persist
	})
	if err != nil && !ok {
		// A lock failure keeps the old fail-open policy: return a decision
		// from the readable snapshot even when its claim cannot be saved.
		ok = true
		decide(st)
	}
	return d, ok
}
