package landing

import "testing"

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
