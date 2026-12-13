package host

// processIdentity records an incarnation, not ownership of a numeric PID.
// An unknown start (at observation or at cleanup) stays fail-closed while alive.
type processIdentity struct {
	PID   int    `json:"pid"`
	Start uint64 `json:"start,omitempty"`
}

type processEvidence []processIdentity

func (p processIdentity) survives(d Deps) bool {
	if !d.Alive(p.PID) {
		return false
	}
	cur, ok := d.Start(p.PID)
	return p.Start == 0 || !ok || cur == p.Start
}

func observeProcesses(d Deps, pids []int) processEvidence {
	seen := map[int]bool{}
	var out processEvidence
	for _, pid := range pids {
		if pid <= 0 || seen[pid] {
			continue
		}
		seen[pid] = true
		start, ok := d.Start(pid)
		if !ok {
			start = 0
		}
		out = append(out, processIdentity{PID: pid, Start: start})
	}
	return out
}

// retain accepts fresh observations only from an independently trusted tree.
// Dead/reused incarnations disappear; fresh readable starts upgrade unknowns.
func (ev processEvidence) retain(d Deps, observed []int) processEvidence {
	now := observeProcesses(d, observed)
	fresh := map[int]processIdentity{}
	for _, p := range now {
		fresh[p.PID] = p
	}
	out := processEvidence{}
	for _, p := range ev {
		if n, ok := fresh[p.PID]; (ok && n.Start > 0 && n.Start != p.Start) || !p.survives(d) {
			continue
		}
		out = append(out, p)
	}
	for _, n := range now {
		dup := false
		for _, p := range out {
			dup = dup || p == n || (p.PID == n.PID && n.Start == 0)
		}
		if !dup {
			out = append(out, n)
		}
	}
	return out
}

// refresh discovers children of retained processes only with a readable,
// matching incarnation. Unknown identity can block cleanup but cannot grant
// ownership of a current stranger's descendants or acquire its start time.
func (ev processEvidence) refresh(d Deps) (processEvidence, error) {
	var observed []int
	for _, p := range ev {
		if p.Start == 0 || !d.Alive(p.PID) {
			continue
		}
		if cur, ok := d.Start(p.PID); ok && cur == p.Start {
			tree, err := d.processTree(p.PID)
			if err != nil {
				return nil, err
			}
			observed = append(observed, tree...)
		}
	}
	return ev.retain(d, observed), nil
}

// unknownProcesses preserves legacy Orca's conservative blocker semantics,
// without assigning the bare numbers a current process's identity.
func unknownProcesses(pids []int) processEvidence {
	out := make(processEvidence, 0, len(pids))
	for _, pid := range pids {
		out = append(out, processIdentity{PID: pid})
	}
	return out
}
