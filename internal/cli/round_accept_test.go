package cli

import (
	"strings"
	"testing"
)

func TestRoundAcceptExitCodes(t *testing.T) {
	deps := testDeps()
	dir := workerProject(t, `{}`)
	if code, _, errOut := rotaInWith(t, deps, dir, "round", "accept"); code != 2 {
		t.Errorf("no item: exit %d, want 2: %s", code, errOut)
	}
	if code, _, errOut := rotaInWith(t, deps, dir, "round", "accept", "B01"); code != 3 {
		t.Errorf("an unknown item exits 3, got %d: %s", code, errOut)
	}
}

// round accept parses --issues with the round report rules: an empty or
// malformed item is a usage error, a blank value still means absent.
func TestRoundAcceptRefusesMalformedIssues(t *testing.T) {
	deps := testDeps()
	dir := workerProject(t, `{}`)
	for _, bad := range []string{"#1,,#2", ",", "#1,", "abc"} {
		if code, _, errOut := rotaInWith(t, deps, dir, "round", "accept", "B01", "--issues", bad); code != 2 {
			t.Errorf("--issues %q: exit %d, want 2: %s", bad, code, errOut)
		}
	}
	// Blank means absent: the verb goes on to resolve the item (unknown, exit 3).
	if code, _, errOut := rotaInWith(t, deps, dir, "round", "accept", "B01", "--issues", "  "); code != 3 {
		t.Errorf("blank --issues: exit %d, want 3: %s", code, errOut)
	}
}

// The refusal quotes the text as typed: a % in it is no format verb.
func TestRoundAcceptQuotesPercentInIssues(t *testing.T) {
	code, _, stderr := rotaInWith(t, testDeps(), workerProject(t, `{}`), "round", "accept", "B01", "--issues", "100%done")
	if code != 2 || !strings.Contains(stderr, `got "100%done"`) {
		t.Fatalf("exit %d, stderr %q", code, stderr)
	}
}
