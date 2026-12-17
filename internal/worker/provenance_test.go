package worker

import (
	"strings"
	"testing"
	"time"

	"github.com/l4ci/rota/internal/jsonx"
)

func TestApprovalsSection(t *testing.T) {
	for _, tc := range []struct {
		name, body, want string
		found            bool
	}{
		{"next H2", "## Approvals\na\nb\n## X\nc", "a\nb", true},
		{"double space", "intro\n##  Approvals  \na", "a", true},
		{"indented and case insensitive", "  ##\tAPPROVALS  \na", "a", true},
		{"empty section", "## Approvals", "", true},
		{"heading suffix", "## Approvalsx\na", "", false},
		{"heading extra words", "## Approvals extra\na", "", false},
		{"no heading space", "##Approvals\na", "", false},
		{"wrong heading depth", "### Approvals\na", "", false},
		{"bare H2 ends section", "## Approvals\n##\nc", "", true},
		{"tab H2 ends section", "## Approvals\na\n##\tNotes\nc", "a", true},
		{"H3 stays in section", "## Approvals\n### Sub\nc", "### Sub\nc", true},
		{"indented H2 stays in section", "## Approvals\na\n  ## Notes\nc", "a\n  ## Notes\nc", true},
		{"hash prefix stays in section", "## Approvals\na\n##Notes\nc", "a\n##Notes\nc", true},
		{"no heading", "no heading", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, found := approvalsSection(tc.body)
			if got != tc.want || found != tc.found {
				t.Errorf("approvalsSection(%q) = %q, %v; want %q, %v", tc.body, got, found, tc.want, tc.found)
			}
		})
	}
}

func relayLog(round int, summary string) []any {
	e := jsonx.NewObject()
	e.Set("round", round)
	e.Set("summary", summary)
	return []any{e}
}

func TestCheckApprovals(t *testing.T) {
	relayed := relayLog(3, "use the shared cache for the lookup")
	for _, c := range []struct {
		name   string
		body   string
		relays []any
		want   string // substring of the failure; "" means pass
	}{
		{"no relays, no section", "just a body", nil, ""},
		{"no section while relays exist", "just a body", relayed, "1 relay(s) logged but the PR body has no ## Approvals section"},
		{"deflation: round never sent", "## Approvals\n- x: orchestrator relay round 5\n", relayed, "relay for round 5 but none is logged"},
		{"deflation: unnumbered cite, none logged", "## Approvals\n- orchestrator relay said so\n", nil, "orchestrator relay but none is logged"},
		{"honest cite of a logged round", "## Approvals\n- x: orchestrator relay round 3\n", relayed, ""},
		{"inflation: relayed text cited as maintainer", "## Approvals\n- the maintainer: use the shared cache for the lookup\n", relayed, "cites the maintainer for text the orchestrator relayed (round 3)"},
		{"maintainer line unrelated to any relay", "## Approvals\n- maintainer in pane: rename the flag\n", relayed, ""},
		{"short summary is too weak to match", "## Approvals\n- the maintainer said ok\n", relayLog(1, "ok"), ""},
		{"heading is case-insensitive", "## approvals\n- x: orchestrator relay round 9\n", relayed, "round 9"},
		{"indented double space heading", "  ##  APPROVALS\n- x: orchestrator relay round 3\n", relayed, ""},
		{"indented heading still checks provenance", "  ## Approvals\n- x: orchestrator relay round 9\n", relayed, "round 9"},
		{"### does not end the section", "## Approvals\n### detail\n- orchestrator relay round 9\n", relayed, "round 9"},
		{"cite after the next ## is ignored", "## Approvals\n- ok\n## Notes\n- orchestrator relay round 9\n", relayed, ""},
		{"settled-in-brief cite passes with no relays", "## Approvals\n- settled in brief: keep the callback signature\n", nil, ""},
		{"settled-in-brief cite passes beside logged relays", "## Approvals\n- settled in brief: keep the callback signature\n", relayed, ""},
		{"settled-in-brief cite is not inflation even when it echoes a relay", "## Approvals\n- settled in brief: the maintainer said use the shared cache for the lookup\n", relayed, ""},
		{"settled-in-brief wording does not launder a relay cite", "## Approvals\n- settled in brief: orchestrator relay round 7\n", relayed, "relay for round 7 but none is logged"},
		{"settled-in-brief line echoing the header's relay phrase passes with none logged", "## Approvals\n- settled in brief: keep the callback signature (not an orchestrator relay)\n", nil, ""},
		{"mixed settled line: unnumbered phrase first does not hide an unlogged round", "## Approvals\n- settled in brief: keep X (not an orchestrator relay); orchestrator relay round 7\n", nil, "relay for round 7 but none is logged"},
		{"mixed settled line with relays that lack the cited round", "## Approvals\n- settled in brief: keep X (not an orchestrator relay); orchestrator relay round 7\n", relayed, "relay for round 7 but none is logged"},
		{"non-object relay entries are skipped", "just a body", []any{"junk"}, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			got := CheckApprovals(c.body, c.relays)
			if c.want == "" && got != "" || !strings.Contains(got, c.want) {
				t.Errorf("CheckApprovals = %q, want %q", got, c.want)
			}
		})
	}
}

func TestNewRelayEntry(t *testing.T) {
	now := time.Date(2026, 10, 5, 12, 30, 0, 0, time.FixedZone("x", 3600))
	e := newRelayEntry(4, now, "--- ORCHESTRATOR (round 4) ---\n\n  do the thing  \nmore")
	if got := jsonx.Str(e, "summary"); got != "do the thing" {
		t.Errorf("summary = %q", got)
	}
	if got := jsonx.Str(e, "ts"); got != "2026-10-05T11:30:00Z" {
		t.Errorf("ts = %q", got)
	}
	if v, _ := e.Get("round"); v != 4 {
		t.Errorf("round = %v", v)
	}
}

func TestCheckApprovalsOffer(t *testing.T) {
	line := "## Approvals\n- round support offer: #7 offered to mac, the maintainer's call\n"
	if got := CheckApprovalsOffer(line, nil, true); got != "" {
		t.Errorf("offered: %q", got)
	}
	if got := CheckApprovalsOffer(line, relayLog(3, "use the shared cache for the lookup"), true); got != "" {
		t.Errorf("offered with relays: %q", got)
	}
	if got := CheckApprovalsOffer(line, nil, false); !strings.Contains(got, "support offer") {
		t.Errorf("no offer comment: %q", got)
	}
}

// A line that cites the offer and a relay nobody logged still fails: the offer
// citation does not shield the rest of the line.
func TestCheckApprovalsOfferDoesNotShieldRelayCite(t *testing.T) {
	body := "## Approvals\n- round support offer and orchestrator relay round 9\n"
	if got := CheckApprovalsOffer(body, nil, true); !strings.Contains(got, "round 9") {
		t.Errorf("got %q", got)
	}
}
