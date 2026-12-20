package cli

import (
	"context"
	"io"
	"strings"
	"testing"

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
	req := postgate.CleanupRequest{Round: 1, Issue: "12", PR: "20", Branch: "missing-topic", Head: "head", Base: "feat/x", MergeCommit: "merge"}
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
