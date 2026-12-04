package reap

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// One preview reads the process table once, whatever kinds hold candidates:
// on a host without /proc each read is a whole lsof run (#4287).
func TestFindReadsProcessTableOnce(t *testing.T) {
	in := tmpInput(t, tmpRoot(t, map[string]time.Duration{"run-a": 5 * time.Hour}), nil, nil)
	in.SystemTemp = sysTemp(t, map[string]time.Duration{"rota-smoke.old": 3 * time.Hour})
	calls := 0
	in.ProcessUses = func() ([]ProcUse, error) {
		calls++
		return nil, nil
	}
	res := find(t, in, KindTmp, KindSysTmp)
	if len(res.Candidates) != 2 {
		t.Fatalf("candidates = %v", ids(res.Candidates))
	}
	if calls != 1 {
		t.Fatalf("ProcessUses calls = %d, want 1", calls)
	}
}

// applyInput lists five old tmp entries and two old systmp dirs and counts the
// process-table reads Apply makes, with uses as the table.
func applyInput(t *testing.T, uses func(call int) ([]ProcUse, error)) (Input, []Candidate, *int) {
	t.Helper()
	in := tmpInput(t, tmpRoot(t, map[string]time.Duration{"a": 5 * time.Hour, "b": 5 * time.Hour, "c": 5 * time.Hour, "d": 5 * time.Hour, "e": 5 * time.Hour}), nil, nil)
	in.SystemTemp = sysTemp(t, map[string]time.Duration{"rota-smoke.old": 3 * time.Hour, "rota-gate-tmp.old": 3 * time.Hour})
	res := find(t, in, KindTmp, KindSysTmp)
	if len(res.Candidates) != 7 {
		t.Fatalf("candidates = %v", ids(res.Candidates))
	}
	calls := 0
	in.ProcessUses = func() ([]ProcUse, error) {
		calls++
		return uses(calls)
	}
	return in, res.Candidates, &calls
}

// Apply shares one read of the process table across its removals: without
// /proc each read is a whole lsof run, so one per entry took hours (#4559).
func TestApplyReadsProcessTableOncePerRun(t *testing.T) {
	in, cands, calls := applyInput(t, func(int) ([]ProcUse, error) { return nil, nil })
	applied := Apply(bg, in, cands)
	if len(applied.Reaped) != 7 || len(applied.Failed) != 0 {
		t.Fatalf("apply = %+v", applied)
	}
	if *calls != 1 {
		t.Fatalf("ProcessUses calls = %d, want 1", *calls)
	}
}

// A shared read older than applyUsesMaxAge is not trusted: the next removal
// reads afresh.
func TestApplyRereadsAStaleProcessTable(t *testing.T) {
	old := applyUsesMaxAge
	applyUsesMaxAge = 0
	t.Cleanup(func() { applyUsesMaxAge = old })
	in, cands, calls := applyInput(t, func(int) ([]ProcUse, error) { return nil, nil })
	Apply(bg, in, cands)
	if *calls != 7 {
		t.Fatalf("ProcessUses calls = %d, want one per removal (7)", *calls)
	}
}

// A read slower than applyUsesMaxAge still serves the removals after it: its
// age counts from when it returned, not from when it started, or every
// removal would run its own lsof again.
func TestApplySlowReadServesTheNextRemovals(t *testing.T) {
	now := time.Now()
	old := clock
	clock = func() time.Time { return now }
	t.Cleanup(func() { clock = old })
	in, cands, calls := applyInput(t, func(int) ([]ProcUse, error) {
		now = now.Add(2 * applyUsesMaxAge)
		return nil, nil
	})
	applied := Apply(bg, in, cands)
	if len(applied.Reaped) != 7 {
		t.Fatalf("apply = %+v", applied)
	}
	if *calls != 1 {
		t.Fatalf("ProcessUses calls = %d, want 1", *calls)
	}
}

// An entry written after the shared read started may belong to a process that
// read did not see: it is re-checked against a fresh read, and held by it.
func TestApplyRechecksAnEntryWrittenAfterTheRead(t *testing.T) {
	old := tmpMinAge
	tmpMinAge = 0
	t.Cleanup(func() { tmpMinAge = old })
	var b string
	in, cands, calls := applyInput(t, func(call int) ([]ProcUse, error) {
		if call == 1 {
			// A run starts in b while the first read is in flight.
			now := time.Now()
			if err := os.Chtimes(filepath.Join(b, "data"), now, now); err != nil {
				t.Error(err)
			}
			return nil, nil
		}
		return []ProcUse{{PID: 7, Paths: []string{b}}}, nil
	})
	b = filepath.Join(in.TempRoot, "b")
	applied := Apply(bg, in, cands)
	if len(applied.Failed) != 1 || applied.Failed[0].ID != "tmp:b" || !strings.Contains(applied.Failed[0].Error, "live process 7") {
		t.Fatalf("failed = %+v", applied.Failed)
	}
	if _, err := os.Lstat(b); err != nil {
		t.Errorf("entry in use was removed: %v", err)
	}
	if *calls != 2 {
		t.Errorf("ProcessUses calls = %d, want 2", *calls)
	}
}

// A table that cannot be read holds every entry, and the failed read is
// shared rather than retried per entry.
func TestApplyUnreadableProcessTableHoldsEveryEntry(t *testing.T) {
	in, cands, calls := applyInput(t, func(int) ([]ProcUse, error) { return nil, errors.New("lsof failed") })
	applied := Apply(bg, in, cands)
	if len(applied.Reaped) != 0 || len(applied.Failed) != 7 {
		t.Fatalf("apply = %+v", applied)
	}
	for _, f := range applied.Failed {
		if !strings.Contains(f.Error, "cannot prove no process uses it: lsof failed") {
			t.Errorf("%s: %s", f.ID, f.Error)
		}
	}
	if *calls != 1 {
		t.Errorf("ProcessUses calls = %d, want 1", *calls)
	}
}

// A long apply run says how far it got every applyProgressEvery removals.
func TestApplyReportsProgress(t *testing.T) {
	old := applyProgressEvery
	applyProgressEvery = 3
	t.Cleanup(func() { applyProgressEvery = old })
	in, cands, _ := applyInput(t, func(int) ([]ProcUse, error) { return nil, nil })
	var steps []string
	in.Progress = func(step string) { steps = append(steps, step) }
	Apply(bg, in, cands)
	want := "reading the process table|removed 3 of 7 candidates|removed 6 of 7 candidates"
	if got := strings.Join(steps, "|"); got != want {
		t.Fatalf("progress = %q, want %q", got, want)
	}
}

// An old entry opened read-only after the shared read leaves its mtime alone,
// so only a fresh read can see the new use. Where a read is cheap (/proc) each
// removal reads afresh and holds it, for both temp kinds (#4594).
func TestApplyHoldsAnOldEntryOpenedAfterTheRead(t *testing.T) {
	for _, kind := range []string{KindTmp, KindSysTmp} {
		t.Run(kind, func(t *testing.T) {
			old := applyProgressEvery
			applyProgressEvery = 3
			t.Cleanup(func() { applyProgressEvery = old })
			opened := false
			var target Candidate
			in, cands, _ := applyInput(t, func(int) ([]ProcUse, error) {
				if opened {
					return []ProcUse{{PID: 9, Paths: []string{filepath.Join(target.Path, "data")}}}, nil
				}
				return nil, nil
			})
			in.CheapProcessUses = true
			for _, c := range cands {
				if c.Kind == kind {
					target = c
				}
			}
			in.Progress = func(step string) {
				if strings.HasPrefix(step, "removed 3 of") {
					opened = true // a process opens target's old file; no mtime changes
				}
			}
			applied := Apply(bg, in, cands)
			if len(applied.Failed) != 1 || applied.Failed[0].ID != target.ID || !strings.Contains(applied.Failed[0].Error, "live process 9") {
				t.Fatalf("failed = %+v", applied.Failed)
			}
			if _, err := os.Lstat(target.Path); err != nil {
				t.Errorf("entry in use was removed: %v", err)
			}
		})
	}
}

// Where a read is costly (lsof on macOS) the shared read stands: the removers
// keep #4559's bound, and the cache window is the accepted race.
func TestApplyCostlyTableStaysSharedAfterAnOpen(t *testing.T) {
	old := applyProgressEvery
	applyProgressEvery = 3
	t.Cleanup(func() { applyProgressEvery = old })
	in, cands, calls := applyInput(t, func(int) ([]ProcUse, error) { return nil, nil })
	applied := Apply(bg, in, cands)
	if len(applied.Reaped) != 7 || *calls != 1 {
		t.Fatalf("apply = %+v, ProcessUses calls = %d, want 7 reaped and 1 call", applied, *calls)
	}
}
