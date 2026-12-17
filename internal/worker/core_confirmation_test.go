package worker

import (
	"bytes"
	"context"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/l4ci/rota/internal/gittest"
	"github.com/l4ci/rota/internal/host"
	"github.com/l4ci/rota/internal/jsonx"
)

type confirmingHost struct {
	*fakeHost
	confirm func() error
}

func (h *confirmingHost) Capabilities() host.Capabilities {
	c := host.CapabilitiesOf(h)
	c.DeliveryReconciler = h
	return c
}

func (h *confirmingHost) ConfirmNotSubmitted(context.Context, string, string) error {
	return h.confirm()
}

func (h *confirmingHost) ReadPane(context.Context, string, string, int) (host.PaneRead, error) {
	return host.PaneRead{}, h.confirm()
}

func coreConfirmationFixture(t *testing.T, state string) (string, Env, *confirmingHost) {
	t.Helper()
	root := gittest.Project(t, `{"round":{"dispatch":"herdr-core"}}`)
	if err := Update(root, func(d *Doc) {
		s := NewSlot("w1", "worker/task", "", "main", "original-program")
		s.SetTask("T1")
		s.o.Set("attempt", "original-attempt")
		p := jsonx.NewObject()
		p.Set("request", "original-request")
		p.Set("payload", "original payload")
		p.Set("state", state)
		s.o.Set("coreDelivery", p)
		d.AppendSlot(s)
	}); err != nil {
		t.Fatal(err)
	}
	h := &confirmingHost{fakeHost: &fakeHost{name: host.HerdrCore}}
	return root, envWith(h), h
}

func TestCoreConfirmationReleasesRegistryDuringHostCall(t *testing.T) {
	for _, state := range []string{"unknown", "submitted"} {
		t.Run(state, func(t *testing.T) {
			root, e, h := coreConfirmationFixture(t, state)
			entered, release := make(chan struct{}), make(chan struct{})
			h.confirm = func() error {
				close(entered)
				<-release
				return nil
			}
			confirmed := make(chan error, 1)
			go func() {
				if state == "unknown" {
					confirmed <- e.ConfirmCoreNotSubmitted(bg, root, "w1")
				} else {
					confirmed <- e.ConfirmCoreDelivered(bg, root, "w1")
				}
			}()
			<-entered
			updated := make(chan error, 1)
			go func() { updated <- Update(root, func(d *Doc) { d.SetSession("other-writer") }) }()
			var updateErr error
			completed := false
			select {
			case updateErr = <-updated:
				completed = true
			case <-time.After(2 * time.Second):
			}
			close(release)
			confirmErr := <-confirmed
			if !completed {
				<-updated
				t.Fatal("registry Update blocked behind host I/O")
			}
			if updateErr != nil || confirmErr != nil {
				t.Fatalf("update=%v confirmation=%v", updateErr, confirmErr)
			}
			s := LoadRegistryTolerant(root).Slot("w1")
			p := corePending(s)
			if state == "unknown" {
				if jsonx.Str(p, "state") != "not-submitted" || !jsonx.Bool(p, "confirmedByHand") || !s.Unsent() {
					t.Fatalf("missing not-submitted confirmation: %v", s.Raw())
				}
			} else {
				audit, _ := s.o.Get("coreDeliveryConfirmed")
				confirmed, ok := audit.(*jsonx.Object)
				if p != nil || !ok || !jsonx.Bool(confirmed, "confirmedDeliveredByHand") {
					t.Fatalf("missing delivered audit: %v", s.Raw())
				}
			}
		})
	}
}

// A successful host check is only evidence for the snapshot it inspected.
func TestCoreConfirmationRejectsChangedEvidence(t *testing.T) {
	changes := []struct {
		name   string
		mutate func(*Doc)
		exit   int
	}{
		{"removed-slot", func(d *Doc) { d.SetSlots(nil) }, 3},
		{"external-slot", func(d *Doc) { d.Slot("w1").MarkExternal("T1", "") }, 4},
		{"missing-handle", func(d *Doc) { d.Slot("w1").SetHandle("") }, 4},
		{"replaced-program", func(d *Doc) { d.Slot("w1").SetHandle("new-program") }, 4},
		{"new-attempt", func(d *Doc) { d.Slot("w1").o.Set("attempt", "new-attempt") }, 4},
		{"new-assignment", func(d *Doc) { d.Slot("w1").SetTask("T2") }, 4},
		{"new-delivery", func(d *Doc) { corePending(d.Slot("w1")).Set("request", "new-request") }, 4},
		{"new-payload", func(d *Doc) { corePending(d.Slot("w1")).Set("payload", "new payload") }, 4},
		{"wrong-state", func(d *Doc) { corePending(d.Slot("w1")).Set("state", "prepared") }, 4},
	}
	for _, state := range []string{"unknown", "submitted"} {
		for _, change := range changes {
			t.Run(state+"/"+change.name, func(t *testing.T) {
				root, e, h := coreConfirmationFixture(t, state)
				var want []byte
				h.confirm = func() error {
					if err := Update(root, change.mutate); err != nil {
						return err
					}
					var err error
					want, err = os.ReadFile(RegistryPath(root))
					return err
				}
				err := confirmCoreForState(e, root, state)
				if exitOf(err) != change.exit {
					t.Fatalf("confirmation exit=%d, want %d: %v", exitOf(err), change.exit, err)
				}
				got, readErr := os.ReadFile(RegistryPath(root))
				if readErr != nil || len(want) == 0 || !bytes.Equal(got, want) {
					t.Fatalf("stale confirmation changed registry evidence: read=%v", readErr)
				}
			})
		}
	}
}

func TestCoreConfirmationRefusalsPreserveEvidence(t *testing.T) {
	for _, state := range []string{"unknown", "submitted"} {
		for _, reason := range []string{"unknown-slot", "external", "missing-handle", "missing-delivery", "empty-payload", "wrong-state", "host-refusal"} {
			t.Run(state+"/"+reason, func(t *testing.T) {
				root, e, h := coreConfirmationFixture(t, state)
				if err := Update(root, func(d *Doc) {
					s := d.Slot("w1")
					switch reason {
					case "unknown-slot":
						d.SetSlots(nil)
					case "external":
						s.MarkExternal("T1", "")
					case "missing-handle":
						s.SetHandle("")
					case "missing-delivery":
						s.ClearCoreDelivery()
					case "empty-payload":
						corePending(s).Set("payload", "")
					case "wrong-state":
						corePending(s).Set("state", "prepared")
					}
				}); err != nil {
					t.Fatal(err)
				}
				calls := 0
				h.confirm = func() error { calls++; return errors.New("unreadable original program") }
				want, err := os.ReadFile(RegistryPath(root))
				if err != nil {
					t.Fatal(err)
				}
				confirmErr := confirmCoreForState(e, root, state)
				wantExit, wantCalls := 4, 0
				if reason == "unknown-slot" {
					wantExit = 3
				}
				if reason == "host-refusal" {
					wantCalls = 1
				}
				if exitOf(confirmErr) != wantExit || calls != wantCalls {
					t.Fatalf("exit=%d host calls=%d, want %d/%d: %v", exitOf(confirmErr), calls, wantExit, wantCalls, confirmErr)
				}
				got, err := os.ReadFile(RegistryPath(root))
				if err != nil || !bytes.Equal(got, want) {
					t.Fatalf("refusal changed evidence: read=%v", err)
				}
			})
		}
	}
}

func TestCoreConfirmationRechecksRelayLog(t *testing.T) {
	for _, queued := range []bool{false, true} {
		t.Run(map[bool]string{false: "slot-log", true: "queued-pr-log"}[queued], func(t *testing.T) {
			root, e, h := coreConfirmationFixture(t, "unknown")
			if err := Update(root, func(d *Doc) {
				s := d.Slot("w1")
				p := corePending(s)
				p.Set("request", "relay:original-request")
				p.Set("payload", "<rota-relay n=\"2\" round=\"90\" from=\"orchestrator\">\noriginal relay")
				s.o.Set("relaySeq", 2)
				logs := []any{jsonx.Obj("summary", "earlier"), jsonx.Obj("summary", "uncertain")}
				if queued {
					p.Set("relayPR", "https://github.com/o/r/pull/1")
					d.QueuePR(QueuedPR{From: "w1", Issue: "T1", PR: "https://github.com/o/r/pull/1", Relays: logs})
				} else {
					s.o.Set("relays", logs)
				}
			}); err != nil {
				t.Fatal(err)
			}
			var want []byte
			h.confirm = func() error {
				if err := Update(root, func(d *Doc) {
					log := d.Slot("w1").o
					if queued {
						log = d.queuedByRef("https://github.com/o/r/pull/1")
					}
					// A correction keeps the log length and sequence valid.
					// Confirmation must still preserve the changed evidence.
					log.Set("relays", []any{jsonx.Obj("summary", "corrected"), jsonx.Obj("summary", "uncertain")})
				}); err != nil {
					return err
				}
				var err error
				want, err = os.ReadFile(RegistryPath(root))
				return err
			}
			if err := e.ConfirmCoreNotSubmitted(bg, root, "w1"); exitOf(err) != 4 {
				t.Fatalf("changed relay log confirmation=%v, want exit 4", err)
			}
			got, err := os.ReadFile(RegistryPath(root))
			if err != nil || len(want) == 0 || !bytes.Equal(got, want) {
				t.Fatalf("confirmation retracted changed relay log: read=%v", err)
			}
		})
	}
}

func confirmCoreForState(e Env, root, state string) error {
	if state == "unknown" {
		return e.ConfirmCoreNotSubmitted(bg, root, "w1")
	}
	return e.ConfirmCoreDelivered(bg, root, "w1")
}
