package worker

import (
	"context"
	"fmt"
	"github.com/l4ci/rota/internal/exitcode"
	"github.com/l4ci/rota/internal/fsio"
	"github.com/l4ci/rota/internal/host"
	"github.com/l4ci/rota/internal/pushhook"
	"github.com/l4ci/rota/internal/repos"
	"os"
	"path/filepath"
	"strings"

	"github.com/l4ci/rota/internal/jsonx"
	"github.com/l4ci/rota/internal/rotastate"
	"github.com/l4ci/rota/internal/rotatree"
)

// WorktreeRoot is where slot worktrees live: one root for every mode (rota-work
// slots and herdr rounds), inside the project and gitignored (rota init writes
// `.worktrees/` to .gitignore), so herdr groups the workspaces under the
// project. Slots created before this lived in .claude/worktrees/rota-worker/<slot>;
// init leaves those where they are.
const WorktreeRoot = rotatree.WorktreeRoot

// InitOpts are the flags of `rota worker pool init`.
type InitOpts struct {
	Slots   int
	Base    string // "" means the current branch
	Session string // "" means "rota"
	// Names provisions these slots instead of w1..wSlots, each on the branch
	// BranchPrefix+name (a round roster parks on ParkBranch(<agent>), #79).
	Names        []string
	BranchPrefix string
}

// slotNames are the slots PoolInit provisions and the branch each starts on.
func (o InitOpts) slotNames() (names []string, branchOf func(string) string) {
	if len(o.Names) > 0 {
		return o.Names, func(n string) string { return o.BranchPrefix + n }
	}
	for i := 1; i <= o.Slots; i++ {
		names = append(names, fmt.Sprintf("w%d", i))
	}
	return names, func(n string) string { return workerBranchPrefix + n }
}

// InitResult is what `pool init` did.
type InitResult struct {
	Session  string
	Base     string
	Slots    []*jsonx.Object
	Changed  bool
	Warnings []string
	// Shared is what round.sharedDirs did, one row per slot and directory.
	Shared []SharedDir
}

// PoolInit creates the slots' worktrees and registers them, then runs
// round.envSetup in each slot worktree whose lockfile hash differs from the one
// stored by its last successful setup. It is
// idempotent: an existing, healthy slot is left alone and only missing slots
// are created. Re-running with a larger Slots grows the pool and never shrinks
// one (use reap).
func (e Env) PoolInit(ctx context.Context, root string, o InitOpts, acc *Accounts) (InitResult, error) {
	e = e.WithDefaults()
	res := InitResult{}
	base := o.Base
	if base == "" {
		cur, _ := e.git(root, "rev-parse", "--abbrev-ref", "HEAD")
		if cur == "" || cur == "HEAD" {
			return res, fail(exitcode.ExitResolution, "cannot resolve base branch — pass --base <branch>")
		}
		base = cur
	}
	if _, code := e.git(root, "rev-parse", "--verify", "--quiet", base); code != 0 {
		return res, fail(exitcode.ExitResolution, fmt.Sprintf("base branch '%s' does not exist", base))
	}
	session := o.Session
	if session == "" {
		session = "rota"
	}
	res.Base, res.Session = base, session
	before := ChangeCount(root)

	if err := os.MkdirAll(filepath.Join(root, WorktreeRoot), 0o777); err != nil {
		return res, fail(exitcode.ExitUnavailable, err.Error())
	}
	// A tracked-looking .worktrees/ makes every `git status` in the project
	// noisy. Warn rather than edit .gitignore: rota init owns that line.
	if _, code := e.git(root, "check-ignore", "-q", WorktreeRoot+"/"); code != 0 {
		res.Warnings = append(res.Warnings, WorktreeRoot+"/ is not gitignored — re-run rota init to add it")
	}

	// tmux handles are known now; herdr tab ids exist only after a dispatch.
	cfg := e.Config(root)
	dispatch := ParseHostConfig(cfg).Dispatch
	ports := ParsePortConfig(cfg)
	deps := ParseDepsConfig(cfg)

	names, branchOf := o.slotNames()
	for _, name := range names {
		branch := branchOf(name)
		rel := filepath.Join(root, WorktreeRoot, name)

		// A slot registered at another path (the pre-.worktrees root) keeps it
		// while that worktree is healthy. Re-adding it here would fail on the
		// branch it already has checked out; moving it is `git worktree move`,
		// done by hand while the slot is idle.
		reg, err := LoadRegistry(root)
		if err != nil {
			return res, err
		}
		regWT := ""
		if s := reg.Slot(name); s != nil {
			regWT = s.Worktree()
		}
		if regWT != "" && regWT != repos.Realpath(rel) {
			if _, code := e.git(regWT, "rev-parse", "--git-dir"); code == 0 {
				// Only a worktree of THIS repository may be adopted: a registry
				// path that is a checkout of some other repo would be handed to
				// dispatch, reset and the gate as if it were a slot (#79).
				ours, theirs := e.commonDir(root), e.commonDir(regWT)
				if ours != theirs {
					return res, fail(exitcode.ExitResolution, fmt.Sprintf("slot %s is registered at %s, a worktree of another repository (%s, not %s); fix or remove the registry entry", name, regWT, theirs, ours))
				}
				rel = regWT
				res.Warnings = append(res.Warnings, fmt.Sprintf("note: slot %s stays at %s (outside %s/); git worktree move it to relocate", name, regWT, WorktreeRoot))
			}
		}

		if _, code := e.git(rel, "rev-parse", "--git-dir"); fsio.IsDir(rel) && code == 0 {
			// healthy slot — leave it alone
		} else {
			// A leftover directory with no working git dir is debris from an
			// interrupted reap; clear it so `worktree add` doesn't refuse.
			if _, err := os.Lstat(rel); err == nil {
				os.RemoveAll(rel)
			}
			e.git(root, "worktree", "prune")
			if _, code := e.git(root, "rev-parse", "--verify", "--quiet", branch); code == 0 {
				if _, code := e.git(root, "worktree", "add", rel, branch); code != 0 {
					return res, fail(exitcode.ExitUnavailable, fmt.Sprintf("could not add worktree for %s on existing branch %s", name, branch))
				}
			} else if _, code := e.git(root, "worktree", "add", "-b", branch, rel, base); code != 0 {
				return res, fail(exitcode.ExitUnavailable, fmt.Sprintf("could not create worktree/branch for %s from %s", name, base))
			}
		}

		abs := repos.Realpath(rel)
		// A healthy slot may sit on a per-task branch (rota worker reset);
		// register what is actually checked out, not the init-time name. A
		// detached worktree has no branch to register: keep what the registry
		// already holds for the slot, else the init-time name.
		if cur, code := e.git(abs, "symbolic-ref", "--short", "-q", "HEAD"); code == 0 && cur != "" {
			branch = cur
		} else if s := reg.Slot(name); s != nil && s.Branch() != "" {
			branch = s.Branch()
		}
		handle := session + ":" + name
		// A round slot has no session until its first dispatch, whatever the
		// host: a nominal handle would read as a dead tab to reconcile.
		if host.CapabilitiesForKind(dispatch).NoNominalHandle || len(o.Names) > 0 {
			handle = ""
		}
		if err := registerSlot(root, name, branch, abs, base, session, handle); err != nil {
			return res, err
		}
		if err := pushhook.Install(ctx, e.Git, root, abs); err != nil {
			return res, err
		}
		// Fail fast: a red setup stops the pool here, the slot stays registered
		// and the next init retries it because no hash was stored.
		portBase, width, err := EnsurePortBase(root, name, ports.Base, ports.Block)
		if err != nil {
			return res, fail(exitcode.ExitUnavailable, err.Error())
		}
		rows, err := e.slotDeps(ctx, root, name, rotatree.InWorktree(root, abs), deps, portBase, width, true)
		res.Shared = append(res.Shared, rows...)
		if err != nil {
			return res, err
		}
	}

	// Spread slots across configured accounts. Assignment is by headroom, not
	// round-robin, so a fleet does not pile onto an account that is nearly
	// spent. Silent no-op when round.accounts is empty: the single-account
	// default inherits the ambient CLAUDE_CONFIG_DIR.
	if acc != nil && len(acc.Configured(root)) > 0 {
		var used []string
		for _, name := range names {
			// Exclude accounts already handed out this pass so slots spread
			// rather than all landing on the single healthiest account. When
			// accounts run out, the exclusion list resets and they share.
			pick, ok := acc.Pick(ctx, root, used)
			if !ok {
				used = nil
				pick, ok = acc.Pick(ctx, root, nil)
			}
			if ok {
				if _, _, err := acc.Assign(ctx, root, name, pick); err == nil {
					used = append(used, pick)
				}
			}
		}
	}

	res.Changed = ChangeCount(root) != before
	reg, err := LoadRegistry(root)
	if err != nil {
		return res, err
	}
	for _, s := range reg.Slots() {
		res.Slots = append(res.Slots, SlotData(s))
	}
	return res, nil
}

// commonDir is the resolved git common dir of a worktree, "" when it has none.
func (e Env) commonDir(dir string) string {
	cd, err := rotastate.CommonDirVia(context.Background(), e.Git, dir)
	if err != nil {
		return ""
	}
	return cd
}

// registerSlot adds or updates one slot in .rota/workers.json, idempotent on
// the slot name.
func registerSlot(root, name, branch, worktree, base, session, handle string) error {
	def := jsonx.NewObject()
	def.Set("session", session)
	def.Set("slots", []any{})
	_, err := update(root, def, func(d *Doc) {
		d.SetSession(session)
		if _, ok := d.doc.Get("slots"); !ok {
			d.doc.Set("slots", []any{})
		}
		if existing := d.Slot(name); existing == nil {
			d.AppendSlot(NewSlot(name, branch, worktree, base, handle))
		} else {
			existing.Reregister(branch, worktree, base, handle)
		}
		d.SortSlots()
	})
	return err
}

// PoolList returns the registry for `pool list`; ok is false when there is none.
func PoolList(root string) (session any, round any, slots []*jsonx.Object, err error) {
	reg, err := LoadRegistry(root)
	if err != nil {
		return nil, nil, nil, err
	}
	if s := reg.Session(); s != "" {
		session = s
	}
	if n, ok := reg.Round(); ok {
		round = n
	}
	for _, s := range reg.Slots() {
		slots = append(slots, SlotData(s))
	}
	return
}

// Reap removes the worktree and force-deletes the branch of the named slots
// (all of them for names == nil), then drops them from the registry. Worker
// branches are throwaway by construction: they are merged into the cycle
// branch through the gate, never shipped directly. An unknown slot is a no-op.
// An adopted (external) slot is only dropped from the registry; its worktree
// and branch stay.
func (e Env) Reap(root string, names []string, all bool) (reaped []string, err error) {
	var failed []string
	e = e.WithDefaults()
	reg, err := LoadRegistry(root)
	if err != nil {
		return nil, fail(exitcode.ExitUnavailable, "reap refused: "+err.Error())
	}
	if !reg.Exists {
		return nil, nil
	}
	want := map[string]bool{}
	for _, n := range names {
		want[n] = true
	}
	for _, s := range reg.Slots() {
		name := s.Name()
		if !all && !want[name] {
			continue
		}
		if s.IsExternal() { // unregister only: the worktree and branch are not rota's
			reaped = append(reaped, name)
			continue
		}
		if wt := s.Worktree(); wt != "" {
			if hit, err := NodeModulesPointer(root, wt); err != nil {
				failed = append(failed, name+": could not verify node_modules pointers: "+err.Error())
				continue
			} else if hit != "" {
				failed = append(failed, name+": "+NodeModulesRefusal(wt, hit))
				continue
			}
		}
		// Orca owns a terminal whose agent can outlive its runtime handle.
		// Retain the worktree and registry until close proves the tree gone.
		if host.CapabilitiesForKind(e.hostKind(root)).TreeKillClose && s.Handle() != "" {
			if err := e.KillSlot(context.Background(), root, name); err != nil {
				failed = append(failed, fmt.Sprintf("%s: %v", name, err))
				continue
			}
		}
		e.ClearLabel(context.Background(), root, name)
		removed := true
		if wt := s.Worktree(); wt != "" {
			if out, code := e.git(root, "worktree", "remove", "--force", wt); code != 0 {
				if _, err := os.Stat(wt); err == nil { // still on disk: keep the slot registered so it is not orphaned
					removed = false
					failed = append(failed, fmt.Sprintf("%s: git worktree remove %s: %s", name, wt, strings.TrimSpace(out)))
				}
			}
		}
		if !removed {
			continue
		}
		reaped = append(reaped, name)
		if br := s.Branch(); br != "" {
			e.git(root, "branch", "-D", br)
		}
	}
	gone := map[string]bool{}
	for _, n := range reaped {
		gone[n] = true
	}
	err = Update(root, func(d *Doc) {
		var keep []*Slot
		for _, s := range d.Slots() {
			if !gone[s.Name()] {
				keep = append(keep, s)
			}
		}
		d.SetSlots(keep)
	})
	if err == nil && len(reaped) > 0 {
		if _, code := e.git(root, "worktree", "prune"); code != 0 {
			return reaped, fail(exitcode.ExitUnavailable, "git worktree prune failed")
		}
	}
	if err == nil && len(failed) > 0 {
		err = fail(exitcode.ExitUnavailable, "could not remove: "+strings.Join(failed, "; ")+" (slot kept in the registry)")
	}
	return reaped, err
}
