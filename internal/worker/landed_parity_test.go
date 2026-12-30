package worker

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/l4ci/rota/internal/gittest"
	"github.com/l4ci/rota/internal/landfreeze"
	"github.com/l4ci/rota/internal/landing"
	"github.com/l4ci/rota/internal/ledger"
)

// Both entry points must abandon the docs-only premise when the forge lands
// another change alongside the verified scratch merge. Keep the fixture and
// assertions together so a drift in either landed-tree path fails this test.
func TestLandedTreeParity(t *testing.T) {
	for _, path := range []string{"gate", "train"} {
		t.Run(path, func(t *testing.T) {
			w := tierWorld(t, map[string]string{"README.md": "updated docs"})
			w.setConfig(`{"test":{"docs":["docs"],"full":["full"]}}`)
			w.forge("pushBeforeMerge", "other.txt")
			e := w.env(false)
			var docsTrees, fullTrees []string
			e.Shell = func(ctx context.Context, dir, cmd string) (string, int) {
				if err := ctx.Err(); err != nil {
					t.Fatalf("verification context cancelled: %v", err)
				}
				tree := gittest.Run(t, dir, "rev-parse", "HEAD^{tree}")
				switch cmd {
				case "docs":
					docsTrees = append(docsTrees, tree)
				case "full":
					fullTrees = append(fullTrees, tree)
				default:
					t.Fatalf("unexpected verification command %q", cmd)
				}
				if _, err := os.Stat(filepath.Join(dir, "other.txt")); err == nil {
					if cmd == "full" {
						return "--- FAIL: TestLandedBase (0s)\nFAIL\n", 1
					}
				} else if !os.IsNotExist(err) {
					t.Fatal(err)
				}
				return "ok\n", 0
			}

			var verdict, message, hint, tier string
			var changed bool
			var err error
			if path == "gate" {
				var r landing.GateResult
				r, err = e.Gate(bg, w.dir, GateOpts{Slot: "w1", Base: "main"})
				verdict, message, hint, tier, changed = r.Verdict, r.Err, r.Hint, r.Tier, r.Changed
			} else {
				var r landing.TrainResult
				r, err = e.Train(bg, w.dir, TrainOpts{Targets: []string{"w1"}, Base: "main"})
				verdict, message, hint, tier, changed = r.Verdict, r.Err, r.Hint, r.Tier, r.Changed
			}
			if err != nil {
				t.Fatal(err)
			}
			landedSHA := gittest.Run(t, w.dir, "rev-parse", "HEAD")
			landedTree := gittest.Run(t, w.dir, "rev-parse", "HEAD^{tree}")
			if tier != "docs" || len(docsTrees) == 0 {
				t.Errorf("scratch verification must use the reduced docs tier: tier=%q trees=%v", tier, docsTrees)
			}
			for _, tree := range docsTrees {
				if tree == landedTree {
					t.Error("reduced docs check ran on the landed tree")
				}
			}
			if len(fullTrees) == 0 {
				t.Error("test.full never ran on the landed tree")
			}
			for _, tree := range fullTrees {
				if tree != landedTree {
					t.Errorf("test.full ran on %s, want landed tree %s", tree, landedTree)
				}
			}
			rows, err := ledger.Load(w.dir)
			if err != nil {
				t.Fatal(err)
			}
			merges := 0
			for _, row := range rows {
				if row.Kind == ledger.KindMerge {
					merges++
				}
			}
			if merges != 1 {
				t.Errorf("a landed PR needs one merge row, got %d: %+v", merges, rows)
			}
			events := verificationEvents(t, w.dir)
			foundFullFailure := false
			for _, event := range events {
				detail := timingDetail(t, event)
				t.Logf("verification tier=%s suites=%+v", detail.Tier, detail.Suites)
				if detail.Tier == tierFull && len(detail.Suites) == 1 && detail.Suites[0].Command == "full" && detail.Suites[0].ExitCode == 1 {
					foundFullFailure = true
				}
			}
			if !foundFullFailure {
				t.Errorf("missing failed test.full verification row for the landed tree: %+v", events)
			}
			freeze, err := landfreeze.Load(bg, e.Git, w.dir)
			if err != nil {
				t.Fatal(err)
			}
			if !freeze.Binds("main") || freeze.SHA != landedSHA || !slices.Equal(freeze.Checks, []string{"full"}) || !slices.Equal(freeze.PRs, []string{ghURL}) {
				t.Errorf("freeze must bind the landed base, failed full check and PR: %+v", freeze)
			}
			if verdict != landing.GateVerifyFailed || !changed || !strings.Contains(hint, "fix forward") {
				t.Errorf("landed failure must keep its verdict and fix-forward hint: verdict=%q changed=%v hint=%q", verdict, changed, hint)
			}
			wantMessage := "landed train base does not pass verification: full"
			if path == "gate" {
				wantMessage = "GATE-FAIL w1 — merged tree does not pass verification at "
			}
			if !strings.Contains(message, wantMessage) {
				t.Errorf("failure message %q must contain %q", message, wantMessage)
			}
		})
	}
}
