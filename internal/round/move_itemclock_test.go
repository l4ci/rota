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
