package worker

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/l4ci/rota/internal/gittest"
	"github.com/l4ci/rota/internal/landing"
	"github.com/l4ci/rota/internal/proc"
	"github.com/l4ci/rota/internal/rotatree"
	"github.com/l4ci/rota/internal/testledger"
	"github.com/l4ci/rota/internal/tracker"
	"os"
	"path/filepath"
	"strings"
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
		if len(cmd.Env) != 1 || !strings.HasPrefix(cmd.Env[0], "ROTA_SCRATCH_OWNERS=") {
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

func TestGateScratchUsesVerifiedPRHeadWithUnpushedLocalCommit(t *testing.T) {
	w := newWorld(t, ghURL)
	head := w.forgeWord("sha")
	gittest.Run(t, w.dir, "fetch", "-q", "origin")
	gittest.Run(t, w.dir, "checkout", "-q", "-b", "w1", "origin/w1")
	trainWrite(t, w, "unpushed.txt", "keep")
	local := gittest.Run(t, w.dir, "rev-parse", "HEAD")
	gittest.Run(t, w.dir, "checkout", "-q", "main")
	e := w.env(false).WithDefaults()
	e.scratchRoot = w.dir
	e.scratchOwners = []rotatree.ScratchOwner{{Round: 1, Slot: "ben", Attempt: "first", Issue: "12", Branch: "w1", PR: ghURL, Head: local}}
	shell := e.Shell
	checked := 0
	e.Shell = func(ctx context.Context, dir, cmd string) (string, int) {
		if raw, ok := ctx.Value(scratchOwnersKey{}).(string); ok {
			var owners []rotatree.ScratchOwner
			if err := json.Unmarshal([]byte(raw), &owners); err != nil {
				t.Fatal(err)
			}
			if len(owners) != 1 || owners[0].Head != head {
				t.Fatalf("scratch attributed to unverified tip: %+v", owners)
			}
			checked++
		}
		return shell(ctx, dir, cmd)
	}
	res, err := e.Gate(bg, w.dir, GateOpts{Slot: "w1", Base: "main"})
	if err != nil || res.Verdict != landing.GatePass || res.CheckedHead != head || checked == 0 {
		t.Fatalf("gate=%+v checks=%d err=%v", res, checked, err)
	}
	if got := gittest.Run(t, w.dir, "rev-parse", "w1"); got != local {
		t.Fatalf("local topic moved: %s", got)
	}
	if w.onMain("unpushed.txt") {
		t.Fatal("unverified local commit landed")
	}
}

type refuseSecondScratchMerge struct{ *fakeForge }

func (f refuseSecondScratchMerge) PRRequestMerge(ctx context.Context, pr int, o tracker.MergeOpts) error {
	if pr == 8 {
		return errors.New("second landing refused")
	}
	return f.fakeForge.PRRequestMerge(ctx, pr, o)
}

func TestTrainPartialLandingKeepsVerifiedHeadsWithUnpushedLocalCommit(t *testing.T) {
	w := slicePRTrain(t)
	w.forge("body#7", "Closes #5\n"+completePRSections)
	w.forge("body#8", "Closes #6\n"+completePRSections)
	w.forge("state#8", "OPEN")
	w.forge("issueLabels", "in-progress")
	registry := `{"slots":[],"prs":[{"issue":"5","branch":"w1","pr":"https://github.com/o/r/pull/7","base":"main","from":"ben","round":1,"attempt":"first"},{"issue":"6","branch":"w2","pr":"https://github.com/o/r/pull/8","base":"main","from":"dana","round":1,"attempt":"second"}]}`
	if err := os.WriteFile(filepath.Join(w.dir, ".rota", "workers.json"), []byte(registry), 0600); err != nil {
		t.Fatal(err)
	}
	gittest.Run(t, w.dir, "fetch", "-q", "origin")
	gittest.Run(t, w.dir, "checkout", "-q", "-b", "w1", "origin/w1")
	trainWrite(t, w, "unpushed.txt", "keep")
	local := gittest.Run(t, w.dir, "rev-parse", "HEAD")
	gittest.Run(t, w.dir, "checkout", "-q", "main")
	e := w.env(false).WithDefaults()
	e.Forge = func(provider, _ string, _ tracker.Settings) (Forge, error) {
		return refuseSecondScratchMerge{&fakeForge{w: w, provider: provider}}, nil
	}
	shell := e.Shell
	checked := 0
	e.Shell = func(ctx context.Context, dir, cmd string) (string, int) {
		if raw, ok := ctx.Value(scratchOwnersKey{}).(string); ok {
			var owners []rotatree.ScratchOwner
			if err := json.Unmarshal([]byte(raw), &owners); err != nil {
				t.Fatal(err)
			}
			if len(owners) != 2 || owners[0].Head != w.forgeWord("sha") || owners[1].Head != w.forgeWord("sha#8") {
				t.Fatalf("train scratch attributed to unverified tips: %+v", owners)
			}
			checked++
		}
		return shell(ctx, dir, cmd)
	}
	res, err := e.Train(bg, w.dir, TrainOpts{Targets: []string{"7", "8"}, Base: "main"})
	if err != nil || len(res.Members) != 2 || !res.Members[0].Landed || res.Members[1].Landed || checked == 0 || !strings.Contains(res.Err, "second landing refused") {
		t.Fatalf("partial train=%+v checks=%d err=%v", res, checked, err)
	}
	if res.Members[0].CheckedHead != w.forgeWord("sha") || res.Members[1].CheckedHead != w.forgeWord("sha#8") {
		t.Fatalf("verified member heads lost: %+v", res.Members)
	}
	if got := gittest.Run(t, w.dir, "rev-parse", "w1"); got != local {
		t.Fatalf("local topic moved: %s", got)
	}
}
