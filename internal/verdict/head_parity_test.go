package verdict

import (
	"errors"
	"slices"
	"testing"

	"github.com/l4ci/rota/internal/config"
)

func TestHeadWhitespaceParity(t *testing.T) {
	const sha = "abc1234"
	for _, head := range []string{sha, " \t" + sha + "\n", " \t" + sha + "def5678\n"} {
		t.Run(head, func(t *testing.T) {
			report := Record{Kind: ReviewSpec, Verdict: Fail, Sha: sha, FromReport: true}
			list := []Record{report}
			if !AtHead(report, head) {
				t.Error("AtHead did not match the trimmed head")
			}
			if got := ForHead(list, head); len(got) != 1 || got[0].Verdict != Fail {
				t.Errorf("ForHead lost the current recovered FAIL: %+v", got)
			}
			if !BlockingGate(list, head, false).Blocked {
				t.Error("gate allowed the current recovered FAIL")
			}
			err := (Check{Store: Store{Branches: map[string][]Record{"b": list}}}).BlockAt("b", head)
			var blocked *BlockedError
			if !errors.As(err, &blocked) || blocked.Stale {
				t.Errorf("BlockAt = %v, want a current-head block", err)
			}
			lens := Record{Kind: ReviewSecurity, Verdict: Pass, Sha: sha, FromReport: true}
			if _, ok := LensAt([]Record{lens}, ReviewSecurity, head); !ok {
				t.Error("LensAt lost current coverage")
			}
			cross := Record{Kind: ReviewCross, Verdict: Pass, Sha: sha, Harness: "hx"}
			if _, ok := CrossAtBy([]Record{cross}, head, func(string) bool { return true }); !ok {
				t.Error("CrossAtBy lost current coverage")
			}
			local := Record{Kind: ReviewQuality, Verdict: Pass, Sha: sha}
			if got := ForHead(append(list, local), head); len(got) != 1 || got[0].Kind != ReviewQuality {
				t.Errorf("local verdict did not supersede recovered reports: %+v", got)
			}
			if got := CoverageAt([]Record{local}, head, Need{Depth: config.DepthLight}); !got.Covered() {
				t.Errorf("CoverageAt lost current coverage: %+v", got)
			}
			if got := Recorded([]Record{local}, head); !slices.Equal(got, []string{ReviewQuality}) {
				t.Errorf("Recorded = %v, want quality coverage", got)
			}
		})
	}
}
