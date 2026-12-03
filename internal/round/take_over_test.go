package round

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/l4ci/rota/internal/blockedby"
	"github.com/l4ci/rota/internal/roundcfg"
)

// takeOverFixture is main with a support machine "mac" whose live worker
// holds issue 12: pinned machine:mac and claimed mac-ben@3 (#4523).
func takeOverFixture(t *testing.T) *assignFixture {
	t.Helper()
	f := newAssignFixture(t)
	f.env.Round.Support = "mac"
	f.env.Forge = f.be.asForge()
	f.be.items["12"].Labels = append(f.be.items["12"].Labels, "machine:mac", "claimed:mac-ben@mac")
	f.be.claims = map[string]string{"12": "mac-ben@3"}
	return f
}

// #4523 AC-1, AC-2: one assign releases the support claim, removes the pin and
// claims the issue for the receiving slot, live claim or not.
func TestAssignTakeOverFromSupport(t *testing.T) {
	f := takeOverFixture(t)
	if _, err := f.assign("12", "dana", func(o *AssignOpts) { o.TakeOver = true }); err != nil {
		t.Fatalf("take-over: %v", err)
	}
	if got := f.be.held("12"); !slices.Equal(got, []string{"dana@1"}) {
		t.Errorf("claims = %v, want [dana@1]", got)
	}
	if slices.Contains(f.be.items["12"].Labels, "machine:mac") || !slices.Contains(f.be.removed, 12) {
		t.Errorf("support pin kept: labels %v removed %v", f.be.items["12"].Labels, f.be.removed)
	}
}

// A best-of:2 take-over: the first attempt takes the issue from support, the
// second joins its claim.
func TestAssignTakeOverBestOf(t *testing.T) {
	f := bestOfFixture(t)
	f.env.Round.Support = "mac"
	f.env.Forge = f.be.asForge()
	f.be.items["12"].Labels = append(f.be.items["12"].Labels, "machine:mac")
	f.be.claims = map[string]string{"12": "mac-ben@3"}
	res, err := f.assign("12", "", func(o *AssignOpts) { o.TakeOver = true })
	if err != nil || len(res.BestOf) != 2 {
		t.Fatalf("take-over best-of: %v %+v", err, res.BestOf)
	}
	if got := f.be.held("12"); !slices.Equal(got, []string{"ben@1", "dana@1"}) || slices.Contains(f.be.items["12"].Labels, "machine:mac") {
		t.Fatalf("claims = %v labels %v", got, f.be.items["12"].Labels)
	}
}

// A rollback that cannot put the pin back says so, naming the label and issue:
// the issue is left with neither the support claim nor its pin.
func TestAssignTakeOverUndoNamesTheLostPin(t *testing.T) {
	f := takeOverFixture(t)
	f.be.commentErr = errors.New("comment down")
	f.be.addErr = errors.New("labels down")
	_, err := f.assign("12", "dana", func(o *AssignOpts) { o.TakeOver = true })
	if err == nil || !strings.Contains(err.Error(), "re-add machine:mac") || !strings.Contains(err.Error(), "12") {
		t.Fatalf("err = %v, want the lost pin named", err)
	}
}

// #4523 AC-3, AC-4: without the flag a pinned or a support-claimed issue is
// refused, the refusal names the flag (and the live holder), and nothing moves.
func TestAssignWithoutTakeOverRefuses(t *testing.T) {
	for _, tc := range []struct {
		name, by string
		pinned   bool
	}{
		{"pinned and claimed", blockedby.Site, true},
		{"claimed only", blockedby.Claimed, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := takeOverFixture(t)
			if !tc.pinned {
				f.be.items["12"].Labels = slices.DeleteFunc(f.be.items["12"].Labels, func(l string) bool { return l == "machine:mac" })
			}
			_, err := f.assign("12", "dana", nil)
			if blockedBy(t, err) != tc.by || !strings.Contains(err.Error(), "--take-over") {
				t.Fatalf("err = %v, want %s naming --take-over", err, tc.by)
			}
			if !strings.Contains(err.Error(), "mac-ben@3") {
				t.Errorf("refusal does not name the holder: %v", err)
			}
			if got := f.be.held("12"); !slices.Equal(got, []string{"mac-ben@3"}) || len(f.be.removed) != 0 || len(f.host.spawned) != 0 {
				t.Errorf("refused assign changed state: claims %v removed %v", got, f.be.removed)
			}
		})
	}
}

// --take-over takes only what is the support machine's: a pin to another
// machine or a main claim still refuses, and the flag needs main with support.
func TestAssignTakeOverLimits(t *testing.T) {
	for _, tc := range []struct {
		name, by string
		mod      func(f *assignFixture)
	}{
		{"pinned elsewhere", blockedby.Site, func(f *assignFixture) {
			f.be.items["12"].Labels = append(f.be.items["12"].Labels, "machine:other")
		}},
		{"pinned only elsewhere", blockedby.Site, func(f *assignFixture) {
			f.be.items["12"].Labels = append(slices.DeleteFunc(f.be.items["12"].Labels, func(l string) bool { return l == "machine:mac" }), "machine:other")
		}},
		{"main claim", blockedby.Claimed, func(f *assignFixture) {
			f.be.more = map[string][]string{"12": {"kit@1"}}
		}},
		{"no support", blockedby.Config, func(f *assignFixture) { f.env.Round.Support = "" }},
		{"support role", blockedby.Role, func(f *assignFixture) { f.env.Round.Role = roundcfg.RoleSupport }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := takeOverFixture(t)
			tc.mod(f)
			_, err := f.assign("12", "dana", func(o *AssignOpts) { o.TakeOver = true })
			if blockedBy(t, err) != tc.by {
				t.Fatalf("err = %v, want blockedBy %s", err, tc.by)
			}
			if len(f.host.spawned) != 0 || !slices.Contains(f.be.held("12"), "mac-ben@3") || slices.Contains(f.be.held("12"), "dana@1") || len(f.be.removed) != 0 {
				t.Errorf("refused take-over changed claims or pin: %v removed %v", f.be.held("12"), f.be.removed)
			}
		})
	}
}
