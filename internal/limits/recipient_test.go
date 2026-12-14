package limits

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

func changeRecipient(t *Target, change string) {
	switch change {
	case "issue":
		t.Issue = "9999"
	case "attempt":
		t.Attempt = "attempt-2"
	case "account":
		t.Account = "new-account"
	case "kind":
		t.Kind = "codex"
	case "handle":
		t.Handle = "new-handle"
	case "pane":
		t.Pane = "new-pane"
	case "idle":
		t.Issue = ""
	}
}

func TestRecipientStateDoesNotSuppressReplacement(t *testing.T) {
	for _, status := range []string{StatusWaiting, StatusFailed, StatusResumed} {
		for _, change := range []string{"same", "issue", "attempt", "account", "kind", "handle", "pane"} {
			t.Run(status+"/"+change, func(t *testing.T) {
				r := slotRig(t)
				r.set.Mode = ModeSleep
				r.build()
				r.step(true)
				old := r.only()
				old.Status, old.ResolvedAt, old.Cycles = status, Time(t0), r.set.MaxResumes
				if err := Save(r.root, old); err != nil {
					t.Fatal(err)
				}
				changeRecipient(&r.targets[1], change)
				r.now = t0.Add(time.Minute)
				r.build() // suppression must use persisted identity, not watcher memory
				r.step(true)
				entries := r.entries()
				if change == "same" {
					if len(entries) != 1 {
						t.Fatalf("matching recipient lost duplicate/quiet/cycle policy: %+v", entries)
					}
					if status == StatusResumed && (entries[0].Status != StatusFailed || r.w.Failed() != 1) {
						t.Fatalf("matching recipient lost resume cap: %+v", entries)
					}
					return
				}
				if len(entries) != 2 || entries[0] != old || entries[1].ID != "l2" ||
					entries[1].Status != StatusWaiting || entries[1].Cycles != 0 || r.w.Failed() != 0 {
					t.Fatalf("replacement inherited old state: %+v", entries)
				}
			})
		}
	}
}

func TestWorkerWaitResumesAfterRestartAndMargin(t *testing.T) {
	for _, sendFails := range []bool{false, true} {
		t.Run(map[bool]string{false: "success", true: "send failure"}[sendFails], func(t *testing.T) {
			r := slotRig(t)
			r.set.Mode = ModeSleep
			r.build()
			r.step(true)
			r.build()
			if sendFails {
				r.w.Send = func(context.Context, Target, string) error { return errors.New("send unavailable") }
			}
			r.now = t0.Add(2*time.Hour + 59*time.Second)
			r.step(false)
			if len(r.sent) != 0 || r.only().Status != StatusWaiting {
				t.Fatalf("acted before margin: %+v, %v", r.only(), r.sent)
			}
			r.now = r.now.Add(time.Second)
			r.step(false)
			e := r.only()
			if sendFails {
				if e.Status != StatusFailed || !strings.Contains(e.Note, "send unavailable") || len(r.notified) != 1 {
					t.Fatalf("lost send-failure reporting: %+v, %v", e, r.notified)
				}
			} else if len(r.sent) != 1 || e.Status != StatusResumed || e.Cycles != 1 || e.ResolvedAt != Time(r.now) {
				t.Fatalf("matching persisted recipient did not resume: %+v, %v", e, r.sent)
			}
		})
	}
}

func TestLegacyWorkerRowsRemainHistoryWithoutAuthorizingActions(t *testing.T) {
	for _, missing := range []string{"all", "issue", "attempt", "handle", "pane"} {
		t.Run(missing, func(t *testing.T) {
			r := slotRig(t)
			r.set.Mode = ModeSleep
			r.build()
			r.step(true)
			legacy := r.only()
			switch missing {
			case "all":
				legacy.Issue, legacy.Attempt, legacy.Handle, legacy.Pane = "", "", "", ""
			case "issue":
				legacy.Issue = ""
			case "attempt":
				legacy.Attempt = ""
			case "handle":
				legacy.Handle = ""
			case "pane":
				legacy.Pane = ""
			}
			if err := Save(r.root, legacy); err != nil {
				t.Fatal(err)
			}
			r.build()
			r.step(true)
			if entries := r.entries(); len(entries) != 2 || entries[0] != legacy {
				t.Fatalf("legacy row suppressed detection or was rewritten: %+v", entries)
			}
			if at := Cooling(r.entries(), "", t0)["a"]; at != t0.Add(2*time.Hour) {
				t.Fatalf("legacy cooling lost: %v", at)
			}
			r.now = t0.Add(3 * time.Hour)
			r.build()
			r.step(false)
			if entries := r.entries(); len(r.sent) != 1 || entries[0] != legacy || entries[1].Status != StatusResumed {
				t.Fatalf("legacy row authorized a resume: %+v, %v", entries, r.sent)
			}
		})
	}
}

func TestRetiredWaitUsesNormalPollInterval(t *testing.T) {
	r := slotRig(t)
	r.set.Mode = ModeSleep
	r.build()
	r.step(true)
	r.targets[1].Attempt = "replacement"
	r.panes["ben"] = ""
	r.now = t0.Add(3 * time.Hour)
	r.build()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var interval time.Duration
	r.w.After = func(d time.Duration) <-chan time.Time {
		interval = d
		cancel()
		return make(chan time.Time)
	}
	r.w.Run(ctx, nil)
	if interval != 5*time.Second || len(r.sent) != 0 {
		t.Fatalf("retired wait scheduled %v, sends %v", interval, r.sent)
	}
}
