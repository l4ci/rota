package round

import (
	"strings"
	"testing"

	"github.com/l4ci/rota/internal/gittest"
	"github.com/l4ci/rota/internal/tracker"
	"github.com/l4ci/rota/internal/worker"
)

// A transfer routes the receiver as assign does: its base and routed tag follow
// the issue's milestone, so no base-drift finding follows (#4996).
func TestTransferRoutesTheReceiverToTheMilestoneBase(t *testing.T) {
	f := newMoveFx(t)
	gittest.Run(t, f.root, "push", "-q", "origin", "main:refs/heads/milestone/M01")
	f.host.sent = ""
	if _, err := f.transfer("12", "dana", nil); err != nil {
		t.Fatal(err)
	}
	dana := f.slot("dana")
	if dana.Base() != "milestone/M01" {
		t.Errorf("receiver base = %q, want milestone/M01", dana.Base())
	}
	if tag, ok := dana.RoutedTag(); !ok || tag != "M01" {
		t.Errorf("receiver routed tag = %q, %v, want M01", tag, ok)
	}
	if !strings.Contains(f.host.sent, "milestone/M01") {
		t.Errorf("brief must name the base:\n%s", f.host.sent)
	}
	// The receiver's PR is waiting: the issue's tag is unchanged, so no drift.
	const url = "https://github.com/o/r/pull/7"
	if err := editSlot(f.root, "dana", func(s *worker.Slot) error {
		s.SetPR(url)
		return s.MarkState("done", "")
	}); err != nil {
		t.Fatal(err)
	}
	f.forge.prs = []tracker.PR{{Number: 7, Branch: dana.Branch(), URL: url}}
	f.env.Forge = f.forge.asForge()
	f.env.Board = f.be
	out, err := f.env.Reconcile(bg, f.root, false)
	if err != nil {
		t.Fatal(err)
	}
	if n := countKind(out.Repaired, BaseDrift) + countKind(out.Drift, BaseDrift); n != 0 {
		t.Errorf("transfer left a base-drift finding: %+v %+v", out.Repaired, out.Drift)
	}
}
