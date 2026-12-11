package landing

// FullTier names the unreduced test.full tier in Evidence.Tier.
const FullTier = "test.full"

// Evidence is what one verification proved about the tree it ran on. The tier
// walk fills it; the freeze clear and the verified-base record read it through
// ClearsFreeze and Records, for the gate and for the train alike (#5150).
type Evidence struct {
	// Tier is the tier that ran: FullTier, or a reduced tier's name such as
	// "test.docs". Empty when nothing ran.
	Tier string
	// CI says CI, not a local run, answered for test.full.
	CI bool
	// Clean says no cache hit, exclusion or flake stood behind the pass, and
	// every configured test.full command passed on its own.
	Clean bool
	// FullPassed says the full tier ran commands and they all passed.
	FullPassed bool
	// E2EPassed says test.e2e ran commands and they all passed.
	E2EPassed bool
}

// ClearsFreeze says a passing verdict with this evidence may clear a landing
// freeze: something real gated the tree, test.full or test.e2e.
func (e Evidence) ClearsFreeze() bool { return e.FullPassed || e.E2EPassed }

// Records says this evidence may be written as a verified base: a fresh, clean,
// local pass of the unreduced test.full.
func (e Evidence) Records() bool {
	return e.Tier == FullTier && !e.CI && e.Clean && e.FullPassed
}
