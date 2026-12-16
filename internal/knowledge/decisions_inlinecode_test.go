package knowledge

import (
	"strings"
	"testing"
)

// A body line that opens with inline code (three backticks, a word, three
// backticks) is not a fence opener: check passes and writes succeed.
func TestDecisionsInlineCodeOpeningLineIsNotAFence(t *testing.T) {
	s := Store{Root: t.TempDir()}
	body := "```rota test``` must pass.\n\n*Why.* Inline code opens this line.\n\n**Forbids.** Blocking writes.\n\n**Permits.** Inline code.\n"
	if _, err := s.AddDecision("Architecture", "Inline", body, "2026-10-27"); err != nil {
		t.Fatalf("first add: %v", err)
	}
	text, _, err := s.DecisionsQuery([]string{"Architecture"})
	if err != nil || !strings.Contains(text, "```rota test```") {
		t.Fatalf("query lost the inline line: %q (%v)", text, err)
	}
	if _, err := s.AddDecision("Architecture", "Second", "Plain.\n\n*Why.* Why.\n\n**Forbids.** A.\n\n**Permits.** B.\n", "2026-10-28"); err != nil {
		t.Fatalf("second add refused after inline-code line: %v", err)
	}
	if _, err := s.RetireDecision("Architecture", "Second", "Lifted.", "2026-10-29"); err != nil {
		t.Fatalf("retire refused: %v", err)
	}
	r, err := s.CheckDecisions()
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Errors) != 0 {
		t.Fatalf("check errors: %v", r.Errors)
	}
}
