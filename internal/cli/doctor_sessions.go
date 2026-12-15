package cli

import (
	"context"
	"fmt"
	"path/filepath"
	"slices"

	"github.com/l4ci/rota/internal/doctor"
	"github.com/l4ci/rota/internal/git"
	"github.com/l4ci/rota/internal/round"
	"github.com/l4ci/rota/internal/roundlease"
	"github.com/l4ci/rota/internal/worker"
)

// doctorSessions reads the main checkout's registry, just as reap does from
// a linked worker checkout. Snapshot and lease reads never close a session.
func (d *Deps) doctorSessions(ctx context.Context, root string) (doctor.SessionState, error) {
	root = d.reapRoot(ctx, root)
	reg, err := worker.LoadRegistry(root)
	if err != nil {
		return doctor.SessionState{}, err
	}
	// Only InRound needs the round settings. A bad round.* value must not hide
	// the leak scan (the config check reports it), so without settings every
	// registered slot counts as a member and the handle match still decides.
	var members []string
	set, settingsOK := d.tolerantRoundSettings(root)
	if settingsOK {
		// The round's own members, not the whole config roster: a roster slot
		// past `round start --slots` that holds no work is outside the round.
		active, draining := round.Members(reg, set)
		members = append(slices.Clone(active), draining...)
	} else {
		for _, slot := range reg.Slots() {
			members = append(members, slot.Name())
		}
	}
	state := doctor.SessionState{}
	for _, slot := range reg.Slots() {
		wt := slot.Worktree()
		if wt == "" {
			wt = filepath.Join(root, worker.WorktreeRoot, slot.Name())
		}
		state.Slots = append(state.Slots, doctor.SessionSlot{
			Name: slot.Name(), Worktree: wt, Handle: slot.PaneHandle(),
			InRound: slices.Contains(members, slot.Name()),
		})
	}
	// Include removed/unregistered slots, whose live session is still a leak.
	wts, err := d.Git(ctx, root, "worktree", "list", "--porcelain")
	if err != nil {
		return state, err
	}
	if wts.ExitCode != 0 {
		return state, fmt.Errorf("git worktree list failed")
	}
	for _, wt := range git.ParseWorktrees(wts.Stdout) {
		if filepath.Dir(wt.Path) != filepath.Join(root, worker.WorktreeRoot) {
			continue
		}
		known := slices.ContainsFunc(state.Slots, func(s doctor.SessionSlot) bool {
			return worker.PathContains(s.Worktree, wt.Path) && worker.PathContains(wt.Path, s.Worktree)
		})
		if !known {
			state.Slots = append(state.Slots, doctor.SessionSlot{Name: filepath.Base(wt.Path), Worktree: wt.Path})
		}
	}
	// An empty pool has no sessions to check. In particular, do not ask a
	// configured host to inspect terminals unrelated to any slot worktree.
	if len(state.Slots) == 0 {
		return state, nil
	}
	env, _ := d.ReapEnv(ctx, root)
	state.Host = env.HostName
	if env.Snapshot == nil {
		return state, fmt.Errorf("host snapshot unavailable")
	}
	state.Agents, err = env.Snapshot(ctx)
	if err != nil {
		return state, err
	}
	lease, status, err := env.ReadLease(ctx, root)
	if err != nil {
		return state, err
	}
	if status == roundlease.Foreign {
		return state, fmt.Errorf("round lease belongs to another machine")
	}
	state.Running = status == roundlease.Live
	currentRound, _ := reg.Round()
	// An old registry cannot grant an exemption under a new lease.
	if lease.Round <= 0 || currentRound != lease.Round {
		for i := range state.Slots {
			state.Slots[i].InRound = false
		}
	}
	return state, nil
}
