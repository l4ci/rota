package worker

import (
	"context"
	"encoding/json"
	"github.com/l4ci/rota/internal/proc"
	"github.com/l4ci/rota/internal/rotatree"
	"github.com/l4ci/rota/internal/testledger"
	"os"
	"path/filepath"
	"testing"
)

func TestRoundScratchQueuedIdentitySurvivesSlotReuse(t *testing.T) {
	root := t.TempDir()
	first := QueuedPR{Round: 3, From: "ben", Attempt: "first", Issue: "12", Branch: "ben/12", PR: ghURL}
	if err := Update(root, func(d *Doc) { d.QueuePR(first) }); err != nil {
		t.Fatal(err)
	}
	reg, err := LoadRegistry(root)
	if err != nil {
		t.Fatal(err)
	}
	target, err := reg.GateTarget(ghURL)
	if err != nil {
		t.Fatal(err)
	}
	owner := (Env{}).ScratchOwner(root, target)
	if owner.Attempt != "first" || owner.Slot != "ben" || owner.Round != 3 {
		t.Fatalf("lost queued identity: %+v", owner)
	}
	if target.Attempt != "" || target.Name != "" {
		t.Fatalf("queued gate behavior changed: %+v", target)
	}
}

func TestRoundScratchShellEnvironmentPreservesCommand(t *testing.T) {
	owner := rotatree.ScratchOwner{Round: 1, Slot: "ben", Attempt: "a", Issue: "12", Branch: "ben/12", PR: ghURL, Head: "abc"}
	e := Env{scratchOwners: []rotatree.ScratchOwner{owner}}
	run := shellRunner(func(_ context.Context, cmd proc.Cmd) (proc.Result, error) {
		if len(cmd.Args) != 2 || cmd.Args[1] != "exact user command" {
			t.Fatalf("rewrote command: %+v", cmd)
		}
		if len(cmd.Env) != 1 {
			t.Fatalf("missing ownership env: %+v", cmd)
		}
		var owners []rotatree.ScratchOwner
		if err := json.Unmarshal([]byte(cmd.Env[0][len("ROTA_SCRATCH_OWNERS="):]), &owners); err != nil {
			t.Fatal(err)
		}
		if len(owners) != 1 || owners[0] != owner {
			t.Fatalf("wrong owners: %+v", owners)
		}
		return proc.Result{}, nil
	}, nil, shellMaxOutput)
	if _, code := run(e.scratchContext(context.Background()), "dir", "exact user command"); code != 0 {
		t.Fatal(code)
	}
}

func TestRoundScratchVerificationFailureLog(t *testing.T) {
	w := newWorld(t, ghURL)
	e := w.env(false).WithDefaults()
	e.scratchRoot = w.dir
	owner := rotatree.ScratchOwner{Round: 1, Slot: "ben", Attempt: "a", Issue: "12", Branch: "ben/12", PR: ghURL, Head: "abc"}
	e.scratchOwners = []rotatree.ScratchOwner{owner}
	e.Shell = func(context.Context, string, string) (string, int) { return "compiler failed", 1 }
	r, err := e.runGateVerify(bg, []string{"check"}, w.dir, testledger.Ledger{}, rerunTemplates{})
	if err != nil {
		t.Fatal(err)
	}
	if r.LogPath == "" {
		t.Fatal("missing failure log")
	}
	b, err := os.ReadFile(filepath.Join(filepath.Dir(r.LogPath), rotatree.ScratchMarker))
	if err != nil {
		t.Fatal(err)
	}
	var record rotatree.ScratchRecord
	if err := json.Unmarshal(b, &record); err != nil {
		t.Fatal(err)
	}
	if len(record.Owners) != 1 || record.Owners[0] != owner {
		t.Fatalf("wrong log owner: %+v", record)
	}
	tempRoot := filepath.Dir(filepath.Dir(r.LogPath))
	before, err := os.ReadDir(tempRoot)
	if err != nil {
		t.Fatal(err)
	}
	e.Shell = func(context.Context, string, string) (string, int) { return "ok", 0 }
	passed, err := e.runGateVerify(bg, []string{"check"}, w.dir, testledger.Ledger{}, rerunTemplates{})
	if err != nil || passed.LogPath != "" {
		t.Fatalf("passing log retained: %+v %v", passed, err)
	}
	after, err := os.ReadDir(tempRoot)
	if err != nil {
		t.Fatal(err)
	}
	if len(before) != len(after) {
		t.Fatalf("passing scratch leaked: before=%d after=%d", len(before), len(after))
	}
	if _, err := os.Stat(r.LogPath); err != nil {
		t.Fatalf("failed log no longer accessible: %v", err)
	}

}
