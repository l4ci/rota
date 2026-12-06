package round

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/l4ci/rota/internal/blockedby"
	"github.com/l4ci/rota/internal/jsonx"
	"github.com/l4ci/rota/internal/landing"
)

// setMergeHead fakes a merge in progress in the slot's worktree and returns the
// path to remove to end it.
func (f *moveFx) setMergeHead(t *testing.T, slot string) string {
	t.Helper()
	mergeHead := gitIn(t, f.wt(slot), "rev-parse", "--path-format=absolute", "--git-path", "MERGE_HEAD")
	if err := os.MkdirAll(filepath.Dir(mergeHead), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(mergeHead, []byte(gitIn(t, f.wt(slot), "rev-parse", "HEAD")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return mergeHead
}

// #4863: return and reclaim park the worktree too, so they refuse a merge in
// progress and a held gate with nothing pushed, released or killed.
func TestReturnAndReclaimRefuseAMergingWorktree(t *testing.T) {
	f := newMoveFx(t)
	branch := f.slot("ben").Branch()
	f.agents("ben")
	rawSlot(f.root, "ben", func(s *jsonx.Object) { s.Set("handle", "w1:ben") })
	mergeHead := f.setMergeHead(t, "ben")
	_, err := f.ret("ben", "stuck", nil)
	if blockedBy(t, err) != blockedby.MergeInProgress {
		t.Fatalf("return: %v, want %q", err, blockedby.MergeInProgress)
	}
	_, err = f.reclaim("ben", func(o *ReclaimOpts) { o.Force = true })
	if blockedBy(t, err) != blockedby.MergeInProgress {
		t.Fatalf("reclaim: %v, want %q", err, blockedby.MergeInProgress)
	}
	if len(f.killed) != 0 {
		t.Errorf("reclaim killed the session before refusing: %v", f.killed)
	}
	if f.remoteHas(t, branch) || f.be.claims["12"] != "ben@1" {
		t.Errorf("a refusal pushes and releases nothing: %v", f.be.claims)
	}
	if err := os.Remove(mergeHead); err != nil {
		t.Fatal(err)
	}
	if _, err := f.ret("ben", "done merging", nil); err != nil {
		t.Fatalf("return after the merge ended: %v", err)
	}
}

func TestReturnAndReclaimRefuseWhileAGateRuns(t *testing.T) {
	f := newMoveFx(t)
	branch := f.slot("ben").Branch()
	f.agents("ben")
	rawSlot(f.root, "ben", func(s *jsonx.Object) { s.Set("handle", "w1:ben") })
	holdLandLock(t, f.root, func() {
		if _, err := f.ret("ben", "stuck", nil); blockedBy(t, err) != landing.GateRunning {
			t.Errorf("return: %v, want %q", err, landing.GateRunning)
		}
		if _, err := f.reclaim("ben", func(o *ReclaimOpts) { o.Force = true }); blockedBy(t, err) != landing.GateRunning {
			t.Errorf("reclaim: %v, want %q", err, landing.GateRunning)
		}
	})
	if len(f.killed) != 0 || f.remoteHas(t, branch) || f.be.claims["12"] != "ben@1" {
		t.Errorf("a refusal changes nothing: killed %v claims %v", f.killed, f.be.claims)
	}
}

// A worker resolving a merge conflict is mid-work: moving its issue now would
// park the worktree under the merge (#2072). Transfer refuses, to the human
// and to a slot alike, until the merge is committed or aborted.
func TestTransferRefusesWhileTheSendersWorktreeIsMerging(t *testing.T) {
	f := newMoveFx(t)
	if _, err := f.assign("12", "ben"); err != nil {
		t.Fatal(err)
	}
	mergeHead := gitIn(t, f.wt("ben"), "rev-parse", "--path-format=absolute", "--git-path", "MERGE_HEAD")
	if err := os.MkdirAll(filepath.Dir(mergeHead), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(mergeHead, []byte(gitIn(t, f.wt("ben"), "rev-parse", "HEAD")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, to := range []string{HumanTarget, "dana"} {
		_, err := f.transfer("12", to, nil)
		if err == nil || blockedBy(t, err) != blockedby.MergeInProgress {
			t.Fatalf("transfer to %s while merging: %v, want blockedBy %q", to, err, blockedby.MergeInProgress)
		}
	}
	if err := os.Remove(mergeHead); err != nil {
		t.Fatal(err)
	}
	if _, err := f.transfer("12", HumanTarget, nil); err != nil {
		t.Fatalf("transfer after the merge ended: %v", err)
	}
}
