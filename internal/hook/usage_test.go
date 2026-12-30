package hook

import (
	"encoding/json"
	"github.com/l4ci/rota/internal/usagelimit"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/l4ci/rota/internal/keepstate"
	"github.com/l4ci/rota/internal/rotastate"
)

func rl(five, seven float64, resets int64) json.RawMessage {
	b, _ := json.Marshal(map[string]any{
		"five_hour": map[string]any{"used_percentage": five, "resets_at": resets},
		"seven_day": map[string]any{"used_percentage": seven, "resets_at": resets + 86400},
	})
	return b
}

func TestUsageOf(t *testing.T) {
	w, p, r, ok := UsageOf(rl(40, 91, 1790000000))
	if !ok || w != usagelimit.WindowSevenDay || p != 91 || r != time.Unix(1790000000+86400, 0).UTC().Format(time.RFC3339) {
		t.Errorf("%s %v %s %v", w, p, r, ok)
	}
	if w, _, _, _ := UsageOf(rl(50, 50, 1)); w != usagelimit.WindowFiveHour {
		t.Errorf("tie went to %s", w)
	}
	for _, raw := range []json.RawMessage{nil, json.RawMessage(`{}`), json.RawMessage(`nope`)} {
		if _, _, _, ok := UsageOf(raw); ok {
			t.Errorf("%s read as a figure", raw)
		}
	}
}

// These are the wire-format edge cases shared with the limit reader; the
// hook still chooses by usage rather than by the later reset.
func TestUsageOfRateWindowEdges(t *testing.T) {
	for _, tc := range []struct {
		name, raw, window, reset string
		pct                      float64
		ok                       bool
	}{
		{"zero counts", `{"five_hour":{"used_percentage":0}}`, "five_hour", "", 0, true},
		{"missing usage", `{"five_hour":{"resets_at":1790000000},"seven_day":{"used_percentage":7}}`, "seven_day", "", 7, true},
		{"null windows", `{"five_hour":null,"seven_day":null}`, "", "", 0, false},
		{"unknown ignored", `{"new_window":{"used_percentage":100}}`, "", "", 0, false},
		{"bad sibling rejects blob", `{"five_hour":{"used_percentage":90},"seven_day":{"resets_at":"bad"}}`, "", "", 0, false},
		{"fractional epoch seconds", `{"five_hour":{"used_percentage":99.5,"resets_at":1790000000.9},"seven_day":{"used_percentage":80,"resets_at":1790086400}}`, "five_hour", "2026-09-21T14:13:20Z", 99.5, true},
		{"winner clears reset", `{"five_hour":{"used_percentage":40,"resets_at":1790000000},"seven_day":{"used_percentage":90}}`, "seven_day", "", 90, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w, p, r, ok := UsageOf(json.RawMessage(tc.raw))
			if w != tc.window || p != tc.pct || r != tc.reset || ok != tc.ok {
				t.Fatalf("UsageOf = %q, %g, %q, %v; want %q, %g, %q, %v", w, p, r, ok, tc.window, tc.pct, tc.reset, tc.ok)
			}
		})
	}
}

// sessionFile writes a hook session state under commonDir.
func sessionFile(t *testing.T, commonDir, id, cwd string, uh *keepstate.UsageHandoff) {
	t.Helper()
	path := filepath.Join(rotastate.SessionDir(commonDir), id+".json")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	err := UpdateState(path, func(st State, _ bool) State {
		st.SessionID, st.Cwd, st.UsageHandoff = id, cwd, uh
		return st
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestUsageMarkerPicksNewestForRootAfterSince(t *testing.T) {
	cd, root, other := t.TempDir(), t.TempDir(), t.TempDir()
	base := time.Date(2026, 10, 20, 12, 0, 0, 0, time.UTC)
	at := func(d time.Duration) string { return base.Add(d).Format(time.RFC3339) }
	mk := func(w, when string) *keepstate.UsageHandoff {
		return &keepstate.UsageHandoff{Window: w, UsedPct: 90, At: when}
	}
	sessionFile(t, cd, "old", root, mk("old", at(-time.Hour)))
	sessionFile(t, cd, "mid", root, mk("mid", at(time.Minute)))
	sessionFile(t, cd, "new", root, mk("new", at(2*time.Minute)))
	sessionFile(t, cd, "elsewhere", other, mk("elsewhere", at(5*time.Minute)))
	sessionFile(t, cd, "none", root, nil)

	got, ok := UsageMarker(cd, root)(base)
	if !ok || got.Window != "new" {
		t.Fatalf("marker = %+v, %v; want window new", got, ok)
	}
	if _, ok := UsageMarker(cd, root)(base.Add(10 * time.Minute)); ok {
		t.Fatal("marker found though every handoff is before since")
	}
}

func TestUsageMarkerFindsASessionThatMovedOffTheRoot(t *testing.T) {
	cd, root := t.TempDir(), t.TempDir()
	now := time.Date(2026, 10, 20, 12, 0, 0, 0, time.UTC)
	dump := func(cwd string) {
		t.Helper()
		in := `{"session_id":"orch","cwd":"` + cwd + `","workspace":{"project_dir":"` + root + `"}}`
		if err := Dump(cd, mustPayload(t, []byte(in)), now); err != nil {
			t.Fatal(err)
		}
	}
	dump(root)
	path, _ := StatePath(cd, "orch")
	if err := UpdateState(path, func(st State, _ bool) State {
		st.UsageHandoff = &keepstate.UsageHandoff{Window: "five_hour", UsedPct: 92, At: now.Format(time.RFC3339)}
		return st
	}); err != nil {
		t.Fatal(err)
	}
	dump(filepath.Join(root, "docs")) // the last refresh before the exit, after a `cd`
	if got, ok := UsageMarker(cd, root)(now); !ok || got.Window != "five_hour" {
		t.Fatalf("marker = %+v, %v; want the orchestrator's handoff", got, ok)
	}
}
