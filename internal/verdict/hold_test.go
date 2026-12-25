package verdict

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestConcernsHoldBlocksAcrossPushUntilReviewed(t *testing.T) {
	var held Record
	if err := json.Unmarshal([]byte(`{"kind":"review-spec","verdict":"CONCERNS","sha":"aaaaaaa","hold":true,"findings":[]}`), &held); err != nil {
		t.Fatal(err)
	}
	for _, head := range []string{"aaaaaaa", "bbbbbbb", ""} {
		d := BlockingGate([]Record{held}, head, false)
		if !d.Blocked || !strings.Contains(d.Err("feat").Error(), "hold") {
			t.Fatalf("head %q: CONCERNS hold must block and name the hold: %+v", head, d)
		}
	}
}

func TestConcernsHoldLifecycle(t *testing.T) {
	for _, combined := range []bool{false, true} {
		t.Run(map[bool]string{false: "single", true: "combined"}[combined], func(t *testing.T) {
			root := t.TempDir()
			add := AddBranch
			if combined {
				add = AddCombinedBranch
			}
			held := Record{Kind: ReviewSpec, Verdict: Concerns, Sha: "aaaaaaa", Hold: true}
			if _, err := add(root, "feat", held); err != nil {
				t.Fatal(err)
			}
			for i := 0; i < 30; i++ {
				if _, err := AddBranch(root, "feat", Record{Kind: ReviewSpec, Verdict: Pass, Sha: "aaaaaaa"}); err != nil {
					t.Fatal(err)
				}
			}
			list := Load(root).Branch("", "feat")
			if !BlockingGate(list, "bbbbbbb", false).Blocked {
				t.Fatal("same-head verdicts or retention dropped the hold")
			}
			if _, err := AddBranch(root, "feat", Record{Kind: ReviewQuality, Verdict: Concerns, Sha: "bbbbbbb"}); err != nil {
				t.Fatal(err)
			}
			if BlockingGate(Load(root).Branch("", "feat"), "bbbbbbb", false).Blocked {
				t.Fatal("new head's own verdict did not end hold")
			}
			if _, err := add(root, "feat", held); err != nil {
				t.Fatal(err)
			}
			if changed, err := ReleaseHold(root, "feat"); err != nil || !changed {
				t.Fatalf("release: %v %v", changed, err)
			}
			if BlockingGate(Load(root).Branch("", "feat"), "aaaaaaa", false).Blocked {
				t.Fatal("release kept hold")
			}
			if changed, err := ReleaseHold(root, "feat"); err != nil || changed {
				t.Fatalf("repeat release: %v %v", changed, err)
			}
		})
	}
}

func TestReleaseHoldPreservesBlockingFindings(t *testing.T) {
	root := t.TempDir()
	r := Record{Kind: ReviewSpec, Verdict: Concerns, Sha: "aaaaaaa", Hold: true, Findings: []Finding{{Severity: "major", Title: "broken"}}}
	if _, err := AddBranch(root, "feat", r); err != nil {
		t.Fatal(err)
	}
	if _, err := ReleaseHold(root, "feat"); err != nil {
		t.Fatal(err)
	}
	d := BlockingGate(Load(root).Branch("", "feat"), "aaaaaaa", false)
	if !d.Blocked || d.Hold || d.Finding != "broken" {
		t.Fatalf("release changed findings: %+v", d)
	}
}
