package plan

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/l4ci/rota/internal/artifact"
	"github.com/l4ci/rota/internal/artifact/artifacttest"
	"github.com/l4ci/rota/internal/backlog"
	"github.com/l4ci/rota/internal/exitcode"
)

// An explicit design names the design being linked, for both item and slice
// plans. A missing design must refuse creation without leaving a plan behind.
func TestStoresExplicitDesignContract(t *testing.T) {
	for _, backend := range []string{"files", "notes"} {
		for _, key := range []string{"M01-B07", "M01-S01"} {
			t.Run(backend+"/"+key, func(t *testing.T) {
				root := project(t)
				st := Files(root)
				n := artifacttest.NewNotes()
				want := ".rota/designs/B99.md"
				if backend == "notes" {
					st = NewNotes(root, func(string) (artifact.Notes, error) { return n, nil }, func() (SliceStore, error) { return &slicesFake{m: map[[2]string]string{}}, nil }, nil)
					want = "note:B99:design"
				}
				o := AddOpts{Key: key, Title: "Plan", Design: "B99"}
				if _, _, err := Add(root, st, o, testDay); exitOf(err) != 3 {
					t.Fatalf("missing explicit design: %v, want exit 3", err)
				}
				if _, err := Show(st, key); exitOf(err) != 3 {
					t.Fatalf("refused add left a plan: %v", err)
				}
				if backend == "notes" {
					n.NotePut("B99", "design", "# Design")
					slices := &slicesFake{m: map[[2]string]string{}}
					st = NewNotes(root, func(string) (artifact.Notes, error) { return n, nil }, func() (SliceStore, error) { return slices, nil }, nil)
				} else if err := os.WriteFile(filepath.Join(root, want), []byte("# Design"), 0o644); err != nil {
					t.Fatal(err)
				}
				if _, _, err := Add(root, st, o, testDay); err != nil {
					t.Fatal(err)
				}
				got, err := Show(st, key)
				if err != nil || !strings.Contains(got, "design: "+want+"\n") {
					t.Fatalf("explicit design pointer: %q, %v; want %s", got, err, want)
				}
			})
		}
	}
}

// Item identity follows the storage owner: the full milestone key for files,
// the item alone for notes. The same key forms govern add and show.
func TestStoresKeyContract(t *testing.T) {
	for _, backend := range []string{"files", "notes"} {
		t.Run(backend, func(t *testing.T) {
			root := project(t)
			st := Files(root)
			if backend == "notes" {
				st, _, _ = itemStore(t)
			}
			if _, _, err := Add(root, st, AddOpts{Key: "M01-B07", Title: "First"}, testDay); err != nil {
				t.Fatal(err)
			}
			wantShow, wantAdd, wantBare := 3, 0, 2
			if backend == "notes" {
				wantShow, wantAdd, wantBare = 0, 4, 0
			}
			if _, err := Show(st, "M02-B07"); exitOf(err) != wantShow {
				t.Errorf("show under another milestone: %v, want exit %d", err, wantShow)
			}
			if _, _, err := Add(root, st, AddOpts{Key: "M02-B07", Title: "Second"}, testDay); exitOf(err) != wantAdd {
				t.Errorf("add under another milestone: %v, want exit %d", err, wantAdd)
			}
			if _, err := Show(st, "B07"); exitOf(err) != wantBare {
				t.Errorf("show bare item: %v, want exit %d", err, wantBare)
			}
			if _, _, err := Add(root, st, AddOpts{Key: "B08", Title: "Bare"}, testDay); exitOf(err) != wantBare {
				t.Errorf("add bare item: %v, want exit %d", err, wantBare)
			}
		})
	}
}

// slicesFake is an in-memory SliceStore.
type slicesFake struct{ m map[[2]string]string }

func (f *slicesFake) SliceUnits(mid string) ([]string, error) {
	var out []string
	for k := range f.m {
		if k[0] == mid {
			out = append(out, k[1])
		}
	}
	sort.Strings(out)
	return out, nil
}

func (f *slicesFake) SliceGet(mid, unit string) (string, bool, error) {
	t, ok := f.m[[2]string{mid, unit}]
	return t, ok, nil
}

func (f *slicesFake) SlicePut(mid, unit, text string) (bool, error) {
	k := [2]string{mid, unit}
	if old, ok := f.m[k]; ok && old == text {
		return false, nil
	}
	f.m[k] = text
	return true, nil
}

func (f *slicesFake) SliceRm(mid, unit string) (bool, error) {
	k := [2]string{mid, unit}
	_, ok := f.m[k]
	delete(f.m, k)
	return ok, nil
}

func (f *slicesFake) SlicePlans(mid string) ([]backlog.SlicePlan, error) {
	units, _ := f.SliceUnits(mid)
	out := []backlog.SlicePlan{}
	for _, u := range units {
		out = append(out, backlog.SlicePlan{Milestone: mid, Unit: u, Text: f.m[[2]string{mid, u}]})
	}
	return out, nil
}

// Both stores answer the verbs the same way, for item plans and slice plans:
// same keys, exits, hints and changed flags.
func TestStoresShareTheVerbs(t *testing.T) {
	notes, slices := artifacttest.NewNotes(), &slicesFake{m: map[[2]string]string{}}
	var warned []string
	root := project(t)
	for _, s := range []struct {
		name string
		st   Store
	}{
		{"files", Files(root)},
		{"notes", NewNotes(root,
			func(string) (artifact.Notes, error) { return notes, nil },
			func() (SliceStore, error) { return slices, nil },
			func(m string) { warned = append(warned, m) })},
	} {
		t.Run(s.name, func(t *testing.T) {
			st := s.st
			if _, _, err := Add(root, st, AddOpts{Key: "M01-B07", Title: "Item"}, testDay); err != nil {
				t.Fatalf("add item plan: %v", err)
			}
			if _, _, err := Add(root, st, AddOpts{Key: "M01-B07", Title: "Item"}, testDay); exitOf(err) != 4 {
				t.Errorf("duplicate item plan: %v, want exit 4", err)
			}
			for i, title := range []string{"One", "Two"} {
				key, kind, err := Add(root, st, AddOpts{Milestone: "M01", Slice: true, Title: title}, testDay)
				if want := "M01-S0" + strconv.Itoa(i+1); err != nil || key != want || kind != "slice" {
					t.Errorf("minted slice: %q %q %v, want %s", key, kind, err, want)
				}
			}
			if _, _, err := Add(root, st, AddOpts{Key: "M01-S02", Title: "x"}, testDay); exitOf(err) != 4 {
				t.Errorf("duplicate slice plan: %v, want exit 4", err)
			}
			list, err := List(st, "M01")
			if err != nil {
				t.Fatal(err)
			}
			slicePlans := 0
			for _, e := range list {
				if e.UnitKind == "slice" {
					slicePlans++
				}
			}
			if slicePlans != 2 {
				t.Errorf("list: %d slice plans, want 2 (%+v)", slicePlans, list)
			}
			for _, key := range []string{"M01-B07", "M01-S01"} {
				got, err := Show(st, key)
				if err != nil || !strings.Contains(got, "key: "+key+"\n") {
					t.Errorf("show %s: %q %v", key, got, err)
				}
				if changed, err := Put(st, key, "# new\n"); err != nil || !changed {
					t.Errorf("put %s: %v %v", key, changed, err)
				}
				if changed, err := Put(st, key, "# new\n"); err != nil || changed {
					t.Errorf("identical put %s: %v %v", key, changed, err)
				}
			}
			if _, err := Show(st, "nope"); exitOf(err) != 2 {
				t.Errorf("malformed key: %v, want exit 2", err)
			}
			for _, key := range []string{"M01-B07", "M01-S01", "M01-S02"} {
				if err := Rm(st, key); err != nil {
					t.Errorf("rm %s: %v", key, err)
				}
				if err := Rm(st, key); exitOf(err) != 3 {
					t.Errorf("second rm %s: %v, want exit 3", key, err)
				}
			}
			_, err = Put(st, "M01-B07", "x")
			var ae *exitcode.Error
			if exitOf(err) != 3 || !asErr(err, &ae) || ae.Hint != "rota plan add M01-B07 --title <text>" {
				t.Errorf("put without a plan: %v, want exit 3 with the add hint", err)
			}
		})
	}
	if len(warned) != 1 {
		t.Errorf("the note store lists slice plans only and says so once, got %v", warned)
	}
}

// concurrentSlices is a tracker boundary safe to call from concurrent clients.
// Yielding after a snapshot lets another client use the same remote view.
type concurrentSlices struct {
	*slicesFake
	mu sync.Mutex
}

func (f *concurrentSlices) SliceUnits(mid string) ([]string, error) {
	f.mu.Lock()
	units, err := f.slicesFake.SliceUnits(mid)
	f.mu.Unlock()
	runtime.Gosched()
	return units, err
}
func (f *concurrentSlices) SliceGet(mid, unit string) (string, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.slicesFake.SliceGet(mid, unit)
}
func (f *concurrentSlices) SlicePut(mid, unit, text string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.slicesFake.SlicePut(mid, unit, text)
}

func TestStoresConcurrentSliceCreation(t *testing.T) {
	for _, backend := range []string{"files", "notes"} {
		t.Run(backend, func(t *testing.T) {
			root := project(t)
			sl := &concurrentSlices{slicesFake: &slicesFake{m: map[[2]string]string{}}}
			store := func() Store {
				if backend == "files" {
					return Files(root)
				}
				return NewNotes(root, nil, func() (SliceStore, error) { return sl, nil }, nil)
			}
			var wg sync.WaitGroup
			keys := make(chan string, 16)
			for i := 0; i < 16; i++ {
				wg.Add(1)
				go func(i int) {
					defer wg.Done()
					key, _, err := Add(root, store(), AddOpts{Milestone: "M01", Slice: true, Title: fmt.Sprint(i)}, testDay)
					if err != nil {
						t.Error(err)
						return
					}
					keys <- key
				}(i)
			}
			wg.Wait()
			close(keys)
			seen := map[string]bool{}
			for key := range keys {
				if seen[key] {
					t.Errorf("two creations returned %s", key)
				}
				seen[key] = true
			}
			if len(seen) != 16 {
				t.Fatalf("created %d distinct plans, want 16", len(seen))
			}
		})
	}
}
