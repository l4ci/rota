package roundtick

import "testing"

// The one base rule the tick and the train nudge share (#5979), against the
// base the forge shows.
func TestLandingBaseAgainstTheForge(t *testing.T) {
	for _, tc := range []struct {
		name, override, recorded, project, forge, want string
		moved                                          bool
	}{
		{"override beats the record", "cycle/x", "feat/y", "main", "cycle/x", "cycle/x", false},
		{"override, PR elsewhere", "cycle/x", "main", "main", "main", "cycle/x", true},
		{"recorded", "", "feat/y", "main", "feat/y", "feat/y", false},
		{"recorded, PR elsewhere", "", "feat/y", "main", "main", "feat/y", true},
		{"project", "", "", "main", "main", "main", false},
		{"project, PR elsewhere", "", "", "main", "release", "main", true},
		{"forge names no base", "", "", "main", "", "main", false},
	} {
		got := LandingBase(tc.override, tc.recorded, tc.project)
		if got != tc.want || BaseMoved(tc.forge, got) != tc.moved {
			t.Errorf("%s: base %q moved %v, want %q %v", tc.name, got, BaseMoved(tc.forge, got), tc.want, tc.moved)
		}
	}
}
