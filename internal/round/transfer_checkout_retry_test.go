package round

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/l4ci/rota/internal/blockedby"
)

func TestTransferQueuedPRRetryAfterCheckoutBeforeBind(t *testing.T) {
	f := newMoveFx(t)
	branch := f.queueBen(t)
	head := gitIn(t, f.wt("ben"), "rev-parse", "HEAD")
	// Lose the claim after checkout, leaving the receiver unbound.
	f.be.claimedBy = "other@1"
	if _, err := f.transfer("12", "dana", nil); err == nil || blockedBy(t, err) != blockedby.Claimed {
		t.Fatalf("first transfer must fail at the claim: %v", err)
	}
	if cur := gitIn(t, f.wt("dana"), "symbolic-ref", "--short", "HEAD"); cur != branch || f.slot("dana").Task() != "" {
		t.Fatalf("failure must leave the branch checked out but unbound: branch %q task %q", cur, f.slot("dana").Task())
	}
	f.be.claimedBy = ""
	res, err := f.transfer("12", "dana", nil)
	if err != nil {
		t.Fatalf("retry must finish the queued transfer: %v", err)
	}
	s := f.slot("dana")
	if !res.Dispatched || s.Task() != "12" || s.PR() != pr7 || s.Branch() != branch || s.ClaimID() != "dana@1" {
		t.Errorf("receiver did not adopt the queued PR: result %+v slot %+v", res, s.Raw())
	}
	if len(f.queued()) != 0 || f.be.claims["12"] != "dana@1" {
		t.Errorf("retry did not consume the queue and move the claim: queued %v claims %v", f.queued(), f.be.claims)
	}
	if got := gitIn(t, f.wt("dana"), "rev-parse", "HEAD"); got != head {
		t.Errorf("retry changed the queued work: got %s want %s", got, head)
	}
}

func TestTransferQueuedPRRetryRefusesUnrelatedWork(t *testing.T) {
	for _, kind := range []string{"another branch", "extra commit on queued branch", "dirty queued branch"} {
		t.Run(kind, func(t *testing.T) {
			f := newMoveFx(t)
			f.queueBen(t)
			f.be.claimedBy = "other@1"
			if _, err := f.transfer("12", "dana", nil); err == nil || blockedBy(t, err) != blockedby.Claimed {
				t.Fatalf("first transfer must fail at the claim: %v", err)
			}
			f.be.claimedBy = ""
			switch kind {
			case "another branch":
				gitIn(t, f.wt("dana"), "switch", "-q", "-c", "unrelated", "main")
				f.commit(t, "dana", "unrelated.txt")
			case "extra commit on queued branch":
				f.commit(t, "dana", "unrelated.txt")
			case "dirty queued branch":
				if err := os.WriteFile(filepath.Join(f.wt("dana"), "unrelated.txt"), []byte("unfinished"), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			beforeHead := gitIn(t, f.wt("dana"), "rev-parse", "HEAD")
			beforeStatus := gitIn(t, f.wt("dana"), "status", "--porcelain")
			beforeClaim := f.be.claims["12"]
			if _, err := f.transfer("12", "dana", nil); err == nil || blockedBy(t, err) != blockedby.SlotBusy {
				t.Fatalf("unrelated work must keep the receiver busy: %v", err)
			}
			if got := gitIn(t, f.wt("dana"), "rev-parse", "HEAD"); got != beforeHead {
				t.Errorf("refusal changed the receiver's commits: got %s want %s", got, beforeHead)
			}
			if got := gitIn(t, f.wt("dana"), "status", "--porcelain"); got != beforeStatus {
				t.Errorf("refusal changed the receiver's work: got %q want %q", got, beforeStatus)
			}
			if f.slot("dana").Task() != "" || len(f.queued()) != 1 || f.be.claims["12"] != beforeClaim {
				t.Errorf("refusal must leave the assignment and queued PR alone: slot %+v queued %v claims %v", f.slot("dana").Raw(), f.queued(), f.be.claims)
			}
		})
	}
}
