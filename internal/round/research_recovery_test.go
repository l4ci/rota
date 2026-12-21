package round

import (
	"errors"
	"testing"

	"github.com/l4ci/rota/internal/backlog"
	"github.com/l4ci/rota/internal/blockedby"
	"github.com/l4ci/rota/internal/marker"
	"github.com/l4ci/rota/internal/tracker"
	"github.com/l4ci/rota/internal/worker"
)

func TestTransferResearchFindingBoundaryWithoutClaimReader(t *testing.T) {
	f := newMoveFx(t)
	f.researchDone(t, true, false)
	be := struct{ Board }{f.be}
	// Preserve the receiver binding when delivery fails, then resume after its finding.
	f.host.sendErr = errors.New("delivery interrupted")
	if _, err := f.env.Transfer(bg, f.root, be, TransferOpts{Issue: "12", To: "dana"}); err == nil {
		t.Fatal("expected dispatch failure")
	}
	slot := f.slot("dana")
	start, ok := slot.FindingStart()
	if !ok {
		t.Fatal("transfer did not persist finding boundary")
	}
	if found, err := findingForSlot(be, "12", slot); err != nil || found {
		t.Fatalf("stale finding accepted: %v %v", found, err)
	}
	if _, err := be.AddComment("12", "finding", "fresh receiver answer"); err != nil {
		t.Fatal(err)
	}
	f.host.sendErr = nil
	if _, err := f.env.Transfer(bg, f.root, be, TransferOpts{Issue: "12", To: "dana"}); err != nil {
		t.Fatal(err)
	}
	slot = f.slot("dana")
	if n, ok := slot.FindingStart(); !ok || n != start {
		t.Fatalf("retry changed boundary: %v %v, want %d", n, ok, start)
	}
	if found, err := findingForSlot(be, "12", slot); err != nil || !found {
		t.Fatalf("fresh finding lost: %v %v", found, err)
	}
	if err := editSlot(f.root, "dana", func(s *worker.Slot) error { return s.MarkState("done", "") }); err != nil {
		t.Fatal(err)
	}
	if _, err := f.env.Accept(bg, f.root, be, AcceptInput{ID: "12", Gist: "receiver answer"}); err != nil {
		t.Fatal(err)
	}
}

type researchResetFailure struct {
	*backlog.Issues
	fail      bool
	statusErr error
}

func (b *researchResetFailure) Status(id string) (*backlog.Status, error) {
	if b.statusErr != nil {
		return nil, b.statusErr
	}
	return b.Issues.Status(id)
}

func (b *researchResetFailure) SetState(id, state string) (bool, error) {
	if b.fail && state == "none" {
		return false, errors.New("state reset interrupted")
	}
	return b.Issues.SetState(id, state)
}

func TestAcceptResearchRetryAfterClaimRelease(t *testing.T) {
	for _, holder := range []string{"", "dana@1", "ben@1"} {
		t.Run("holder="+holder, func(t *testing.T) {
			f := newMoveFx(t)
			issues, remote := researchAcceptanceBoard(t, f)
			be := &researchResetFailure{Issues: issues, fail: true}
			in := AcceptInput{ID: "12", Gist: "Use X"}
			if _, err := f.env.Accept(bg, f.root, be, in); err == nil {
				t.Fatal("expected interrupted reset")
			}
			st, err := be.Status("12")
			if err != nil || len(openClaimsOf(st)) != 0 || remote.Issues[0].State != "closed" || f.slot("ben").HeldID() != "12" {
				t.Fatalf("interrupted close: status=%+v err=%v", st, err)
			}
			if holder != "" {
				// Simulate a later assignment even when it reused the same claim id.
				if _, err := remote.AddComment(bg, tracker.NumKey(12), marker.Claim(holder)); err != nil {
					t.Fatal(err)
				}
			}
			count := len(remote.Issues[0].Comments)
			be.fail = false
			res, err := f.env.Accept(bg, f.root, be, in)
			if holder == "" {
				if err != nil || !res.Changed || f.slot("ben").HeldID() != "" {
					t.Fatalf("retry: %+v %v", res, err)
				}
			} else {
				want := blockedby.Claimed
				if holder == "ben@1" {
					want = blockedby.FindingMissing
				}
				if err == nil || blockedBy(t, err) != want || f.slot("ben").HeldID() != "12" {
					t.Fatalf("unsafe retry: %+v %v", res, err)
				}
				if len(remote.Issues[0].Comments) != count {
					t.Fatal("unsafe retry changed comments")
				}
				st, err := be.Status("12")
				if err != nil || st.Claim != holder {
					t.Fatalf("retry affected new holder: %+v %v", st, err)
				}
			}
		})
	}
}

func TestAcceptResearchRetryRequiresClosedItemAndReadableClaims(t *testing.T) {
	for _, tc := range []string{"reopened", "unreadable"} {
		t.Run(tc, func(t *testing.T) {
			f := newMoveFx(t)
			issues, remote := researchAcceptanceBoard(t, f)
			be := &researchResetFailure{Issues: issues, fail: true}
			in := AcceptInput{ID: "12", Gist: "Use X"}
			if _, err := f.env.Accept(bg, f.root, be, in); err == nil {
				t.Fatal("expected interrupted reset")
			}
			be.fail = false
			if tc == "reopened" {
				remote.Issues[0].State = "open"
			} else {
				be.statusErr = errors.New("claims unavailable")
			}
			comments := len(remote.Issues[0].Comments)
			if _, err := f.env.Accept(bg, f.root, be, in); err == nil {
				t.Fatal("unsafe retry succeeded")
			} else if tc == "reopened" && blockedBy(t, err) != blockedby.FindingMissing {
				t.Fatalf("reopened item: %v", err)
			} else if tc == "unreadable" && !errors.Is(err, be.statusErr) {
				t.Fatalf("claims read failure lost: %v", err)
			}
			if len(remote.Issues[0].Comments) != comments || f.slot("ben").HeldID() != "12" {
				t.Fatal("unsafe retry changed item or slot")
			}
		})
	}
}
