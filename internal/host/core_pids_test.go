package host

import (
	"context"
	"errors"
	"os"
	"reflect"
	"strings"
	"testing"
)

func corePidFixture(t *testing.T, tree ...int) (Host, *coreFake, *coreHost, *pidTable) {
	t.Helper()
	h, f := coreFixture(t)
	c := h.(*coreHost)
	tab := &pidTable{alive: map[int]bool{}, start: map[int]uint64{}, hidden: map[int]bool{}}
	c.d.Alive, c.d.Start, c.d.KillWait = tab.isAlive, tab.startOf, 1
	c.d.Tree = func(p int) []int { return append([]int{p}, tree...) }
	return h, f, c, tab
}

func readProcs(t *testing.T, c *coreHost, s string) processEvidence {
	t.Helper()
	v, e := c.owned(s)
	if e != nil {
		t.Fatal(e)
	}
	st, _ := c.pidStore(v)
	f, e := readCorePIDs(st)
	if e != nil {
		t.Fatal(e)
	}
	return f.Procs
}

func writePIDs(t *testing.T, c *coreHost, s, raw string) {
	t.Helper()
	v, e := c.owned(s)
	if e != nil {
		t.Fatal(e)
	}
	p, _ := c.recordPath(v)
	if e = c.d.FS.WriteFileAtomic(p+".pids", []byte(raw)); e != nil {
		t.Fatal(e)
	}
}

func TestCoreKillIgnoresReusedPidButBlocksOnSurvivor(t *testing.T) {
	h, f, c, tab := corePidFixture(t, 77)
	tab.set(77, true, 100)
	s := coreSpawn(t, h)
	f.missing = true
	err := h.Kill(context.Background(), "dana", s)
	if err == nil || !strings.Contains(err.Error(), "cleanup unproved; surviving pids: 77") {
		t.Fatalf("genuine survivor (same start) must block: %v", err)
	}
	// The number is now held by an unrelated process.
	tab.set(77, true, 200)
	if err = h.Kill(context.Background(), "dana", s); err != nil {
		t.Fatalf("reused pid blocked cleanup: %v", err)
	}
	if f.kills != 0 {
		t.Fatalf("missing terminal was killed: %d", f.kills)
	}
	for _, p := range readProcs(t, c, s) {
		if p.PID == 77 {
			t.Fatalf("reused pid kept as evidence: %+v", p)
		}
	}
}

// Kill closes the terminal over RPC and only polls recorded pids; it never
// signals one. A live terminal is still closed while a stale recorded pid, now
// held by a stranger, is ignored.
func TestCoreKillClosesLiveTerminalPastReusedPid(t *testing.T) {
	h, f, _, tab := corePidFixture(t, 77)
	tab.set(77, true, 100)
	s := coreSpawn(t, h)
	tab.set(77, true, 200)
	c := h.(*coreHost)
	c.d.Tree = func(p int) []int { return []int{p} } // the stranger is not in the tree
	if err := h.Kill(context.Background(), "dana", s); err != nil {
		t.Fatal(err)
	}
	if f.kills != 1 {
		t.Fatalf("kills=%d", f.kills)
	}
}

func TestCoreLegacyBarePidsIgnoredWithoutLiveTree(t *testing.T) {
	h, f, c, tab := corePidFixture(t)
	s := coreSpawn(t, h)
	// A legacy file from before start times: pid 77 is now a stranger.
	tab.set(77, true, 9)
	tab.set(88, true, 9)
	writePIDs(t, c, s, "[77,88]")
	f.missing = true
	if err := h.Kill(context.Background(), "dana", s); err != nil {
		t.Fatalf("legacy bare pids outside the live tree blocked cleanup: %v", err)
	}
}

func TestCoreLegacyBarePidRecordedWhenSeenInLiveTree(t *testing.T) {
	h, _, c, tab := corePidFixture(t, 77)
	tab.set(77, true, 100)
	s := coreSpawn(t, h)
	writePIDs(t, c, s, "[77,88]")
	tab.set(88, true, 9) // stranger, not in the tree
	err := h.Kill(context.Background(), "dana", s)
	if err == nil || !strings.Contains(err.Error(), "surviving pids: 77") || strings.Contains(err.Error(), "88") {
		t.Fatalf("legacy pid in the live tree must block, stranger must not: %v", err)
	}
	var found bool
	for _, p := range readProcs(t, c, s) {
		if p.PID == 88 {
			t.Fatalf("stranger kept: %+v", p)
		}
		if p.PID == 77 && p.Start == 100 {
			found = true
		}
	}
	if !found {
		t.Fatal("legacy pid not upgraded with its start time")
	}
}

func TestCoreKillRefusesEmptyBarePids(t *testing.T) {
	for _, state := range []string{"live", "finished", "not_found"} {
		t.Run(state, func(t *testing.T) {
			h, f, c, _ := corePidFixture(t)
			s := coreSpawn(t, h)
			writePIDs(t, c, s, "[]")
			if state == "not_found" {
				f.missing = true
			} else {
				f.state = state
			}
			if err := h.Kill(context.Background(), "dana", s); err == nil || !strings.Contains(err.Error(), "process evidence corrupt") {
				t.Fatalf("empty bare evidence must refuse cleanup: %v", err)
			}
			if f.kills != 0 {
				t.Fatalf("unproved cleanup closed a terminal: %d", f.kills)
			}
			v, err := c.owned(s)
			if err != nil {
				t.Fatalf("refusal lost ownership: %v", err)
			}
			store, err := c.pidStore(v)
			if err != nil {
				t.Fatal(err)
			}
			raw, err := c.d.FS.ReadFile(store.path)
			if err != nil || string(raw) != "[]" {
				t.Fatalf("refusal rewrote invalid evidence: %q, %v", raw, err)
			}
		})
	}
}

// The spawn-time .pids write can fail after the handle is saved. A later Kill
// of a finished terminal then has nothing it can prove gone, so it must refuse
// instead of proving only that the terminal is closed.
func TestCoreKillRefusesFinishedTerminalWhenPidsFileMissing(t *testing.T) {
	h, f, c, tab := corePidFixture(t, 77)
	tab.set(77, true, 100)
	s := coreSpawn(t, h)
	v, e := c.owned(s)
	if e != nil || len(v.PIDs) != 0 {
		t.Fatalf("new handle must carry no pids: %+v %v", v, e)
	}
	st, _ := c.pidStore(v)
	if e = c.d.FS.Remove(st.path); e != nil {
		t.Fatal(e)
	}
	f.state = "finished"
	err := h.Kill(context.Background(), "dana", s)
	if err == nil || !strings.Contains(err.Error(), "without process evidence") {
		t.Fatalf("kill must fail closed on missing evidence: %v", err)
	}
}

// Slots spawned before the upgrade hold handles with bare pids. Snapshot
// re-encodes the stored record, which must still equal the recorded handle.
func TestCoreSnapshotMatchesHandleWithBarePids(t *testing.T) {
	h, _, c, _ := corePidFixture(t)
	v, e := c.owned(coreSpawn(t, h))
	if e != nil {
		t.Fatal(e)
	}
	v.PIDs = []int{v.PID, 77}
	if e = c.save(v); e != nil {
		t.Fatal(e)
	}
	agents, e := h.Capabilities().Snapshotter.Snapshot(context.Background())
	if e != nil || len(agents) != 1 || agents[0].Tab != coreEncode(v) {
		t.Fatalf("older handle no longer matches: %+v %v", agents, e)
	}
}

// A worker that exits during startup finishes before the first process-evidence
// write. The finished terminal holds nothing to kill, so Kill must clear it
// (AC-1), also once Core removed the terminal (AC-2), without a manual .pids.
func TestCoreKillClearsStartupExitBeforeEvidenceWrite(t *testing.T) {
	for _, removed := range []bool{false, true} {
		h, f, _, _ := corePidFixture(t)
		f.state = "finished"
		s, e := h.Spawn(context.Background(), SpawnOpts{Slot: "dana", Cwd: "/work", Launch: "codex"})
		if s == "" || e == nil || !strings.Contains(e.Error(), "finished during startup") {
			t.Fatalf("removed=%v: want startup exit with handle: %q %v", removed, s, e)
		}
		f.missing = removed
		if err := h.Kill(context.Background(), "dana", s); err != nil {
			t.Fatalf("removed=%v: startup-exit slot not cleared: %v", removed, err)
		}
	}
}

// AC-3: a live terminal with no recorded evidence and no observable tree keeps
// the refusal.
func TestCoreKillRefusesLiveTerminalWithoutEvidence(t *testing.T) {
	h, f, c, tab := corePidFixture(t)
	tab.set(77, true, 100)
	s := coreSpawn(t, h)
	v, _ := c.owned(s)
	st, _ := c.pidStore(v)
	if e := c.d.FS.Remove(st.path); e != nil {
		t.Fatal(e)
	}
	c.d.Tree = func(int) []int { return nil }
	_ = f
	err := h.Kill(context.Background(), "dana", s)
	if err == nil || !strings.Contains(err.Error(), "without process evidence") {
		t.Fatalf("live terminal must keep the refusal: %v", err)
	}
}

// The terminal root can exit before a retained child spawns its own child.
// Closing the native terminal then ends the retained child, but not its child.
func TestCoreKillRefreshesRetainedDescendantsAfterRootExit(t *testing.T) {
	h, f, c, tab := corePidFixture(t, 77)
	tab.set(42, true, 10)
	tab.set(77, true, 100)
	s := coreSpawn(t, h)
	tab.set(42, false, 10)
	f.state = "finished"
	tab.set(88, true, 300)
	c.d.Tree = func(pid int) []int {
		if pid == 77 {
			return []int{77, 88}
		}
		return []int{pid}
	}
	v, err := c.owned(s)
	if err != nil {
		t.Fatal(err)
	}
	store, err := c.pidStore(v)
	if err != nil {
		t.Fatal(err)
	}
	intent, err := c.spawnIntentPath(v.Endpoint, v.Core, v.Slot, v.Cwd)
	if err != nil {
		t.Fatal(err)
	}
	var beforeClose evidenceFile
	var readErr error
	f.onKill = func() {
		beforeClose, readErr = store.Load()
		tab.set(77, false, 100)
	}
	if err := h.Kill(context.Background(), "dana", s); err == nil || !strings.Contains(err.Error(), "surviving pids: 88") {
		t.Fatalf("cleanup must refuse while the later descendant survives: %v", err)
	}
	if want := (processEvidence{{77, 100}, {88, 300}}); readErr != nil || !reflect.DeepEqual(beforeClose.Procs, want) {
		t.Fatalf("complete proof must persist before close: got %v, error %v, want %v", beforeClose.Procs, readErr, want)
	}
	if _, err := c.d.FS.Stat(intent); err != nil {
		t.Fatalf("failed cleanup lost spawn intent: %v", err)
	}
	// Retry through an absent native handle: only the saved new descendant
	// can prevent false success now that its parent has also exited.
	f.missing = true
	if err := h.Kill(context.Background(), "dana", s); err == nil || !strings.Contains(err.Error(), "surviving pids: 88") {
		t.Fatalf("retry lost the later descendant: %v", err)
	}
	tab.set(88, false, 300)
	if err := h.Kill(context.Background(), "dana", s); err != nil {
		t.Fatalf("cleanup refused after all observed incarnations exited: %v", err)
	}
	if _, err := c.d.FS.Stat(intent); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("successful cleanup kept spawn intent: %v", err)
	}
	if f.kills != 1 {
		t.Fatalf("absent terminal received another kill: %d", f.kills)
	}
}

func TestCoreKillRefreshesRetainedDescendantsWithAbsentTerminal(t *testing.T) {
	h, f, c, tab := corePidFixture(t, 77)
	tab.set(42, true, 10)
	tab.set(77, true, 100)
	s := coreSpawn(t, h)
	tab.set(42, false, 10)
	f.missing = true
	tab.set(88, true, 300)
	c.d.Tree = func(pid int) []int {
		if pid == 77 {
			return []int{77, 88}
		}
		return []int{pid}
	}
	if err := h.Kill(context.Background(), "dana", s); err == nil || !strings.Contains(err.Error(), "88") {
		t.Fatalf("absent terminal lost the later descendant: %v", err)
	}
	if want := (processEvidence{{77, 100}, {88, 300}}); !reflect.DeepEqual(readProcs(t, c, s), want) {
		t.Fatalf("later descendant not persisted: got %v, want %v", readProcs(t, c, s), want)
	}
	tab.set(77, false, 100)
	if err := h.Kill(context.Background(), "dana", s); err == nil || !strings.Contains(err.Error(), "surviving pids: 88") {
		t.Fatalf("absent-terminal retry lost the later descendant: %v", err)
	}
	tab.set(88, false, 300)
	if err := h.Kill(context.Background(), "dana", s); err != nil {
		t.Fatal(err)
	}
	if f.kills != 0 {
		t.Fatalf("absent terminal received kill RPCs: %d", f.kills)
	}
}

func TestCoreKillRetainedIdentityDoesNotAdoptStrangers(t *testing.T) {
	for _, kind := range []string{"reused", "observed-unreadable", "current-unreadable"} {
		t.Run(kind, func(t *testing.T) {
			h, f, c, tab := corePidFixture(t, 77)
			tab.set(42, true, 10)
			tab.set(77, true, 100)
			tab.hidden[77] = kind == "observed-unreadable"
			s := coreSpawn(t, h)
			tab.set(42, false, 10)
			f.state = "finished"
			tab.hidden[77] = kind == "current-unreadable"
			if kind == "reused" {
				tab.set(77, true, 200)
			}
			tab.set(88, true, 300)
			c.d.Tree = func(pid int) []int { return []int{pid, 88} }
			err := h.Kill(context.Background(), "dana", s)
			want := processEvidence{}
			if kind == "reused" {
				if err != nil {
					t.Fatalf("reused PID or its stranger descendants blocked cleanup: %v", err)
				}
			} else {
				if err == nil || !strings.Contains(err.Error(), "surviving pids: 77") || strings.Contains(err.Error(), "88") {
					t.Fatalf("unknown identity must block without adopting descendants: %v", err)
				}
				start := uint64(100)
				if kind == "observed-unreadable" {
					start = 0 // today's readable identity cannot upgrade the old unknown
				}
				want = processEvidence{{77, start}}
			}
			if got := readProcs(t, c, s); !reflect.DeepEqual(got, want) {
				t.Fatalf("untrusted descendants or identity persisted: got %v, want %v", got, want)
			}
			tab.set(77, false, 100)
			if err := h.Kill(context.Background(), "dana", s); err != nil {
				t.Fatalf("stranger descendant still blocks after retained process exited: %v", err)
			}
		})
	}
}

type refuseCoreEvidenceFS struct{ FileSystem }

func (f refuseCoreEvidenceFS) WriteFileAtomic(path string, data []byte) error {
	if strings.HasSuffix(path, ".pids") {
		return os.ErrPermission
	}
	return f.FileSystem.WriteFileAtomic(path, data)
}

func TestCoreKillRefusesUnpersistedRefreshedDescendants(t *testing.T) {
	h, f, c, tab := corePidFixture(t, 77)
	tab.set(42, true, 10)
	tab.set(77, true, 100)
	s := coreSpawn(t, h)
	before := readProcs(t, c, s)
	tab.set(42, false, 10)
	f.state = "finished"
	tab.set(88, true, 300)
	c.d.Tree = func(pid int) []int { return []int{pid, 88} }
	fs := c.d.FS
	c.d.FS = refuseCoreEvidenceFS{fs}
	if err := h.Kill(context.Background(), "dana", s); err == nil || !strings.Contains(err.Error(), "pre-close process evidence could not persist") {
		t.Fatalf("unpersisted evidence must refuse before close: %v", err)
	}
	if f.kills != 0 {
		t.Fatalf("closed before persisting new descendants: %d", f.kills)
	}
	if got := readProcs(t, c, s); !reflect.DeepEqual(got, before) {
		t.Fatalf("failed save changed evidence: got %v, want %v", got, before)
	}
	c.d.FS = fs
	f.onKill = func() {
		tab.set(77, false, 100)
		tab.set(88, false, 300)
	}
	if err := h.Kill(context.Background(), "dana", s); err != nil {
		t.Fatalf("cleanup refused after both descendants exited on close: %v", err)
	}
	if f.kills != 1 {
		t.Fatalf("successful retry did not close the terminal: %d", f.kills)
	}
}

func TestCoreKillRefusesUntrustedCleanupInputs(t *testing.T) {
	for _, kind := range []string{"invalid-handle", "changed-ownership", "initial-transport", "corrupt-evidence", "unreadable-evidence"} {
		t.Run(kind, func(t *testing.T) {
			h, f, c, _ := corePidFixture(t)
			s := coreSpawn(t, h)
			switch kind {
			case "invalid-handle":
				s = "invalid"
			case "changed-ownership":
				f.labels["rota.owner"] = "foreign"
			case "initial-transport":
				f.failMethod = "terminal.get"
			case "corrupt-evidence":
				writePIDs(t, c, s, "{")
			case "unreadable-evidence":
				v, err := c.owned(s)
				if err != nil {
					t.Fatal(err)
				}
				store, err := c.pidStore(v)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.Remove(store.path); err != nil {
					t.Fatal(err)
				}
				if err := os.Mkdir(store.path, 0700); err != nil {
					t.Fatal(err)
				}
			}
			if err := h.Kill(context.Background(), "dana", s); err == nil {
				t.Fatal("untrusted cleanup input permitted close")
			}
			if f.kills != 0 {
				t.Fatalf("untrusted cleanup input killed a terminal: %d", f.kills)
			}
		})
	}
}
