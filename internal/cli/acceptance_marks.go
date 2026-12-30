package cli

import (
	"github.com/l4ci/rota/internal/acceptance"
	"github.com/l4ci/rota/internal/artifact"
)

// markAcceptance owns the fresh read/merge/write of one acceptance mark. The
// note is updated through artifact.UpdateNote, which locks on the canonical
// item, so aliases of an item share one lock, including across linked
// worktrees. Keep tracker I/O here, outside the pure acceptance grammar.
func markAcceptance(c *Ctx, root, id string, mark acceptance.Mark) (changed bool, err error) {
	if mark.Fingerprint == "" {
		mark.Fingerprint = acceptance.TextFingerprint(mark.Text)
	}
	mark.Text = ""
	return artifact.UpdateNote(artifact.NoteLocks{Dir: itemNoteLockDir(c, root)}, id, "acceptance", func() (artifact.Notes, error) {
		// Proof validation may have cached the old notes, and another mark
		// may have finished while we waited for the lock. Refresh only now.
		c.deps().freshReads()
		return itemNotes(c, id, &who{})()
	}, func(old string, _ bool) (string, bool, error) {
		return acceptance.RenderMarks(acceptance.Upsert(acceptance.ParseMarks(old), mark)), true, nil
	})
}
