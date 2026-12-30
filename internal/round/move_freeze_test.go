package round

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/l4ci/rota/internal/blockedby"
	"github.com/l4ci/rota/internal/tracker"
	"github.com/l4ci/rota/internal/worker"
)

const roundFreeze = `{"active":true,"base":"main","sha":"0123456789012345678901234567890123456789","repairIssue":"13"}`

func writeRoundFreeze(t *testing.T, root, body string) {
	t.Helper()
	p := filepath.Join(root, ".git", "rota", "freeze.json")
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestTransferFreezeRefusesBeforeMoving(t *testing.T) {
	f := newMoveFx(t)
	writeRoundFreeze(t, f.root, roundFreeze)
	before := f.slot("ben").ClaimID()
	comments := len(f.be.comments["12"])
	senderBranch := gitIn(t, f.wt("ben"), "branch", "--show-current")
	receiverBranch := gitIn(t, f.wt("dana"), "branch", "--show-current")
	f.host.sents = nil
	res, err := f.transfer("12", "dana", nil)
	if err == nil {
		t.Fatalf("frozen round transferred unrelated work: %+v", res)
	}
	if got := blockedBy(t, err); got != blockedby.Freeze {
		t.Fatalf("blockedBy = %q, want freeze", got)
	}
	if res.Changed || f.slot("ben").HeldID() != "12" || f.slot("ben").ClaimID() != before || f.slot("dana").HeldID() != "" || len(f.host.sents) != 0 {
		t.Fatalf("refusal moved work: %+v", res)
	}
	if f.be.claims["12"] != before || len(f.be.comments["12"]) != comments || len(f.killed) != 0 {
		t.Fatalf("refusal changed claims, comments or sessions: %+v", res)
	}
	if gitIn(t, f.wt("ben"), "branch", "--show-current") != senderBranch || gitIn(t, f.wt("dana"), "branch", "--show-current") != receiverBranch {
		t.Fatal("refusal switched a worktree branch")
	}
}

func TestTransferFreezePolicy(t *testing.T) {
	for _, tc := range []struct {
		name, body, to string
		bundle, refuse bool
	}{
		{"repair issue", strings.Replace(roundFreeze, `"13"`, `"12"`, 1), "dana", false, false},
		{"repair PR", strings.Replace(roundFreeze, `"repairIssue":"13"`, `"repairPR":"7"`, 1), "dana", false, false},
		{"unreadable", `{not json`, "dana", false, true},
		{"unrelated bundle member", strings.Replace(roundFreeze, `"13"`, `"12"`, 1), "dana", true, true},
		{"human handoff", roundFreeze, HumanTarget, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newMoveFx(t)
			f.finish(t, "ben", pr7)
			if tc.bundle {
				f.bundled(t, "15")
			}
			writeRoundFreeze(t, f.root, tc.body)
			res, err := f.transfer("12", tc.to, nil)
			if tc.refuse {
				if err == nil || blockedBy(t, err) != blockedby.Freeze || res.Changed || f.slot("ben").HeldID() != "12" || f.slot("dana").HeldID() != "" {
					t.Fatalf("freeze must refuse without moving: %+v %v", res, err)
				}
				return
			}
			if err != nil || !res.Changed || f.slot("ben").HeldID() != "" {
				t.Fatalf("admitted transfer must move: %+v %v", res, err)
			}
			if tc.to == HumanTarget {
				if res.Dispatched || f.be.claims["12"] != "" {
					t.Fatalf("human handoff dispatched or retained a claim: %+v", res)
				}
			} else if !res.Dispatched || f.slot("dana").HeldID() != "12" || f.be.claims["12"] != "dana@1" {
				t.Fatalf("repair was not dispatched: %+v", res)
			}
		})
	}
}

func TestContinueFreezeKeepsQueuedWork(t *testing.T) {
	for _, failedGate := range []bool{false, true} {
		name := "review"
		if failedGate {
			name = "failed gate"
		}
		t.Run(name, func(t *testing.T) {
			f, fg := followFx(t)
			fg.notes = []tracker.Comment{{ID: "6", Author: "alice", Body: "handle the empty case", CreatedAt: f.later(time.Hour)}}
			list, _, _, err := f.env.FollowUps(bg, f.root, fg)
			if err != nil || len(list) != 1 {
				t.Fatalf("follow-ups: %+v %v", list, err)
			}
			seen := f.queued()[0].ReviewSeen
			writeRoundFreeze(t, f.root, roundFreeze)
			f.host.sents = nil
			var res Transferred
			if failedGate {
				res, err = f.env.ContinueFailed(bg, f.root, f.be, ContinueFailedOpts{PR: pr7, Why: "stale", To: "dana"})
			} else {
				res, err = f.env.Continue(bg, f.root, f.be, ContinueOpts{FollowUp: list[0], To: "dana", MaxBounces: 3})
			}
			if err == nil || blockedBy(t, err) != blockedby.Freeze || res.Changed {
				t.Fatalf("frozen continuation: %+v %v", res, err)
			}
			q := f.queued()
			if len(q) != 1 || q[0].PR != pr7 || q[0].ReviewSeen != seen || f.slot("dana").HeldID() != "" || len(f.host.sents) != 0 {
				t.Fatalf("frozen continuation changed queue or receiver: %+v", q)
			}
			if n := worker.LoadRegistryTolerant(f.root).Bounces("12"); n != 0 {
				t.Fatalf("freeze refusal counted %d bounces", n)
			}
		})
	}
}

func TestAdoptFreezeRegistersExistingWork(t *testing.T) {
	root, e, be := adoptFixture(t)
	writeRoundFreeze(t, root, roundFreeze)
	res, err := e.Adopt(bg, root, be, AdoptOpts{Ref: "codex/12-thing", Issue: "12"})
	if err != nil {
		t.Fatal(err)
	}
	s := worker.LoadRegistryTolerant(root).Slot(res.Slot)
	if s == nil || !s.IsExternal() || s.HeldID() != "12" || s.Handle() != "" {
		t.Fatalf("adoption must register existing hostless work: %+v", res)
	}
}
