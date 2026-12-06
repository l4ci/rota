package round

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/l4ci/rota/internal/blockedby"
)

// A transfer of a sender-held issue that failed after the check-out step
// finishes when the same command runs again (#4992).
func TestTransferSenderHeldRetryAfterCheckout(t *testing.T) {
	f := newMoveFx(t)
	branch := f.slot("ben").Branch()
	head := gitIn(t, f.wt("ben"), "rev-parse", "HEAD")
	f.be.claimedBy = "other@1"
	if _, err := f.transfer("12", "dana", nil); err == nil || blockedBy(t, err) != blockedby.Claimed {
		t.Fatalf("first transfer must fail at the claim: %v", err)
	}
	if cur := gitIn(t, f.wt("dana"), "symbolic-ref", "--short", "HEAD"); cur != branch {
		t.Fatalf("failure must leave the branch checked out in the receiver: %q", cur)
	}
	f.be.claimedBy = ""
	res, err := f.transfer("12", "dana", nil)
	if err != nil {
		t.Fatalf("retry must finish the transfer: %v", err)
	}
	s := f.slot("dana")
	if !res.Dispatched || s.Task() != "12" || s.Branch() != branch || f.be.claims["12"] != "dana@1" {
		t.Errorf("receiver did not take the issue: result %+v slot %+v claims %v", res, s.Raw(), f.be.claims)
	}
	if got := gitIn(t, f.wt("dana"), "rev-parse", "HEAD"); got != head {
		t.Errorf("retry changed the work: got %s want %s", got, head)
	}
}

// The guard still refuses a receiver that holds other work (AC-2).
func TestTransferSenderHeldRetryRefusesUnrelatedWork(t *testing.T) {
	for _, kind := range []string{"another branch", "dirty task branch"} {
		t.Run(kind, func(t *testing.T) {
			f := newMoveFx(t)
			f.be.claimedBy = "other@1"
			if _, err := f.transfer("12", "dana", nil); err == nil || blockedBy(t, err) != blockedby.Claimed {
				t.Fatalf("first transfer must fail at the claim: %v", err)
			}
			f.be.claimedBy = ""
			switch kind {
			case "another branch":
				gitIn(t, f.wt("dana"), "switch", "-q", "-c", "unrelated", "main")
				f.commit(t, "dana", "unrelated.txt")
			case "dirty task branch":
				if err := os.WriteFile(filepath.Join(f.wt("dana"), "unrelated.txt"), []byte("x"), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := f.transfer("12", "dana", nil); err == nil || blockedBy(t, err) != blockedby.SlotBusy {
				t.Fatalf("unrelated work must keep the receiver busy: %v", err)
			}
		})
	}
}
