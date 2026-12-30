package round

import (
	"context"
	"fmt"
	"path/filepath"

	"github.com/l4ci/rota/internal/harness"
	"github.com/l4ci/rota/internal/stamp"
	"github.com/l4ci/rota/internal/worker"
)

// C8: a solo round runs its workers as in-harness subagents, so no verb here
// drives a pane. assign and transfer hand the brief back instead of sending it.

// soloHandOff records the task on the slot as a dispatch does, with no handle,
// session or account, and returns the signed brief and the absolute
// project folder of the slot's worktree. The caller launches the subagent with the one as its prompt and the
// other as its working directory.
func (e Env) soloHandOff(ctx context.Context, root, agent, task, kind, text string, round int) (brief, worktree string, err error) {
	reg, err := worker.LoadRegistry(root)
	if err != nil {
		return "", "", err
	}
	s := reg.Slot(agent)
	if s == nil {
		return "", "", fmt.Errorf("slot %s is not in the registry", agent)
	}
	worktree = s.ProjectDir(root)
	if worktree != "" && !filepath.IsAbs(worktree) {
		worktree = filepath.Join(root, worktree)
	}
	if err := worker.HandOffTask(root, agent, task, kind, stamp.Format(e.now())); err != nil {
		return "", "", err
	}
	// The text dispatch would send into the pane, inside its rota-relay element.
	return harness.WrapRelay(e.Worker.SigningRound(ctx, root, round), 0, text), worktree, nil
}
