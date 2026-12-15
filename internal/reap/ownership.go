package reap

import (
	"os"
	"path/filepath"
	"strings"

	"github.com/l4ci/rota/internal/host"
	"github.com/l4ci/rota/internal/round"
	"github.com/l4ci/rota/internal/worker"
)

// ownership answers "does anything live own this?" for every kind reap
// removes. It is built once per Find or Apply from the round report and the
// checkouts, so a rule change lands here and not in each finder.
type ownership struct {
	base, wtDir string
	checkouts   []checkout
	agents      []host.Agent    // the host snapshot the report was built from
	registered  map[string]bool // row names with a slot
	holders     []worker.Holder // the worktree each registered slot holds
	rowAgent    map[string]bool // row names the report matched an agent to
	slotBranch  map[string]bool // branches registered rows name
	slotTab     map[string]bool // tab handles registered rows name
	agentTab    map[string]bool // tabs a host agent runs in
}

// newOwnership reads rep once. A nil report owns nothing by itself; the
// caller's host-availability check keeps that from failing open.
func newOwnership(rep *round.Report, base, wtDir string, checkouts []checkout) *ownership {
	o := &ownership{registered: map[string]bool{}, base: base, wtDir: wtDir, checkouts: checkouts,
		rowAgent: map[string]bool{}, slotBranch: map[string]bool{}, slotTab: map[string]bool{}, agentTab: map[string]bool{}}
	if rep == nil {
		return o
	}
	o.agents = rep.Agents
	for _, a := range rep.Agents {
		o.agentTab[a.Tab] = true
	}
	for _, r := range rep.Rows {
		if r.Agent != "" {
			o.rowAgent[r.Name] = true
		}
		if !r.Registered {
			continue
		}
		o.registered[r.Name] = true
		// A slot with no recorded checkout holds the pool's .worktrees/<name>.
		wt := r.Worktree
		if wt == "" {
			wt = filepath.Join(wtDir, r.Name)
		}
		o.holders = append(o.holders, worker.Holder{Name: r.Name, Worktree: wt})
		if r.Branch != "" {
			o.slotBranch[r.Branch] = true
		}
		if r.Tab != "" {
			o.slotTab[r.Tab] = true
		}
	}
	return o
}

func protectedBranch(b, base string) bool {
	return b == base || worker.IsPark(b)
}

// physical resolves symlinks, falling back to the cleaned path when p is gone.
func physical(p string) string {
	if real, err := filepath.EvalSymlinks(p); err == nil {
		return real
	}
	return filepath.Clean(p)
}

// agentIn: some host agent works inside dir.
func (o *ownership) agentIn(dir string) bool {
	for _, a := range o.agents {
		if worker.PathContains(dir, a.Cwd) {
			return true
		}
	}
	return false
}

// tabLive: an agent runs in the tab, or a registered slot names it.
func (o *ownership) tabLive(id string) bool { return o.agentTab[id] || o.slotTab[id] }

// slotHolds: a registered slot holds the worktree at path, by the rule ship's
// clearing shares (worker.HeldBy), or is named for its .worktrees/ directory
// whatever Worktree it recorded. Reap fails closed: either keeps it.
func (o *ownership) slotHolds(path string) bool {
	if worker.HeldBy(filepath.Dir(o.wtDir), o.holders, path) != "" {
		return true
	}
	return filepath.Dir(path) == o.wtDir && o.registered[filepath.Base(path)]
}

// Worktree: a checkout reap must never remove.
func (o *ownership) Worktree(c *checkout) bool {
	name := filepath.Base(c.path)
	return o.slotHolds(c.path) || c.isLocked || protectedBranch(c.branch, o.base) || o.agentIn(c.path) || o.rowAgent[name]
}

// checkoutHold says why the worktree kind would keep the checkout at root,
// "" when root is no listed direct child of .worktrees/ or nothing holds it.
// The process kind follows these holds so one checkout is kept or ended by one
// rule. A registered slot or a matched agent row holds it as well.
func (o *ownership) checkoutHold(root string) string {
	if filepath.Dir(root) != o.wtDir {
		return ""
	}
	for i := range o.checkouts {
		c := &o.checkouts[i]
		if c.path != root {
			continue
		}
		switch {
		case c.isLocked:
			return "checkout is locked"
		case protectedBranch(c.branch, o.base):
			return "checkout is on parked or base branch " + c.branch
		case o.slotHolds(c.path), o.rowAgent[filepath.Base(c.path)]:
			return "checkout is held by a registered slot"
		}
	}
	return ""
}

// Branch: a branch reap must never delete for liveness reasons.
func (o *ownership) Branch(b string) bool {
	return protectedBranch(b, o.base) || o.slotBranch[b]
}

// cwd: whether something working in cwd belongs to something reap must leave
// alone: a registered, parked, base-branch or live checkout, or anything
// outside .worktrees/ (another project's, or the main checkout's).
func (o *ownership) cwd(cwd string) bool {
	if !worker.PathContains(o.wtDir, cwd) {
		return true
	}
	rel, err := filepath.Rel(physical(o.wtDir), physical(cwd))
	if err != nil {
		return true
	}
	name := strings.Split(rel, string(os.PathSeparator))[0]
	if name == "." || name == "" {
		return true
	}
	for i := range o.checkouts {
		if c := &o.checkouts[i]; filepath.Base(c.path) == name && filepath.Dir(c.path) == o.wtDir {
			return o.Worktree(c)
		}
	}
	return o.slotHolds(filepath.Join(o.wtDir, name)) || o.agentIn(filepath.Join(o.wtDir, name))
}

// Tab: a tab reap must not close, including one it cannot prove agentless.
func (o *ownership) Tab(t host.Tab) bool {
	if !t.Agentless || o.tabLive(t.ID) || len(t.Cwds) == 0 {
		return true
	}
	for _, c := range t.Cwds {
		if o.cwd(c) {
			return true
		}
	}
	return false
}
