package round

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"testing"

	"github.com/l4ci/rota/internal/tracker"
	"github.com/l4ci/rota/internal/worker"
)

// needsHuman puts the needs-human label on issue id, on the tracker and on the item.
func (f *moveFx) needsHuman(id string, n int) {
	if f.forge.labels == nil {
		f.forge.labels = map[int][]string{}
	}
	f.forge.labels[n] = append(f.forge.labels[n], "needs-human")
	f.be.items[id].Labels = append(f.be.items[id].Labels, "needs-human")
}

func (f *moveFx) hasNeedsHuman(n int) bool { return slices.Contains(f.forge.labels[n], "needs-human") }

// #4528: a slot-to-slot transfer of an issue still labelled needs-human takes the
// label off: the receiver holds it.
func TestTransferSlotToSlotClearsNeedsHuman(t *testing.T) {
	f := newMoveFx(t)
	f.needsHuman("12", 12)
	res, err := f.transfer("12", "dana", nil)
	if err != nil {
		t.Fatal(err)
	}
	if res.From != "ben" || res.To != "dana" || !res.Changed {
		t.Fatalf("%+v", res)
	}
	if f.hasNeedsHuman(12) || f.be.items["12"].HasLabel("needs-human") {
		t.Errorf("needs-human kept after the transfer: %v", f.forge.labels[12])
	}
}

// #4528: a transfer of an unlabelled issue touches no label.
func TestTransferSlotToSlotLeavesLabelsAlone(t *testing.T) {
	f := newMoveFx(t)
	if _, err := f.transfer("12", "dana", nil); err != nil {
		t.Fatal(err)
	}
	if len(f.forge.removed) != 0 {
		t.Errorf("removed labels on %v", f.forge.removed)
	}
}

// #4528: --accept-needs-human assigns over the label and then takes it off the
// lead and its bundle members; without the label nothing is removed.
func TestAssignAcceptNeedsHumanClearsTheLabel(t *testing.T) {
	f := newMoveFx(t)
	f.be.add("15", "Ready lead", "M01", false, "## Acceptance\n- [ ] works\n\n## Touches\n- internal/other.go\n")
	f.be.items["15"].Number = 15
	f.needsHuman("15", 15)
	f.needsHuman("13", 13)
	o := AssignOpts{ID: "15", Bundle: []string{"13"}, Agent: "dana", AcceptOverlap: true, SettledAnswers: "approved", AcceptNeedsHuman: true}
	if _, err := f.env.Assign(bg, f.root, f.be, o); err != nil {
		t.Fatal(err)
	}
	if f.hasNeedsHuman(15) || f.hasNeedsHuman(13) {
		t.Errorf("needs-human kept: 15 %v, 13 %v", f.forge.labels[15], f.forge.labels[13])
	}
}

// #4528: a needs-human issue that a slot or a queued PR holds (lead or bundle
// member) waits on its worker, not on the human.
func TestNeedsYouSkipsHeldNeedsHumanIssues(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, ".rota"), 0755); err != nil {
		t.Fatal(err)
	}
	registry := `{"slots":[{"name":"ben","task":"99","state":"busy","bundle":["102"]}],"prs":[{"issue":"100","pr":"#10"}]}`
	if err := os.WriteFile(worker.RegistryPath(root), []byte(registry), 0600); err != nil {
		t.Fatal(err)
	}
	e := Env{NeedsHuman: "needs-human", Forge: needsYouForge{
		issues: []tracker.Issue{{Key: "99"}, {Key: "100"}, {Key: "101"}, {Key: "102"}}, states: map[int]string{10: "open"},
	}}
	rows, warnings := e.NeedsYou(context.Background(), root)
	if len(warnings) != 0 {
		t.Fatal(warnings)
	}
	want := []MaintainerWait{{"needs-human", "#101", "Resolve the parked item and clear needs-human", "", "hold"}}
	if !reflect.DeepEqual(rows, want) {
		t.Fatalf("only the unheld issue waits on the human:\n got %#v\nwant %#v", rows, want)
	}
}

// #5709: assign refuses a closed issue and an unaccepted needs-human issue as
// blocked refusals, so the autopilot tick skips them and names the reason.
func TestAssignRefusesClosedAndNeedsHumanIssues(t *testing.T) {
	f := newMoveFx(t)
	f.be.add("15", "Ready lead", "M01", false, "## Acceptance\n- [ ] works\n\n## Touches\n- internal/other.go\n")
	f.be.items["15"].Number = 15
	f.be.add("16", "Held lead", "M01", false, "## Acceptance\n- [ ] works\n\n## Touches\n- internal/another.go\n")
	f.be.items["16"].Number = 16
	f.needsHuman("16", 16)
	f.be.items["15"].Closed = true
	for id, by := range map[string]string{"15": "closed item", "16": "not ready"} {
		_, err := f.env.Assign(bg, f.root, f.be, AssignOpts{ID: id, Agent: "dana", AcceptOverlap: true, SettledAnswers: "approved"})
		var blk *BlockedError
		if !errors.As(err, &blk) || blk.By != by {
			t.Errorf("assign %s: err %v, want a refusal blockedBy %q", id, err, by)
		}
	}
	if s := worker.LoadRegistryTolerant(f.root).Slot("dana"); s != nil && s.HeldID() != "" {
		t.Errorf("dana holds %s after the refusals", s.HeldID())
	}
}
