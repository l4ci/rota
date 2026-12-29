package round

import (
	"context"
	"github.com/l4ci/rota/internal/stamp"
	"path/filepath"

	"github.com/l4ci/rota/internal/harness"
	"github.com/l4ci/rota/internal/worker"
)

// C8: a solo round runs its workers as in-harness subagents, so no verb here
// drives a pane. assign and transfer hand the brief back instead of sending it.

// soloHandOff marks the slot busy the way a dispatch does (state, activeAt,
// the task's PR and relay log cleared), with no handle, session or account,
// and returns the signed brief and the slot's absolute worktree. The caller
// launches the subagent with the one as its prompt and the other as its
// working directory.
func (e Env) soloHandOff(ctx context.Context, root, agent, text string, round int) (brief, worktree string, err error) {
	now := e.Now
	at := stamp.Format(now())
	reg, err := worker.LoadRegistry(root)
	if err != nil {
		return "", "", err
	}
	if s := reg.Slot(agent); s != nil {
		worktree = s.Worktree()
	}
	if worktree != "" && !filepath.IsAbs(worktree) {
		worktree = filepath.Join(root, worktree)
	}
	err = editSlot(root, agent, func(s *worker.Slot) error {
		if err := s.MarkState("busy", at); err != nil {
			return err
		}
		s.Touch(at)
		s.ClearSeen()
		s.ClearEvent() // a new brief answers whatever the worker last sent
		s.SetPR("")
		s.ResetRelays()
		return nil
	})
	// The text dispatch would send into the pane, inside its rota-relay element.
	return harness.WrapRelay(e.Worker.SigningRound(ctx, root, round), 0, text), worktree, err
}
