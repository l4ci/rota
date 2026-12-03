package verdict

import (
	"testing"

	"github.com/l4ci/rota/internal/git"
)

type fixedHeadRunner struct{ head string }

func (r fixedHeadRunner) Run(args ...string) (git.Result, error) {
	return git.Result{Stdout: r.head + "\n"}, nil
}

// The implicit head is a --short sha, so a record stored with the full sha of
// the same commit must not read as stale.
func TestCheckBlockStaleFlagMatchesByPrefix(t *testing.T) {
	const full = "abc1234def5678abc1234def5678abc1234def56"
	for name, tc := range map[string]struct {
		sha, head string
		stale     bool
	}{
		"full sha, short head":        {sha: full, head: "abc1234", stale: false},
		"short sha, full head":        {sha: "abc1234", head: full, stale: false},
		"same short sha":              {sha: "abc1234", head: "abc1234", stale: false},
		"FAIL at another commit":      {sha: "ffffffffff", head: "abc1234", stale: true},
		"unreadable head is stale":    {sha: full, head: "", stale: true},
		"recorded on a longer abbrev": {sha: "abc1234def", head: "abc1234", stale: false},
	} {
		t.Run(name, func(t *testing.T) {
			// ForHead drops nothing for a local record, so the FAIL reaches
			// the stale comparison whatever the head is.
			store := emptyStore()
			store.Branches["b"] = []Record{{Kind: ReviewSpec, Verdict: Fail, Sha: tc.sha}}
			err := Check{Git: fixedHeadRunner{tc.head}, Store: store}.Block("b")
			blocked, ok := err.(*BlockedError)
			if !ok {
				t.Fatalf("Block = %v, want *BlockedError", err)
			}
			if blocked.Stale != tc.stale {
				t.Fatalf("Stale = %v, want %v", blocked.Stale, tc.stale)
			}
		})
	}
}
