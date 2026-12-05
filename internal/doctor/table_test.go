package doctor

import (
	"context"
	"testing"
)

// The legacy-state line leads the report, and nothing else is moved ahead of
// the git line that otherwise opens it.
func TestRunLegacyStateLeadsTheReport(t *testing.T) {
	f := &fake{have: map[string]bool{}, reply: map[string]Result{}}
	r := Run(context.Background(), Input{LegacyDir: "/p", Exec: f.exec, Look: f.look})
	if len(r.Checks) < 2 || r.Checks[0].Name != "state" || r.Checks[1].Name != "git" {
		t.Fatalf("report opens with %+v, want state then git", r.Checks)
	}
}
