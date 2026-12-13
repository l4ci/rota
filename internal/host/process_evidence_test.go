package host

import (
	"os"
	"path/filepath"
	"reflect"
	"sync"
	"testing"
)

// pidTable is a fake process table: which pids are alive and their start times.
type pidTable struct {
	mu     sync.Mutex
	alive  map[int]bool
	start  map[int]uint64
	hidden map[int]bool // start time unreadable
}

func (p *pidTable) isAlive(pid int) bool { p.mu.Lock(); defer p.mu.Unlock(); return p.alive[pid] }
func (p *pidTable) startOf(pid int) (uint64, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.hidden[pid] {
		return 0, false
	}
	s, ok := p.start[pid]
	return s, ok
}
func (p *pidTable) set(pid int, alive bool, start uint64) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.alive[pid], p.start[pid] = alive, start
}

func evidenceFixture() (Deps, *pidTable) {
	p := &pidTable{alive: map[int]bool{}, start: map[int]uint64{}, hidden: map[int]bool{}}
	return Deps{Alive: p.isAlive, Start: p.startOf, Tree: func(pid int) []int { return []int{pid} }}, p
}

func TestProcessEvidenceRefreshAfterRootExit(t *testing.T) {
	d, p := evidenceFixture()
	p.set(123, true, 10)
	p.set(456, true, 100)
	ev := observeProcesses(d, []int{123, 456})
	p.set(123, false, 10)
	p.set(789, true, 300)
	d.Tree = func(pid int) []int { return []int{pid, 789} }
	ev = refreshEvidence(t, ev, d)
	if want := (processEvidence{{456, 100}, {789, 300}}); !reflect.DeepEqual(ev, want) {
		t.Fatalf("surviving child and its new descendant: got %v, want %v", ev, want)
	}
	// Reuse cannot seed another descendant, while a genuine retained one stays.
	p.set(456, true, 200)
	p.set(999, true, 400)
	d.Tree = func(pid int) []int {
		if pid == 456 {
			return []int{456, 999}
		}
		return []int{pid}
	}
	ev = refreshEvidence(t, ev, d)
	if want := (processEvidence{{789, 300}}); !reflect.DeepEqual(ev, want) {
		t.Fatalf("reused PID acquired descendants: got %v, want %v", ev, want)
	}
	if !ev[0].survives(d) {
		t.Fatal("retained descendant lost incarnation ownership")
	}
}

func TestProcessEvidenceUnknownIdentityBlocksWithoutExpanding(t *testing.T) {
	for _, unknownAtObservation := range []bool{false, true} {
		t.Run(map[bool]string{false: "current-unreadable", true: "observed-unreadable"}[unknownAtObservation], func(t *testing.T) {
			d, p := evidenceFixture()
			p.set(456, true, 100)
			p.hidden[456] = unknownAtObservation
			d.Start = func(pid int) (uint64, bool) {
				start, ok := p.startOf(pid)
				if !ok {
					return 999, false // only a successful read carries an identity
				}
				return start, true
			}
			ev := observeProcesses(d, []int{456})
			if unknownAtObservation && ev[0].Start != 0 {
				t.Fatalf("invented an observation identity: %v", ev)
			}
			p.hidden[456] = !unknownAtObservation
			d.Tree = func(int) []int { return []int{456, 789} }
			ev = refreshEvidence(t, ev, d)
			if len(ev) != 1 || ev[0].PID != 456 || !ev[0].survives(d) {
				t.Fatalf("unknown identity must block without expanding: %v", ev)
			}
			if unknownAtObservation && ev[0].Start != 0 {
				t.Fatalf("assigned today's identity to an unknown old PID: %v", ev)
			}
			p.set(456, false, 100)
			if got := refreshEvidence(t, ev, d); len(got) != 0 {
				t.Fatalf("exited unknown process kept: %v", got)
			}
		})
	}
}

func TestProcessEvidenceRetentionPrunesAndUpgradesTrustedObservations(t *testing.T) {
	d, p := evidenceFixture()
	p.set(42, true, 10)
	p.hidden[42] = true
	ev := observeProcesses(d, []int{42})
	p.hidden[42] = false
	ev = ev.retain(d, []int{42, 42, -1})
	if want := (processEvidence{{42, 10}}); !reflect.DeepEqual(ev, want) {
		t.Fatalf("trusted tree did not upgrade unknown start or deduplicate: %v", ev)
	}
	for i := 0; i < 60; i++ {
		pid := 1000 + i
		p.set(pid, true, uint64(i+1))
		if i > 0 {
			p.set(pid-1, false, 0)
		}
		ev = ev.retain(d, []int{42, pid})
	}
	p.set(1059, true, 777)
	ev = ev.retain(d, []int{42})
	if want := (processEvidence{{42, 10}}); !reflect.DeepEqual(ev, want) {
		t.Fatalf("dead/reused observations accumulated: %v", ev)
	}
}

func TestProcessEvidenceUnreadableObservationPreservesKnownIncarnation(t *testing.T) {
	d, p := evidenceFixture()
	p.set(456, true, 100)
	ev := observeProcesses(d, []int{456})
	p.hidden[456] = true
	ev = ev.retain(d, []int{456})
	if len(ev) != 1 || !ev[0].survives(d) {
		t.Fatal("unreadable observation discarded a surviving recorded process")
	}
	p.hidden[456] = false
	p.set(456, true, 200)
	if ev[0].survives(d) {
		t.Fatal("unreadable fresh observation left an unknown blocker for a reused PID")
	}
}

func TestProcessEvidenceLegacyStaysUnknown(t *testing.T) {
	d, p := evidenceFixture()
	p.set(3, true, 999)
	d.Tree = func(int) []int { return []int{3, 789} }
	ev := refreshEvidence(t, unknownProcesses([]int{3}), d)
	if want := (processEvidence{{PID: 3}}); !reflect.DeepEqual(ev, want) {
		t.Fatalf("legacy evidence acquired current incarnation/descendants: %v", ev)
	}
	if !ev[0].survives(d) {
		t.Fatal("legacy unknown process must conservatively block alone")
	}
}

func TestOrcaProcessesGone(t *testing.T) {
	d, p := evidenceFixture()
	d.FS = OSFileSystem{}
	o := &orca{d: d}
	h := orcaHandle{PIDFile: filepath.Join(t.TempDir(), "pid")}
	if o.processesGone(h) {
		t.Fatal("unreadable evidence must not prove the processes gone")
	}
	if err := os.WriteFile(h.PIDFile, []byte("456"), 0o600); err != nil {
		t.Fatal(err)
	}
	store := evidenceStore{fs: d.FS, path: h.PIDFile + ".tree"}
	if err := store.Save(processEvidence{{456, 100}, {789, 300}}); err != nil {
		t.Fatal(err)
	}
	p.set(789, true, 300)
	if o.processesGone(h) {
		t.Fatal("a surviving retained identity was reported gone")
	}
	p.set(789, true, 301)
	if !o.processesGone(h) {
		t.Fatal("a reused PID counted as a survivor")
	}
	if err := store.Save(processEvidence{}); err != nil {
		t.Fatal(err)
	}
	if !o.processesGone(h) {
		t.Fatal("empty evidence must mean gone")
	}
}

func refreshEvidence(t *testing.T, ev processEvidence, d Deps) processEvidence {
	t.Helper()
	out, err := ev.refresh(d)
	if err != nil {
		t.Fatal(err)
	}
	return out
}
