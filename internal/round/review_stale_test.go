package round

import (
	"testing"
	"time"

	"github.com/l4ci/rota/internal/worker"
)

// A FAIL recorded only at a head the PR has moved past is not review input
// (#3162, #4737): the relay carries nothing and counts nothing.
func TestReviewRelayHeadRule(t *testing.T) {
	const head = "bbbbbbb222222222"
	for name, tc := range map[string]struct {
		head    string
		shas    []string
		relayed bool
	}{
		"older head only":       {head, []string{"aaaaaaa111111111"}, false},
		"too short to name it":  {head, []string{"bbb"}, false},
		"current head":          {head, []string{head}, true},
		"abbreviated head":      {head, []string{"bbbbbbb"}, true},
		"one of several":        {head, []string{"aaaaaaa111111111", head}, true},
		"forge reports no head": {"", []string{"aaaaaaa111111111"}, true},
		"verdict with no shas":  {head, nil, true},
	} {
		t.Run(name, func(t *testing.T) {
			f, fg, o := reviewFx(t)
			fg.notes, fg.head = nil, tc.head
			o.Verdict = &worker.ReviewVerdict{At: time.Date(2026, 10, 8, 11, 0, 0, 0, time.UTC), Text: "review FAIL", Shas: tc.shas}
			got, err := f.env.ReviewRelay(bg, f.root, o)
			if err != nil {
				t.Fatal(err)
			}
			reg := worker.LoadRegistryTolerant(f.root)
			count, seen := reg.Bounces("12"), reg.Slot("ben").ReviewSeen()
			if got.Nothing == tc.relayed || (count == 1) != tc.relayed || (seen != "") != tc.relayed {
				t.Fatalf("relayed want %v: %+v, bounces %d, cursor %q", tc.relayed, got, count, seen)
			}
		})
	}
}
