package worker

import (
	"testing"

	"github.com/l4ci/rota/internal/flakeledger"
	"github.com/l4ci/rota/internal/landing"
	"github.com/l4ci/rota/internal/testledger"
)

// The gate and the train fill their evidence the same way: the walk folds each
// tier's result through foldEvidence, and the train's per-prefix test.full run
// folds through it too. The same results give the same ClearsFreeze() and
// Records() answers on all three paths (#5150, AC-4).
func TestEvidenceParityOverResults(t *testing.T) {
	fullCmds := []string{"a", "b"}
	pass := VerifyResult{Verified: []string{"a", "b"}}
	cases := []struct {
		name          string
		full, e2e     *VerifyResult
		priorFlake    bool // a flake from an earlier run of this verify (VERIFY-AGAIN)
		clears, saves bool
	}{
		{"clean full", &pass, nil, false, true, true},
		{"clean full and e2e", &pass, &VerifyResult{Verified: []string{"e"}}, false, true, true},
		{"cached e2e", &pass, &VerifyResult{Verified: []string{"e"}, Cached: true}, false, true, false},
		{"excluded e2e", &pass, &VerifyResult{Verified: []string{"e"}, Excluded: []testledger.Entry{{}}}, false, true, false},
		{"flaky e2e", &pass, &VerifyResult{Verified: []string{"e"}, Flaky: []flakeledger.Entry{{}}}, false, true, false},
		{"cached full", &VerifyResult{Verified: []string{"a", "b"}, Cached: true}, nil, false, true, false},
		{"flaky full", &VerifyResult{Verified: []string{"a", "b"}, Flaky: []flakeledger.Entry{{}}}, nil, false, true, false},
		{"flake in an earlier run of the verify", &pass, nil, true, true, false},
		{"command missing from the pass", &VerifyResult{Verified: []string{"a"}}, nil, false, true, false},
		{"empty full, e2e passes", &VerifyResult{NoCommands: true}, &VerifyResult{Verified: []string{"e"}}, false, true, false},
		{"empty full, no e2e", &VerifyResult{NoCommands: true}, nil, false, false, false},
		{"red full", &VerifyResult{Failed: []string{"b"}, Verified: []string{"a"}}, nil, false, false, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			walk := func(sink *[]flakeledger.Entry) landing.Evidence {
				var notes, verified []string
				var excluded []testledger.Entry
				w := &tierWalk{
					ev: landing.Evidence{Tier: tierFull}, fullCmds: fullCmds,
					notes: &notes, verified: &verified, excluded: &excluded, flaky: sink,
				}
				w.take(tierFull, *c.full)
				if c.e2e != nil {
					w.take(tierE2E, *c.e2e)
				}
				return w.ev
			}
			var prior []flakeledger.Entry
			if c.priorFlake {
				prior = []flakeledger.Entry{{}}
			}
			gate, train := walk(&prior), walk(&[]flakeledger.Entry{})
			if c.priorFlake {
				train = walk(&[]flakeledger.Entry{{}})
			}
			if gate != train {
				t.Fatalf("gate evidence %+v, train evidence %+v", gate, train)
			}
			if gate.ClearsFreeze() != c.clears || gate.Records() != c.saves {
				t.Errorf("evidence %+v: ClearsFreeze %v Records %v, want %v %v", gate, gate.ClearsFreeze(), gate.Records(), c.clears, c.saves)
			}
			if c.e2e == nil && !c.priorFlake {
				prefix := foldEvidence(landing.Evidence{Tier: tierFull}, tierFull, fullCmds, *c.full, !c.full.NoCommands && c.full.OK(), false)
				if prefix != gate {
					t.Errorf("per-prefix evidence %+v, walk evidence %+v", prefix, gate)
				}
			}
		})
	}
}
