package tracker

import "context"

// ---- assign and close on merge -------------------------------------------------

// AssignSelf makes the key's user the assignee; It's a Plan has one.
func (t *Itsaplan) AssignSelf(ctx context.Context, key IssueKey) error {
	me, err := t.viewer(ctx)
	if err != nil {
		return err
	}
	id, err := t.issueID(ctx, key)
	if err != nil {
		return err
	}
	return t.patch(ctx, id, map[string]any{"assigneeUserId": me})
}

// CloseAfterMerge closes the issue a merged PR names. rota does not rely on
// It's a Plan's own forge webhook, which is optional: an issue already in a
// completed or canceled column, by that webhook or by hand, is left alone.
func (t *Itsaplan) CloseAfterMerge(ctx context.Context, key IssueKey, pr string) error {
	return closeAfterMerge(ctx, key, pr, t.Close, func() (bool, error) {
		m, err := t.projectMeta(ctx)
		if err != nil {
			return false, err
		}
		d, err := t.issue(ctx, key)
		if err != nil {
			return false, err
		}
		c := m.column(d.ColumnID)
		return c != nil && (c.StateType == "completed" || c.StateType == "canceled"), nil
	})
}
