package landing

import (
	"encoding/json"
	"os"
	"testing"
)

type evidenceCase struct {
	ID       string   `json:"id"`
	Input    Evidence `json:"input"`
	Expected struct {
		ClearsFreeze       bool `json:"clearsFreeze"`
		EndsManualOverride bool `json:"endsManualOverride"`
		Records            bool `json:"records"`
	} `json:"expected"`
}

func readEvidenceCases(t *testing.T) []evidenceCase {
	t.Helper()
	data, err := os.ReadFile("testdata/evidence.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []evidenceCase
	if err := json.Unmarshal(data, &cases); err != nil {
		t.Fatalf("testdata/evidence.json: %v", err)
	}
	return cases
}

// Literal decisions keep this corpus independent of the predicates it checks.
func TestEvidenceFixture(t *testing.T) {
	for _, c := range readEvidenceCases(t) {
		t.Run(c.ID, func(t *testing.T) {
			for _, decision := range []struct {
				name      string
				got, want bool
			}{
				{"ClearsFreeze", c.Input.ClearsFreeze(), c.Expected.ClearsFreeze},
				{"EndsManualOverride", c.Input.EndsManualOverride(), c.Expected.EndsManualOverride},
				{"Records", c.Input.Records(), c.Expected.Records},
			} {
				if decision.got != decision.want {
					t.Errorf("%s() = %v, want %v", decision.name, decision.got, decision.want)
				}
			}
		})
	}
}

// One table distinguishes freeze clearance, manual override expiry and
// verified-base recording for both the gate and the train.
func TestEvidencePredicates(t *testing.T) {
	cases := []struct {
		name                        string
		ev                          Evidence
		clears, endsOverride, saves bool
	}{
		{"nothing ran", Evidence{}, false, false, false},
		{"clean local full", Evidence{Tier: FullTier, Clean: true, FullPassed: true}, true, true, true},
		{"full with a cache hit, exclusion or flake", Evidence{Tier: FullTier, FullPassed: true}, true, true, false},
		{"full on CI", Evidence{Tier: FullTier, CI: true, Clean: true, FullPassed: true}, true, true, false},
		{"reduced tier", Evidence{Tier: "test.docs", Clean: true, FullPassed: true}, true, false, false},
		{"empty full, e2e passed", Evidence{Tier: FullTier, E2EPassed: true}, true, false, false},
		{"e2e passed after a clean full", Evidence{Tier: FullTier, Clean: true, FullPassed: true, E2EPassed: true}, true, true, true},
		{"clean flag without a full pass", Evidence{Tier: FullTier, Clean: true}, false, false, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := c.ev.ClearsFreeze(); got != c.clears {
				t.Errorf("ClearsFreeze() = %v, want %v", got, c.clears)
			}
			if got := c.ev.EndsManualOverride(); got != c.endsOverride {
				t.Errorf("EndsManualOverride() = %v, want %v", got, c.endsOverride)
			}
			if got := c.ev.Records(); got != c.saves {
				t.Errorf("Records() = %v, want %v", got, c.saves)
			}
		})
	}
}
