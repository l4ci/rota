package backlog

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/l4ci/rota/internal/acceptance"
	"github.com/l4ci/rota/internal/proof"
	"github.com/l4ci/rota/internal/tracker"
)

func TestUnmetAcceptanceExcludesFencedExamples(t *testing.T) {
	for _, fence := range []string{"```", "~~~", "````"} {
		t.Run(fence, func(t *testing.T) {
			example := fence + "markdown\n- [ ] example only\n- [ ] AC-99: explicit example\n" + fence + "\n"
			if HasAcceptanceIDs("## Acceptance\n" + example) {
				t.Fatal("literal IDs created a completion requirement")
			}
			body, _ := acceptance.Number("## Acceptance\n\n- [ ] actual criterion\n\nExample output:\n\n" + example)
			comments := []tracker.Comment{
				{ID: "1", Body: "<!-- rota:acceptance -->\n" + acceptance.RenderMarks([]acceptance.Mark{
					{ID: "AC-1", Date: "2026-12-13", Sha: "abc1234", Check: "tests", Text: "actual criterion"},
					{ID: "AC-99", Date: "2026-12-13", Sha: "abc1234", Check: "tests", Text: "removed criterion"},
				})},
				{ID: "2", Body: "<!-- rota:proof -->\n## Proof\n- 2026-12-13 · tests · PASS · abc1234 · ok\n"},
			}
			unmet, ignored, err := UnmetAcceptance("1", body, comments, proof.Lookup, nil, nil)
			if err != nil || len(unmet) != 0 || len(ignored) != 0 {
				t.Fatalf("PASS for real criterion must complete: unmet %v, ignored %v, err %v", unmet, ignored, err)
			}
			unmet, _, err = UnmetAcceptance("1", body, comments[1:], proof.Lookup, nil, nil)
			if err != nil || len(unmet) != 1 || unmet[0].ID != "AC-1" || unmet[0].Text != "actual criterion" {
				t.Fatalf("only real criterion must require a mark: unmet %v, err %v", unmet, err)
			}
		})
	}
}

// A failed access lookup for one author leaves that comment untrusted and does
// not fail the check for the others.
func TestTrustedDecisionIDsSkipsAFailedLookup(t *testing.T) {
	comments := []tracker.Comment{
		{ID: "1", Author: "ghost", Body: "<!-- rota:comment decision -->\nx"},
		{ID: "2", Author: "maintainer", Body: "<!-- rota:comment decision -->\ny"},
	}
	trust := func(a string) (bool, error) {
		if a == "ghost" {
			return false, errors.New("not a login")
		}
		return true, nil
	}
	ids, unchecked, err := TrustedDecisionIDs(comments, trust)
	if err != nil || len(ids) != 1 || ids[0] != "2" {
		t.Fatalf("ids %v err %v", ids, err)
	}
	if unchecked == nil || !strings.Contains(unchecked.Error(), "ghost") || !strings.Contains(unchecked.Error(), "not a login") {
		t.Errorf("unchecked %v does not name the author and cause", unchecked)
	}
}

// A cancelled context is an error, not an untrusted author.
func TestTrustedDecisionIDsPropagatesCancellation(t *testing.T) {
	comments := []tracker.Comment{{ID: "1", Author: "a", Body: "<!-- rota:comment decision -->\nx"}}
	_, _, err := TrustedDecisionIDs(comments, func(string) (bool, error) { return false, context.Canceled })
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err %v, want context.Canceled", err)
	}
}

func TestUnmetAcceptanceCompactAndLegacyMarks(t *testing.T) {
	for _, compact := range []bool{false, true} {
		for _, decision := range []bool{false, true} {
			m := acceptance.Mark{ID: "AC-1", Date: "2026-12-20", Sha: "abc1234", Check: "tests", Text: "first"}
			if compact {
				m.Fingerprint, m.Text = acceptance.TextFingerprint(m.Text), ""
			}
			if decision {
				m.Sha, m.Check = acceptance.DecisionSha, "3"
			}
			comments := []tracker.Comment{
				{ID: "1", Body: "<!-- rota:acceptance -->\n" + acceptance.RenderMarks([]acceptance.Mark{m})},
				{ID: "2", Body: "<!-- rota:proof -->\n## Proof\n- 2026-12-20 · tests · PASS · abc1234 · ok\n"},
				{ID: "3", Author: "maintainer", Body: "<!-- rota:comment decision -->\nApproved"},
			}
			for _, edited := range []bool{false, true} {
				text := "first"
				if edited {
					text = "edited"
				}
				unmet, _, err := UnmetAcceptance("1", "## Acceptance\n- [ ] AC-1: "+text+"\n", comments, proof.Lookup, func(string) (bool, error) { return true, nil }, nil)
				if err != nil || (len(unmet) > 0) != edited {
					t.Fatalf("compact=%v decision=%v edited=%v unmet=%+v err=%v", compact, decision, edited, unmet, err)
				}
			}
		}
	}
}
