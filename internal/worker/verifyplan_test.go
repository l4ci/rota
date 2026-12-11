package worker

import (
	"errors"
	"strings"
	"testing"

	"github.com/l4ci/rota/internal/change"
)

// planTier is the one tier plan the gate and the train build (#5150).
func TestPlanTier(t *testing.T) {
	cfg := GateConfig{Full: []string{"full"}, E2E: []string{"e2e"}, Docs: []string{"docs"}, Small: []string{"small {files}"}}
	notFrozen := func() bool { return false }
	frozen := func() bool { return true }
	files := func() ([]string, error) { return []string{"a.go"}, nil }
	bad := func() ([]string, error) { return nil, errors.New("boom") }
	cases := []struct {
		name     string
		in       tierPlanInput
		tier     change.Tier
		reduced  string
		skipped  int
		noteHas  string
		reasonIn string
	}{
		{"full stays full", tierPlanInput{Tier: change.TierFull, Frozen: notFrozen}, change.TierFull, "", 0, "", ""},
		{"docs reduces", tierPlanInput{Tier: change.TierDocs, Frozen: notFrozen}, change.TierDocs, "test.docs", 2, "ran test.docs; skipped test.full, test.e2e", ""},
		{"small takes the files", tierPlanInput{Tier: change.TierSmall, Frozen: notFrozen, ListFiles: files}, change.TierSmall, "test.small", 2, "ran test.small", ""},
		{"freeze keeps the full tiers", tierPlanInput{Tier: change.TierDocs, Frozen: frozen, Base: "main"}, change.TierDocs, "", 0, "not applied: a landing freeze binds main", ""},
		{"CI records, does not apply", tierPlanInput{Tier: change.TierDocs, CI: true, Frozen: notFrozen}, change.TierDocs, "", 0, "not applied: test.fullWhere is ci", ""},
		{"CI full says nothing", tierPlanInput{Tier: change.TierFull, CI: true}, change.TierFull, "", 0, "", ""},
		{"unreadable file list fails closed", tierPlanInput{Tier: change.TierSmall, Frozen: notFrozen, ListFiles: bad, Span: "a...b"}, change.TierFull, "", 0, "", "could not list the files of a...b for test.small: boom"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			c.in.Cfg, c.in.Subject, c.in.Reason = cfg, "w1", "why"
			p := planTier(c.in)
			if p.Tier != c.tier || p.Ran != c.reduced || len(p.Skipped) != c.skipped || (p.Cfg != nil) != (c.reduced != "") {
				t.Fatalf("plan = %+v, want tier %s ran %q skipped %d", p, c.tier, c.reduced, c.skipped)
			}
			if c.noteHas == "" && p.Note != "" || !strings.Contains(p.Note, c.noteHas) {
				t.Errorf("note %q, want it to contain %q", p.Note, c.noteHas)
			}
			if c.reasonIn != "" && p.Reason != c.reasonIn {
				t.Errorf("reason %q, want %q", p.Reason, c.reasonIn)
			}
		})
	}
}
