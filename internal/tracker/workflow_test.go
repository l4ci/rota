package tracker

import "testing"

func TestFirstWorkflowState(t *testing.T) {
	states := []linearState{
		{ID: "started", Type: "started", Position: -10},
		{ID: "later", Type: "unstarted", Position: 3},
		{ID: "first", Type: "unstarted", Position: 1.5},
		{ID: "tied", Type: "unstarted", Position: 1.5},
	}
	for _, tc := range []struct {
		name string
		want []string
		id   string
	}{
		{"type before position", []string{"unstarted", "started"}, "first"},
		{"fallback", []string{"missing", "started"}, "started"},
		{"no match", []string{"completed"}, ""},
		{"no requested types", nil, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := firstWorkflowState(states, func(s linearState) (string, float64) { return s.Type, s.Position }, tc.want...)
			if tc.id == "" {
				if got != nil {
					t.Fatalf("got %+v, want no state", got)
				}
			} else if got == nil || got.ID != tc.id {
				t.Fatalf("got %+v, want state %q", got, tc.id)
			}
		})
	}
}
