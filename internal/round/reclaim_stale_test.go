package round

import (
	"context"
	"github.com/l4ci/rota/internal/git"
	"github.com/l4ci/rota/internal/tracker"
	"github.com/l4ci/rota/internal/worker"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestAssignReclaimStale(t *testing.T) {
	f := newAssignFixture(t)
	now := time.Date(2026, 10, 25, 12, 0, 0, 0, time.UTC)
	f.be.claims = map[string]string{"12": "mac-ben@3"}
	f.be.claimTimes = map[string]map[string]time.Time{"12": {"mac-ben@3": now.Add(-5 * time.Hour)}}
	f.be.items["12"].Labels = append(f.be.items["12"].Labels, "claimed:mac-ben@mac")
	f.env.Forge = f.be.asForge()
	f.wire(func(w *worker.Env) { w.Now = func() time.Time { return now } })
	f.env.Git = func(ctx context.Context, dir string, args ...string) (git.Result, error) {
		if args[0] == "ls-remote" {
			return git.Result{}, nil
		}
		return git.Exec(ctx, dir, args...)
	}
	_, err := f.assign("12", "dana", func(o *AssignOpts) { o.ReclaimStale = "mac-ben@3" })
	if err != nil {
		t.Fatalf("reclaim stale: %v", err)
	}
	if got := f.be.held("12"); len(got) != 1 || got[0] != "dana@1" {
		t.Fatalf("claims after = %v, want [dana@1]", got)
	}
	if s := worker.LoadRegistryTolerant(f.root).Slot("dana"); s.ClaimID() != "dana@1" {
		t.Fatalf("slot claim %s", s.ClaimID())
	}
}

func TestAssignReclaimStaleRefusals(t *testing.T) {
	for _, name := range []string{"fresh", "wrong holder", "disabled", "no claim", "PR woke up", "plain assign"} {
		t.Run(name, func(t *testing.T) {
			f := newAssignFixture(t)
			now := time.Date(2026, 10, 25, 12, 0, 0, 0, time.UTC)
			holder := "mac-ben@3"
			at := now.Add(-5 * time.Hour)
			f.be.claims = map[string]string{"12": holder}
			f.be.claimTimes = map[string]map[string]time.Time{"12": {holder: at}}
			f.be.items["12"].Labels = append(f.be.items["12"].Labels, "claimed:mac-ben@mac")
			f.env.Forge = f.be.asForge()
			f.wire(func(w *worker.Env) { w.Now = func() time.Time { return now } })
			f.env.Git = func(ctx context.Context, dir string, args ...string) (git.Result, error) {
				if args[0] == "ls-remote" {
					return git.Result{}, nil
				}
				return git.Exec(ctx, dir, args...)
			}
			switch name {
			case "fresh":
				f.be.claimTimes["12"][holder] = now.Add(-time.Minute)
			case "wrong holder":
				holder = "mac-kit@3"
			case "disabled":
				f.env.Round.ClaimStaleMinutes = 0
			case "no claim":
				delete(f.be.claims, "12")
			case "PR woke up":
				f.be.prs = []tracker.PR{{Branch: "mac-ben/12-work", UpdatedAt: now.Add(-time.Minute)}}
			case "plain assign":
				holder = ""
			}
			_, err := f.assign("12", "dana", func(o *AssignOpts) { o.ReclaimStale = holder })
			want := "not-stale"
			if name == "plain assign" {
				want = "claimed"
			}
			if err == nil || blockedBy(t, err) != want {
				t.Fatalf("err=%v want blockedBy %s", err, want)
			}
			if name != "no claim" && f.be.claims["12"] != "mac-ben@3" {
				t.Fatalf("claim changed: %v", f.be.claims)
			}
			if len(f.be.notes) != 0 || len(f.host.spawned) != 0 {
				t.Fatalf("refused assign mutated state")
			}
		})
	}
}

type wakingClaimForge struct {
	remoteForge
	calls int
	now   time.Time
}

func (f *wakingClaimForge) OpenPRs(context.Context) ([]tracker.PR, error) {
	f.calls++
	if f.calls > 1 {
		return []tracker.PR{{Branch: "mac-ben/12-work", UpdatedAt: f.now}}, nil
	}
	return nil, nil
}
func TestAssignReclaimStaleRechecksAtClaim(t *testing.T) {
	f := newAssignFixture(t)
	now := time.Date(2026, 10, 25, 12, 0, 0, 0, time.UTC)
	f.be.claims = map[string]string{"12": "mac-ben@3"}
	f.be.claimTimes = map[string]map[string]time.Time{"12": {"mac-ben@3": now.Add(-5 * time.Hour)}}
	f.be.items["12"].Labels = append(f.be.items["12"].Labels, "claimed:mac-ben@mac")
	forge := &wakingClaimForge{remoteForge: remoteForge{f.be}, now: now}
	f.env.Forge = forge
	f.wire(func(w *worker.Env) { w.Now = func() time.Time { return now } })
	f.env.Git = func(ctx context.Context, dir string, args ...string) (git.Result, error) {
		if args[0] == "ls-remote" {
			return git.Result{}, nil
		}
		return git.Exec(ctx, dir, args...)
	}
	_, err := f.assign("12", "dana", func(o *AssignOpts) { o.ReclaimStale = "mac-ben@3" })
	if err == nil || blockedBy(t, err) != "not-stale" {
		t.Fatalf("err=%v want not-stale after activity", err)
	}
	if f.be.claims["12"] != "mac-ben@3" || len(f.be.notes) != 0 {
		t.Fatalf("fresh holder changed: claims=%v notes=%v", f.be.claims, f.be.notes)
	}
}

func TestAssignReclaimStaleBestOf(t *testing.T) {
	f := bestOfFixture(t)
	now := time.Date(2026, 10, 25, 12, 0, 0, 0, time.UTC)
	f.be.claims = map[string]string{"12": "mac-ben@3"}
	f.be.claimTimes = map[string]map[string]time.Time{"12": {"mac-ben@3": now.Add(-5 * time.Hour)}}
	f.be.items["12"].Labels = append(f.be.items["12"].Labels, "claimed:mac-ben@mac")
	f.env.Forge = f.be.asForge()
	f.wire(func(w *worker.Env) { w.Now = func() time.Time { return now } })
	f.env.Git = func(ctx context.Context, dir string, args ...string) (git.Result, error) {
		if args[0] == "ls-remote" {
			return git.Result{}, nil
		}
		return git.Exec(ctx, dir, args...)
	}
	res, err := f.assign("12", "", func(o *AssignOpts) { o.ReclaimStale = "mac-ben@3" })
	if err != nil {
		t.Fatalf("reclaim best-of: %v", err)
	}
	if len(res.BestOf) != 2 {
		t.Fatalf("attempts=%v want two", res.BestOf)
	}
	got := f.be.held("12")
	if len(got) != 2 || got[0] != "ben@1" || got[1] != "dana@1" {
		t.Fatalf("claims=%v want [ben@1 dana@1]", got)
	}
}

// staleLaterClaimFixture seeds #12 with two open claims: a fresh earliest one
// (mac-kit@2) and a stale later one (mac-ben@3), the shape of a re-taken or
// shared issue.
func staleLaterClaimFixture(t *testing.T, bestOf bool) *assignFixture {
	t.Helper()
	f := newAssignFixture(t)
	if bestOf {
		f = bestOfFixture(t)
	}
	now := time.Date(2026, 10, 25, 12, 0, 0, 0, time.UTC)
	f.be.claims = map[string]string{"12": "mac-kit@2"}
	f.be.more = map[string][]string{"12": {"mac-ben@3"}}
	f.be.claimTimes = map[string]map[string]time.Time{"12": {"mac-kit@2": now.Add(-time.Minute), "mac-ben@3": now.Add(-5 * time.Hour)}}
	f.env.Forge = f.be.asForge()
	f.wire(func(w *worker.Env) { w.Now = func() time.Time { return now } })
	f.env.Git = func(ctx context.Context, dir string, args ...string) (git.Result, error) {
		if args[0] == "ls-remote" {
			return git.Result{}, nil
		}
		return git.Exec(ctx, dir, args...)
	}
	return f
}

// The stale claim status lists is one the check accepts, though it is not the
// earliest open claim. The live earliest claim leaves no holder place (best-of
// needs both), so the assign refuses before releasing anything and names the
// live holder (#4524).
func TestReclaimStaleLaterClaimLiveHolder(t *testing.T) {
	for _, bestOf := range []bool{false, true} {
		f := staleLaterClaimFixture(t, bestOf)
		ctx, key := context.Background(), f.be.items["12"].IssueKey()
		listed, warns := f.env.StaleClaims(ctx, f.root, f.be, []tracker.IssueKey{key})
		if len(listed) != 1 || listed[0].Holder != "mac-ben@3" {
			t.Fatalf("stale claims = %+v (warnings %v), want only mac-ben@3", listed, warns)
		}
		if err := f.env.checkStaleClaim(ctx, f.root, f.be, key, listed[0].Holder); err != nil {
			t.Fatalf("listed stale claim refused: %v", err)
		}
		_, err := f.assign("12", "dana", func(o *AssignOpts) { o.ReclaimStale = "mac-ben@3" })
		if err == nil || blockedBy(t, err) != "claimed" || !strings.Contains(err.Error(), "mac-kit@2") {
			t.Fatalf("best-of %v: err=%v want claimed by mac-kit@2", bestOf, err)
		}
		if got := f.be.held("12"); !slices.Equal(got, []string{"mac-kit@2", "mac-ben@3"}) || len(f.host.spawned) != 0 {
			t.Fatalf("best-of %v: refusal changed state: claims %v spawned %v", bestOf, got, f.host.spawned)
		}
	}
}

// With the live claim on the support machine, --take-over frees it: the assign
// with the stale later claim id succeeds and holds the issue alone.
func TestReclaimStaleLaterClaimWithTakeOver(t *testing.T) {
	f := staleLaterClaimFixture(t, false)
	f.env.Round.Support = "mac"
	f.be.items["12"].Labels = append(f.be.items["12"].Labels, "machine:mac")
	f.be.claims["12"], f.be.more["12"] = "mac-kit@2", []string{"ben@3"}
	f.be.claimTimes["12"]["ben@3"] = f.be.claimTimes["12"]["mac-ben@3"]
	if _, err := f.assign("12", "dana", func(o *AssignOpts) { o.ReclaimStale, o.TakeOver = "ben@3", true }); err != nil {
		t.Fatalf("reclaim with take-over: %v", err)
	}
	if got := f.be.held("12"); !slices.Equal(got, []string{"dana@1"}) {
		t.Fatalf("claims after = %v, want [dana@1]", got)
	}
}

// Two stale claims on a one-holder issue: a stale claim is not a live holder,
// so each approved --reclaim-stale releases its claim, and the second assign
// takes the issue. Only the named claim is released each time.
func TestReclaimStaleTwoStaleClaims(t *testing.T) {
	f := staleLaterClaimFixture(t, false)
	f.be.claimTimes["12"]["mac-kit@2"] = f.be.claimTimes["12"]["mac-ben@3"]
	_, err := f.assign("12", "dana", func(o *AssignOpts) { o.ReclaimStale = "mac-kit@2" })
	if err == nil || blockedBy(t, err) != "claimed" || !strings.Contains(err.Error(), "mac-ben@3") {
		t.Fatalf("first reclaim: err=%v want claimed by the other stale claim mac-ben@3", err)
	}
	if got := f.be.held("12"); !slices.Equal(got, []string{"mac-ben@3"}) {
		t.Fatalf("after first reclaim claims = %v, want [mac-ben@3]", got)
	}
	if _, err := f.assign("12", "dana", func(o *AssignOpts) { o.ReclaimStale = "mac-ben@3" }); err != nil {
		t.Fatalf("second reclaim: %v", err)
	}
	if got := f.be.held("12"); !slices.Equal(got, []string{"dana@1"}) {
		t.Fatalf("claims after = %v, want [dana@1]", got)
	}
}

// A claim id that is not open on the issue is refused with the open ones named.
func TestReclaimStaleNamesOpenClaims(t *testing.T) {
	f := staleLaterClaimFixture(t, false)
	_, err := f.assign("12", "dana", func(o *AssignOpts) { o.ReclaimStale = "mac-ben@2" })
	if err == nil || blockedBy(t, err) != "not-stale" || !strings.Contains(err.Error(), "open claims: mac-kit@2, mac-ben@3") {
		t.Fatalf("err=%v want not-stale naming mac-kit@2, mac-ben@3", err)
	}
	if got := f.be.held("12"); len(got) != 2 {
		t.Fatalf("refusal changed claims: %v", got)
	}
}
