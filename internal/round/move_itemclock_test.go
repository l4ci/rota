package round

import (
	"testing"
	"time"

	"github.com/l4ci/rota/internal/worker"
)

// A returned or reclaimed item gives its clock up, so the next assign starts a
// new one instead of timing out minutes later (#4997).
func TestReturnStopsTheItemClock(t *testing.T) {
	f := newMoveFx(t)
	if err := worker.RecordItemStart(f.root, "12", time.Now().Add(-72*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, err := f.ret("ben", "premise is wrong", nil); err != nil {
		t.Fatal(err)
	}
	if _, ok := worker.LoadRegistryTolerant(f.root).ItemStart("12"); ok {
		t.Error("return must clear the item clock")
	}
}

func TestReclaimStopsTheItemClock(t *testing.T) {
	f := newMoveFx(t)
	f.agents()
	if err := worker.RecordItemStart(f.root, "12", time.Now().Add(-72*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, err := f.reclaim("ben", nil); err != nil {
		t.Fatal(err)
	}
	if _, ok := worker.LoadRegistryTolerant(f.root).ItemStart("12"); ok {
		t.Error("reclaim must clear the item clock")
	}
}

// A transfer between slots keeps the clock: the item is still the same work.
func TestTransferToSlotKeepsTheItemClock(t *testing.T) {
	f := newMoveFx(t)
	at := time.Now().Add(-72 * time.Hour).UTC().Truncate(time.Second)
	// The fixture's assign already stamped a start; replace it.
	if err := worker.ClearItemStart(f.root, "12"); err != nil {
		t.Fatal(err)
	}
	if err := worker.RecordItemStart(f.root, "12", at); err != nil {
		t.Fatal(err)
	}
	if _, err := f.transfer("12", "dana", nil); err != nil {
		t.Fatal(err)
	}
	got, ok := worker.LoadRegistryTolerant(f.root).ItemStart("12")
	if !ok || !got.Equal(at) {
		t.Errorf("transfer must keep the clock: got %v %v, want %v", got, ok, at)
	}
}
