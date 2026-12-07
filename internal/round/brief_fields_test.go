package round

import (
	"strings"
	"testing"

	"github.com/l4ci/rota/internal/worker"
)

// The three callers of the worker brief (assign, transfer, rebuild) read one
// field set, so a moved or recovered worker gets what assign would give it.

func TestTransferredResearchItemGetsTheResearchBrief(t *testing.T) {
	f := newMoveFx(t)
	f.be.items["12"].Labels = []string{"decision:research"}
	f.host.sent = ""
	if _, err := f.transfer("12", "dana", nil); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(f.host.sent, "finding:") {
		t.Errorf("brief lacks the finding sentinel:\n%s", f.host.sent)
	}
	for _, absent := range []string{"Pre-flight before `rota worker done`", "ROTA-DONE dana <pr-url>"} {
		if strings.Contains(f.host.sent, absent) {
			t.Errorf("research brief carries the code-PR line %q:\n%s", absent, f.host.sent)
		}
	}
}

func TestTransferredBriefKeepsPickAndSmokeSection(t *testing.T) {
	f := newMoveFx(t)
	f.env.Round.SmokeDir = "test/sections"
	f.be.items["12"].Labels = []string{"harness:claude"}
	if _, err := worker.UpdateSlot(f.root, "ben", func(s *worker.Slot) {
		s.Bind(worker.Binding{Task: s.Task(), ClaimID: s.ClaimID(), Kind: s.Kind(), Tier: s.Tier(), SmokeSection: 181})
	}); err != nil {
		t.Fatal(err)
	}
	f.host.sent = ""
	if _, err := f.transfer("12", "dana", nil); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"The issue asks for", "number 181 (test/sections/181_*.sh)"} {
		if !strings.Contains(f.host.sent, want) {
			t.Errorf("brief lacks %q:\n%s", want, f.host.sent)
		}
	}
	if got := f.slot("dana").SmokeSection(); got != 181 {
		t.Errorf("receiver keeps section %d, want 181", got)
	}
}

func TestTransferBriefKeepsItsOwnParagraphsAndNoHandoffNote(t *testing.T) {
	f := newMoveFx(t)
	f.host.sent = ""
	if _, err := f.transfer("12", "dana", nil); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(f.host.sent, "This issue was handed to you by ben.") {
		t.Errorf("brief lacks the handed-over paragraph:\n%s", f.host.sent)
	}
	if strings.Contains(f.host.sent, "An earlier worker handed this issue back") {
		t.Errorf("brief repeats the handoff-branch note:\n%s", f.host.sent)
	}
}

func TestRebuiltBriefNamesTheRoutedBase(t *testing.T) {
	f := newMoveFx(t)
	if _, err := f.assign("12", "ben"); err != nil {
		t.Fatal(err)
	}
	if _, err := worker.UpdateSlot(f.root, "ben", func(s *worker.Slot) { s.RouteBase("milestone/M01") }); err != nil {
		t.Fatal(err)
	}
	brief, _, err := f.env.RebuildTaskBrief(bg, f.root, f.be, worker.DispatchOpts{Slot: "ben", Task: "12"}, f.env.Round)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(brief, "Your base branch is milestone/M01") {
		t.Errorf("rebuilt brief lacks the base:\n%s", brief)
	}
}
