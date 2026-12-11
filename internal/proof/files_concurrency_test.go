package proof

import (
	"fmt"
	"sync"
	"testing"
)

// Overlapping appends on one item keep every measured row in the file store.
// The issue store shares its lock and lost-update test with the other notes
// in internal/artifact (TestUpdateNoteKeepsEveryConcurrentEdit).
func TestConcurrentAddsKeepEveryRowInFiles(t *testing.T) {
	st := flat(t)
	const n = 4
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			o := AddOpts{Check: fmt.Sprintf("check %d", i), Result: "PASS", Evidence: "ok", Sha: "abc1234"}
			if _, _, err := Add(st, "B07", proofDay, o); err != nil {
				t.Errorf("add %d: %v", i, err)
			}
		}(i)
	}
	wg.Wait()
	rows, _, err := Show(st, "B07")
	if err != nil || len(rows) != n {
		t.Errorf("rows = %d, want %d (err %v): %+v", len(rows), n, err, rows)
	}
}
