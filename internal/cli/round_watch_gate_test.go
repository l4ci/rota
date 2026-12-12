package cli

import (
	"strings"
	"testing"
	"time"

	"github.com/l4ci/rota/internal/landing"
	"github.com/l4ci/rota/internal/ledger"
	"github.com/l4ci/rota/internal/round"
)

func gateEntry(verdict, sha string) ledger.Entry {
	return ledger.Entry{TS: time.Now(), Kind: ledger.KindGate, Slot: "w3", PR: "#2369", Detail: ledger.GateDetailAt(verdict, "", nil, sha)}
}

// AC-1: a re-report after a failed gate names the new head and says it is
// newer than the verdict on record.
func TestSlotGateTextNamesTheNewHead(t *testing.T) {
	st := round.StandingOf([]ledger.Entry{gateEntry(landing.GateVerifyFailed, "ac84e06ffff")}, "w3", "#2369", "445a77e0000")
	got := slotGateText("w3", "#2369", st)
	for _, want := range []string{"w3 done #2369", "@445a77e", "newer than the last gate verdict", "verify-failed at ac84e06", "review the delta"} {
		if !strings.Contains(got, want) {
			t.Errorf("note %q lacks %q", got, want)
		}
	}
}

// AC-2: a released lock after a failed gate says the gate failed.
func TestGateReleasedTextAfterAFailedGate(t *testing.T) {
	got := gateReleasedText([]ledger.Entry{gateEntry(landing.GateVerifyFailed, "ac84e06ffff")}, "2369")
	if strings.Contains(got, "assign now") || !strings.Contains(got, "gate failed") || !strings.Contains(got, "bounced") {
		t.Errorf("after a failed gate: %q", got)
	}
	if got := gateReleasedText([]ledger.Entry{gateEntry(landing.GatePass, "ac84e06ffff")}, "2369"); got != "gate cleared (was 2369): assign now" {
		t.Errorf("after a pass: %q", got)
	}
	if got := gateReleasedText(nil, "2369"); !strings.Contains(got, "assign now") {
		t.Errorf("no verdict on record: %q", got)
	}
}

// AC-3: the status column shows the failed gate, not plain done.
func TestHostStateTextShowsAFailedGate(t *testing.T) {
	if got := hostStateText(round.Row{HostState: "done", GateFailed: "ac84e06"}); got != "done/gate-failed@ac84e06" {
		t.Errorf("hostStateText = %q", got)
	}
	if got := hostStateText(round.Row{HostState: "done"}); got != "done" {
		t.Errorf("plain done = %q", got)
	}
}
