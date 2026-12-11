package worker

import (
	"context"
	"encoding/json"
	"github.com/l4ci/rota/internal/gittest"
	"github.com/l4ci/rota/internal/landfreeze"
	"github.com/l4ci/rota/internal/landing"
	"github.com/l4ci/rota/internal/tracker"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestGateFreezeAfterLandedFailure(t *testing.T) {
	w := newWorld(t, ghURL)
	w.setConfig(`{"test":{"full":["test ! -f other.txt"]}}`)
	w.forge("pushBeforeMerge", "other.txt")
	res, err := w.gate(false, GateOpts{})
	if err != nil || res.Verdict != landing.GateVerifyFailed || !res.Changed {
		t.Fatalf("gate: %+v %v", res, err)
	}
	b, err := os.ReadFile(filepath.Join(w.dir, ".git", "rota", "freeze.json"))
	if err != nil {
		t.Fatalf("landed failure must persist a freeze: %v", err)
	}
	var f struct {
		Active      bool
		Base, SHA   string
		PRs, Checks []string
	}
	if err := json.Unmarshal(b, &f); err != nil {
		t.Fatal(err)
	}
	if !f.Active || f.Base != "main" || f.SHA != gittest.Run(t, w.dir, "rev-parse", "HEAD") || len(f.PRs) != 1 || f.PRs[0] != ghURL || len(f.Checks) == 0 {
		t.Fatalf("freeze must identify landed PR, failed checks and full base SHA: %s", b)
	}
}

func TestGateFreezeRefusesLanding(t *testing.T) {
	w := newWorld(t, ghURL)
	p := filepath.Join(w.dir, ".git", "rota")
	if err := os.MkdirAll(p, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(p, "freeze.json"), []byte(`{"active":true,"base":"main","sha":"0123456789012345678901234567890123456789","prs":["old"],"checks":["false"],"repairIssue":"99"}`), 0644); err != nil {
		t.Fatal(err)
	}
	res, err := w.gate(false, GateOpts{})
	if err != nil || res.Verdict != "freeze" || res.Changed {
		t.Fatalf("frozen gate must refuse without landing: %+v %v", res, err)
	}
}

func TestTrainFreezeRefusesUnrelatedMembers(t *testing.T) {
	w := trainWorld(t, "true", "b1", "b2")
	p := filepath.Join(w.dir, ".git", "rota")
	if err := os.MkdirAll(p, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(p, "freeze.json"), []byte(`{"active":true,"base":"main","sha":"0123456789012345678901234567890123456789","repairIssue":"99"}`), 0644); err != nil {
		t.Fatal(err)
	}
	res, err := w.train(TrainOpts{Targets: []string{"b1", "b2"}})
	if err != nil || res.Verdict != "freeze" || res.Changed {
		t.Fatalf("frozen train must refuse: %+v %v", res, err)
	}
}

func TestGateFreezeRepairCanLandAndClear(t *testing.T) {
	w := newWorld(t, ghURL)
	e := w.env(false).WithDefaults()
	// A repair PR number names the same PR as its full URL.
	p := filepath.Join(w.dir, ".git", "rota", "freeze.json")
	if err := os.MkdirAll(filepath.Dir(p), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(`{"active":true,"base":"main","sha":"0123456789012345678901234567890123456789","repairPR":"7"}`), 0644); err != nil {
		t.Fatal(err)
	}
	res, err := e.Gate(bg, w.dir, GateOpts{Slot: "w1", Base: "main"})
	if err != nil || res.Verdict != landing.GatePass || !res.Changed {
		t.Fatalf("repair gate: %+v %v", res, err)
	}
	b, _ := os.ReadFile(p)
	var f struct {
		Active                bool
		ClearedBy, ClearedSHA string
	}
	if err := json.Unmarshal(b, &f); err != nil {
		t.Fatal(err)
	}
	if f.Active || f.ClearedBy == "" || f.ClearedSHA != gittest.Run(t, w.dir, "rev-parse", "HEAD") {
		t.Fatalf("verified repair did not clear with provenance: %s", b)
	}
}

func TestGateFreezeScratchFailureDoesNotFreeze(t *testing.T) {
	w := newWorld(t, ghURL)
	w.setConfig(`{"test":{"full":["false"]}}`)
	res, err := w.gate(false, GateOpts{})
	if err != nil || res.Verdict != landing.GateVerifyFailed || res.Changed {
		t.Fatalf("scratch gate: %+v %v", res, err)
	}
	if _, err := os.Stat(filepath.Join(w.dir, ".git", "rota", "freeze.json")); !os.IsNotExist(err) {
		t.Fatalf("scratch failure must not freeze: %v", err)
	}
}

func TestTrainFreezeAfterLandedFailure(t *testing.T) {
	w := newWorld(t, ghURL)
	w.setConfig(`{"test":{"full":["test ! -f other.txt"]}}`)
	w.forge("pushBeforeMerge", "other.txt")
	res, err := w.train(TrainOpts{Targets: []string{"w1"}})
	if err != nil || res.Verdict != landing.GateVerifyFailed || !res.Changed {
		t.Fatalf("landed train: %+v %v", res, err)
	}
	b, err := os.ReadFile(filepath.Join(w.dir, ".git", "rota", "freeze.json"))
	if err != nil {
		t.Fatal(err)
	}
	var f struct {
		Active      bool
		PRs, Checks []string
		SHA         string
	}
	if err := json.Unmarshal(b, &f); err != nil {
		t.Fatal(err)
	}
	if !f.Active || len(f.PRs) != 1 || f.PRs[0] != ghURL || len(f.Checks) == 0 || f.SHA != gittest.Run(t, w.dir, "rev-parse", "HEAD") {
		t.Fatalf("train freeze: %s", b)
	}
}

func TestTrainFreezeRepairClearsOnlyWithVerification(t *testing.T) {
	for _, skip := range []bool{false, true} {
		t.Run(map[bool]string{false: "verified", true: "skipped"}[skip], func(t *testing.T) {
			w := newWorld(t, ghURL)
			p := filepath.Join(w.dir, ".git", "rota", "freeze.json")
			if err := os.MkdirAll(filepath.Dir(p), 0755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(p, []byte(`{"active":true,"base":"main","sha":"0123456789012345678901234567890123456789","repairPR":"7"}`), 0644); err != nil {
				t.Fatal(err)
			}
			if skip {
				res, err := w.gate(false, GateOpts{NoVerify: true})
				if err != nil || res.Verdict != landing.GatePass {
					t.Fatalf("skipped repair: %+v %v", res, err)
				}
			} else {
				res, err := w.train(TrainOpts{Targets: []string{"w1"}})
				if err != nil || res.Verdict != landing.GatePass {
					t.Fatalf("train repair: %+v %v", res, err)
				}
			}
			b, _ := os.ReadFile(p)
			var f struct{ Active bool }
			if err := json.Unmarshal(b, &f); err != nil {
				t.Fatal(err)
			}
			if f.Active != skip {
				t.Fatalf("active=%v skip=%v: %s", f.Active, skip, b)
			}
		})
	}
}

// CI answers normally until the forge lands a different tree, then stops
// answering. This exercises the public train's post-landing verification.
type landedIncompleteForge struct {
	*fakeForge
	notRun bool
}

func (f landedIncompleteForge) CommitChecks(ctx context.Context, sha string) ([]tracker.CheckRun, error) {
	if f.w.forgeWord("state") == "MERGED" {
		if f.notRun {
			return nil, nil
		}
		return []tracker.CheckRun{{Name: "ci/test", State: tracker.CheckPending}}, nil
	}
	return f.fakeForge.CommitChecks(ctx, sha)
}

func TestTrainFreezeIncompleteCIVerification(t *testing.T) {
	for _, notRun := range []bool{false, true} {
		t.Run(map[bool]string{false: "timeout", true: "not-run"}[notRun], func(t *testing.T) {
			w := newWorld(t, ghURL)
			w.setConfig(ciCfg)
			w.forge("pushBeforeMerge", "other.txt")
			e := w.ciEnv().withForge(func(provider, dir string) Forge {
				return landedIncompleteForge{fakeForge: &fakeForge{w: w, provider: provider}, notRun: notRun}
			}, false)
			res, err := e.Train(bg, w.dir, TrainOpts{Targets: []string{"w1"}, Base: "main"})
			want := landing.GateVerifyTimeout
			if notRun {
				want = landing.GateCINotRun
			}
			if err != nil || res.Verdict != want || !res.Changed || !w.onOriginMain("work.txt") {
				t.Fatalf("incomplete landed CI must stop with %s: %+v %v", want, res, err)
			}
			if strings.Contains(res.Err, "nothing landed") {
				t.Errorf("stop must report the landing truthfully: %s", res.Err)
			}
			if _, err := os.Stat(filepath.Join(w.dir, ".git", "rota", "freeze.json")); !os.IsNotExist(err) {
				t.Fatalf("incomplete verification must not freeze: %v", err)
			}
		})
	}
}

// A repair of a frozen base runs what recovery runs: a docs or small change is
// not verified by its reduced tier, so it cannot clear a freeze whose checks it
// never ran (#4707).
func TestFreezeRepairRunsFullTiers(t *testing.T) {
	changes := []struct {
		tier, cfg string
		files     map[string]string
	}{
		{"docs", `"docs":["true"]}`, map[string]string{"README.md": "moved image"}},
		{"small", `"small":["true"]},"change":{"smallBelow":100,"smallPaths":["*.go"]}`, map[string]string{"x.go": "package x"}},
	}
	for _, c := range changes {
		for _, entry := range []string{"gate", "train"} {
			for _, e2e := range []string{"false", "echo e2e"} {
				t.Run(c.tier+"/"+entry+"/e2e "+e2e, func(t *testing.T) {
					w := tierWorld(t, c.files)
					w.setConfig(`{"test":{"full":["true"],"e2e":["` + e2e + `"],` + c.cfg + `}`)
					p := filepath.Join(w.dir, ".git", "rota", "freeze.json")
					if err := os.MkdirAll(filepath.Dir(p), 0755); err != nil {
						t.Fatal(err)
					}
					if err := os.WriteFile(p, []byte(`{"active":true,"base":"main","sha":"0123456789012345678901234567890123456789","checks":["false"],"repairPR":"7"}`), 0644); err != nil {
						t.Fatal(err)
					}
					var verdict, tier string
					var verified, skipped, notes []string
					if entry == "gate" {
						res, err := w.gate(false, GateOpts{})
						if err != nil {
							t.Fatal(err)
						}
						verdict, tier, verified, skipped, notes = res.Verdict, res.Tier, res.Verified, res.Skipped, res.Notes
					} else {
						res, err := w.train(TrainOpts{Targets: []string{"w1"}})
						if err != nil {
							t.Fatal(err)
						}
						verdict, tier, verified, skipped, notes = res.Verdict, res.Tier, res.Verified, res.Skipped, res.Notes
					}
					r, err := landfreeze.Read(p)
					if err != nil {
						t.Fatal(err)
					}
					want, active := landing.GatePass, false
					if e2e == "false" {
						want, active = landing.GateVerifyFailed, true
					}
					if verdict != want || r.Active != active {
						t.Fatalf("verdict %q active %v, want %q %v\n%s", verdict, r.Active, want, active, strings.Join(notes, "\n"))
					}
					if tier != c.tier || len(skipped) != 0 {
						t.Errorf("tier %q skipped %v, want %q and nothing skipped", tier, skipped, c.tier)
					}
					// The gate does not list test.e2e passes; the red e2e case proves it runs.
					if !active && !slices.Contains(verified, "true") {
						t.Errorf("cleared without the full tiers: verified %v", verified)
					}
					if !strings.Contains(strings.Join(notes, "\n"), "not applied: a landing freeze binds main") {
						t.Errorf("notes do not say why the tier was not applied:\n%s", strings.Join(notes, "\n"))
					}
				})
			}
		}
	}
}

// With test.full empty and test.e2e set, a repair whose e2e passes clears the
// freeze through the gate and through a train alike (#5150).
func TestFreezeClearEmptyFullE2EParity(t *testing.T) {
	for _, entry := range []string{"gate", "train"} {
		t.Run(entry, func(t *testing.T) {
			w := tierWorld(t, map[string]string{"README.md": "moved image"})
			w.setConfig(`{"test":{"full":[],"e2e":["echo e2e"]}}`)
			p := filepath.Join(w.dir, ".git", "rota", "freeze.json")
			if err := os.MkdirAll(filepath.Dir(p), 0755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(p, []byte(`{"active":true,"base":"main","sha":"0123456789012345678901234567890123456789","checks":["false"],"repairPR":"7"}`), 0644); err != nil {
				t.Fatal(err)
			}
			var verdict string
			if entry == "gate" {
				res, err := w.gate(false, GateOpts{})
				if err != nil {
					t.Fatal(err)
				}
				verdict = res.Verdict
			} else {
				res, err := w.train(TrainOpts{Targets: []string{"w1"}})
				if err != nil {
					t.Fatal(err)
				}
				verdict = res.Verdict
			}
			r, err := landfreeze.Read(p)
			if err != nil {
				t.Fatal(err)
			}
			if verdict != landing.GatePass || r.Active {
				t.Fatalf("verdict %q, freeze active %v; a passing e2e must clear the freeze", verdict, r.Active)
			}
		})
	}
}
