package worker

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/l4ci/rota/internal/git"
	"github.com/l4ci/rota/internal/landfreeze"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/l4ci/rota/internal/gittest"
	"github.com/l4ci/rota/internal/landing"
	"github.com/l4ci/rota/internal/ledger"
)

func TestBaseCheckAnchorsStayOnTheirBase(t *testing.T) {
	for _, fork := range []string{"before", "after"} {
		t.Run(fork, func(t *testing.T) {
			root, e, commits := bisectBaseFixture(t, true)
			e.Shell = func(context.Context, string, string) (string, int) { return "ok", 0 }
			if r, err := e.BaseCheck(bg, root, BaseCheckOpts{Base: "main", BaseSHA: commits[4]}); err != nil || r.Verdict != "green" {
				t.Fatalf("main anchor: %+v %v", r, err)
			}
			start := commits[0]
			if fork == "after" {
				start = commits[4]
			}
			gittest.Run(t, root, "checkout", "-qb", "release", start)
			if err := os.WriteFile(filepath.Join(root, "release.txt"), []byte("release"), 0644); err != nil {
				t.Fatal(err)
			}
			gittest.Run(t, root, "add", "release.txt")
			gittest.Run(t, root, "commit", "-qm", "release diverges")
			release := gittest.Run(t, root, "rev-parse", "HEAD")
			gittest.Run(t, root, "checkout", "-q", "main")
			gittest.Run(t, root, "commit", "--allow-empty", "-qm", "small after main anchor")
			main := gittest.Run(t, root, "rev-parse", "HEAD")
			if err := ledger.Append(root, ledger.Entry{TS: time.Now(), Kind: ledger.KindGate, Detail: ledger.GateDetailAt("pass", "small", nil, "", main)}); err != nil {
				t.Fatal(err)
			}
			if r, err := e.BaseCheck(bg, root, BaseCheckOpts{Base: "release", BaseSHA: release}); err != nil || r.Verdict != "green" {
				t.Fatalf("release check: %+v %v", r, err)
			}
			r, err := e.BaseCheck(bg, root, BaseCheckOpts{Base: "main", BaseSHA: main})
			if err != nil || r.Verdict != "reused" || r.Count != 1 {
				t.Fatalf("release changed main count/recovery: %+v %v", r, err)
			}
			rows, err := ledger.Load(root)
			if err != nil {
				t.Fatal(err)
			}
			for _, row := range rows {
				if row.Kind == ledger.KindBaseCheck {
					base, _ := row.Detail.Get("base")
					if base != "main" && base != "release" {
						t.Fatalf("base-check row lost its base: %+v", row)
					}
				}
			}
		})
	}
}

func TestBaseAnchorBadOptionalStateRecovers(t *testing.T) {
	for _, state := range []string{"missing-object", "unreadable", "divergent", "baseless-row"} {
		t.Run(state, func(t *testing.T) {
			root, e, commits := bisectBaseFixture(t, false)
			e.Shell = func(context.Context, string, string) (string, int) { return "ok", 0 }
			switch state {
			case "missing-object":
				rec := VerifiedBase{Base: "main", Commit: strings.Repeat("f", 40), Tree: "tree", By: VerifiedByGate, At: "2026-01-01T00:00:00Z", Commands: []string{"full-check"}}
				if err := RecordVerifiedBase(bg, e.Git, root, rec); err != nil {
					t.Fatal(err)
				}
			case "unreadable":
				p, err := verifiedBasePath(bg, e.Git, root)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.MkdirAll(p, 0755); err != nil {
					t.Fatal(err)
				}
			case "divergent":
				gittest.Run(t, root, "checkout", "-qb", "release", commits[0])
				gittest.Run(t, root, "commit", "--allow-empty", "-qm", "unrelated anchor")
				other := gittest.Run(t, root, "rev-parse", "HEAD")
				gittest.Run(t, root, "checkout", "-q", "main")
				rec := VerifiedBase{Base: "main", Commit: other, Tree: "tree", By: VerifiedByGate, At: "2026-01-01T00:00:00Z", Commands: []string{"full-check"}}
				if err := RecordVerifiedBase(bg, e.Git, root, rec); err != nil {
					t.Fatal(err)
				}
			case "baseless-row":
				if err := ledger.Append(root, ledger.Entry{TS: time.Now(), Kind: ledger.KindBaseCheck, Detail: ledger.BaseCheckDetail("", "green", commits[4], nil)}); err != nil {
					t.Fatal(err)
				}
			}
			r, err := e.BaseCheck(bg, root, BaseCheckOpts{Base: "main", BaseSHA: commits[4]})
			if err != nil || r.Verdict != "green" || r.Count != 5 {
				t.Fatalf("bad optional %s state prevented conservative recovery: %+v %v", state, r, err)
			}
		})
	}
}

func TestAutomaticBaseCheckSkipsNonProjectBase(t *testing.T) {
	for _, verb := range []string{"gate", "train"} {
		t.Run(verb, func(t *testing.T) {
			const cfg = `{"git":{"baseBranch":"main"},"test":{"full":["base-full"],"small":["member-small"],"baseEvery":5},"change":{"smallBelow":100,"smallPaths":["*.go"]}}`
			var w *world
			target := "w1"
			if verb == "gate" {
				w = tierWorld(t, map[string]string{"x.go": "changed"})
				w.setConfig(cfg)
				w.forge("base", "release")
			} else {
				w = tierTrainWorld(t, cfg, map[string]string{"b1": "b1.go"})
				target = "b1"
			}
			gittest.Run(t, w.dir, "checkout", "-qb", "release", "main")
			gittest.Run(t, w.dir, "push", "-q", "origin", "release")
			seedSmallLandings(t, w.dir, 5)
			e := w.env(false)
			var commands []string
			e.Shell = func(_ context.Context, _, command string) (string, int) {
				commands = append(commands, command)
				if command == "base-full" {
					return "red base", 1
				}
				return "ok", 0
			}
			var verdict string
			var err error
			if verb == "gate" {
				var r landing.GateResult
				r, err = e.Gate(bg, w.dir, GateOpts{Slot: target, Base: "release"})
				verdict = r.Verdict
			} else {
				var r landing.TrainResult
				r, err = e.Train(bg, w.dir, TrainOpts{Base: "release", Targets: []string{target}})
				verdict = r.Verdict
			}
			if err != nil || verdict != landing.GatePass || !slices.Equal(commands, []string{"member-small"}) {
				t.Fatalf("non-project %s ran automatic base check: verdict=%s commands=%q err=%v", verb, verdict, commands, err)
			}
		})
	}
}

func TestUnanchoredBaseRejectsForeignParent(t *testing.T) {
	root := gittest.NewRepo(t, "main")
	if err := os.MkdirAll(filepath.Join(root, ".rota"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, ".rota", "config.json"), []byte(`{"test":{"full":["full-check"]}}`), 0644); err != nil {
		t.Fatal(err)
	}
	gittest.Run(t, root, "checkout", "-qb", "release")
	gittest.Run(t, root, "commit", "--allow-empty", "-qm", "release one")
	gittest.Run(t, root, "commit", "--allow-empty", "-qm", "release two")
	foreign := gittest.Run(t, root, "rev-parse", "HEAD")
	gittest.Run(t, root, "checkout", "-q", "main")
	row := ledger.Entry{TS: time.Now(), Kind: ledger.KindGate, Detail: ledger.GateDetailAt("pass", "small", nil, "", foreign)}
	if err := ledger.Append(root, row); err != nil {
		t.Fatal(err)
	}
	e := Env{Config: diskConfig}.WithDefaults()
	a, err := e.baseAnchor(bg, root, "main", []ledger.Entry{row})
	if err != nil || a.SHA != "" || smallSince([]ledger.Entry{row}, a) != 1 {
		t.Fatalf("foreign fallback parent is unproven: %+v err=%v", a, err)
	}
	e.Shell = func(context.Context, string, string) (string, int) { return "ok", 0 }
	r, err := e.BaseCheck(bg, root, BaseCheckOpts{Base: "main", BaseSHA: gittest.Run(t, root, "rev-parse", "main")})
	if err != nil || r.Verdict != "green" {
		t.Fatalf("foreign landing prevented recovery: %+v %v", r, err)
	}
}

func reviewOverride(t *testing.T, root string) bool {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(root, ".git", "rota", "freeze.json"))
	if err != nil {
		t.Fatal(err)
	}
	var row map[string]any
	if err := json.Unmarshal(b, &row); err != nil {
		t.Fatal(err)
	}
	return row["baseCheckOverride"] == true
}

func reviewClear(t *testing.T, e Env, root string) {
	t.Helper()
	p := filepath.Join(root, ".git", "rota", "freeze.json")
	if err := os.MkdirAll(filepath.Dir(p), 0755); err != nil {
		t.Fatal(err)
	}
	sha := gittest.Run(t, root, "rev-parse", "main")
	if err := os.WriteFile(p, []byte(`{"active":true,"base":"main","sha":"`+sha+`","prs":["#99"],"checks":["base-full"]}`), 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Freeze(bg, root, FreezeOpts{Clear: true, Reason: "accepted known failure"}); err != nil {
		t.Fatal(err)
	}
}

func TestManualBaseOverrideSurvivesMultipleLandings(t *testing.T) {
	w := tierTrainWorld(t, `{"forge":{"provider":"local"},"test":{"full":["base-full"],"small":["member-small"],"baseEvery":1},"change":{"smallBelow":100,"smallPaths":["*.go"]}}`, map[string]string{"b1": "b1.go", "b2": "b2.go"})
	seedSmallLandings(t, w.dir, 5)
	e := w.env(false).WithDefaults()
	reviewClear(t, e, w.dir)
	var calls []string
	e.Shell = func(_ context.Context, _, command string) (string, int) {
		calls = append(calls, command)
		if command == "base-full" {
			return "red base", 1
		}
		return "ok", 0
	}
	for _, slot := range []string{"b1", "b2"} {
		r, err := e.Gate(bg, w.dir, GateOpts{Slot: slot, Base: "main"})
		if err != nil || r.Verdict != landing.GatePass {
			t.Fatalf("clear must persist for %s: %+v %v", slot, r, err)
		}
	}
	if !slices.Equal(calls, []string{"member-small", "member-small"}) || !reviewOverride(t, w.dir) {
		t.Fatalf("clear expired after a landing: calls=%q override=%v", calls, reviewOverride(t, w.dir))
	}
}

func TestManualBaseOverrideIgnoresStaleLocalSHA(t *testing.T) {
	w := tierWorld(t, map[string]string{"x.go": "changed"})
	w.setConfig(`{"test":{"full":["base-full"],"small":["member-small"],"baseEvery":1},"change":{"smallBelow":100,"smallPaths":["*.go"]}}`)
	seedSmallLandings(t, w.dir, 5)
	e := w.env(false).WithDefaults()
	reviewClear(t, e, w.dir)
	advanceMainOn(w, "remote-ahead.txt")
	var calls []string
	e.Shell = func(_ context.Context, _, command string) (string, int) {
		calls = append(calls, command)
		if command == "base-full" {
			return "red base", 1
		}
		return "ok", 0
	}
	r, err := e.Gate(bg, w.dir, GateOpts{Slot: "w1", Base: "main"})
	if err != nil || r.Verdict != landing.GatePass || !slices.Equal(calls, []string{"member-small"}) {
		t.Fatalf("stale local clearance failed: %+v calls=%q err=%v", r, calls, err)
	}
}

func TestManualBaseOverrideEndsOnVerification(t *testing.T) {
	for _, mode := range []string{"green", "reused", "repair"} {
		t.Run(mode, func(t *testing.T) {
			w := tierWorld(t, map[string]string{"x.go": "changed"})
			w.setConfig(`{"test":{"full":["base-full"],"baseEvery":1}}`)
			e := w.env(false).WithDefaults()
			reviewClear(t, e, w.dir)
			if !reviewOverride(t, w.dir) {
				t.Fatal("manual clear must persist a base-check override")
			}
			sha := gittest.Run(t, w.dir, "rev-parse", "main")
			if mode == "reused" {
				if err := RecordVerifiedBase(bg, e.Git, w.dir, VerifiedBase{Base: "main", Commit: sha, Tree: gittest.Run(t, w.dir, "rev-parse", "main^{tree}"), By: VerifiedByGate, At: "2026-01-01T00:00:00Z", Commands: []string{"base-full"}}); err != nil {
					t.Fatal(err)
				}
			}
			e.Shell = func(context.Context, string, string) (string, int) { return "ok", 0 }
			if mode == "repair" {
				r, err := e.Gate(bg, w.dir, GateOpts{Slot: "w1", Base: "main"})
				if err != nil || r.Verdict != landing.GatePass {
					t.Fatalf("repair=%+v %v", r, err)
				}
			} else {
				r, err := e.BaseCheck(bg, w.dir, BaseCheckOpts{Base: "main", BaseSHA: sha})
				if err != nil || r.Verdict != mode || !r.Changed {
					t.Fatalf("verification=%+v %v", r, err)
				}
			}
			if reviewOverride(t, w.dir) {
				t.Fatal("successful verification did not end inactive override")
			}
		})
	}
}

func TestManualBaseOverrideLandingParity(t *testing.T) {
	for _, c := range []struct {
		name, cfg, file, command string
		endsOverride             bool
	}{
		{"docs", `{"test":{"full":["full"],"docs":["docs"]}}`, "README.md", "docs", false},
		{"small", `{"test":{"full":["full"],"small":["small"]},"change":{"smallBelow":100,"smallPaths":["*.go"]}}`, "x.go", "small", false},
		{"e2e only", `{"test":{"full":[],"e2e":["e2e"]}}`, "x.go", "e2e", false},
		{"clean local full", `{"test":{"full":["full"]}}`, "x.go", "full", true},
	} {
		for _, entry := range []string{"gate", "train"} {
			t.Run(c.name+"/"+entry, func(t *testing.T) {
				w := tierWorld(t, map[string]string{c.file: "changed"})
				w.setConfig(c.cfg)
				e := w.env(false).WithDefaults()
				reviewClear(t, e, w.dir)
				if !reviewOverride(t, w.dir) {
					t.Fatal("fixture did not establish a manual override")
				}
				var calls []string
				e.Shell = func(_ context.Context, _, command string) (string, int) {
					calls = append(calls, command)
					return "ok", 0
				}
				if entry == "gate" {
					r, err := e.Gate(bg, w.dir, GateOpts{Slot: "w1", Base: "main"})
					if err != nil || r.Verdict != landing.GatePass || !r.Changed {
						t.Fatalf("gate: %+v %v", r, err)
					}
				} else {
					r, err := e.Train(bg, w.dir, TrainOpts{Targets: []string{"w1"}, Base: "main"})
					if err != nil || r.Verdict != landing.GatePass || !slices.Equal(r.Landed, []string{"w1"}) {
						t.Fatalf("train: %+v %v", r, err)
					}
				}
				if !slices.Equal(calls, []string{c.command}) {
					t.Fatalf("verification calls=%q, want %q", calls, []string{c.command})
				}
				frozen, err := e.Freeze(bg, w.dir, FreezeOpts{})
				if err != nil || frozen.Active || reviewOverride(t, w.dir) != !c.endsOverride {
					t.Fatalf("freeze=%+v err=%v, want inactive with override=%v", frozen, err, !c.endsOverride)
				}
				rec, match, reason, err := MatchVerifiedBase(bg, e.Git, w.dir, "main", e.GateConfig(w.dir).Full)
				if err != nil || match != c.endsOverride {
					t.Fatalf("verified base=%+v match=%v reason=%s err=%v, want match=%v", rec, match, reason, err, c.endsOverride)
				}
				if match && (rec.By != entry || rec.Commit != gittest.Run(t, w.dir, "rev-parse", "HEAD")) {
					t.Fatalf("verified base does not identify this %s landing: %+v", entry, rec)
				}
			})
		}
	}
}

func TestExplicitRedPreservesClearAndDoesNotDuplicateEscape(t *testing.T) {
	root, e, commits := bisectBaseFixture(t, true)
	first, err := e.BaseCheck(bg, root, BaseCheckOpts{Base: "main", BaseSHA: commits[4]})
	if err != nil || first.Culprit != "#103" {
		t.Fatalf("initial=%+v %v", first, err)
	}
	if _, err := e.Freeze(bg, root, FreezeOpts{Clear: true, Reason: "accepted"}); err != nil {
		t.Fatal(err)
	}
	before, err := e.Freeze(bg, root, FreezeOpts{})
	if err != nil {
		t.Fatal(err)
	}
	again, err := e.BaseCheck(bg, root, BaseCheckOpts{Base: "main", BaseSHA: commits[4]})
	if err != nil || again.Verdict != "red" || again.Culprit != "#103" {
		t.Fatalf("repeat=%+v %v", again, err)
	}
	after, err := e.Freeze(bg, root, FreezeOpts{})
	if err != nil || after.Active || !reviewOverride(t, root) || !slices.Equal(before.PRs, after.PRs) || before.Reason != after.Reason || before.CreatedAt != after.CreatedAt {
		t.Fatalf("red recheck revoked/lost manual clearance: before=%+v after=%+v err=%v", before, after, err)
	}
	rows, err := ledger.Load(root)
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, r := range rows {
		if r.Kind == ledger.KindEscape {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("same culprit emitted %d escapes, want 1", n)
	}
}

func TestFreshLandedFailureOverridesManualBaseBypass(t *testing.T) {
	w := newWorld(t, "")
	e := w.env(false).WithDefaults()
	reviewClear(t, e, w.dir)
	if err := e.freezeLandedFailure(bg, w.dir, "main", []string{"#100"}, []string{"fresh-e2e"}); err != nil {
		t.Fatal(err)
	}
	r, err := e.Freeze(bg, w.dir, FreezeOpts{})
	if err != nil || !r.Active || reviewOverride(t, w.dir) || !slices.Contains(r.PRs, "#100") {
		t.Fatalf("fresh landing failure must freeze despite periodic override: %+v %v", r, err)
	}
}

func TestBaseCheckSkipPrecedesOptionalState(t *testing.T) {
	for _, reason := range []string{"test.fullWhere ci", "test.full empty"} {
		for _, automatic := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/auto=%v", reason, automatic), func(t *testing.T) {
				root := gittest.NewRepo(t, "main")
				if err := os.MkdirAll(filepath.Join(root, ".rota", "ledger.jsonl"), 0755); err != nil {
					t.Fatal(err)
				}
				cfg := `{"test":{"full":[],"baseEvery":5}}`
				if reason == "test.fullWhere ci" {
					cfg = `{"test":{"full":["must-not-run"],"baseEvery":5,"fullWhere":"ci"}}`
				}
				if err := os.WriteFile(filepath.Join(root, ".rota", "config.json"), []byte(cfg), 0644); err != nil {
					t.Fatal(err)
				}
				gitCalls, shellCalls := 0, 0
				e := Env{Config: diskConfig, Git: func(ctx context.Context, dir string, args ...string) (git.Result, error) {
					gitCalls++
					return git.Exec(ctx, dir, args...)
				}, Shell: func(context.Context, string, string) (string, int) { shellCalls++; return "must not run", 1 }}.WithDefaults()
				var r BaseCheck
				var notes []string
				var err error
				if automatic {
					r, notes, err = e.checkDueBase(bg, root, "main", "unused", 1)
				} else {
					r, err = e.BaseCheck(bg, root, BaseCheckOpts{Base: "main", BaseSHA: "unused"})
					notes = []string{r.Line()}
				}
				if err != nil || r.Verdict != "skipped" || gitCalls != 0 || shellCalls != 0 || !strings.Contains(strings.Join(notes, "\n"), reason) {
					t.Fatalf("skip touched optional state: result=%+v notes=%q git=%d shell=%d err=%v", r, notes, gitCalls, shellCalls, err)
				}
			})
		}
	}
}

func TestExcludedSuccessAnchorsCadenceWithoutCleanEvidence(t *testing.T) {
	for _, flaky := range []bool{false, true} {
		for _, active := range []bool{false, true} {
			t.Run(fmt.Sprintf("flake=%v/active=%v", flaky, active), func(t *testing.T) {
				w := gateLedgerWorld(t, "known")
				if flaky {
					w.setConfig(`{"test":{"full":["known","new"]}}`)
				}
				w.setLedger(ledgerEntry("TestKnown", futureDay))
				seedSmallLandings(t, w.dir, 5)
				e := w.env(false).WithDefaults()
				reviewClear(t, e, w.dir)
				if active {
					p := filepath.Join(w.dir, ".git", "rota", "freeze.json")
					r, err := landfreeze.Read(p)
					if err != nil {
						t.Fatal(err)
					}
					r.Active = true
					r.BaseCheckOverride = false
					if err := landfreeze.Save(p, r); err != nil {
						t.Fatal(err)
					}
				}
				n := 0
				e.Shell = func(_ context.Context, _, command string) (string, int) {
					if command == "known" {
						return "--- FAIL: TestKnown (0.00s)\nFAIL\n", 1
					}
					n++
					if n == 1 {
						return "--- FAIL: TestNew (0.00s)\nFAIL\n", 1
					}
					return "recovered", 0
				}
				sha := gittest.Run(t, w.dir, "rev-parse", "main")
				r, err := e.BaseCheck(bg, w.dir, BaseCheckOpts{Base: "main", BaseSHA: sha})
				if err != nil {
					t.Fatal(err)
				}
				rows, err := ledger.Load(w.dir)
				if err != nil {
					t.Fatal(err)
				}
				a, err := e.baseAnchor(bg, w.dir, "main", rows)
				want := "green"
				if flaky {
					want = "flake"
				}
				if r.Verdict != want || !r.Excluded || err != nil || a.SHA != sha || smallSince(rows, a) != 0 {
					t.Fatalf("accepted exclusion did not anchor cadence: result=%+v anchor=%+v count=%d err=%v", r, a, smallSince(rows, a), err)
				}
				frozen, err := e.Freeze(bg, w.dir, FreezeOpts{})
				if err != nil || frozen.Active != active || frozen.BaseCheckOverride {
					t.Fatalf("accepted cadence changed active freeze or kept inactive override: %+v %v", frozen, err)
				}
				if _, match, _, _ := MatchVerifiedBase(bg, e.Git, w.dir, "main", e.GateConfig(w.dir).Full); match {
					t.Fatal("exclusion invented clean verification")
				}
			})
		}
	}
}

func TestDisabledBaseCheckDoesNotResolveOptionalState(t *testing.T) {
	calls := 0
	e := Env{Config: func(string) any { return decodeCfg(t, `{"test":{"baseEvery":0,"fullWhere":"ci"}}`) }, Git: func(context.Context, string, ...string) (git.Result, error) {
		calls++
		return git.Result{ExitCode: 1}, nil
	}}.WithDefaults()
	r, notes, err := e.checkDueBase(bg, t.TempDir(), "unresolved", "unused", 1)
	if err != nil || r.Verdict != "" || len(notes) != 0 || calls != 0 {
		t.Fatalf("disabled check must be silent and independent of git: %+v %q calls=%d err=%v", r, notes, calls, err)
	}
}
