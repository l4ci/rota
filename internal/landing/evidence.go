package landing

// FullTier names the unreduced test.full tier in Evidence.Tier.
const FullTier = "test.full"

// Evidence is what one verification proved about the tree it ran on. The tier
// walk fills it; the freeze clear, manual override expiry and verified-base
// record read its predicates, for the gate and for the train alike (#5150).
type Evidence struct {
	// Tier is the tier that ran: FullTier, or a reduced tier's name such as
	// "test.docs". Empty when nothing ran.
	Tier string
	// CI says CI, not a local run, answered for test.full.
	CI bool
	// Clean says no cache hit, exclusion or flake stood behind the pass, and
	// every configured test.full command passed on its own.
	Clean bool
	// FullPassed says the selected full or reduced tier passed with commands.
	FullPassed bool
	// E2EPassed says test.e2e ran commands and they all passed.
	E2EPassed bool
}

// ClearsFreeze says a passing verdict with this evidence may clear a landing
// freeze: the selected full or reduced tier, or test.e2e, passed with commands.
func (e Evidence) ClearsFreeze() bool { return e.FullPassed || e.E2EPassed }

// EndsManualOverride says a passing landing may end an inactive manual
// base-check override: the unreduced test.full passed. Reduced tiers and
// test.e2e alone leave the override in place; a clean local run is not required.
func (e Evidence) EndsManualOverride() bool { return e.Tier == FullTier && e.FullPassed }

// Records says this evidence may be written as a verified base: a fresh, clean,
// local pass of the unreduced test.full.
func (e Evidence) Records() bool {
	return e.EndsManualOverride() && !e.CI && e.Clean
}
