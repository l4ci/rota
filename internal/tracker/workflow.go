package tracker

import "context"

// firstWorkflowState selects the lowest position within the first available
// type in want. Equal positions keep their input order; no match returns nil.
func firstWorkflowState[S any](states []S, describe func(S) (string, float64), want ...string) *S {
	for _, typ := range want {
		var best *S
		var position float64
		for i, s := range states {
			kind, pos := describe(s)
			if kind == typ && (best == nil || pos < position) {
				best, position = &states[i], pos
			}
		}
		if best != nil {
			return best
		}
	}
	return nil
}

type commentAdder interface {
	AddComment(context.Context, IssueKey, string) (string, error)
}

// closeInOrder keeps state last: a refused comment or label leaves the issue
// open. label is nil for trackers that encode not-planned in the state itself.
func closeInOrder(ctx context.Context, tr commentAdder, key IssueKey, comment string, label, state func() error) error {
	if comment != "" {
		if _, err := tr.AddComment(ctx, key, comment); err != nil {
			return err
		}
	}
	if label != nil {
		if err := label(); err != nil {
			return err
		}
	}
	return state()
}

func closedStateType(reason string) string {
	if reason == CloseNotPlanned {
		return "canceled"
	}
	return "completed"
}
