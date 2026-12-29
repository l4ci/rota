package worker

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/l4ci/rota/internal/gittest"
	"github.com/l4ci/rota/internal/rotatree"
	"github.com/l4ci/rota/internal/roundlease"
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
	a, first, err := e.slotTmpEnv(bg, w.dir, "w1")
	if err != nil {
		t.Fatal(err)
	}
	_, err = UpdateSlot(w.dir, "w1", func(s *Slot) { s.o.Set("attempt", "second"); s.o.Set("pr", ghURL) })
	if err != nil {
		t.Fatal(err)
	}
	b, second, err := e.slotTmpEnv(bg, w.dir, "w1")
	if err != nil {
		t.Fatal(err)
	}
	if first != "first" || second != "second" || len(a) == 0 || len(b) == 0 || a[0] == b[0] {
		t.Fatalf("attempts share scratch: %v %v", a, b)
	}
	buf, err := os.ReadFile(filepath.Join(strings.TrimPrefix(b[0], "TMPDIR="), rotatree.ScratchMarker))
	if err != nil {
		t.Fatal(err)
	}
	var rec rotatree.ScratchRecord
	if err := json.Unmarshal(buf, &rec); err != nil || len(rec.Owners) != 1 || rec.Owners[0].Attempt != "second" || rec.Owners[0].PR != "" || rec.Owners[0].Head != "" {
		t.Fatalf("redispatch must use assignment identity: %s (%v)", buf, err)
	}
}

func TestRoundScratchSessionAttemptRequiresSuccessfulDispatch(t *testing.T) {
	w := newWorld(t, ghURL)
	bind := func(task, attempt string) {
		_, err := UpdateSlot(w.dir, "w1", func(s *Slot) { s.Bind(Binding{Task: task, Attempt: attempt}) })
		if err != nil {
			t.Fatal(err)
		}
	}
	check := func(want string) {
		t.Helper()
		if got := LoadRegistryTolerant(w.dir).Slot("w1").SessionAttempt(); got != want {
			t.Fatalf("session attempt %q, want %q", got, want)
		}
	}
	bind("12", "first")
	if err := recordDispatch(w.dir, "w1", "old", "12", "", nil, 0, "", "first"); err != nil {
		t.Fatal(err)
	}
	check("first")
	bind("13", "second")
	check("")
	if err := recordDispatch(w.dir, "w1", "old", "", "", nil, 0, "", ""); err != nil {
		t.Fatal(err)
	}
	check("")
	// A concurrent rebind after allocation invalidates the spawn evidence.
	if err := recordDispatch(w.dir, "w1", "new", "13", "", nil, 0, "", "earlier"); err != nil {
		t.Fatal(err)
	}
	check("")
	if err := recordDispatch(w.dir, "w1", "new", "13", "", nil, 0, "", "second"); err != nil {
		t.Fatal(err)
	}
	check("second")
}

func TestRoundScratchRelayWithTaskNeverProvesReplacement(t *testing.T) {
	dir := gittest.Project(t, `{}`)
	goInit(t, dir, InitOpts{Slots: 1, Base: "main"})
	f := tmuxFake()
	e := envWith(f)
	if _, err := e.Dispatch(bg, dir, DispatchOpts{Slot: "w1", BodyFile: writeBrief(t, "task\n"), Task: "12"}); err != nil {
		t.Fatal(err)
	}
	if _, err := UpdateSlot(dir, "w1", func(s *Slot) { s.Bind(Binding{Task: "13", Attempt: "second"}) }); err != nil {
		t.Fatal(err)
	}
	f.calls = nil
	if _, err := e.Dispatch(bg, dir, DispatchOpts{Slot: "w1", BodyFile: writeBrief(t, "relay\n"), Task: "13", Relay: true}); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(f.calls, ","); got != "send w1 w9:t7" {
		t.Fatalf("expected unchanged session: %s", got)
	}
	if got := LoadRegistryTolerant(dir).Slot("w1").SessionAttempt(); got != "" {
		t.Fatalf("relay credited old handle to new attempt %q", got)
	}
}

// A record that cannot be written leaves no private dir, and each caller keeps
// its own fallback. The umask makes the new dir fail the privacy check.
func TestRoundScratchFailedMarkFallsBack(t *testing.T) {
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
	var stderr strings.Builder
	e := w.env(false).WithDefaults()
	e.Stderr = &stderr
	e.scratchRoot = w.dir
	e.scratchOwners = []rotatree.ScratchOwner{{Round: 1, Slot: "ben", Attempt: "a", Issue: "12", Branch: "ben/12", PR: ghURL, Head: "abc"}}
	Update(w.dir, func(d *Doc) { d.SetRound(1) })
	if _, err := UpdateSlot(w.dir, "w1", func(s *Slot) { s.o.Set("attempt", "first"); s.o.Set("task", "12") }); err != nil {
		t.Fatal(err)
	}
	tr, ok, err := rotatree.TempRootVia(bg, e.Git, w.dir)
	if err != nil || !ok {
		t.Fatal(ok, err)
	}
	slotDir := SlotTmpDir(tr, "w1")
	if err := os.MkdirAll(slotDir, 0o700); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadDir(tr)
	if err != nil {
		t.Fatal(err)
	}
	old := syscall.Umask(0o100)
	defer syscall.Umask(old)

	env, attempt, err := e.slotTmpEnv(bg, w.dir, "w1")
	if err != nil || attempt != "" || len(env) != 1 || env[0] != "TMPDIR="+slotDir {
		t.Fatalf("no shared fallback: %v %q %v", env, attempt, err)
	}
	if !strings.Contains(stderr.String(), "scratch attribution") {
		t.Fatalf("silent worker fallback: %q", stderr.String())
	}
	if left, err := os.ReadDir(slotDir); err != nil || len(left) != 0 {
		t.Fatalf("worker scratch left behind: %v %v", left, err)
	}
	if dir, _ := e.verificationLogDir(bg); dir != e.Getenv("TMPDIR") {
		t.Fatalf("no gate fallback: %s", dir)
	}
	if after, err := os.ReadDir(tr); err != nil || len(after) != len(before) {
		t.Fatalf("gate scratch left behind: %v %v", after, err)
	}
}
