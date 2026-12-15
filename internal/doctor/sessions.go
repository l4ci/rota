package doctor

import (
	"fmt"
	"strings"
	"time"

	"github.com/l4ci/rota/internal/harness"
	"github.com/l4ci/rota/internal/host"
	"github.com/l4ci/rota/internal/worker"
)

// SessionSlot is a slot worktree and its recorded session in the current roster.
type SessionSlot struct {
	Name, Worktree, Handle string
	InRound                bool
}

// SessionState is a read-only observation of the round and its host agents.
type SessionState struct {
	Running bool
	Host    host.Kind
	Slots   []SessionSlot
	Agents  []host.Agent
}

func (d *runner) agentSessions() []Check {
	if d.in.AgentSessions == nil {
		return nil
	}
	state, err := d.in.AgentSessions(d.ctx)
	unknown := func(why string) []Check {
		return []Check{unobserved("agent sessions", "cannot prove live slot sessions: "+why)}
	}
	if err != nil {
		return unknown(err.Error())
	}
	if len(state.Slots) == 0 {
		return nil
	}
	if d.in.ProcessUses == nil || d.in.ProcessAge == nil || d.in.Procs == nil {
		return unknown("process table unavailable")
	}
	rows, err := d.in.ProcessUses()
	if err != nil {
		return unknown(err.Error())
	}
	parents := make(map[int]int, len(rows))
	for _, p := range rows {
		parents[p.PID] = p.PPID
	}
	type sessionProcess struct {
		pid     int
		cwd     string
		age     time.Duration
		known   bool
		session bool
	}
	var processes []sessionProcess
	unreadable := false
	for _, p := range rows {
		session := harness.IsSessionProcess(p.Comm, p.Exe, p.Argv0)
		// A failed identity join leaves the path row useful but cannot prove
		// that a process in a slot is not a session, even if the host misses it.
		if !session && p.Comm != "" {
			continue
		}
		state, stateOK := d.in.Procs.State(p.PID)
		if stateOK && strings.HasPrefix(state, "Z") {
			continue
		}
		cwd := d.in.Procs.Cwd(p.PID)
		if cwd == "" {
			unreadable = true
			continue
		}
		var age time.Duration
		known := false
		if session && p.Comm != "" {
			age, known = d.in.ProcessAge(p.Start)
		}
		processes = append(processes, sessionProcess{
			pid: p.PID, cwd: cwd, age: age,
			known: known && stateOK && state != "", session: session && p.Comm != "",
		})
	}
	var checks []Check
	for _, slot := range state.Slots {
		var agents []host.Agent
		for _, a := range state.Agents {
			// Reap's ownership.agentIn uses this same physical cwd matcher.
			if worker.PathContains(slot.Worktree, a.Cwd) {
				agents = append(agents, a)
			}
		}
		var slotProcesses []sessionProcess
		sessions := map[int]bool{}
		for _, p := range processes {
			if worker.PathContains(slot.Worktree, p.cwd) {
				slotProcesses = append(slotProcesses, p)
				if p.session {
					sessions[p.pid] = true
				}
			}
		}
		var ages []time.Duration
		unknownEvidence := false
		for _, p := range slotProcesses {
			if p.session {
				// A wrapper and its native child are one session. Only the
				// topmost session process in this worktree contributes an age.
				nested, cyclic := sessionAncestor(p.pid, parents, sessions)
				unknownEvidence = unknownEvidence || cyclic
				if nested && !cyclic {
					continue
				}
			}
			ages = append(ages, p.age)
			unknownEvidence = unknownEvidence || !p.known
		}
		if len(agents) == 0 && len(ages) == 0 {
			continue
		}
		// Cwd proves ownership, not which of several co-located sessions owns
		// a process. Do not invent an age or bless ambiguous live handles.
		if unknownEvidence || len(agents) != 1 || len(ages) != 1 || agents[0].Handle() == "" || agents[0].Status.State == host.StatusUnverifiable {
			checks = append(checks, unobserved("agent sessions", "slot "+slot.Name+": cannot associate a live agent process and age with a unique host session"))
			continue
		}
		a := agents[0]
		if state.Running && slot.InRound && slot.Handle != "" && slot.Handle == a.Handle() {
			continue
		}
		checks = append(checks, Check{Name: "agent sessions", Status: Warn,
			Detail: fmt.Sprintf("slot %s: live agent session %s, age %s, outside the running round's recorded sessions", slot.Name, a.Handle(), ages[0]),
			Hint:   fmt.Sprintf("open session %s in %s and exit the agent, or close that terminal", a.Handle(), state.Host)})
	}
	if unreadable {
		checks = append(checks, unknown("a possible agent process working directory is unreadable")...)
	}
	return checks
}

// sessionAncestor follows only the shared table's PPIDs. Missing ancestors
// end the observed tree; a cycle cannot establish a topmost session.
func sessionAncestor(pid int, parents map[int]int, sessions map[int]bool) (found, cyclic bool) {
	seen := map[int]bool{pid: true}
	for parent := parents[pid]; parent > 0; parent = parents[parent] {
		if seen[parent] {
			return found, true
		}
		seen[parent] = true
		found = found || sessions[parent]
	}
	return found, false
}
