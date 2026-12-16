package reap

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/l4ci/rota/internal/harness"
	"github.com/l4ci/rota/internal/host"
	"github.com/l4ci/rota/internal/rotatree"
	"github.com/l4ci/rota/internal/worker"
)

// The process kind (#5462) lists a process a dead worker or gate run left
// running, and proves it rota's from the process table and rota-owned paths,
// never from its name. A process is a candidate only when all hold:
//
//  1. Its parent is gone: its ppid is 1, or the user's service manager
//     (`systemd` whose own parent is pid 1), the subreaper an orphan lands
//     under on a systemd host. Any other parent, a terminal host server
//     included, is alive.
//     Under the user's service manager the parent alone proves little: a
//     service the manager started has it as parent from birth. The cgroup
//     tells them apart. A process in a `.scope` unit is an orphan. One in a
//     `.service` unit is held, as a possible user service, unless that unit is
//     the terminal host's own (herdr-core.service, or the unit a tmux or
//     herdr server runs in), whose leftover children are orphans. A cgroup
//     that cannot be read is held. A ppid 1 orphan needs no such proof.
//  2. One of its paths lies in an owned root: a direct child of .worktrees/,
//     of the project temp root, or a leaked run dir in the system temp dir.
//  3. Neither it, an ancestor, nor a descendant is an agent session or a
//     terminal host server, by its name, executable path or argv[0], or has
//     a name that cannot be read (a name only ever shields).
//  4. It is not the running rota, an ancestor of it, or above it.
//
// It is held, listed and never signalled, while a host agent works in its
// root, its root is a checkout the worktree kind keeps (locked, parked, on the
// base branch or held by a registered slot), another live process outside the orphan trees of that root uses the
// root, or the root is a temp entry younger than LeftoverAge.

// processTermGrace is how long ending processes waits after SIGTERM before it
// proves the survivors again for SIGKILL, and processPoll how often it looks.
// Vars only for tests.
var (
	processTermGrace = 5 * time.Second
	processPoll      = 100 * time.Millisecond
)

// maxAncestry bounds a walk up the process tree; a longer one, or a cycle,
// leaves the process unproven.
const maxAncestry = 64

// procKey is one process: its pid and the start time it was read with.
type procKey struct {
	pid   int
	start uint64
}

// procScan is one judgement of the process table.
type procScan struct {
	cands []Candidate
	// trees maps a candidate's pid to it and its descendants, as read.
	trees map[int][]procKey
}

func (sc procScan) candidate(pid int) (Candidate, bool) {
	for _, c := range sc.cands {
		if c.PID == pid {
			return c, true
		}
	}
	return Candidate{}, false
}

func findProcesses(_ context.Context, s *state) ([]Candidate, error) {
	if s.in.Procs == nil {
		return nil, nil
	}
	if !s.hostOK {
		s.warn("host unavailable: no agent can be matched by cwd, so process candidates skipped")
		return nil, nil
	}
	r := s.sharedUses()
	sc, why := s.scanProcesses(r.uses, r.err)
	if why != "" {
		s.warn("%s; process candidates skipped", why)
	}
	return sc.cands, nil
}

// ownedRoots are the directories whose direct children are owned roots.
type ownedRoots struct{ wt, temp, sys string }

func (s *state) ownedRoots() ownedRoots {
	o := ownedRoots{wt: s.wtDir()}
	if tr := s.in.TempRoot; tr != "" && rotatree.Owned(tr) {
		o.temp = physical(tr)
	}
	if st := s.in.SystemTemp; st != "" {
		o.sys = physical(st)
	}
	return o
}

// childName is the first element of p under dir, false when p is not below it.
func childName(dir, p string) (string, bool) {
	if dir == "" {
		return "", false
	}
	rel, err := filepath.Rel(dir, filepath.Clean(p))
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(os.PathSeparator)) {
		return "", false
	}
	name := strings.Split(rel, string(os.PathSeparator))[0]
	return name, name != "" && name != "." && name != ".."
}

// root is the owned root path p lies in, "" when none. temp says it is an
// entry of the project or system temp dir, which the age rule holds while young.
func (o ownedRoots) root(p string) (root string, temp bool) {
	if name, ok := childName(o.wt, p); ok {
		return filepath.Join(o.wt, name), false
	}
	if name, ok := childName(o.temp, p); ok && tmpName(name) {
		return filepath.Join(o.temp, name), true
	}
	if name, ok := childName(o.sys, p); ok && sysTmpName(name) && sysTmpOwned(filepath.Join(o.sys, name)) {
		return filepath.Join(o.sys, name), true
	}
	return "", false
}

// orphan is a process that passes rules 1 to 4.
type orphan struct {
	use    ProcUse
	root   string
	temp   bool   // root is a temp entry (ownedRoots.root)
	parent string // how its parent is gone
	hold   string // why the cgroup rule holds it, "" when it proves an orphan
	tree   []procKey
}

// scanProcesses judges uses, one read of the path table. why, when set, says
// why no process could be judged; the scan then lists none (AC-4).
func (s *state) scanProcesses(uses []ProcUse, usesErr error) (sc procScan, why string) {
	if usesErr != nil {
		return sc, "process table unreadable: " + usesErr.Error()
	}
	src := s.in.Procs
	s.hostUnits = nil
	ppids, ok := src.Parents()
	if !ok {
		return sc, "process parents unreadable"
	}
	byPID := make(map[int]*ProcUse, len(uses))
	for i := range uses {
		u := &uses[i]
		byPID[u.PID] = u
		if u.Start != 0 {
			ppids[u.PID] = u.PPID
		}
	}
	kids := map[int][]int{}
	for p, pp := range ppids {
		kids[pp] = append(kids[pp], p)
	}
	for _, k := range kids {
		sort.Ints(k)
	}
	// shielded is rule 3 for one process. A name that cannot be read is not
	// known not to be a session, so it shields too (fail closed).
	shielded := func(pid int) bool {
		u := byPID[pid]
		c, exe, argv0 := "", "", ""
		if u != nil {
			c, exe, argv0 = u.Comm, u.Exe, u.Argv0
		}
		if c == "" {
			c = src.Comm(pid)
		}
		return c == "" || harness.IsSessionProcess(c, exe, argv0) || host.ServerComm(c) || c == string(host.HerdrCore)
	}
	start := func(pid int) (uint64, bool) {
		if u := byPID[pid]; u != nil && u.Start != 0 {
			return u.Start, true
		}
		_, st, ok := src.Stat(pid)
		return st, ok && st != 0
	}

	// AC-8: rota and its ancestors. An ancestry rota cannot read for itself
	// proves nothing about any process.
	self := s.in.Self
	if self <= 0 {
		self = os.Getpid()
	}
	selfLine := map[int]bool{self: true}
	for cur, n := self, 0; cur > 1; n++ {
		pp, _, ok := src.Stat(cur)
		if !ok || n >= maxAncestry || (pp > 1 && selfLine[pp]) {
			return sc, fmt.Sprintf("cannot read the ancestry of rota itself (pid %d)", cur)
		}
		selfLine[pp] = true
		cur = pp
	}

	roots := s.ownedRoots()
	var found []orphan
	for _, u := range uses {
		if u.Start == 0 || selfLine[u.PID] {
			continue
		}
		parent, gone, viaManager := parentGone(src, u)
		if !gone {
			continue
		}
		hold := ""
		if viaManager {
			hold = s.managerChildHold(src, u.PID, ppids)
		}
		root, temp := "", false
		for _, p := range u.Paths {
			if root, temp = roots.root(p); root != "" {
				break
			}
		}
		if root == "" || shieldedAbove(src, u, shielded) {
			continue
		}
		tree, ok := descendants(u, kids, shielded, start, selfLine)
		if !ok {
			continue
		}
		found = append(found, orphan{use: u, root: root, temp: temp, parent: parent, hold: hold, tree: tree})
	}

	sc.trees = map[int][]procKey{}
	ages := map[string]string{}
	for _, o := range found {
		c := Candidate{ID: fmt.Sprintf("%s:%d", KindProcess, o.use.PID), Kind: KindProcess, Name: o.use.Comm, Path: o.root,
			PID: o.use.PID, Start: o.use.Start,
			Reason: fmt.Sprintf("parent gone (%s); uses %s; %s", o.parent, s.display(o.root), plural(len(o.tree)-1, "descendant"))}
		c.Held = s.heldProcess(o, found, uses, ages)
		sc.cands = append(sc.cands, c)
		sc.trees[o.use.PID] = o.tree
	}
	return sc, ""
}

// parentGone reports whether u's parent is gone (rule 1) and how. A parent
// whose name or own parent cannot be read is not proven gone. viaManager is
// true when the parent is the user's service manager, which proves nothing
// until managerChildHold reads the cgroup.
func parentGone(src interface {
	Stat(int) (int, uint64, bool)
	Comm(int) string
}, u ProcUse) (parent string, gone, viaManager bool) {
	if u.PPID == 1 {
		return "ppid 1", true, false
	}
	if u.PPID <= 1 {
		return "", false, false
	}
	gpp, _, ok := src.Stat(u.PPID)
	pc := src.Comm(u.PPID)
	if !ok || pc == "" {
		return "", false, false
	}
	if pc == "systemd" && gpp == 1 {
		return fmt.Sprintf("ppid %d %s", u.PPID, pc), true, true
	}
	return "", false, false
}

// herdrCoreUnit is the unit the terminal host runs in under systemd.
const herdrCoreUnit = "herdr-core.service"

// managerChildHold decides what a child of the user's service manager is: ""
// when its cgroup proves an orphan, else why it is held. Only a `.scope` unit
// and the terminal host's own unit prove an orphan; any other unit may be a
// user service. A cgroup rota cannot read holds (fail closed).
func (s *state) managerChildHold(src interface{ Comm(int) string }, pid int, ppids map[int]int) string {
	cg, ok := s.in.Procs.(interface{ Cgroup(int) (string, bool) })
	if !ok {
		return "its cgroup cannot be read: it may be a user service"
	}
	unit, ok := cg.Cgroup(pid)
	if !ok {
		return "its cgroup cannot be read: it may be a user service"
	}
	if strings.HasSuffix(unit, ".scope") || unit == herdrCoreUnit {
		return ""
	}
	if s.hostUnits == nil {
		s.hostUnits = map[string]bool{}
		for p := range ppids {
			if c := src.Comm(p); host.ServerComm(c) || c == string(host.HerdrCore) {
				if u, ok := cg.Cgroup(p); ok {
					s.hostUnits[u] = true
				}
			}
		}
	}
	if s.hostUnits[unit] {
		return ""
	}
	return "runs in unit " + unit + ": it may be a user service"
}

// shieldedAbove reports whether u or an ancestor is a session or host server,
// or the walk up cannot be finished: then u is unproven and stays off the list.
func shieldedAbove(src interface {
	Stat(int) (int, uint64, bool)
}, u ProcUse, shielded func(int) bool) bool {
	seen := map[int]bool{}
	for cur, n := u.PID, 0; ; n++ {
		if n >= maxAncestry || seen[cur] {
			return true
		}
		seen[cur] = true
		if shielded(cur) {
			return true
		}
		if cur <= 1 {
			return false
		}
		pp := u.PPID
		if cur != u.PID {
			var ok bool
			if pp, _, ok = src.Stat(cur); !ok {
				return true
			}
		}
		cur = pp
	}
}

// descendants is u and its descendant tree with start times. ok is false when
// a descendant is a session, a host server or rota's own line (rules 3, 4).
// A descendant whose start time cannot be read stays in the shield check but
// is never signalled.
func descendants(u ProcUse, kids map[int][]int, shielded func(int) bool, start func(int) (uint64, bool), selfLine map[int]bool) (tree []procKey, ok bool) {
	tree = []procKey{{u.PID, u.Start}}
	seen := map[int]bool{u.PID: true}
	queue := []int{u.PID}
	for len(queue) > 0 {
		p := queue[0]
		queue = queue[1:]
		for _, k := range kids[p] {
			if seen[k] {
				continue
			}
			seen[k] = true
			if selfLine[k] || shielded(k) {
				return nil, false
			}
			if st, ok := start(k); ok {
				tree = append(tree, procKey{k, st})
			}
			queue = append(queue, k)
		}
	}
	return tree, true
}

// heldProcess says why orphan o must not be ended, "" when nothing holds it.
// ages caches the age rule per root across one scan.
func (s *state) heldProcess(o orphan, found []orphan, uses []ProcUse, ages map[string]string) string {
	// (a) a host agent works in its root.
	if s.live.agentIn(o.root) {
		return "a host agent works in " + s.display(o.root)
	}
	// (a1) a possible user service, by its cgroup.
	if o.hold != "" {
		return o.hold
	}
	// (a2) the worktree kind would keep this checkout (AC-3 of #5531).
	if h := s.live.checkoutHold(o.root); h != "" {
		return "checkout " + s.display(o.root) + " " + h
	}
	// (b) another live process uses its root: the run is still going. Every
	// orphan tree in the same root is what is to be ended, so it does not count.
	mine := map[int]bool{}
	for _, f := range found {
		// An orphan held as a possible user service is alive: it counts as a
		// live process using the root, not as part of what is to be ended.
		if f.root == o.root && f.hold == "" {
			for _, k := range f.tree {
				mine[k.pid] = true
			}
		}
	}
	for _, u := range uses {
		if mine[u.PID] {
			continue
		}
		for _, p := range u.Paths {
			if worker.PathContains(o.root, p) {
				return fmt.Sprintf("live process %d (%s) uses %s", u.PID, u.Comm, p)
			}
		}
	}
	// (c) a temp entry younger than LeftoverAge may belong to a run still going.
	if o.temp {
		h, ok := ages[o.root]
		if !ok {
			_, newest, walkErr, exists := entryStat(o.root)
			switch {
			case !exists:
			case walkErr != nil:
				h = "cannot prove its age, a subtree is unreadable: " + walkErr.Error()
			case time.Since(newest) < tmpMinAge:
				h = fmt.Sprintf("%s is younger than %s (a run may still own it)", s.display(o.root), humanAge(tmpMinAge))
			}
			ages[o.root] = h
		}
		if h != "" {
			return h
		}
	}
	return ""
}

// display is path relative to the project root when it lies under it.
func (s *state) display(path string) string {
	if rel, err := filepath.Rel(s.root, path); err == nil && rel != "." && !strings.HasPrefix(rel, "..") {
		return rel
	}
	return path
}

func plural(n int, noun string) string {
	if n == 1 {
		return "1 " + noun
	}
	return fmt.Sprintf("%d %ss", n, noun)
}

// freshScan judges a fresh read of the table.
func (s *state) freshScan() (procScan, string) {
	s.table = nil
	r := s.sharedUses()
	return s.scanProcesses(r.uses, r.err)
}

// alive reports whether k is still running: sig 0 succeeds, or answers
// anything but "no such process" (EPERM: it exists).
func (s *state) alive(k procKey) bool {
	err := s.in.Signal(k.pid, k.start, 0)
	return err == nil || !errors.Is(err, syscall.ESRCH)
}

// processEndError is the capability check shared by the census and apply.
// Candidate identity and holds still need proving again before any signal.
func (in Input) processEndError() error {
	switch {
	case !in.CheapProcessUses:
		return errors.New("ending processes needs /proc (a start time read elsewhere cannot tell a reused pid); listed only")
	case in.Signal == nil || in.Procs == nil:
		return errors.New("no signal sender; left running")
	case !in.hostAvailable():
		return errors.New("host unavailable; left running")
	}
	return nil
}

// endProcesses ends the process candidates in one pass (AC-5): it proves each
// again on a fresh read, sends SIGTERM to it and each descendant by explicit
// pid (never a process group), waits up to processTermGrace for all of them
// at once, then proves every survivor again and sends SIGKILL only to one
// that is still the same process and still in an unheld candidate's tree. A
// process that exited counts as ended. The result maps each ID to its error.
func (s *state) endProcesses(cands []Candidate) map[string]error {
	out := map[string]error{}
	failAll := func(err error) map[string]error {
		for _, c := range cands {
			out[c.ID] = err
		}
		return out
	}
	if err := s.in.processEndError(); err != nil {
		return failAll(err)
	}
	sc, why := s.freshScan()
	if why != "" {
		return failAll(errors.New(why + "; left running"))
	}
	type job struct {
		c    Candidate
		tree []procKey
	}
	var jobs []job
	for _, c := range cands {
		cur, ok := sc.candidate(c.PID)
		switch {
		case !ok:
			out[c.ID] = fmt.Errorf("process %d is no longer provably a leftover; left running", c.PID)
		case cur.Start != c.Start:
			out[c.ID] = fmt.Errorf("pid %d is another process now; left alone", c.PID)
		case cur.Held != "":
			out[c.ID] = fmt.Errorf("process %d is held: %s; left running", c.PID, cur.Held)
		default:
			out[c.ID] = nil // ended unless a signal below fails
			jobs = append(jobs, job{c, sc.trees[c.PID]})
		}
	}
	if len(jobs) == 0 {
		return out
	}
	note := func(id string, err error) {
		if out[id] == nil {
			out[id] = err
		}
	}
	for _, j := range jobs {
		for _, k := range j.tree {
			if err := s.in.Signal(k.pid, k.start, syscall.SIGTERM); err != nil && !errors.Is(err, syscall.ESRCH) {
				note(j.c.ID, fmt.Errorf("SIGTERM %d: %w", k.pid, err))
			}
		}
	}
	deadline := time.Now().Add(processTermGrace)
	for {
		running := false
		for _, j := range jobs {
			for _, k := range j.tree {
				if s.alive(k) {
					running = true
				}
			}
		}
		if !running {
			return out
		}
		if time.Now().After(deadline) {
			break
		}
		time.Sleep(processPoll)
	}
	// Survivors: prove each again on a fresh read before SIGKILL.
	allowed := map[procKey]bool{}
	if sc2, why := s.freshScan(); why == "" {
		for _, c := range sc2.cands {
			if c.Held == "" {
				for _, k := range sc2.trees[c.PID] {
					allowed[k] = true
				}
			}
		}
	}
	for _, j := range jobs {
		for _, k := range j.tree {
			if !s.alive(k) {
				continue
			}
			if !allowed[k] {
				note(j.c.ID, fmt.Errorf("process %d outlived SIGTERM and is no longer provably a leftover; not killed", k.pid))
				continue
			}
			if err := s.in.Signal(k.pid, k.start, syscall.SIGKILL); err != nil && !errors.Is(err, syscall.ESRCH) {
				note(j.c.ID, fmt.Errorf("SIGKILL %d: %w", k.pid, err))
			}
		}
	}
	return out
}

// removeProcess reports how Apply's one pass over the process candidates
// ended c, or ends c alone when it was not part of that pass.
func removeProcess(_ context.Context, s *state, c Candidate) error {
	if err, ok := s.procEnded[c.ID]; ok {
		return err
	}
	return s.endProcesses([]Candidate{c})[c.ID]
}
