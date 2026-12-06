package worker

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/l4ci/rota/internal/git"
	"github.com/l4ci/rota/internal/gittest"
	"github.com/l4ci/rota/internal/landing"
)

func TestTrainRecordsVerifiedBase(t *testing.T) {
	for _, prefix := range []bool{false, true} {
		t.Run(map[bool]string{false: "whole", true: "land-green"}[prefix], func(t *testing.T) {
			cmd := "true"
			if prefix {
				cmd = "test ! -f b2.txt"
			}
			w := trainWorld(t, cmd, "b1", "b2")
			res, err := w.train(TrainOpts{Targets: []string{"b1", "b2"}, LandGreen: prefix})
			if err != nil || len(res.Landed) == 0 || !prefix && res.Verdict != landing.GatePass {
				t.Fatalf("train: %+v %v", res, err)
			}
			rec, match, reason, err := MatchVerifiedBase(bg, git.Exec, w.dir, "main", []string{cmd})
			if err != nil || !match {
				t.Fatalf("no verified-base record after a green full train: reason=%s err=%v", reason, err)
			}
			if rec.By != "train" || rec.Commit != gittest.Run(t, w.dir, "rev-parse", "HEAD") || rec.Tree != gittest.Run(t, w.dir, "rev-parse", "HEAD^{tree}") {
				t.Fatalf("wrong landed evidence: %+v", rec)
			}
			if prefix && (len(res.Landed) != 1 || w.onMain("b2.txt")) {
				t.Fatalf("wrong landed prefix: %+v", res)
			}
		})
	}
}

func TestTrainVerifiedBaseEligibility(t *testing.T) {
	for _, tc := range []struct {
		name, cfg, file string
		want            bool
		noVerify        bool
	}{
		{"small", `{"test":{"full":["true"],"small":["true"]},"change":{"smallBelow":100,"smallPaths":["*.txt"]}}`, "b1.txt", false, false},
		{"docs", `{"test":{"full":["true"],"docs":["true"]}}`, "b1.md", false, false},
		{"empty small falls back to full", `{"test":{"full":["true"],"small":[]},"change":{"smallBelow":100,"smallPaths":["*.txt"]}}`, "b1.txt", true, false},
		{"empty full", `{"test":{"full":[]}}`, "b1.txt", false, true},
		{"e2e only", `{"test":{"full":[],"e2e":["true"]}}`, "b1.txt", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := tierTrainWorld(t, tc.cfg, map[string]string{"b1": tc.file})
			res, err := w.train(TrainOpts{Targets: []string{"b1"}, NoVerify: tc.noVerify})
			if err != nil || res.Verdict != landing.GatePass {
				t.Fatalf("train: %+v %v", res, err)
			}
			_, match, reason, err := MatchVerifiedBase(bg, git.Exec, w.dir, "main", []string{"true"})
			if err != nil || match != tc.want {
				t.Fatalf("match=%v want=%v reason=%s err=%v", match, tc.want, reason, err)
			}
		})
	}
	t.Run("CI", func(t *testing.T) {
		w, res := ciTrain(t, "", "", "b1")
		if res.Verdict != landing.GatePass {
			t.Fatalf("CI train: %+v", res)
		}
		assertNoVerifiedBase(t, w)
	})
	for _, prefix := range []bool{false, true} {
		for _, kind := range []string{"excluded", "flaky"} {
			t.Run(fmt.Sprintf("%s/prefix=%v", kind, prefix), func(t *testing.T) {
				cmd := failFlaky
				if kind == "flaky" {
					seen := filepath.Join(t.TempDir(), "seen")
					cmd = "test -f " + seen + " || { touch " + seen + "; " + goFail("TestFlaky", "ex.com/p") + "; }"
					if prefix {
						cmd = "test -f b2.txt || { " + cmd + "; }"
					}
				}
				if prefix {
					cmd = "test ! -f b2.txt && { " + cmd + "; }"
				}
				w := trainWorld(t, cmd, "b1", "b2")
				if kind == "excluded" {
					w.setLedger(ledgerEntry("TestFlaky", futureDay))
				}
				res, err := w.train(TrainOpts{Targets: []string{"b1", "b2"}, LandGreen: prefix})
				if err != nil || len(res.Landed) == 0 {
					t.Fatalf("train: %+v %v", res, err)
				}
				assertNoVerifiedBase(t, w)
			})
		}
	}
}

func assertNoVerifiedBase(t *testing.T, w *world) {
	t.Helper()
	p, err := verifiedBasePath(bg, git.Exec, w.dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(p); !os.IsNotExist(err) {
		t.Fatalf("ineligible run wrote verified-base record: %v", err)
	}
}

func TestTrainVerifiedBaseDeclinesCachedCommandSet(t *testing.T) {
	w := trainWorld(t, "touch new-command-marker", "b1")
	base := gittest.Run(t, w.dir, "rev-parse", "main")
	head := gittest.Run(t, w.dir, "rev-parse", "b1")
	cache := loadTrainCache(w.dir)
	cache.retainBase(base)
	cache.put(trainKey(tierKey(tierFull, []string{"touch new-command-marker"}), base, []string{head}), VerifyResult{Verified: []string{"true"}})
	if err := cache.save(); err != nil {
		t.Fatal(err)
	}
	res, err := w.train(TrainOpts{Targets: []string{"b1"}})
	if err != nil || res.Verdict != landing.GatePass || len(res.CacheHits) == 0 {
		t.Fatalf("cached train: %+v %v", res, err)
	}
	assertNoVerifiedBase(t, w)
}

func TestTrainVerifiedBaseRequiresFullEvidenceForLandedPrefix(t *testing.T) {
	w := trainWorld(t, "true", "b1", "b2")
	w.setConfig(`{"test":{"full":["true"],"e2e":["test ! -f b2.txt"]}}`)
	res, err := w.train(TrainOpts{Targets: []string{"b1", "b2"}, LandGreen: true})
	if err != nil || len(res.Landed) != 1 || res.Landed[0] != "b1" || len(res.Verified) == 0 {
		t.Fatalf("prefix train: %+v %v", res, err)
	}
	// Full passed on both members; only e2e ran on the landed prefix. That
	// full-tree result cannot prove test.full for a different prefix tree.
	assertNoVerifiedBase(t, w)
}
