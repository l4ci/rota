package round

import (
	"testing"

	"github.com/l4ci/rota/internal/blockedby"
)

// #5848: Transfer applies the tier and site rules Assign applies. The same
// item goes through both verbs and both must agree.
func TestTransferResearchTierMatchesAssign(t *testing.T) {
	label := func(f *moveFx, id string) { f.be.items[id].Labels = append(f.be.items[id].Labels, "decision:research") }

	a := newMoveFx(t)
	label(a, "13")
	if _, err := a.assign("13", "dana"); err != nil {
		t.Fatal(err)
	}
	tr := newMoveFx(t)
	label(tr, "12")
	if _, err := tr.transfer("12", "dana", nil); err != nil {
		t.Fatal(err)
	}
	if got, want := tr.slot("dana").Tier(), a.slot("dana").Tier(); got != want || got != "light" {
		t.Errorf("transfer tier = %q, assign tier = %q, want both light", got, want)
	}

	// An explicit --tier still wins over the research default.
	ex := newMoveFx(t)
	label(ex, "12")
	if _, err := ex.transfer("12", "dana", func(o *TransferOpts) { o.Tier = "standard" }); err != nil {
		t.Fatal(err)
	}
	if got := ex.slot("dana").Tier(); got != "standard" {
		t.Errorf("explicit --tier: got %q, want standard", got)
	}
}

func TestTransferSitePinRefusesAsAssignDoes(t *testing.T) {
	pin := func(f *moveFx, id string) {
		f.env.Round.Support = "mac"
		f.be.items[id].Labels = append(f.be.items[id].Labels, "machine:mac")
	}
	a := newMoveFx(t)
	pin(a, "13")
	_, aErr := a.assign("13", "dana")
	tr := newMoveFx(t)
	pin(tr, "12")
	_, tErr := tr.transfer("12", "dana", nil)
	if blockedBy(t, aErr) != blockedby.Site || blockedBy(t, tErr) != blockedby.Site {
		t.Fatalf("assign: %v; transfer: %v; want both blockedBy %s", aErr, tErr, blockedby.Site)
	}
	if tr.slot("dana").Task() != "" {
		t.Errorf("refused transfer still claimed the receiver: %q", tr.slot("dana").Task())
	}
}
