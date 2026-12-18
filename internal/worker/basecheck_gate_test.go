package worker

import (
	"context"
	"errors"
	"fmt"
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

func seedSmallLandings(t *testing.T, root string, n int) {
	t.Helper()
	for i := 0; i < n; i++ {
		if err := ledger.Append(root, ledger.Entry{TS: time.Date(2026, 1, 1, 0, 0, i, 0, time.UTC), Kind: ledger.KindGate, Detail: ledger.GateDetailAt("pass", "small", nil, fmt.Sprint(i))}); err != nil {
			t.Fatal(err)
		}
	}
}

// This self-contained fixture also runs unchanged in the original base archive.
func TestBaseEveryMeasurements(t *testing.T) {
	for _, every := range []int{5, 0} {
		t.Run(fmt.Sprint(every), func(t *testing.T) {
			w := tierWorld(t, map[string]string{"x.go": "changed"})
			w.setConfig(fmt.Sprintf(`{"test":{"full":["base-full"],"small":["member-small"],"baseEvery":%d},"change":{"smallBelow":100,"smallPaths":["*.go"]}}`, every))
			seedSmallLandings(t, w.dir, 5)
			e := w.env(false)
			var commands []string
			e.Shell = func(_ context.Context, _, command string) (string, int) {
				commands = append(commands, command)
				return "ok", 0
			}
			res, err := e.Gate(bg, w.dir, GateOpts{Slot: "w1", Base: "main"})
			if err != nil || res.Verdict != landing.GatePass {
				t.Fatalf("gate=%+v err=%v", res, err)
			}
			baseRuns := 0
			for _, c := range commands {
				if c == "base-full" {
					baseRuns++
				}
			}
			want := 1
			if os.Getenv("ROTA_MEASURE_ORIGINAL_BASE") == "1" || every == 0 {
				want = 0
			}
			t.Logf("baseEvery=%d sixth-small base-runs=%d total-commands=%d commands=%q", every, baseRuns, len(commands), commands)
			if baseRuns != want || len(commands) != want+1 {
				t.Fatalf("base runs=%d total=%d want=%d/%d", baseRuns, len(commands), want, want+1)
			}
		})
	}
}

func TestGateWaitsForDueBaseCheck(t *testing.T) {
	w := tierWorld(t, map[string]string{"x.go": "changed"})
	w.setConfig(`{"test":{"full":["base-full"],"small":["member-small"],"baseEvery":5},"change":{"smallBelow":100,"smallPaths":["*.go"]}}`)
	seedSmallLandings(t, w.dir, 5)
	advanceMainOn(w, "remote-only.txt")
	base := gittest.Run(t, w.worker, "rev-parse", "main")
	if base == gittest.Run(t, w.dir, "rev-parse", "main") {
		t.Fatal("fixture did not move remote base")
	}
	e := w.env(false)
	var commands []string
	e.Shell = func(_ context.Context, dir, command string) (string, int) {
		commands = append(commands, command)
		if command == "base-full" && (dir == w.dir || gittest.Run(t, dir, "rev-parse", "HEAD") != base) {
			t.Fatalf("base check must use pinned scratch SHA %s: %s", base, dir)
		}
		return "ok", 0
	}
	res, err := e.Gate(bg, w.dir, GateOpts{Slot: "w1", Base: "main"})
	if err != nil || res.Verdict != landing.GatePass || !slices.Equal(commands, []string{"base-full", "member-small"}) || !strings.Contains(strings.Join(res.Notes, "\n"), "BASE-DUE main — 5 small-tier landings") {
		t.Fatalf("due gate=%+v commands=%q err=%v", res, commands, err)
	}
}

func TestGateBaseCheckRedRefuses(t *testing.T) {
	w := tierWorld(t, map[string]string{"x.go": "changed"})
	w.setConfig(`{"test":{"full":["base-full"],"small":["member-small"],"baseEvery":5},"change":{"smallBelow":100,"smallPaths":["*.go"]}}`)
	seedSmallLandings(t, w.dir, 5)
	before := gittest.Run(t, w.dir, "rev-parse", "main")
	e := w.env(false)
	var commands []string
	e.Shell = func(_ context.Context, _, command string) (string, int) {
		commands = append(commands, command)
		if command == "base-full" {
			return "red", 1
		}
		return "ok", 0
	}
	res, err := e.Gate(bg, w.dir, GateOpts{Slot: "w1", Base: "main"})
	if err != nil || res.Verdict != "base-due" || res.Changed || gittest.Run(t, w.dir, "rev-parse", "main") != before || !slices.Equal(commands, []string{"base-full", "base-full"}) {
		t.Fatalf("red due gate=%+v commands=%q err=%v", res, commands, err)
	}
	again, err := e.Gate(bg, w.dir, GateOpts{Slot: "w1", Base: "main"})
	if err != nil || again.Verdict != landing.GateFreeze || again.Changed || len(commands) != 2 {
		t.Fatalf("frozen gate should refuse without commands: %+v %q %v", again, commands, err)
	}
}

func TestTrainWaitsForDueBaseCheck(t *testing.T) {
	w := tierTrainWorld(t, `{"test":{"full":["base-full"],"small":["member-small"],"baseEvery":5},"change":{"smallBelow":100,"smallPaths":["*.go"]}}`, map[string]string{"b1": "b1.go", "b2": "b2.go", "b3": "b3.go"})
	seedSmallLandings(t, w.dir, 4)
	base := gittest.Run(t, w.dir, "rev-parse", "main")
	e := w.env(false)
	var commands []string
	e.Shell = func(_ context.Context, dir, command string) (string, int) {
		commands = append(commands, command)
		if command == "base-full" && gittest.Run(t, dir, "rev-parse", "HEAD") != base {
			t.Fatal("base check ran after scratch merge")
		}
		return "ok", 0
	}
	res, err := e.Train(bg, w.dir, TrainOpts{Base: "main", Targets: []string{"b1", "b2", "b3"}})
	if err != nil || res.Verdict != landing.GatePass || res.Tier != "small" || !slices.Equal(commands, []string{"base-full", "member-small"}) || len(res.Landed) != 3 {
		t.Fatalf("train=%+v commands=%q err=%v", res, commands, err)
	}
}

func TestBaseEveryZeroRunsNothing(t *testing.T) {
	w := tierWorld(t, map[string]string{"x.go": "changed"})
	w.setConfig(`{"test":{"full":["base-full"],"small":["member-small"],"baseEvery":0},"change":{"smallBelow":100,"smallPaths":["*.go"]}}`)
	seedSmallLandings(t, w.dir, 20)
	e := w.env(false)
	var commands []string
	e.Shell = func(_ context.Context, _, command string) (string, int) {
		commands = append(commands, command)
		return "ok", 0
	}
	res, err := e.Gate(bg, w.dir, GateOpts{Slot: "w1", Base: "main"})
	if err != nil || res.Verdict != landing.GatePass || !slices.Equal(commands, []string{"member-small"}) || strings.Contains(strings.Join(res.Notes, "\n"), "BASE-DUE") {
		t.Fatalf("disabled gate=%+v commands=%q err=%v", res, commands, err)
	}
}

func TestGateBaseCheckModesSkip(t *testing.T) {
	for _, tc := range []struct {
		name string
		opts GateOpts
		want int
	}{{"check-only", GateOpts{CheckOnly: true}, 0}, {"no-verify", GateOpts{NoVerify: true}, 0}, {"train-member", GateOpts{LandVerified: true}, 0}, {"land-lock-owned", GateOpts{HoldsLandLock: true}, 1}} {
		t.Run(tc.name, func(t *testing.T) {
			w := tierWorld(t, map[string]string{"x.go": "changed"})
			w.setConfig(`{"test":{"full":["base-full"],"small":["member-small"],"baseEvery":5},"change":{"smallBelow":100,"smallPaths":["*.go"]}}`)
			seedSmallLandings(t, w.dir, 5)
			e := w.env(false)
			var commands []string
			e.Shell = func(_ context.Context, _, command string) (string, int) {
				commands = append(commands, command)
				return "ok", 0
			}
			opts := tc.opts
			opts.Slot, opts.Base = "w1", "main"
			res, err := e.Gate(bg, w.dir, opts)
			if err != nil || len(commands) != tc.want || slices.Contains(commands, "base-full") || strings.Contains(strings.Join(res.Notes, "\n"), "BASE-DUE") {
				t.Fatalf("skipped gate=%+v commands=%q err=%v", res, commands, err)
			}
		})
	}
}

func TestGateBaseCheckCI(t *testing.T) {
	w := tierWorld(t, map[string]string{"x.go": "changed"})
	w.setConfig(`{"test":{"full":["base-full"],"fullWhere":"ci","ciChecks":["ci/test"],"small":["member-small"],"baseEvery":5},"change":{"smallBelow":100,"smallPaths":["*.go"]}}`)
	seedSmallLandings(t, w.dir, 5)
	e := w.ciEnv()
	calls := 0
	e.Shell = func(context.Context, string, string) (string, int) { calls++; return "must not run", 1 }
	res, err := e.Gate(bg, w.dir, GateOpts{Slot: "w1", Base: "main"})
	if err != nil || res.Verdict != landing.GatePass || calls != 0 || strings.Count(strings.Join(res.Notes, "\n"), "BASE-DUE skipped — test.fullWhere ci") != 1 {
		t.Fatalf("CI gate=%+v calls=%d err=%v", res, calls, err)
	}
}

func TestDueBaseCheckAdmitsFrozenRepair(t *testing.T) {
	for _, verb := range []string{"gate", "train"} {
		t.Run(verb, func(t *testing.T) {
			w := tierWorld(t, map[string]string{"x.go": "repair"})
			w.setConfig(`{"test":{"full":["repair-full"],"e2e":["repair-e2e"],"small":["member-small"],"baseEvery":1},"change":{"smallBelow":100,"smallPaths":["*.go"]}}`)
			seedSmallLandings(t, w.dir, 20)
			p := filepath.Join(w.dir, ".git", "rota", "freeze.json")
			if err := os.MkdirAll(filepath.Dir(p), 0755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(p, []byte(`{"active":true,"base":"main","sha":"0123456789012345678901234567890123456789","repairPR":"7"}`), 0644); err != nil {
				t.Fatal(err)
			}
			base := gittest.Run(t, w.dir, "rev-parse", "main")
			e := w.env(false)
			var commands []string
			e.Shell = func(_ context.Context, dir, command string) (string, int) {
				commands = append(commands, command)
				if gittest.Run(t, dir, "rev-parse", "HEAD") == base {
					return "base is still broken", 1
				}
				return "fixed", 0
			}
			var verdict string
			var notes []string
			if verb == "gate" {
				r, err := e.Gate(bg, w.dir, GateOpts{Slot: "w1", Base: "main"})
				if err != nil {
					t.Fatal(err)
				}
				verdict, notes = r.Verdict, r.Notes
			} else {
				r, err := e.Train(bg, w.dir, TrainOpts{Base: "main", Targets: []string{"w1"}})
				if err != nil {
					t.Fatal(err)
				}
				verdict, notes = r.Verdict, r.Notes
			}
			f, err := landfreeze.Read(p)
			if err != nil || f.Active || verdict != landing.GatePass || !slices.Equal(commands, []string{"repair-full", "repair-e2e"}) || strings.Contains(strings.Join(notes, "\n"), "BASE-DUE") {
				t.Fatalf("repair verdict=%s commands=%q freeze=%+v err=%v notes=%q", verdict, commands, f, err, notes)
			}
		})
	}
}

func TestTrainBaseCheckRedRefuses(t *testing.T) {
	w := tierTrainWorld(t, `{"test":{"full":["base-full"],"small":["member-small"],"baseEvery":5},"change":{"smallBelow":100,"smallPaths":["*.go"]}}`, map[string]string{"b1": "b1.go", "b2": "b2.go", "b3": "b3.go"})
	seedSmallLandings(t, w.dir, 4)
	before := gittest.Run(t, w.dir, "rev-parse", "main")
	e := w.env(false)
	var commands []string
	e.Shell = func(_ context.Context, _, command string) (string, int) {
		commands = append(commands, command)
		return "red", 1
	}
	r, err := e.Train(bg, w.dir, TrainOpts{Base: "main", Targets: []string{"b1", "b2", "b3"}})
	if err != nil || r.Verdict != "base-due" || !r.Refused(err) || r.Changed || len(r.Culprits) != 0 || r.Culprit != "" || len(r.Landed) != 0 || !slices.Equal(commands, []string{"base-full", "base-full"}) || gittest.Run(t, w.dir, "rev-parse", "main") != before {
		t.Fatalf("red base blamed/landed train: %+v commands=%q err=%v", r, commands, err)
	}
	again, err := e.Train(bg, w.dir, TrainOpts{Base: "main", Targets: []string{"b1", "b2", "b3"}})
	if err != nil || again.Verdict != landing.GateFreeze || again.Changed || len(commands) != 2 {
		t.Fatalf("frozen train should refuse without commands: %+v %q %v", again, commands, err)
	}
}

func TestBaseDueThreshold(t *testing.T) {
	for _, tc := range []struct {
		count, adding int
		want          bool
	}{{4, 1, false}, {5, 1, true}, {4, 3, true}, {5, 0, false}, {6, 0, true}} {
		t.Run(fmt.Sprintf("%d+%d", tc.count, tc.adding), func(t *testing.T) {
			w := newWorld(t, "")
			w.setConfig(`{"test":{"baseEvery":5}}`)
			seedSmallLandings(t, w.dir, tc.count)
			count, due, err := w.env(false).baseDue(bg, w.dir, "main", tc.adding)
			if err != nil || count != tc.count || due != tc.want {
				t.Fatalf("count=%d due=%v err=%v", count, due, err)
			}
		})
	}
}

func TestIntegrationBuildSkipsDueBaseCheck(t *testing.T) {
	w := integrationWorld(t)
	w.setConfig(`{"test":{"full":["integration-full"],"baseEvery":1}}`)
	seedSmallLandings(t, w.dir, 5)
	base := gittest.Run(t, w.dir, "rev-parse", "main")
	e := w.env(false)
	baseRuns, total := 0, 0
	e.Shell = func(_ context.Context, dir, cmd string) (string, int) {
		total++
		if gittest.Run(t, dir, "rev-parse", "HEAD") == base {
			baseRuns++
		}
		return "ok", 0
	}
	r, err := e.Train(bg, w.dir, TrainOpts{Base: "main", Targets: []string{"7", "8"}, Integration: "a"})
	if err != nil || r.Verdict != landing.GatePass || baseRuns != 0 || total != 1 || strings.Contains(strings.Join(r.Notes, "\n"), "BASE-DUE") {
		t.Fatalf("integration build must leave base checks to landing: result=%+v baseRuns=%d total=%d err=%v", r, baseRuns, total, err)
	}
}

func TestManualFreezeClearAllowsDueLandingUntilVerification(t *testing.T) {
	w := tierWorld(t, map[string]string{"x.go": "repair bypass"})
	w.setConfig(`{"test":{"full":["base-full"],"small":["member-small"],"baseEvery":5},"change":{"smallBelow":100,"smallPaths":["*.go"]}}`)
	seedSmallLandings(t, w.dir, 5)
	before := gittest.Run(t, w.dir, "rev-parse", "main")
	p := filepath.Join(w.dir, ".git", "rota", "freeze.json")
	if err := os.MkdirAll(filepath.Dir(p), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(`{"active":true,"base":"main","sha":"`+before+`","prs":["#99"],"checks":["base-full"]}`), 0644); err != nil {
		t.Fatal(err)
	}
	e := w.env(false)
	var commands []string
	e.Shell = func(_ context.Context, _, command string) (string, int) {
		commands = append(commands, command)
		if command == "base-full" {
			return "persistent red", 1
		}
		return "ok", 0
	}
	if _, err := e.Freeze(bg, w.dir, FreezeOpts{Clear: true, Reason: "known failure accepted"}); err != nil {
		t.Fatal(err)
	}
	r, err := e.Gate(bg, w.dir, GateOpts{Slot: "w1", Base: "main"})
	if err != nil || r.Verdict != landing.GatePass || !slices.Equal(commands, []string{"member-small"}) {
		t.Fatalf("manual clear must allow the next due landing: result=%+v commands=%q err=%v", r, commands, err)
	}
	next := gittest.Run(t, w.dir, "rev-parse", "main")
	if next == before {
		t.Fatal("fixture did not land")
	}
	checked, _, err := e.checkDueBase(bg, w.dir, "main", next, 1)
	if err != nil || checked.Verdict != "" {
		t.Fatalf("clear override expired on changed base: %+v %v", checked, err)
	}
}

func TestGateBaseCheckFlakeContinues(t *testing.T) {
	w := tierWorld(t, map[string]string{"x.go": "changed"})
	w.setConfig(`{"test":{"full":["base-full"],"small":["member-small"],"baseEvery":5},"change":{"smallBelow":100,"smallPaths":["*.go"]}}`)
	seedSmallLandings(t, w.dir, 5)
	e := w.env(false)
	var commands []string
	e.Shell = func(_ context.Context, _, command string) (string, int) {
		commands = append(commands, command)
		if len(commands) == 1 {
			return baseBrokenOutput, 1
		}
		return "recovered", 0
	}
	r, err := e.Gate(bg, w.dir, GateOpts{Slot: "w1", Base: "main"})
	if err != nil || r.Verdict != landing.GatePass || !slices.Equal(commands, []string{"base-full", "base-full", "member-small"}) || !strings.Contains(strings.Join(r.Notes, "\n"), "BASE-CHECK flake") {
		t.Fatalf("flake blocked landing: %+v commands=%q err=%v", r, commands, err)
	}
}

func TestDueBaseDiagnosisUndeterminedHoldsTarget(t *testing.T) {
	const cfg = `{"test":{"full":["base-full"],"small":["member-small"],"baseEvery":5},"change":{"smallBelow":100,"smallPaths":["*.go"]}}`
	for _, verb := range []string{"gate", "train"} {
		t.Run(verb, func(t *testing.T) {
			var w *world
			target := "w1"
			if verb == "gate" {
				w = tierWorld(t, map[string]string{"x.go": "changed"})
				w.setConfig(cfg)
			} else {
				w = tierTrainWorld(t, cfg, map[string]string{"b1": "b1.go"})
				target = "b1"
			}
			e := w.env(false).WithDefaults()
			base := gittest.Run(t, w.dir, "rev-parse", "main")
			// Legacy rows lack mergeCommit and therefore count conservatively even
			// when the verified commit has no corresponding gate row in the ledger.
			seedSmallLandings(t, w.dir, 5)
			rec := VerifiedBase{Base: "main", Commit: base, Tree: gittest.Run(t, w.dir, "rev-parse", "main^{tree}"), By: VerifiedByGate, At: "2026-01-01T00:00:00Z", Commands: []string{"older-command"}}
			if err := RecordVerifiedBase(bg, e.Git, w.dir, rec); err != nil {
				t.Fatal(err)
			}
			var commands []string
			e.Shell = func(_ context.Context, _, command string) (string, int) {
				commands = append(commands, command)
				if command == "base-full" {
					return "persistent red", 1
				}
				return "ok", 0
			}
			var verdict, detail, culprit string
			var changed bool
			var culpritMembers int
			var runErr error
			if verb == "gate" {
				r, err := e.Gate(bg, w.dir, GateOpts{Slot: target, Base: "main"})
				verdict, detail, changed, runErr = r.Verdict, r.Err, r.Changed, err
			} else {
				r, err := e.Train(bg, w.dir, TrainOpts{Base: "main", Targets: []string{target}})
				verdict, detail, changed, runErr = r.Verdict, r.Err, r.Changed, err
				culprit, culpritMembers = r.Culprit, len(r.Culprits)
			}
			if runErr != nil || verdict != landing.GateBaseDue || changed || culprit != "" || culpritMembers != 0 || !strings.Contains(detail, "culprit undetermined") {
				t.Fatalf("undetermined base diagnosis must hold the waiting target without blame: verdict=%s changed=%v culprit=%q culpritMembers=%d detail=%q err=%v", verdict, changed, culprit, culpritMembers, detail, runErr)
			}
			if !slices.Equal(commands, []string{"base-full", "base-full"}) || gittest.Run(t, w.dir, "rev-parse", "main") != base {
				t.Fatalf("undetermined base diagnosis must not verify or land the target: commands=%q", commands)
			}
			rows, err := ledger.Load(w.dir)
			if err != nil {
				t.Fatal(err)
			}
			for _, row := range rows {
				if row.Kind == ledger.KindEscape || row.Kind == ledger.KindBaseCheck {
					t.Fatalf("undetermined diagnosis wrote evidence: %+v", row)
				}
			}
			frozen, err := landfreeze.Load(bg, e.Git, w.dir)
			if err != nil || frozen != nil {
				t.Fatalf("undetermined diagnosis wrote a freeze: %+v err=%v", frozen, err)
			}
			got, match, _, err := MatchVerifiedBase(bg, e.Git, w.dir, "main", []string{"older-command"})
			if err != nil || !match || got.Commit != rec.Commit || got.At != rec.At {
				t.Fatalf("undetermined diagnosis moved the verified anchor: %+v match=%v err=%v", got, match, err)
			}
		})
	}
}

func TestDueBaseDiagnosisCancellationPropagates(t *testing.T) {
	const cfg = `{"test":{"full":["base-full"],"small":["member-small"],"baseEvery":5},"change":{"smallBelow":100,"smallPaths":["*.go"]}}`
	for _, verb := range []string{"gate", "train"} {
		t.Run(verb, func(t *testing.T) {
			var w *world
			target := "w1"
			if verb == "gate" {
				w = tierWorld(t, map[string]string{"x.go": "changed"})
				w.setConfig(cfg)
			} else {
				w = tierTrainWorld(t, cfg, map[string]string{"b1": "b1.go"})
				target = "b1"
			}
			seedSmallLandings(t, w.dir, 5)
			e := w.env(false)
			ctx, cancel := context.WithCancel(bg)
			defer cancel()
			e.Shell = func(context.Context, string, string) (string, int) { cancel(); return "cancelled", 127 }
			var runErr error
			var verdict string
			if verb == "gate" {
				r, err := e.Gate(ctx, w.dir, GateOpts{Slot: target, Base: "main"})
				runErr, verdict = err, r.Verdict
			} else {
				r, err := e.Train(ctx, w.dir, TrainOpts{Base: "main", Targets: []string{target}})
				runErr, verdict = err, r.Verdict
			}
			// Train's public boundary translates cancellation into its existing
			// cancelled result; Gate propagates the context error directly.
			if verb == "train" {
				if runErr != nil || verdict != landing.GateCancelled {
					t.Fatalf("train cancellation changed: verdict=%s err=%v", verdict, runErr)
				}
			} else if !errors.Is(runErr, context.Canceled) || verdict == landing.GateBaseDue {
				t.Fatalf("gate cancellation became an expected refusal: verdict=%s err=%v", verdict, runErr)
			}
		})
	}
}
