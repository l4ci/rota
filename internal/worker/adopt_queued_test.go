package worker

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/l4ci/rota/internal/jsonx"
)

const adoptPR = "https://github.com/o/r/pull/7"

func adoptRelay(summary string) *jsonx.Object {
	o := jsonx.NewObject()
	o.Set("round", 1)
	o.Set("ts", "2026-01-01T00:00:00Z")
	o.Set("summary", summary)
	return o
}

func adoptRoot(t *testing.T, relays ...any) string {
	t.Helper()
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, ".rota"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(RegistryPath(root), []byte(`{"slots":[]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := Update(root, func(d *Doc) {
		d.AppendSlot(NewSlot("dana", "park/dana", filepath.Join(root, "dana"), "main", ""))
		d.QueuePR(QueuedPR{Issue: "12", Branch: "ben/12-x", PR: adoptPR, From: "ben", Relays: relays, Adopted: true, ReviewSeen: "c1"})
	}); err != nil {
		t.Fatal(err)
	}
	return root
}

// #5360 AC-2: a relay that lands on the queue entry after the transfer was
// planned is read under the lock, so the receiver ends with it.
func TestAdoptQueuedPRKeepsALateRelay(t *testing.T) {
	root := adoptRoot(t, adoptRelay("r1"))
	// the transfer planned here; r2 lands before adoption
	if err := Update(root, func(d *Doc) {
		d.AppendQueuedRelay("ben", adoptRelay("r2"))
	}); err != nil {
		t.Fatal(err)
	}
	ok, err := AdoptQueuedPR(root, adoptPR, "dana", "")
	if err != nil || !ok {
		t.Fatalf("adopted %v: %v", ok, err)
	}
	s := LoadRegistryTolerant(root).Slot("dana")
	if got := len(s.Relays()); got != 2 {
		t.Errorf("dana has %d relays, want r1 and r2", got)
	}
	if s.PR() != adoptPR || s.ReviewSeen() != "c1" {
		t.Errorf("PR %q, cursor %q", s.PR(), s.ReviewSeen())
	}
	if LoadRegistryTolerant(root).QueuedPR(adoptPR) != nil {
		t.Error("the queue entry must go")
	}
}

// #5360 AC-3: adopting again ends with one owner and one copy of each relay;
// an explicit cursor wins over the recorded one.
func TestAdoptQueuedPRTwiceLeavesOneOwner(t *testing.T) {
	root := adoptRoot(t, adoptRelay("r1"))
	if ok, err := AdoptQueuedPR(root, adoptPR, "dana", "explicit"); err != nil || !ok {
		t.Fatalf("first: %v %v", ok, err)
	}
	if ok, err := AdoptQueuedPR(root, adoptPR, "dana", "explicit"); err != nil || ok {
		t.Fatalf("second: adopted %v: %v", ok, err)
	}
	reg := LoadRegistryTolerant(root)
	if got := len(reg.Slot("dana").Relays()); got != 1 {
		t.Errorf("%d relay copies", got)
	}
	if reg.Slot("dana").ReviewSeen() != "explicit" {
		t.Errorf("cursor %q", reg.Slot("dana").ReviewSeen())
	}
	if n := len(reg.PRs()); n != 0 {
		t.Errorf("%d queue entries", n)
	}
}

// A missing receiver refuses and leaves the queue entry.
func TestAdoptQueuedPRMissingSlotKeepsTheEntry(t *testing.T) {
	root := adoptRoot(t, adoptRelay("r1"))
	_, err := AdoptQueuedPR(root, adoptPR, "ghost", "")
	if err == nil || err.Error() != "slot ghost is not in the registry" {
		t.Fatalf("%v", err)
	}
	if LoadRegistryTolerant(root).QueuedPR(adoptPR) == nil {
		t.Error("the entry must stay")
	}
}
