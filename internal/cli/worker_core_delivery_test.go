package cli

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/l4ci/rota/internal/gittest"
	"github.com/l4ci/rota/internal/harness"
	"github.com/l4ci/rota/internal/host"
	"github.com/l4ci/rota/internal/jsonx"
	"github.com/l4ci/rota/internal/testutil/coretest"
	"github.com/l4ci/rota/internal/worker"
)

func TestWorkerDispatchConfirmNotSubmitted(t *testing.T) {
	for _, tc := range []struct {
		name             string
		queued, explicit bool
	}{
		{"held-issue", false, false}, {"queued-pr", true, false}, {"explicit-pr-after-reassignment", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			queued := tc.queued
			dir := workerProject(t, `{"round":{"dispatch":"herdr-core"}}`)
			deps := testDeps()
			if tc.explicit {
				var forgeCalls []string
				deps = workerForge(t, &forgeCalls)
				gittest.Run(t, dir, "remote", "add", "origin", "https://github.com/o/r.git")
			}
			pinNow(deps, "2026-11-05T12:34:56Z")
			peer, h := coretest.New(t, "claude-code")
			useHost(deps, h)
			deps.Getenv = func(string) string { return "" }
			if code, out, errs := rotaInWith(t, deps, dir, "worker", "pool", "init", "--slots", "1", "--base", "main"); code != 0 {
				t.Fatalf("pool: %d %s %s", code, out, errs)
			}
			handle, err := h.Spawn(context.Background(), host.SpawnOpts{Slot: "w1", Cwd: filepath.Join(dir, ".worktrees", "w1"), Launch: "claude", BootTimeout: 1})
			if err != nil {
				t.Fatal(err)
			}
			prior := jsonx.NewObject()
			prior.Set("summary", "prior delivered relay")
			if err := worker.Update(dir, func(d *worker.Doc) {
				s := d.Slot("w1")
				s.Dispatch(handle, "T1", harness.Claude, "2026-11-05T00:00:00Z")
				if queued {
					if tc.explicit {
						s.SetTask("T2")
					} else {
						s.SetTask("")
					}
					d.QueuePR(worker.QueuedPR{From: "w1", Issue: "T1", PR: "https://github.com/o/r/pull/1", Relays: []any{prior}})
				} else {
					s.AppendRelay(prior)
				}
			}); err != nil {
				t.Fatal(err)
			}
			brief := filepath.Join(t.TempDir(), "relay")
			if err := os.WriteFile(brief, []byte("one recoverable relay"), 0600); err != nil {
				t.Fatal(err)
			}
			send := []string{"worker", "dispatch", "w1", "--relay", "--body-file", brief, "--json"}
			if tc.explicit {
				send = append(send, "--pr", "1")
			}
			peer.Mode("uncertain")
			if code, _, _ := rotaInWith(t, deps, dir, send...); code != 5 {
				t.Fatalf("uncertain relay exit=%d, want 5", code)
			}
			peer.Mode("")
			if code, _, _ := rotaInWith(t, deps, dir, send...); code != 5 {
				t.Fatalf("unconfirmed retry exit=%d, want 5", code)
			}
			if code, _, _ := rotaInWith(t, deps, dir, "worker", "dispatch", "w1", "--confirm-not-submitted", "--body-file", brief); code != 2 {
				t.Fatalf("confirmation combined with send exit=%d, want 2", code)
			}
			for _, mode := range []string{"replaced", "unreadable"} {
				peer.Mode(mode)
				if code, _, _ := rotaInWith(t, deps, dir, "worker", "dispatch", "w1", "--confirm-not-submitted"); code != 4 {
					t.Fatalf("%s delivery confirmation exit=%d, want 4", mode, code)
				}
			}
			failedRecord, _ := worker.LoadRegistryTolerant(dir).Slot("w1").Raw().Get("coreDelivery")
			if p := failedRecord.(*jsonx.Object); jsonx.Bool(p, "confirmedByHand") || jsonx.Str(p, "confirmedAt") != "" {
				t.Fatalf("refused confirmation wrote a manual audit: %v", p)
			}
			peer.Mode("")
			code, out, errs := rotaInWith(t, deps, dir, "worker", "dispatch", "w1", "--confirm-not-submitted", "--json")
			if code != 0 {
				t.Fatalf("confirmation: exit=%d %s %s", code, out, errs)
			}
			if d := data(t, out); d["delivery"] != "not-submitted" || d["changed"] != true {
				t.Fatalf("confirmation data=%v", d)
			}
			runs, sends, _ := peer.Counts()
			if runs != 1 || sends != 1 {
				t.Fatalf("confirmation sent input: runs=%d sends=%d", runs, sends)
			}
			reg := worker.LoadRegistryTolerant(dir)
			s := reg.Slot("w1")
			logs := s.Relays()
			if queued {
				logs = reg.QueuedFrom("w1").Relays
			}
			pending, _ := s.Raw().Get("coreDelivery")
			confirmation := pending.(*jsonx.Object)
			if !jsonx.Bool(confirmation, "confirmedByHand") || jsonx.Str(confirmation, "confirmedAt") != "2026-11-05T12:34:56Z" {
				t.Fatalf("manual confirmation audit missing: %v", confirmation)
			}
			if s.Handle() != handle || len(logs) != 1 || s.RelayPending() != 0 {
				t.Fatalf("reconciliation changed ownership or retained false provenance: %+v logs=%v", s.Raw(), logs)
			}
			if code, out, errs := rotaInWith(t, deps, dir, send...); code != 0 {
				t.Fatalf("retry: %d %s %s", code, out, errs)
			}
			pending, _ = worker.LoadRegistryTolerant(dir).Slot("w1").Raw().Get("coreDelivery")
			confirmation = pending.(*jsonx.Object)
			if !jsonx.Bool(confirmation, "confirmedByHand") || jsonx.Str(confirmation, "confirmedAt") != "2026-11-05T12:34:56Z" {
				t.Fatalf("retry erased manual confirmation audit: %v", confirmation)
			}
			sent := peer.Sent()
			if len(sent) != 2 || sent[0] != sent[1] || !strings.Contains(sent[1], `n="2"`) {
				t.Fatalf("retry changed original relay identity: %v", sent)
			}
			// Positive delivery evidence cannot be dismissed by the confirmation flag.
			if code, _, _ := rotaInWith(t, deps, dir, "worker", "dispatch", "w1", "--confirm-not-submitted"); code != 4 {
				t.Fatalf("picked-up delivery was cleared: exit=%d", code)
			}
		})
	}
}

// Claude can consume an injected relay within the running turn. Its echo may
// leave the capture before another dispatch, leaving only submitted evidence.
func TestWorkerDispatchConfirmDeliveredBusyRelay(t *testing.T) {
	dir := workerProject(t, `{"round":{"dispatch":"herdr-core"}}`)
	deps := testDeps()
	pinNow(deps, "2026-12-14T12:34:56Z")
	peer, h := coretest.New(t, "claude-code")
	useHost(deps, h)
	deps.Getenv = func(string) string { return "" }
	if code, out, errs := rotaInWith(t, deps, dir, "worker", "pool", "init", "--slots", "1", "--base", "main"); code != 0 {
		t.Fatalf("pool: %d %s %s", code, out, errs)
	}
	handle, err := h.Spawn(context.Background(), host.SpawnOpts{Slot: "w1", Cwd: filepath.Join(dir, ".worktrees", "w1"), Launch: "claude", BootTimeout: 1})
	if err != nil {
		t.Fatal(err)
	}
	if err := worker.Update(dir, func(d *worker.Doc) {
		d.Slot("w1").Dispatch(handle, "T1", harness.Claude, "2026-12-14T00:00:00Z")
	}); err != nil {
		t.Fatal(err)
	}
	brief := filepath.Join(t.TempDir(), "relay")
	if err := os.WriteFile(brief, []byte("inspect the reported bug"), 0600); err != nil {
		t.Fatal(err)
	}
	send := []string{"worker", "dispatch", "w1", "--relay", "--body-file", brief, "--json"}
	peer.Busy()
	peer.Mode("submitted")
	code, out, errs := rotaInWith(t, deps, dir, send...)
	if code != 0 || data(t, out)["delivery"] != "submitted" {
		t.Fatalf("busy relay: %d %s %s; want submitted", code, out, errs)
	}
	// The worker has acted on the message, but its exact echo is outside the
	// bounded capture. No extra turn boundary, done event or push proves it.
	peer.Capture("● Inspected the reported bug; preparing a fix.\n❯ \n", "\x18\x1b[H\x1b[2J❯ \x1b[?9001l", 100, 30)
	next := filepath.Join(t.TempDir(), "next")
	if err := os.WriteFile(next, []byte("include the reproducer in the PR"), 0600); err != nil {
		t.Fatal(err)
	}
	later := []string{"worker", "dispatch", "w1", "--relay", "--body-file", next, "--json"}
	code, out, errs = rotaInWith(t, deps, dir, later...)
	if code != 5 || !strings.Contains(out+errs, "--confirm-delivered") || strings.Contains(out+errs, "--confirm-not-submitted") {
		t.Fatalf("submitted refusal must name the screen-confirmed delivery remedy: %d %s %s", code, out, errs)
	}
	code, out, errs = rotaInWith(t, deps, dir, "worker", "dispatch", "w1", "--confirm-not-submitted")
	if code != 4 || !strings.Contains(out+errs, "--confirm-delivered") || !strings.Contains(out+errs, "state: submitted") {
		t.Fatalf("non-submission refusal must name delivered confirmation: %d %s %s", code, out, errs)
	}
	// The delivered assertion has a deliberately narrower scope than the
	// unknown-delivery recovery flag: only an accepted submission qualifies.
	for _, state := range []string{"prepared", "unknown", "not-submitted", "queued", "picked-up"} {
		if err := worker.Update(dir, func(d *worker.Doc) {
			p, _ := d.Slot("w1").Raw().Get("coreDelivery")
			p.(*jsonx.Object).Set("state", state)
		}); err != nil {
			t.Fatal(err)
		}
		if code, _, _ := rotaInWith(t, deps, dir, "worker", "dispatch", "w1", "--confirm-delivered"); code != 4 {
			t.Fatalf("%s confirmation exit=%d, want 4", state, code)
		}
		slot := worker.LoadRegistryTolerant(dir).Slot("w1")
		if _, audited := slot.Raw().Get("coreDeliveryConfirmed"); audited || slot.CoreDeliveryState() != state {
			t.Fatalf("refusal changed %s evidence: %v", state, slot.Raw())
		}
	}
	if err := worker.Update(dir, func(d *worker.Doc) {
		p, _ := d.Slot("w1").Raw().Get("coreDelivery")
		p.(*jsonx.Object).Set("state", "submitted")
	}); err != nil {
		t.Fatal(err)
	}
	for _, mode := range []string{"replaced", "unreadable"} {
		peer.Mode(mode)
		if code, _, _ := rotaInWith(t, deps, dir, "worker", "dispatch", "w1", "--confirm-delivered"); code != 4 {
			t.Fatalf("%s confirmation exit=%d, want 4", mode, code)
		}
	}
	peer.Mode("")
	code, out, errs = rotaInWith(t, deps, dir, "worker", "dispatch", "w1", "--confirm-delivered", "--json")
	if code != 0 || data(t, out)["delivery"] != "picked-up" {
		t.Fatalf("confirm delivered: %d %s %s", code, out, errs)
	}
	slot := worker.LoadRegistryTolerant(dir).Slot("w1")
	if _, pending := slot.Raw().Get("coreDelivery"); pending {
		t.Fatal("confirmation left the pending delivery behind")
	}
	confirmed, _ := slot.Raw().Get("coreDeliveryConfirmed")
	audit := confirmed.(*jsonx.Object)
	if slot.Handle() != handle || len(slot.Relays()) != 1 || slot.RelaySeq() != 1 || !strings.Contains(jsonx.Str(audit, "payload"), "inspect the reported bug") || !strings.HasPrefix(jsonx.Str(audit, "request"), "relay:") || !jsonx.Bool(audit, "confirmedDeliveredByHand") || jsonx.Str(audit, "confirmedAt") != "2026-12-14T12:34:56Z" {
		t.Fatalf("confirmation lost ownership, provenance or audit: %v", slot.Raw())
	}
	if _, sends, _ := peer.Counts(); sends != 1 {
		t.Fatalf("confirmation sent input: %d sends", sends)
	}
	if code, out, errs := rotaInWith(t, deps, dir, later...); code != 0 {
		t.Fatalf("next relay: %d %s %s", code, out, errs)
	}
	if runs, sends, _ := peer.Counts(); runs != 1 || sends != 2 {
		t.Fatalf("recovery runs=%d sends=%d, want 1 and 2", runs, sends)
	}
	slot = worker.LoadRegistryTolerant(dir).Slot("w1")
	if len(slot.Relays()) != 2 || slot.RelaySeq() != 2 {
		t.Fatalf("next relay lost sequence: %v", slot.Raw())
	}
	confirmed, _ = slot.Raw().Get("coreDeliveryConfirmed")
	if jsonx.Str(confirmed.(*jsonx.Object), "request") != jsonx.Str(audit, "request") {
		t.Fatal("next relay erased confirmation provenance")
	}
	if code, _, _ := rotaInWith(t, deps, dir, "worker", "dispatch", "absent", "--confirm-delivered"); code != 3 {
		t.Fatalf("missing slot confirmation exit=%d, want 3", code)
	}
}

// Unknown delivery must stay distinguishable from a definite send failure in
// both the JSON envelope and the operator's recovery instructions.
func TestWorkerDispatchUnknownCodexDelivery(t *testing.T) {
	for name, sendErr := range map[string]error{
		"unknown":            host.ErrDeliveryUnknown,
		"possibly submitted": errors.Join(host.ErrDeliveryUnknown, host.ErrMaybeSubmitted),
	} {
		t.Run(name, func(t *testing.T) {
			deps := testDeps()
			dir := workerProject(t, `{"round":{"dispatch":"herdr-core"}}`)
			rotaInWith(t, deps, dir, "worker", "pool", "init", "--slots", "1", "--base", "main")
			h := &unknownDeliveryCoreHost{cliHost: &cliHost{inSession: true, core: true, sendErr: sendErr}}
			useCodex(deps, h, "codex-cli 0.200.0", true)
			brief := bodyFile(t, "work once")
			args := []string{"worker", "dispatch", "w1", "--body-file", brief, "--task", "T1", "--kind", "codex"}
			code, out, stderr := rotaInWith(t, deps, dir, append(args, "--json")...)
			if code != ExitUnavailable {
				t.Errorf("unknown delivery exit = %d, want unavailable: %s %s", code, out, stderr)
			}
			if d := data(t, out); d["delivery"] != "unknown" || d["slot"] != "w1" || d["handle"] != "rota:w1" || d["address"] != "rota:w1" {
				t.Errorf("unknown delivery data lost: %v", d)
			}
			errData, _ := envelope(t, out)["error"].(map[string]any)
			hint, _ := errData["hint"].(string)
			if !strings.Contains(hint, "herdr-core read rota:w1") || !strings.Contains(hint, "Retrying the identical dispatch is safe") || !strings.Contains(hint, "Do not paste the brief by hand.") || strings.Contains(out, "never picked up") {
				t.Errorf("missing uncertainty/recovery hint: %s", out)
			}
			// Human output on an identical retry must keep the same guidance.
			code, out, stderr = rotaInWith(t, deps, dir, args...)
			if code != ExitUnavailable || !strings.Contains(stderr, "herdr-core read rota:w1") || !strings.Contains(stderr, "cannot confirm whether the worker received") || !strings.Contains(stderr, "Do not paste the brief by hand.") || strings.Contains(stderr, "never picked up") {
				t.Errorf("human retry: exit %d, stdout %s, stderr %s", code, out, stderr)
			}
		})
	}
}

type unknownDeliveryCoreHost struct{ *cliHost }

func (*unknownDeliveryCoreHost) Kind() host.Kind { return host.HerdrCore }
func (h *unknownDeliveryCoreHost) Capabilities() host.Capabilities {
	c := host.CapabilitiesOf(h)
	c.DeliveryReconciler = cliReceipts{}
	return c
}
