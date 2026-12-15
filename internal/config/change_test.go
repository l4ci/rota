package config

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/l4ci/rota/internal/change"
)

// defaultDocsPaths pins the change.docsPaths default in keys.go.
var defaultDocsPaths = []string{"*.md", "docs/**", "**/*.png", "**/*.jpg", "**/*.jpeg", "**/*.gif", "**/*.svg", "**/*.webp"}

func TestChangePolicyDefaults(t *testing.T) {
	p, err := ChangePolicyOf(decode(t, `{}`))
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(p.DocsPaths, defaultDocsPaths) || len(p.RiskyPaths) != 0 || p.SmallBelow != 0 {
		t.Fatalf("defaults = %+v, want docsPaths %v, no riskyPaths, smallBelow 0", p, defaultDocsPaths)
	}
	p, err = ChangePolicyOf(decode(t, `{"change":{"docsPaths":["docs/**"],"riskyPaths":["go.mod"],"smallBelow":100}}`))
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(p.DocsPaths, []string{"docs/**"}) || !slices.Equal(p.RiskyPaths, []string{"go.mod"}) || p.SmallBelow != 100 {
		t.Fatalf("set = %+v", p)
	}
}

func TestChangeValidate(t *testing.T) {
	for _, c := range []struct {
		key, in string
		ok      bool
	}{
		{ChangeSmallBelowKey, `0`, true},
		{ChangeSmallBelowKey, `100`, true},
		{ChangeSmallBelowKey, `-1`, false},
		{ChangeSmallBelowKey, `1.5`, false},
		{ChangeDocsPathsKey, `["*.md","docs/**","**/*.png"]`, true},
		{ChangeDocsPathsKey, `["/abs.md"]`, false},
		{ChangeDocsPathsKey, `["{a,b}.md"]`, false},
		{ChangeDocsPathsKey, `["docs/**x"]`, false},
		{ChangeRiskyPathsKey, `["[bad"]`, false},
		{ChangeRiskyPathsKey, `[3]`, false},
	} {
		if err := Validate(c.key, c.in); (err == nil) != c.ok {
			t.Errorf("Validate(%s, %s) = %v, want ok=%v", c.key, c.in, err, c.ok)
		}
	}
	if _, err := ChangePolicyOf(decode(t, `{"change":{"riskyPaths":["/x"]}}`)); err == nil || !strings.Contains(err.Error(), ChangeRiskyPathsKey) {
		t.Fatalf("a bad riskyPaths glob read as %v, want an error naming the key", err)
	}
}

func TestDoorOneWay(t *testing.T) {
	if !DoorOneWay("x\n  Door: one-way. Blast radius: y") || DoorOneWay("Door: two-way") || DoorOneWay("") {
		t.Fatal("DoorOneWay does not match the review-depth Door line")
	}
}

func TestValidateRefusesBadGlobsInApprovalAndSharedPaths(t *testing.T) {
	for _, key := range []string{"ship.mergeApprovalPaths", RoundSharedPathsKey} {
		for _, bad := range []string{
			`["internal/gate/{gate,land}.go"]`, `["/abs"]`, `["a**b/x"]`, `[1]`,
		} {
			if err := Validate(key, bad); !errors.Is(err, ErrBadValue) {
				t.Errorf("%s %s: err = %v, want ErrBadValue", key, bad, err)
			}
		}
		if err := Validate(key, `["internal/gate/*.go","docs/"]`); err != nil {
			t.Errorf("%s valid: %v", key, err)
		}
	}
}

// A padded glob entry is stored trimmed, so it matches the path its unpadded
// form matches (#5548).
func TestPaddedGlobsStoredTrimmed(t *testing.T) {
	p, err := ChangePolicyOf(decode(t, `{"change":{"riskyPaths":[" internal/gate/** "],"docsPaths":["\tdocs/**"]}}`))
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(p.RiskyPaths, []string{"internal/gate/**"}) || !slices.Equal(p.DocsPaths, []string{"docs/**"}) {
		t.Fatalf("change globs = %q / %q, want trimmed", p.RiskyPaths, p.DocsPaths)
	}
	cp, err := ChangePolicyOf(decode(t, `{"change":{"riskyPaths":[" internal/gate/**"]}}`))
	if err != nil {
		t.Fatal(err)
	}
	if r := change.Classify(change.Input{Files: []string{"internal/gate/x.go"}, Lines: 1}, cp); r.Tier != change.TierFull || !r.Risky {
		t.Fatalf("padded risky glob: tier = %v risky = %v, want full", r.Tier, r.Risky)
	}
	rp, err := ParseReviewPolicy(decode(t, `{"paths":{" a/** ":"none"},"supportPaths":[" docs/** "]}`))
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := rp.Paths["a/**"]; !ok || len(rp.Paths) != 1 {
		t.Fatalf("review paths = %v, want key a/**", rp.Paths)
	}
	if !slices.Equal(rp.SupportPaths, []string{"docs/**"}) {
		t.Fatalf("supportPaths = %q, want trimmed", rp.SupportPaths)
	}
}
