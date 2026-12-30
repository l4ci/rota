package worker

import (
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/l4ci/rota/internal/harness"
	"github.com/l4ci/rota/internal/jsonx"
)

func render(t *testing.T, s *Slot) string {
	t.Helper()
	b, err := jsonx.MarshalCompact(s.Raw())
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func boundSlot() *Slot {
	s := NewSlot("ben", "ben/5-x", "/wt/ben", "main", "tab1")
	s.Bind(Binding{Task: "#5", ClaimID: "ben@1", Kind: "task", Tier: "standard", Model: "sonnet", TierReason: "size"})
	s.SetPR("https://example.test/pull/9")
	_ = s.MarkState("busy", "t1")
	return s
}

// One table of transitions: every verb that frees a slot lands on the same
// record, whichever field set it used to clear.
func TestSlotTransitions(t *testing.T) {
	for _, tc := range []struct {
		name string
		do   func(*Slot)
		want string
	}{
		{"unbind", func(s *Slot) { s.Unbind() },
			`{"name":"ben","branch":"ben/5-x","worktree":"/wt/ben","base":"main","handle":"tab1","state":"busy","task":null,"pr":null,"relays":[],"configDir":null,"activeAt":"t1"}`},
		{"park keeps handle", func(s *Slot) { s.Park(false, "") },
			`{"name":"ben","branch":"park/ben","worktree":"/wt/ben","base":"main","handle":"tab1","state":"idle","task":null,"pr":null,"relays":[],"configDir":null,"activeAt":"t1"}`},
		{"park drops handle", func(s *Slot) { s.Park(true, "") },
			`{"name":"ben","branch":"park/ben","worktree":"/wt/ben","base":"main","handle":null,"state":"idle","task":null,"pr":null,"relays":[],"configDir":null,"activeAt":"t1"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := boundSlot()
			tc.do(s)
			got := render(t, s)
			// The bound fixture's keys follow activeAt-less creation order; compare
			// on the fields a verb is responsible for.
			var g, w map[string]any
			_ = json.Unmarshal([]byte(got), &g)
			_ = json.Unmarshal([]byte(tc.want), &w)
			for _, k := range []string{"task", "pr", "claimId", "kind", "tier", "model", "tierReason", "state", "branch", "handle"} {
				if g[k] != w[k] {
					t.Errorf("%s: got %v want %v (%s)", k, g[k], w[k], got)
				}
			}
		})
	}
}

func TestSlotMarkStateRejectsUnknown(t *testing.T) {
	s := boundSlot()
	if err := s.MarkState("bogus", "t"); err == nil || !strings.Contains(err.Error(), "bogus") {
		t.Fatalf("want rejection, got %v", err)
	}
	if s.State() != "busy" {
		t.Errorf("state changed to %q", s.State())
	}
	if err := s.MarkState("DONE", "t2"); err != nil || s.State() != "done" || s.ActiveAt() != "t2" {
		t.Errorf("DONE: %v %q %q", err, s.State(), s.ActiveAt())
	}
}

// TestSlotUnbindClearsEveryBindingField fills every Binding field, so a field
// added later is covered, unbinds, and expects a freed slot with none left.
func TestSlotUnbindClearsEveryBindingField(t *testing.T) {
	var b Binding
	v := reflect.ValueOf(&b).Elem()
	for i := 0; i < v.NumField(); i++ {
		switch f := v.Field(i); f.Kind() {
		case reflect.String:
			f.SetString("x")
		case reflect.Int:
			f.SetInt(7)
		case reflect.Slice:
			f.Set(reflect.ValueOf([]string{"#6"}))
		default:
			t.Fatalf("Binding.%s has kind %s: teach this test to fill it", v.Type().Field(i).Name, f.Kind())
		}
	}
	s := NewSlot("ben", "ben/5-x", "/wt/ben", "main", "tab1")
	s.Bind(b)
	s.SetPR("https://example.test/pull/9")
	s.Unbind()
	freed := NewSlot("ben", "ben/5-x", "/wt/ben", "main", "tab1")
	freed.Unbind()
	if got, want := render(t, s), render(t, freed); got != want {
		t.Errorf("leftover binding after unbind:\n got  %s\n want %s", got, want)
	}
}

func TestSlotFileUnchangedOnDisk(t *testing.T) {
	root := t.TempDir()
	if err := Update(root, func(d *Doc) { d.AppendSlot(NewSlot("ben", "park/ben", "/wt", "main", "")) }); err != nil {
		t.Fatal(err)
	}
	found, err := UpdateSlot(root, "ben", func(s *Slot) { s.Bind(Binding{Task: "#1", ClaimID: "ben@1"}); _ = s.MarkState("busy", "") })
	if err != nil || !found {
		t.Fatal(found, err)
	}
	reg := LoadRegistryTolerant(root)
	got := render(t, reg.Slot("ben"))
	want := `{"name": "ben", "branch": "park/ben", "worktree": "/wt", "base": "main", "handle": null, "state": "busy", "task": "#1", "pr": null, "relays": [], "configDir": null, "claimId": "ben@1"}`
	if got != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
}

func TestSlotAttemptLifecycle(t *testing.T) {
	a, b := NewAttempt(), NewAttempt()
	if len(a) != 8 || a == b {
		t.Fatalf("attempt ids are 8 hex chars and unique: %q %q", a, b)
	}
	s := NewSlot("ben", "ben/5-x", "/wt/ben", "main", "tab1")
	if s.Attempt() != "" {
		t.Errorf("a fresh slot has no attempt: %q", s.Attempt())
	}
	s.Bind(Binding{Task: "#5", Attempt: a})
	if s.Attempt() != a {
		t.Errorf("bind records the attempt: %q want %q", s.Attempt(), a)
	}
	s.Unbind()
	if s.Attempt() != "" {
		t.Errorf("unbind drops the attempt: %q", s.Attempt())
	}
}

// The owed assign row belongs to one attempt: a rebind of it keeps the mark,
// another attempt (a transfer in) or an unbind drops it.
func TestSlotAssignRowOwedFollowsTheAttempt(t *testing.T) {
	for name, tc := range map[string]struct {
		do   func(*Slot)
		want bool
	}{
		"same attempt":  {func(s *Slot) { s.Bind(Binding{Task: "#5", Attempt: "a"}) }, true},
		"other attempt": {func(s *Slot) { s.Bind(Binding{Task: "#5", Attempt: "b"}) }, false},
		"unbind":        {func(s *Slot) { s.Unbind() }, false},
	} {
		s := NewSlot("ben", "ben/5-x", "/wt/ben", "main", "tab1")
		s.Bind(Binding{Task: "#5", Attempt: "a"})
		s.SetAssignRowOwed(true)
		tc.do(s)
		if got := s.AssignRowOwed(); got != tc.want {
			t.Errorf("%s: owed = %v, want %v", name, got, tc.want)
		}
	}
}

func TestSlotParkClearsFinding(t *testing.T) {
	s := boundSlot()
	s.SetFinding("42")
	s.Park(false, "")
	if s.Finding() != "" {
		t.Errorf("a parked slot keeps no finding: %s", render(t, s))
	}
}

// SetAccountFor and AccountFor are the one place a kind picks its registry
// key: claude uses account+configDir, a kind without a usage meter uses
// codexAccount, and neither reads the other's (#2638). The key names and the
// bytes written stay as they were.
func TestSlotAccountAccessorsPickTheKindsKey(t *testing.T) {
	for _, tc := range []struct {
		kind, key string
		wantJSON  string
	}{
		{harness.Claude, "account", `{"configDir": "/w", "account": "work"}`},
		{harness.Codex, "codexAccount", `{"codexAccount": "work"}`},
	} {
		t.Run(tc.kind, func(t *testing.T) {
			s := &Slot{o: jsonx.NewObject()}
			s.SetAccountFor(tc.kind, "work", "/w")
			if got := render(t, s); got != tc.wantJSON {
				t.Fatalf("registry bytes %s, want %s", got, tc.wantJSON)
			}
			if got := s.AccountFor(tc.kind); got != "work" {
				t.Fatalf("AccountFor(%s) = %q", tc.kind, got)
			}
			other := harness.Codex
			if tc.kind == harness.Codex {
				other = harness.Claude
			}
			if got := s.AccountFor(other); got != "" {
				t.Fatalf("AccountFor(%s) read the %s key: %q", other, tc.kind, got)
			}
			s.SetAccountFor(tc.kind, "", "")
			if got := s.AccountFor(tc.kind); got != "" {
				t.Fatalf("not cleared: %q", got)
			}
		})
	}
}

// Park and Release go through setState: the stall clock restarts at the change
// and a liveness reason from the old state is gone (#4869).
func TestSlotParkAndReleaseStampActiveAt(t *testing.T) {
	for _, tc := range []struct {
		name string
		do   func(*Slot)
	}{
		{"park", func(s *Slot) { s.Park(false, "t9") }},
		{"release", func(s *Slot) { s.Release("t9") }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := boundSlot()
			s.SetReason("pane-unreadable")
			tc.do(s)
			if s.State() != "idle" || s.ActiveAt() != "t9" || s.Reason() != "" {
				t.Errorf("state %q activeAt %q reason %q, want idle t9 empty", s.State(), s.ActiveAt(), s.Reason())
			}
		})
	}
}

func TestSlotProtectedBases(t *testing.T) {
	s := NewSlot("ben", "ben/7-x", "/wt/ben", "develop", "")
	if got := s.ProtectedBases(); !slices.Equal(got, []string{"develop"}) {
		t.Fatalf("unrouted: %v", got)
	}
	s.RouteBase("milestone/M01")
	if got := s.ProtectedBases(); !slices.Equal(got, []string{"milestone/M01", "develop"}) {
		t.Fatalf("routed: %v", got)
	}
	s.RouteBase("")
	if got := s.ProtectedBases(); !slices.Equal(got, []string{"develop"}) {
		t.Fatalf("routed back: %v", got)
	}
}

// A brief the host never submitted marks the slot unsent. Giving the issue
// back must clear the mark, or a parked slot polls BLOCKED for work it no
// longer holds (#5875).
func TestParkClearsPerAssignmentSessionState(t *testing.T) {
	s := NewSlot("ben", "ben/5-x", "/wt/ben", "main", "tab1")
	s.Bind(Binding{Task: "#5"})
	s.SetUnsent(true)
	s.Park(false, "")
	if s.Unsent() {
		t.Error("parked slot still carries unsent")
	}
	if slotTarget(s).unsent {
		t.Error("poll target of a parked slot is unsent, so classify returns BLOCKED")
	}
}
