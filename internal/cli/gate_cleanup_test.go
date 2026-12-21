package cli

import (
	"context"
	"github.com/l4ci/rota/internal/jsonx"
	"github.com/l4ci/rota/internal/rotatree"
	"github.com/l4ci/rota/internal/roundlease"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	gateaudit "github.com/l4ci/rota/internal/gate"
	"github.com/l4ci/rota/internal/git"
	"github.com/l4ci/rota/internal/host"
	"github.com/l4ci/rota/internal/postgate"
	"github.com/l4ci/rota/internal/reap"
	"github.com/l4ci/rota/internal/round"
	"github.com/l4ci/rota/internal/worker"
)

func TestLandedCleanupAuditAndManualOutput(t *testing.T) {
	root := workerProject(t, `{}`)
	d := testDeps()
	d.ReapEnv = func(context.Context, string) (round.Env, reap.HostOps) {
		e := (round.Env{Git: git.Exec, Base: "feat/x"}).WithWorkerEnv(worker.Env{Config: worker.NoConfig})
		e.Snapshot = func(context.Context) ([]host.Agent, error) { return nil, nil }
		return e, nil
	}
	c := &Ctx{Deps: d, Stderr: io.Discard, ctx: context.Background()}
	// A missing topic is held rather than removed. The same lines feed manual
	// warnings and roundtick's warning transport, with a matching audit entry.
	req := postgate.CleanupRequest{Round: 1, Issue: "12", PR: "20", Branch: "missing-topic", Head: "head", LocalHead: "head", Base: "feat/x", MergeCommit: "merge"}
	out := applyLandedCleanup(c)(context.Background(), root, req)
	if len(out.Holds) != 1 || len(out.Removed) != 0 {
		t.Fatalf("result %+v", out)
	}
	records, err := gateaudit.ReadAudit(root)
	if err != nil || len(records) != 1 {
		t.Fatalf("audit %+v %v", records, err)
	}
	r := records[0]
	if r.Verb != "landed-cleanup" || r.Target != req.Branch || !strings.Contains(r.Note, "removed=0 bytes=0") || !strings.Contains(r.Note, out.Lines()[0]) {
		t.Fatalf("audit %+v result %+v", r, out)
	}
}

func TestLandedCleanupCaptureQueuedOriginalAttempt(t *testing.T) {
	for _, mode := range []string{"original", "stale round", "missing attempt"} {
		t.Run(mode, func(t *testing.T) {
			root, cd := t.TempDir(), t.TempDir()
			q := worker.QueuedPR{Round: 7, From: "ben", Attempt: "first", Issue: "12", Branch: "ben/12", PR: "https://github.com/acme/repo/pull/20"}
			if mode == "stale round" {
				q.Round = 6
			}
			if mode == "missing attempt" {
				q.Attempt = ""
			}
			if err := worker.Update(root, func(d *worker.Doc) {
				d.QueuePR(q)
				d.AppendSlot(worker.AsSlot(jsonx.Obj("name", "ben", "attempt", "second", "branch", "ben/13", "task", "13")))
			}); err != nil {
				t.Fatal(err)
			}
			lease := roundlease.Env{Host: "fixture", Alive: func(int) bool { return true }, StartTime: func(int) (uint64, bool) { return 1, true }, Now: func() time.Time { return time.Unix(1, 0) }}
			if _, _, _, err := lease.Acquire(cd, root, roundlease.Holder{PID: 123, Start: 1}, 7); err != nil {
				t.Fatal(err)
			}
			d := testDeps()
			d.WorkerEnv = func() worker.Env {
				return worker.Env{Lease: func() roundlease.Env { return lease }, Git: func(context.Context, string, ...string) (git.Result, error) { return git.Result{Stdout: cd}, nil }}
			}
			d.Git = func(_ context.Context, _ string, args ...string) (git.Result, error) {
				switch strings.Join(args, " ") {
				case "rev-parse --git-common-dir":
					return git.Result{Stdout: cd}, nil
				case "rev-parse --verify refs/heads/ben/12":
					return git.Result{Stdout: "head"}, nil
				default:
					t.Fatalf("unexpected git %q", args)
					return git.Result{}, nil
				}
			}
			c := &Ctx{Deps: d, Stderr: io.Discard, ctx: context.Background()}
			got, err := captureLandedCleanup(c)(context.Background(), root, []string{q.PR})
			if err != nil {
				t.Fatal(err)
			}
			if mode != "original" {
				if len(got) != 0 {
					t.Fatalf("unsafe capture %+v", got)
				}
				return
			}
			if len(got) != 1 || got[0].Slot != "ben" || got[0].Attempt != "first" || got[0].Round != 7 || got[0].Issue != "12" || got[0].LocalHead != "head" || got[0].Head != "" {
				t.Fatalf("queued identity lost %+v", got)
			}
		})
	}
}

func TestLandedCleanupScratchIndependentOfBranchAndAudited(t *testing.T) {
	root := workerProject(t, `{}`)
	d := testDeps()
	d.ReapEnv = func(context.Context, string) (round.Env, reap.HostOps) {
		e := (round.Env{Git: git.Exec, Base: "main"}).WithWorkerEnv(worker.Env{Config: worker.NoConfig})
		e.Snapshot = func(context.Context) ([]host.Agent, error) { return nil, nil }
		return e, nil
	}
	d.ProcessUses = func() ([]reap.ProcUse, error) { return nil, nil }
	temp, ok, err := rotatree.TempRootVia(context.Background(), git.Exec, root)
	if err != nil || !ok {
		t.Fatalf("temp root: %s %v", temp, err)
	}
	path := filepath.Join(temp, "rota-review-test")
	if err = os.Mkdir(path, 0700); err != nil {
		t.Fatal(err)
	}
	req := postgate.CleanupRequest{Round: 1, Slot: "ben", Attempt: "first", Issue: "12", PR: "20", Branch: "missing-topic", Head: "head", LocalHead: "head", Base: "main", MergeCommit: "merge"}
	owner := rotatree.ScratchOwner{Round: 1, Slot: "ben", Attempt: "first", Issue: "12", PR: "20", Branch: "missing-topic", Head: "head"}
	if err = rotatree.MarkScratch(path, "review", []rotatree.ScratchOwner{owner}); err != nil {
		t.Fatal(err)
	}
	marker, err := os.ReadFile(filepath.Join(path, rotatree.ScratchMarker))
	if err != nil {
		t.Fatal(err)
	}
	c := &Ctx{Deps: d, Stderr: io.Discard, ctx: context.Background()}
	out := applyLandedCleanup(c)(context.Background(), root, req)
	if len(out.Holds) != 1 || len(out.Removed) != 1 || out.Removed[0].Kind != reap.KindTmp || out.Bytes() != int64(len(marker)) {
		t.Fatalf("result %+v", out)
	}
	records, err := gateaudit.ReadAudit(root)
	if err != nil || len(records) != 1 {
		t.Fatalf("audit %+v %v", records, err)
	}
	if !strings.Contains(records[0].Note, out.Lines()[0]) || !strings.Contains(records[0].Note, "removed=1 bytes=") {
		t.Fatalf("missing measured removal %+v", records)
	}
}
