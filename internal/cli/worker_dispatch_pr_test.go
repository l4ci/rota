package cli

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/l4ci/rota/internal/gittest"
	"github.com/l4ci/rota/internal/proc"
	"github.com/l4ci/rota/internal/tracker"
	"github.com/l4ci/rota/internal/worker"
)

func explicitPRSlot(t *testing.T) (string, *Deps, *cliHost, string) {
	t.Helper()
	dir := workerProject(t, `{}`)
	var calls []string
	deps := workerForge(t, &calls)
	h := &cliHost{inSession: true}
	useHost(deps, h)
	gittest.Run(t, dir, "remote", "add", "origin", "https://github.com/o/r.git")
	if code, out, errs := rotaInWith(t, deps, dir, "worker", "pool", "init", "--slots", "1", "--base", "main"); code != 0 {
		t.Fatalf("pool: %d %s %s", code, out, errs)
	}
	if err := worker.Update(dir, func(d *worker.Doc) {
		s := d.Slot("w1")
		s.SetTask("8")
		s.SetHandle("rota:w1")
		d.QueuePR(worker.QueuedPR{From: "w1", Issue: "7", PR: "https://github.com/o/r/pull/7", Branch: "dana/7-x", Base: "main"})
	}); err != nil {
		t.Fatal(err)
	}
	brief := filepath.Join(t.TempDir(), "relay")
	if err := os.WriteFile(brief, []byte("use the cache"), 0600); err != nil {
		t.Fatal(err)
	}
	return dir, deps, h, brief
}

func TestWorkerDispatchExplicitPR(t *testing.T) {
	dir, deps, _, brief := explicitPRSlot(t)
	code, out, errs := rotaInWith(t, deps, dir, "worker", "dispatch", "w1", "--relay", "--pr", "7", "--body-file", brief)
	if code != 0 {
		t.Fatalf("explicit PR dispatch: %d %s %s", code, out, errs)
	}
	reg := worker.LoadRegistryTolerant(dir)
	if msg := worker.CheckApprovals("## Approvals\n- orchestrator relay round 1\n", reg.QueuedPR("7").Relays); msg != "" {
		t.Fatal(msg)
	}
	if len(reg.Slot("w1").Relays()) != 0 {
		t.Fatal("explicit PR relay attached to the current issue")
	}
	for _, flags := range [][]string{{"--pr", "7"}, {"--relay", "--pr", "0"}, {"--relay", "--pr", "-1"}, {"--relay", "--pr", "x"}, {"--confirm-not-submitted", "--pr", "7"}} {
		args := append([]string{"worker", "dispatch", "w1", "--body-file", brief}, flags...)
		if code, _, _ := rotaInWith(t, deps, dir, args...); code != 2 {
			t.Errorf("%v: exit %d, want 2", flags, code)
		}
	}
}

func TestWorkerDispatchExplicitPRRefusesBeforeSending(t *testing.T) {
	for _, state := range []string{"CLOSED", "MERGED", "unlisted"} {
		t.Run(state, func(t *testing.T) {
			dir, deps, h, brief := explicitPRSlot(t)
			deps.TrackerOptions = []tracker.Option{tracker.WithExec(func(context.Context, proc.Cmd) (proc.Result, error) {
				return proc.Result{Stdout: `{"state":"` + state + `"}`}, nil
			}, func(n string) (string, error) { return "/fake/" + n, nil })}
			pr := "7"
			if state == "unlisted" {
				pr = "9"
			}
			path := filepath.Join(dir, ".rota", "workers.json")
			before, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			code, out, errs := rotaInWith(t, deps, dir, "worker", "dispatch", "w1", "--relay", "--pr", pr, "--body-file", brief, "--round", "55")
			after, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			t.Logf("%s: exit=%d, host calls=%d, registry unchanged=%v", state, code, len(h.calls), bytes.Equal(before, after))
			if code != 4 || len(h.calls) != 0 || !bytes.Equal(before, after) {
				t.Fatalf("refused target: exit=%d %s %s", code, out, errs)
			}
		})
	}
}

func TestWorkerDispatchRelayInfersQueuedPR(t *testing.T) {
	dir, deps, h, brief := explicitPRSlot(t)
	if err := os.WriteFile(brief, []byte("REVIEW https://github.com/o/r/pull/7 (1 items): use the cache"), 0600); err != nil {
		t.Fatal(err)
	}
	code, out, errs := rotaInWith(t, deps, dir, "worker", "dispatch", "w1", "--relay", "--body-file", brief)
	if code != 0 {
		t.Fatalf("inferred PR dispatch: %d %s %s", code, out, errs)
	}
	reg := worker.LoadRegistryTolerant(dir)
	if n := len(reg.QueuedPR("7").Relays); n != 1 {
		t.Fatalf("queued PR relays = %d, want 1", n)
	}
	if n := len(reg.Slot("w1").Relays()); n != 0 {
		t.Fatalf("slot relays = %d, want 0: logged against the slot's issue", n)
	}
	_ = h
}

// On GitLab an MR is !7 and #7 is an issue with a number of its own, so only
// the first names the queued MR.
func TestWorkerDispatchRelayReadsGitLabMRReferences(t *testing.T) {
	for _, c := range []struct {
		body         string
		queued, slot int
	}{
		{"Approved for !7: drop the old flag", 1, 0},
		{"Approved for MR 7: drop the old flag", 1, 0},
		{"Approved for PR 7: drop the old flag", 1, 0},
		{"Approved for PR #7: drop the old flag", 1, 0},
		{"REVIEW https://gitlab.com/g/r/-/merge_requests/7 (1 items)", 1, 0},
		{"On #7: use the cache", 0, 1},
	} {
		t.Run(c.body, func(t *testing.T) {
			dir, deps, _, brief := explicitPRSlot(t)
			gittest.Run(t, dir, "remote", "set-url", "origin", "https://gitlab.com/g/r.git")
			deps.TrackerOptions = []tracker.Option{tracker.WithExec(func(context.Context, proc.Cmd) (proc.Result, error) {
				return proc.Result{Stdout: `{"source_branch":"dana/7-x","sha":"aaaa","state":"opened"}`}, nil
			}, func(n string) (string, error) { return "/fake/" + n, nil })}
			if err := worker.Update(dir, func(d *worker.Doc) {
				d.QueuePR(worker.QueuedPR{From: "w1", Issue: "7", PR: "https://gitlab.com/g/r/-/merge_requests/7", Branch: "dana/7-x", Base: "main"})
			}); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(brief, []byte(c.body), 0600); err != nil {
				t.Fatal(err)
			}
			code, out, errs := rotaInWith(t, deps, dir, "worker", "dispatch", "w1", "--relay", "--body-file", brief)
			if code != 0 {
				t.Fatalf("dispatch: %d %s %s", code, out, errs)
			}
			reg := worker.LoadRegistryTolerant(dir)
			if q, s := len(reg.QueuedPR("7").Relays), len(reg.Slot("w1").Relays()); q != c.queued || s != c.slot {
				t.Errorf("relays on MR 7 = %d, on the slot = %d; want %d, %d", q, s, c.queued, c.slot)
			}
		})
	}
}

func TestWorkerDispatchRelayRefusesAmbiguousQueuedPRs(t *testing.T) {
	dir, deps, h, brief := explicitPRSlot(t)
	if err := worker.Update(dir, func(d *worker.Doc) {
		d.QueuePR(worker.QueuedPR{From: "w1", Issue: "6", PR: "https://github.com/o/r/pull/6", Branch: "dana/6-x", Base: "main"})
	}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(brief, []byte("bounces on #6 and #7"), 0600); err != nil {
		t.Fatal(err)
	}
	code, out, errs := rotaInWith(t, deps, dir, "worker", "dispatch", "w1", "--relay", "--body-file", brief)
	if code != 4 || len(h.calls) != 0 || !strings.Contains(out+errs, "--pr") {
		t.Fatalf("ambiguous relay: exit=%d calls=%d %s %s", code, len(h.calls), out, errs)
	}
}

// An idle slot (no task, no PR of its own) with several queued PRs still logs a
// relay on the older queued PR its body names, not on the newest one.
func TestWorkerDispatchRelayInfersOlderQueuedPROnIdleSlot(t *testing.T) {
	dir, deps, _, brief := explicitPRSlot(t)
	if err := worker.Update(dir, func(d *worker.Doc) {
		d.Slot("w1").SetTask("")
		d.QueuePR(worker.QueuedPR{From: "w1", Issue: "9", PR: "https://github.com/o/r/pull/9", Branch: "dana/9-x", Base: "main"})
	}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(brief, []byte("REVIEW https://github.com/o/r/pull/7 (1 items): use the cache"), 0600); err != nil {
		t.Fatal(err)
	}
	code, out, errs := rotaInWith(t, deps, dir, "worker", "dispatch", "w1", "--relay", "--body-file", brief)
	if code != 0 {
		t.Fatalf("idle slot dispatch: %d %s %s", code, out, errs)
	}
	reg := worker.LoadRegistryTolerant(dir)
	if n := len(reg.QueuedPR("7").Relays); n != 1 {
		t.Fatalf("PR 7 relays = %d, want 1", n)
	}
	if n := len(reg.QueuedPR("9").Relays); n != 0 {
		t.Fatalf("PR 9 (newest) relays = %d, want 0", n)
	}
}

// A relay naming no queued PR still falls back to the newest queued record.
func TestWorkerDispatchRelayNoMatchFallsBackToNewestQueued(t *testing.T) {
	dir, deps, _, brief := explicitPRSlot(t)
	code, out, errs := rotaInWith(t, deps, dir, "worker", "dispatch", "w1", "--relay", "--body-file", brief)
	if code != 0 {
		t.Fatalf("no-match dispatch: %d %s %s", code, out, errs)
	}
	reg := worker.LoadRegistryTolerant(dir)
	if n := len(reg.Slot("w1").Relays()); n != 1 {
		t.Fatalf("slot relays = %d, want 1 (current issue)", n)
	}
}

func TestWorkerDispatchConfirmNotSubmittedIsAlone(t *testing.T) {
	for _, flag := range []string{"--body-file=b", "--task=7", "--relay=false", "--pr=7", "--round=1", "--review-through=x", "--boot-timeout=60", "--kind=claude", "--accept-codex-version", "--confirm-delivered=false"} {
		code, out, errs := rotaIn(t, t.TempDir(), "worker", "dispatch", "w1", "--confirm-not-submitted", flag)
		if code != 2 || !strings.Contains(out+errs, "--confirm-not-submitted must be used alone") {
			t.Errorf("%s: %d %s %s", flag, code, out, errs)
		}
	}
}

func TestWorkerDispatchConfirmDeliveredIsAlone(t *testing.T) {
	for _, flag := range []string{"--body-file=b", "--task=7", "--relay=false", "--pr=7", "--round=1", "--review-through=x", "--boot-timeout=60", "--kind=claude", "--accept-codex-version", "--confirm-not-submitted=false", "--confirm-not-submitted"} {
		code, out, errs := rotaIn(t, t.TempDir(), "worker", "dispatch", "w1", "--confirm-delivered", flag)
		if code != 2 || !strings.Contains(out+errs, "--confirm-delivered must be used alone") {
			t.Errorf("%s: %d %s %s", flag, code, out, errs)
		}
	}
}
