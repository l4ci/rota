package round

import (
	"slices"
	"strings"
	"testing"

	"github.com/l4ci/rota/internal/roundcfg"
	"github.com/l4ci/rota/internal/tracker"
)

// One rule for the label and deferred-PR holds: candidates and assign (lead and
// bundle member, check-only and plain) agree on a held item, and releasing the
// hold releases it on both paths.
func TestHoldsAgreeBetweenCandidatesAndAssign(t *testing.T) {
	label := func(name string) func(*moveFx) {
		return func(f *moveFx) { f.forge.labels = map[int][]string{13: {name}} }
	}
	unlabel := func(f *moveFx) { f.forge.labels[13] = nil }
	for _, tc := range []struct {
		name          string
		hold, release func(*moveFx)
		hidden        bool   // candidates leaves the item out
		reason        string // part of the assign refusal
		final         bool   // --accept-needs-human does not release it
	}{
		{name: "needs-human", hold: label("needs-human"), release: unlabel, hidden: true,
			reason: "rota round transfer 13 --to <slot>"},
		{name: "on-hold", hold: label("waiting-for-vendor"), release: unlabel, hidden: true,
			reason: "a person must remove waiting-for-vendor", final: true},
		{name: "needs-info", hold: label(NeedsInfoLabel), release: unlabel,
			reason: "triage found it unclear, so it waits for the reporter"},
		{name: "deferred PR",
			hold: func(f *moveFx) {
				f.be.details["13"] += "\n\nDeferred minor finding from the review-quality PASS verdict on #77.\n"
				f.be.items["13"].Fields.Related = "#77"
				f.forge.prs = []tracker.PR{{Number: 77, Branch: "kit/9-other"}}
			},
			release: func(f *moveFx) { f.forge.prs = nil },
			reason:  "depends on PR #77"},
	} {
		for _, bundle := range []bool{false, true} {
			t.Run(tc.name+map[bool]string{false: "/lead", true: "/bundle"}[bundle], func(t *testing.T) {
				f := newMoveFx(t)
				f.env.OnHold = "waiting-for-vendor"
				tc.hold(f)
				o := AssignOpts{ID: "13", Agent: "dana", AcceptOverlap: true, SettledAnswers: "approved"}
				if bundle {
					f.be.add("15", "Ready lead", "M01", false, "## Acceptance\n- [ ] works\n\n## Touches\n- internal/cli/round.go\n")
					o.ID, o.Bundle = "15", []string{"13"}
				}
				candidate := func() *Candidate {
					t.Helper()
					cs, err := f.env.Candidates(bg, f.root, f.be, CandidateOpts{Scope: roundcfg.ScopeMilestone})
					if err != nil {
						t.Fatal(err)
					}
					if i := slices.IndexFunc(cs, func(c Candidate) bool { return c.ID == "13" }); i >= 0 {
						return &cs[i]
					}
					return nil
				}
				c := candidate()
				if tc.hidden && c != nil {
					t.Fatal("held item offered as a candidate")
				}
				if !tc.hidden && (c == nil || c.Ready() || !strings.Contains(strings.Join(c.NotReady(), "\n"), tc.reason)) {
					t.Fatalf("candidates should list it as not ready (%s): %+v", tc.reason, c)
				}

				spawned := len(f.host.spawned)
				check := o
				check.CheckOnly = true
				res, err := f.env.Assign(bg, f.root, f.be, check)
				if err != nil || res.Ready() {
					t.Fatalf("check-only should report not ready: %+v, %v", res, err)
				}
				_, err = f.env.Assign(bg, f.root, f.be, o)
				if err == nil {
					t.Fatal("assigned a held item")
				}
				if got := blockedBy(t, err); got != "not ready" || !strings.Contains(err.Error(), tc.reason) {
					t.Fatalf("blocked by %q: %v", got, err)
				}
				if f.be.claims["13"] != "" || len(f.host.spawned) != spawned {
					t.Fatal("hold refusal mutated claims or dispatched")
				}
				if hinted := strings.Contains(err.Error(), "--accept-needs-human"); hinted == tc.final {
					t.Fatalf("override hint shown=%v: %v", hinted, err)
				}
				override := check
				override.AcceptNeedsHuman = true
				if res, err := f.env.Assign(bg, f.root, f.be, override); err != nil || res.Ready() == tc.final {
					t.Fatalf("override: ready=%v, %v", res.Ready(), err)
				}

				tc.release(f)
				if c := candidate(); c == nil || strings.Contains(strings.Join(c.NotReady(), "\n"), tc.reason) {
					t.Fatalf("release should restore the candidate: %+v", c)
				}
				if res, err := f.env.Assign(bg, f.root, f.be, check); err != nil || !res.Ready() {
					t.Fatalf("release should allow assignment preflight: %+v, %v", res, err)
				}
			})
		}
	}
}
