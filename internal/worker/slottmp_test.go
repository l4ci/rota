package worker

import (
	"github.com/l4ci/rota/internal/roundlease"
	"testing"
)

func TestSystemTmpEnvironDropsOnlySlotTmpdir(t *testing.T) {
	root := "/p/.rota/tmp"
	for _, c := range []struct {
		tmp  string
		kept bool
	}{
		{root + "/slots/ben", false},
		{root + "/slots", false},
		{root + "/slotsx", true},
		{"/var/tmp/x", true},
	} {
		got := SystemTmpEnviron([]string{"A=1", "TMPDIR=" + c.tmp}, root)
		if kept := len(got) == 2; kept != c.kept {
			t.Errorf("TMPDIR=%s: got %v, kept=%v want %v", c.tmp, got, kept, c.kept)
		}
	}
}

func TestSlotTmpRoundScratchSeparateAttempts(t *testing.T) {
	w := newWorld(t, ghURL)
	lease := fakeLeaseEnv(100)
	cd, err := CommonDir(bg, w.env(false).WithDefaults().Git, w.dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := lease.Acquire(cd, w.dir, roundlease.Holder{PID: 100}, 1); err != nil {
		t.Fatal(err)
	}
	w.lease = func() roundlease.Env { return lease }
	e := w.env(false).WithDefaults()
	Update(w.dir, func(d *Doc) { d.SetRound(1) })
	_, err = UpdateSlot(w.dir, "w1", func(s *Slot) { s.o.Set("attempt", "first"); s.o.Set("task", "12") })
	if err != nil {
		t.Fatal(err)
	}
	a, err := e.slotTmpEnv(bg, w.dir, "w1")
	if err != nil {
		t.Fatal(err)
	}
	_, err = UpdateSlot(w.dir, "w1", func(s *Slot) { s.o.Set("attempt", "second") })
	if err != nil {
		t.Fatal(err)
	}
	b, err := e.slotTmpEnv(bg, w.dir, "w1")
	if err != nil {
		t.Fatal(err)
	}
	if len(a) == 0 || len(b) == 0 || a[0] == b[0] {
		t.Fatalf("attempts share scratch: %v %v", a, b)
	}
}
