package landing

import (
	"encoding/json"
	"os"
	"testing"
)

type evidenceCase struct {
	ID        string   `json:"id"`
	Synthetic *bool    `json:"synthetic"`
	Input     Evidence `json:"-"`
	Fields    struct {
		Tier                             *string
		CI, Clean, FullPassed, E2EPassed *bool
	} `json:"input"`
	Expected struct {
		ClearsFreeze       *bool `json:"clearsFreeze"`
		EndsManualOverride *bool `json:"endsManualOverride"`
		Records            *bool `json:"records"`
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
	for i := range cases {
		c := &cases[i]
		f := c.Fields
		if f.Tier == nil || f.CI == nil || f.Clean == nil || f.FullPassed == nil || f.E2EPassed == nil {
			t.Fatalf("%s: input must explicitly contain Tier, CI, Clean, FullPassed and E2EPassed", c.ID)
		}
		c.Input = Evidence{Tier: *f.Tier, CI: *f.CI, Clean: *f.Clean, FullPassed: *f.FullPassed, E2EPassed: *f.E2EPassed}
		if c.Synthetic == nil || *c.Synthetic != syntheticEvidence(c.Input) {
			t.Errorf("%s: synthetic must be %t for %+v", c.ID, syntheticEvidence(c.Input), c.Input)
		}
		if c.Expected.ClearsFreeze == nil || c.Expected.EndsManualOverride == nil || c.Expected.Records == nil {
			t.Fatalf("%s: expected must explicitly contain clearsFreeze, endsManualOverride and records", c.ID)
		}
	}
	return cases
}

// Synthetic means incompatible with the worker tier walk, including failed
// attempts. A skipped walk has zero evidence. A failed selection can have a
// tier but no pass. With an empty local full tier, e2e can still run alone.
// CI always selects full and must pass before e2e. Reduced tiers skip e2e.
// See worker/{verifytier,verifyplan,gatecfg}.go.
func syntheticEvidence(e Evidence) bool {
	if e.Tier == "" {
		return e != (Evidence{})
	}
	if e.Clean && !e.FullPassed {
		return true
	}
	if e.Tier == "test.docs" {
		return e.CI || e.E2EPassed
	}
	return e.CI && !e.FullPassed && e.E2EPassed
}

// The predicates distinguish tiers only by equality with "test.full".
// "test.docs" represents reduced tiers; empty stays explicit for no-run inputs.
// Revisit these partitions if another tier gains distinct predicate behavior.
func TestEvidenceFixtureCoverage(t *testing.T) {
	cases := readEvidenceCases(t)
	ids := make(map[string]bool)
	inputs := make(map[Evidence]string)
	for _, c := range cases {
		if c.ID == "" {
			t.Error("empty case ID")
		}
		if ids[c.ID] {
			t.Errorf("duplicate case ID %q", c.ID)
		}
		ids[c.ID] = true
		if previous, exists := inputs[c.Input]; exists {
			t.Errorf("duplicate input in %q and %q: %+v", previous, c.ID, c.Input)
		}
		inputs[c.Input] = c.ID
		if c.Input.Tier != "" && c.Input.Tier != "test.full" && c.Input.Tier != "test.docs" {
			t.Errorf("%s: tier %q is outside the fixture domain", c.ID, c.Input.Tier)
		}
	}
	if len(cases) != 48 {
		t.Errorf("fixture has %d cases, want 48", len(cases))
	}
	for _, tier := range []string{"", "test.full", "test.docs"} {
		// Bit order matches the IDs: CI, Clean, FullPassed, E2EPassed.
		for flags := 0; flags < 16; flags++ {
			input := Evidence{
				Tier: tier, CI: flags&8 != 0, Clean: flags&4 != 0,
				FullPassed: flags&2 != 0, E2EPassed: flags&1 != 0,
			}
			if _, exists := inputs[input]; !exists {
				t.Errorf("missing input: %+v", input)
			}
		}
	}
}

// Literal decisions keep this corpus independent of the predicates it checks.
func TestEvidenceFixture(t *testing.T) {
	for _, c := range readEvidenceCases(t) {
		t.Run(c.ID, func(t *testing.T) {
			clears, endsOverride, records := c.Input.ClearsFreeze(), c.Input.EndsManualOverride(), c.Input.Records()
			for _, decision := range []struct {
				name      string
				got, want bool
			}{
				{"ClearsFreeze", clears, *c.Expected.ClearsFreeze},
				{"EndsManualOverride", endsOverride, *c.Expected.EndsManualOverride},
				{"Records", records, *c.Expected.Records},
			} {
				if decision.got != decision.want {
					t.Errorf("%s() = %v, want %v", decision.name, decision.got, decision.want)
				}
			}
			if records && !endsOverride {
				t.Error("Records() requires EndsManualOverride()")
			}
			if endsOverride && !clears {
				t.Error("EndsManualOverride() requires ClearsFreeze()")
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
