package round

import (
	"slices"
	"testing"
	"time"

	"github.com/l4ci/rota/internal/roundlease"
	"github.com/l4ci/rota/internal/tracker"
	"github.com/l4ci/rota/internal/worker"
)

func TestItemTimeoutReportedWithoutApply(t *testing.T) {
	f := newMoveFx(t)
	f.env.Round.ItemTimeoutMinutes = 120
	f.now = f.now.Add(3 * time.Hour)
	out, err := f.env.Reconcile(bg, f.root, false)
	if err != nil {
		t.Fatal(err)
	}
	if !hasKind(kinds(out.Drift)["ben"], ItemTimeout) {
		t.Fatalf("over the limit must be reported: %+v", out)
	}
	if f.slot("ben").Task() != "12" || slices.Contains(f.forge.labels[12], "needs-human") {
		t.Error("report-only must not park")
	}
}

func TestItemTimeoutApplyParksNeedsHuman(t *testing.T) {
	f := newMoveFx(t)
	f.env.Round.ItemTimeoutMinutes = 120
	f.env.Board = f.be
	f.env.HolderPID = 100
	f.env.NeedsHuman = "needs-human"
	f.now = f.now.Add(3 * time.Hour)
	out, err := f.env.Reconcile(bg, f.root, true)
	if err != nil {
		t.Fatal(err)
	}
	if !hasKind(kinds(out.Repaired)["ben"], ItemTimeout) || hasKind(kinds(out.Drift)["ben"], ItemTimeout) {
		t.Fatalf("apply must park it: %+v warnings %v", out, out.Report.Warnings)
	}
	if got := f.forge.labels[12]; !slices.Contains(got, "needs-human") {
		t.Errorf("labels %v", got)
	}
	if s := f.slot("ben"); s.Task() != "" || s.State() != "idle" {
		t.Errorf("slot freed: %v", s)
	}
	if _, ok := worker.LoadRegistryTolerant(f.root).ItemStart("12"); ok {
		t.Error("parking stops the clock")
	}
}

func TestItemClockSurvivesATransferToAnotherSlot(t *testing.T) {
	f := newMoveFx(t)
	first, ok := worker.LoadRegistryTolerant(f.root).ItemStart("12")
	if !ok {
		t.Fatal("assign must start the clock")
	}
	f.now = f.now.Add(2 * time.Hour)
	if _, err := f.transfer("12", "dana", nil); err != nil {
		t.Fatal(err)
	}
	again, ok := worker.LoadRegistryTolerant(f.root).ItemStart("12")
	if !ok || !again.Equal(first) {
		t.Fatalf("clock moved: %v -> %v", first, again)
	}
	f.env.Round.ItemTimeoutMinutes = 90
	f.now = f.now.Add(time.Minute)
	rep, err := f.env.Status(bg, f.root)
	if err != nil {
		t.Fatal(err)
	}
	if !hasKind(kinds(rep.Findings)["dana"], ItemTimeout) {
		t.Errorf("dana inherits the elapsed time: %+v", rep.Findings)
	}
}

// A transfer that gives a parked item back to a slot starts a new clock, so the
// cap applies to the receiver too.
func TestItemClockStartsWhenATransferUnparksTheItem(t *testing.T) {
	for _, tc := range []struct {
		name string
		park func(*testing.T, *moveFx)
	}{
		{"from the human", func(t *testing.T, f *moveFx) {
			if _, err := f.transfer("12", HumanTarget, nil); err != nil {
				t.Fatal(err)
			}
		}},
		{"orphaned PR of a reclaimed slot", func(t *testing.T, f *moveFx) {
			branch := f.slot("ben").Branch()
			gitIn(t, f.wt("ben"), "push", "-q", "origin", branch)
			f.forge.prs = []tracker.PR{orphanPR12(branch)}
			f.agents() // ben's tab is gone
			if _, err := f.reclaim("ben", nil); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newMoveFx(t)
			tc.park(t, f)
			if at, ok := worker.LoadRegistryTolerant(f.root).ItemStart("12"); ok {
				t.Fatalf("parking must stop the clock, still %v", at)
			}
			f.now = f.now.Add(5 * time.Hour)
			if _, err := f.transfer("12", "dana", nil); err != nil {
				t.Fatal(err)
			}
			if at, ok := worker.LoadRegistryTolerant(f.root).ItemStart("12"); !ok || !at.Equal(f.now.Truncate(time.Second)) {
				t.Errorf("clock: got %v %v, want the transfer's time %v", at, ok, f.now)
			}
			f.env.Round.ItemTimeoutMinutes = 120
			f.now = f.now.Add(3 * time.Hour)
			rep, err := f.env.Status(bg, f.root)
			if err != nil {
				t.Fatal(err)
			}
			if !hasKind(kinds(rep.Findings)["dana"], ItemTimeout) {
				t.Errorf("dana is past the cap: %+v", rep.Findings)
			}
		})
	}
}

// The member promoted when its lead goes to the human is the slot's task from
// then on, so its clock starts there.
func TestItemClockStartsForAPromotedBundleMember(t *testing.T) {
	f := newMoveFx(t)
	f.bundled(t, "15", "16")
	f.now = f.now.Add(5 * time.Hour)
	if _, err := f.transfer("12", HumanTarget, nil); err != nil {
		t.Fatal(err)
	}
	if got := f.slot("ben").Task(); got != "15" {
		t.Fatalf("ben holds %q, want the promoted 15", got)
	}
	reg := worker.LoadRegistryTolerant(f.root)
	if at, ok := reg.ItemStart("15"); !ok || !at.Equal(f.now.Truncate(time.Second)) {
		t.Errorf("clock of 15: got %v %v, want the promotion's time %v", at, ok, f.now)
	}
	for _, id := range []string{"12", "16"} {
		if at, ok := reg.ItemStart(id); ok {
			t.Errorf("%s has a clock: %v", id, at)
		}
	}
	f.env.Round.ItemTimeoutMinutes = 120
	f.now = f.now.Add(3 * time.Hour)
	rep, err := f.env.Status(bg, f.root)
	if err != nil {
		t.Fatal(err)
	}
	if !hasKind(kinds(rep.Findings)["ben"], ItemTimeout) {
		t.Errorf("ben is past the cap on 15: %+v", rep.Findings)
	}
}

// The timeout park resolves the lease holder through Env.Getenv, not the
// process environment.
func TestItemTimeoutApplyReadsHolderFromEnvGetenv(t *testing.T) {
	f := newMoveFx(t)
	f.env.Round.ItemTimeoutMinutes = 120
	f.env.Board = f.be
	f.env.NeedsHuman = "needs-human"
	f.env.HolderPID = 0 // discover the holder from the environment
	asked := false
	withGetenv(&f.env, func(k string) string {
		if k == roundlease.HolderPIDEnv {
			asked = true
			return "100"
		}
		return ""
	})
	f.now = f.now.Add(3 * time.Hour)
	out, err := f.env.Reconcile(bg, f.root, true)
	if err != nil {
		t.Fatal(err)
	}
	if !asked {
		t.Error("the transfer must read the holder through Env.Getenv")
	}
	if !hasKind(kinds(out.Repaired)["ben"], ItemTimeout) || !slices.Contains(f.forge.labels[12], "needs-human") {
		t.Fatalf("apply must park it: %+v warnings %v", out, out.Report.Warnings)
	}
}
