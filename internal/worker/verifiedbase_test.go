package worker

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/l4ci/rota/internal/git"
	"github.com/l4ci/rota/internal/gittest"
	"github.com/l4ci/rota/internal/landing"
)

func TestVerifiedBaseMatchesTreeAcrossCommitsAndWorktrees(t *testing.T) {
	root := gittest.NewRepo(t, "main")
	rec := VerifiedBase{Base: "main", Commit: gittest.Run(t, root, "rev-parse", "HEAD"), Tree: gittest.Run(t, root, "rev-parse", "HEAD^{tree}"), By: "gate", Target: "ben", At: time.Now().UTC().Format(time.RFC3339), Commands: []string{"true"}}
	if err := RecordVerifiedBase(bg, git.Exec, root, rec); err != nil {
		t.Fatal(err)
	}
	wt := filepath.Join(t.TempDir(), "linked")
	gittest.Run(t, root, "worktree", "add", "-qb", "other", wt)
	gittest.Run(t, wt, "commit", "--allow-empty", "-qm", "different commit, identical tree")
	got, match, reason, err := MatchVerifiedBase(bg, git.Exec, wt, "main", []string{"true"})
	if err != nil || !match || got.Commit != rec.Commit {
		t.Fatalf("match: %+v %v %s %v", got, match, reason, err)
	}
	// A record for another base cannot replace main's evidence.
	other := rec
	other.Base = "release/x"
	other.Commands = []string{"false"}
	if err := RecordVerifiedBase(bg, git.Exec, wt, other); err != nil {
		t.Fatal(err)
	}
	if _, match, _, err := MatchVerifiedBase(bg, git.Exec, root, "main", []string{"true"}); err != nil || !match {
		t.Fatalf("main record lost: %v", err)
	}
	if _, match, reason, _ := MatchVerifiedBase(bg, git.Exec, root, "missing", []string{"true"}); match || reason != "no-record" {
		t.Fatalf("wrong base matches: %v %s", match, reason)
	}
}

func TestVerifiedBaseMissingAndCorruptState(t *testing.T) {
	root := gittest.NewRepo(t, "main")
	for _, corrupt := range []bool{false, true} {
		if corrupt {
			if err := os.MkdirAll(filepath.Join(root, ".git", "rota"), 0755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(root, ".git", "rota", "verified-base.json"), []byte("{"), 0644); err != nil {
				t.Fatal(err)
			}
		}
		if _, match, reason, err := MatchVerifiedBase(bg, git.Exec, root, "main", []string{"true"}); err != nil || match || reason != "no-record" {
			t.Fatalf("match=%v reason=%s err=%v", match, reason, err)
		}
	}
}

func TestGateRecordsVerifiedLandedBase(t *testing.T) {
	for _, moved := range []bool{false, true} {
		t.Run(map[bool]string{false: "same-tree", true: "verify-again"}[moved], func(t *testing.T) {
			w := newWorld(t, ghURL)
			if moved {
				w.setConfig(`{"test":{"full":["true"],"small":["test ! -f other.txt"]}}`)
			} else {
				w.setConfig(`{"test":{"full":["true"]}}`)
			}
			if moved {
				w.forge("pushBeforeMerge", "other.txt")
			}
			res, err := w.gate(false, GateOpts{})
			if err != nil || res.Verdict != landing.GatePass {
				t.Fatalf("gate: %+v %v", res, err)
			}
			rec, match, reason, err := MatchVerifiedBase(bg, git.Exec, w.dir, "main", []string{"true"})
			if err != nil || !match || rec.By != "gate" || rec.Commit != gittest.Run(t, w.dir, "rev-parse", "HEAD") {
				t.Fatalf("record: %+v match=%v reason=%s err=%v", rec, match, reason, err)
			}
			if moved && !strings.Contains(strings.Join(res.Notes, "\n"), "VERIFY-AGAIN") {
				t.Fatal("fixture did not reverify landed tree")
			}
		})
	}
}

func TestGateVerifiedBaseEligibility(t *testing.T) {
	for _, tc := range []struct {
		name, cfg, file string
		opts            GateOpts
		want            bool
	}{
		{"small", `{"test":{"full":["true"],"small":["true"]},"change":{"smallBelow":100,"smallPaths":["*.go"]}}`, "x.go", GateOpts{}, false},
		{"docs", `{"test":{"full":["true"],"docs":["true"]}}`, "README.md", GateOpts{}, false},
		{"empty small falls back to full", `{"test":{"full":["true"],"small":[]},"change":{"smallBelow":100,"smallPaths":["*.go"]}}`, "x.go", GateOpts{}, true},
		{"no verify", `{"test":{"full":["true"]}}`, "x.go", GateOpts{NoVerify: true}, false},
		{"train member", `{"test":{"full":["true"]}}`, "x.go", GateOpts{LandVerified: true}, false},
		{"empty full", `{"test":{"full":[]}}`, "x.go", GateOpts{NoVerify: true}, false},
		{"e2e only", `{"test":{"full":[],"e2e":["true"]}}`, "x.go", GateOpts{}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := tierWorld(t, map[string]string{tc.file: "changed"})
			w.setConfig(tc.cfg)
			res, err := w.gate(false, tc.opts)
			if err != nil || res.Verdict != landing.GatePass {
				t.Fatalf("gate: %+v %v", res, err)
			}
			_, match, reason, err := MatchVerifiedBase(bg, git.Exec, w.dir, "main", []string{"true"})
			if err != nil || match != tc.want {
				t.Fatalf("match=%v want=%v reason=%s err=%v", match, tc.want, reason, err)
			}
		})
	}
	t.Run("CI", func(t *testing.T) {
		w := newWorld(t, ghURL)
		w.setConfig(ciCfg)
		res, err := w.ciGate(GateOpts{})
		if err != nil || res.Verdict != landing.GatePass {
			t.Fatalf("CI gate: %+v %v", res, err)
		}
		assertNoVerifiedBase(t, w)
	})
	t.Run("excluded", func(t *testing.T) {
		w := gateLedgerWorld(t, failFlaky)
		w.setLedger(ledgerEntry("TestFlaky", futureDay))
		res, err := w.gate(false, GateOpts{})
		if err != nil || res.Verdict != landing.GatePass || len(res.Excluded) == 0 {
			t.Fatalf("gate: %+v %v", res, err)
		}
		assertNoVerifiedBase(t, w)
	})
	t.Run("flaky", func(t *testing.T) {
		seen := filepath.Join(t.TempDir(), "seen")
		w := gateLedgerWorld(t, "test -f "+seen+" || { touch "+seen+"; "+goFail("TestFlaky", "ex.com/p")+"; }")
		res, err := w.gate(false, GateOpts{})
		if err != nil || res.Verdict != landing.GatePass || len(res.Flaky) == 0 {
			t.Fatalf("gate: %+v %v", res, err)
		}
		assertNoVerifiedBase(t, w)
	})
}
