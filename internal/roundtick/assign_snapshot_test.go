package roundtick

import (
	"context"
	"reflect"
	"testing"

	"github.com/l4ci/rota/internal/round"
	"github.com/l4ci/rota/internal/roundcfg"
	"github.com/l4ci/rota/internal/worker"
)

type assignSnapshotWorld struct {
	fakeWorld
	reg, next worker.Registry
	loads     int
}

func (w *assignSnapshotWorld) TolerantRegistry() worker.Registry {
	w.loads++
	reg := w.reg
	w.reg = w.next
	return reg
}

func TestAssignUsesOneRegistrySnapshotAndRefreshesNextCall(t *testing.T) {
	for _, observe := range []bool{false, true} {
		t.Run(map[bool]string{false: "execute", true: "observe"}[observe], func(t *testing.T) {
			// The membership expands as soon as the first registry read returns.
			// Its idle dana must not be combined with the later membership.
			w := &assignSnapshotWorld{
				fakeWorld: fakeWorld{observing: observe, cands: []round.Candidate{cand("#1", true), cand("#2", true)}},
				reg:       worker.ParseRegistry(`{"slotCount":1,"slots":[{"name":"ben","state":"working","issue":"#3"},{"name":"dana","state":"idle"}]}`),
				next:      worker.ParseRegistry(`{"slotCount":2,"slots":[{"name":"ben","state":"working","issue":"#3"},{"name":"dana","state":"idle"}]}`),
			}
			e := NewEnv(w, Config{Settings: roundcfg.Settings{Roster: []string{"ben", "dana"}}})
			for call, want := range []int{0, 1} {
				r := Result{Observed: e.Observe}
				if err := e.assign(context.Background(), &r, nil, 0, nil, nil); err != nil {
					t.Fatal(err)
				}
				if w.loads != call+1 {
					t.Fatalf("call %d: registry loads = %d, want %d", call+1, w.loads, call+1)
				}
				got := len(r.Did)
				if observe {
					got = len(r.Proposed)
				}
				if got != want {
					t.Fatalf("call %d: assignments = %d, want %d: %+v", call+1, got, want, r)
				}
			}
			if want := map[bool]int{false: 1, true: 0}[observe]; w.assigns != want {
				t.Fatalf("assign calls = %d, want %d", w.assigns, want)
			}
		})
	}
}

func TestAssignReadsActiveOnceAndKeepsNilSemantics(t *testing.T) {
	for _, tc := range []struct {
		name   string
		filter bool
		active []string
		want   []string
	}{
		{name: "nil callback", want: []string{"#2", "#3"}},
		{name: "nil membership", filter: true},
		{name: "active membership", filter: true, active: []string{"ben", "dana", "kit", "nia"}, want: []string{"#2"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := &fake{
				slots: []Slot{{Name: "ben", State: "idle"}, {Name: "dana"}, {Name: "kit", State: "idle", Issue: "#9"}, {Name: "nia", State: "working"}, {Name: "outside", State: "idle"}},
				cands: []round.Candidate{cand("#1", true), cand("#2", true), cand("#3", true), cand("#4", true)},
			}
			e := f.env()
			e.Cap = 3
			reads := 0
			if tc.filter {
				e.Active = func() []string { reads++; return tc.active }
			}
			if err := e.assign(context.Background(), &Result{}, nil, 1, []string{"ben"}, []string{"#1"}); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(f.assigned, tc.want) {
				t.Fatalf("assigned %v, want %v", f.assigned, tc.want)
			}
			if tc.filter && reads != 1 {
				t.Fatalf("Active reads = %d, want 1", reads)
			}
		})
	}
}
