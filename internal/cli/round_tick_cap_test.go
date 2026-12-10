package cli

import (
	"context"
	"github.com/l4ci/rota/internal/config"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/l4ci/rota/internal/cfgdir"
	"github.com/l4ci/rota/internal/harness"
	"github.com/l4ci/rota/internal/host"
	"github.com/l4ci/rota/internal/limits"
	"github.com/l4ci/rota/internal/round"
	"github.com/l4ci/rota/internal/roundcfg"
	"github.com/l4ci/rota/internal/roundtick"
	"github.com/l4ci/rota/internal/worker"
)

// TestTickWithEveryAccountCoolingFillsNothingAndSaysWhy runs the real tick
// loop against the real quota cap (a cooling round.accounts pool read through its
// meters) and checks what `rota round tick` prints.
func TestTickWithEveryAccountCoolingFillsNothingAndSaysWhy(t *testing.T) {
	root := gitRepo(t)
	write(t, filepath.Join(root, ".rota", "config.json"),
		`{"round":{"dispatch":"herdr","accounts":[{"name":"a","configDir":"/nowhere"}],"roster":["ben"]}}`)
	set, err := roundcfg.FromConfig(config.Load(cfgdir.OSEnv(), root))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 10, 8, 12, 0, 0, 0, time.UTC)
	renv := round.Env{Worker: round.FromWorkerEnv(worker.Env{Config: diskConfig, Now: func() time.Time { return now }, Accounts: &worker.Accounts{Env: worker.Env{Config: diskConfig, Now: func() time.Time { return now }},
		Read: claudeReading(100, func() *time.Time { r := now.Add(time.Hour); return &r }(), 0)}})}

	assigned := 0
	e := roundtick.Env{
		Cap:       1,
		Reconcile: func(context.Context) (roundtick.Inspection, error) { return roundtick.Inspection{}, nil },
		Slots:     func() []roundtick.Slot { return []roundtick.Slot{{Name: "ben", State: "idle"}} },
		Candidates: func(context.Context) ([]round.Candidate, error) {
			return []round.Candidate{{ID: "#1"}}, nil
		},
		Assign: func(context.Context, string) ([]string, error) { assigned++; return []string{"ben"}, nil },
		Capped: quotaCapped(renv, root, set),
	}
	r, err := roundtick.Run(context.Background(), e)
	if err != nil {
		t.Fatal(err)
	}
	if assigned != 0 {
		t.Fatalf("a capped tick assigned %d", assigned)
	}
	if got := tickLines(r); !strings.HasPrefix(got, "capped\t") || !strings.Contains(got, "round.accounts") || !strings.Contains(got, "13:00") {
		t.Errorf("tick text %q", got)
	}
	if got, _ := tickData(r).Get("capped"); got == nil || got == "" {
		t.Errorf("tick data has no capped reason: %v", got)
	}
	if got := tickLines(roundtick.Result{}); got != "nothing to do" {
		t.Errorf("uncapped text %q", got)
	}
}

// The global cap stays open for Claude, but a Codex-pinned item cannot use
// either logged-limited login. Exercise the real assignment refusal through
// the tick, rather than supplying a pre-classified quota error.
func TestTickLoggedLimitsCapThePinnedHarness(t *testing.T) {
	f := newScopeFx(t, "warn", `,"dispatch":"herdr","harnesses":["claude","codex"],"accounts":[{"name":"a","configDir":"/nowhere"},{"kind":"codex","name":"c1","dir":"/h1"},{"kind":"codex","name":"c2","dir":"/h2"}]`)
	f.issues["2"] = strings.Replace(f.issues["2"], `"labels":[]`, `"labels":[{"name":"harness:codex"}]`, 1)
	now := time.Date(2026, 10, 8, 12, 0, 0, 0, time.UTC)
	f.deps.Now = func() time.Time { return now }
	f.deps.WorkerAccounts = func() *worker.Accounts {
		return &worker.Accounts{Env: worker.Env{Config: f.deps.Config, Now: f.deps.Now}, Read: claudeReading(10, nil, 0)}
	}
	oldWorker := f.deps.WorkerEnv
	f.deps.WorkerEnv = func() worker.Env {
		w := oldWorker()
		w.LookPath = func(name string) (string, error) { return "/fake/" + name, nil }
		w.Run = func(context.Context, string, []string, []string) (host.Result, error) {
			return host.Result{}, nil // codex login status succeeds
		}
		return w
	}
	for i, account := range []string{"c1", "c2"} {
		addLimit(t, f.root, limits.Entry{Kind: harness.Codex, Account: account, Status: limits.StatusWaiting,
			ResetsAt: limits.Time(now.Add(time.Duration(2-i) * time.Hour))})
	}
	ctx := context.Background()
	c := &Ctx{Deps: f.deps, ctx: ctx, holderPID: scopePID}
	renv := accountedRoundEnv(c, ctx, f.root)
	be, err := claimBoard(c, f.root, nil)
	if err != nil {
		t.Fatal(err)
	}
	if cap := renv.QuotaCap(ctx, f.root, renv.Round); cap.Reduced() {
		t.Fatalf("Claude still has headroom: %+v", cap)
	}
	attempts := 0
	r, err := roundtick.Run(ctx, roundtick.Env{
		Cap:       1,
		Reconcile: func(context.Context) (roundtick.Inspection, error) { return roundtick.Inspection{}, nil },
		Slots:     func() []roundtick.Slot { return []roundtick.Slot{{Name: "dana", State: "idle"}} },
		Candidates: func(context.Context) ([]round.Candidate, error) {
			return []round.Candidate{{ID: "2"}}, nil
		},
		Assign: func(ctx context.Context, id string) ([]string, error) {
			attempts++
			_, err := renv.Assign(ctx, f.root, be, round.AssignOpts{ID: id, Agent: "dana", AcceptOverlap: true})
			return nil, err
		},
		Capped: quotaCapped(renv, f.root, renv.Round),
	})
	if err != nil || attempts != 1 || !strings.Contains(r.Capped, "slots fill again at 2026-10-08 13:00 UTC") {
		t.Fatalf("tick: attempts %d, capped %q, err %v, needsYou %+v", attempts, r.Capped, err, r.NeedsYou)
	}
	if got := tickLines(r); !strings.HasPrefix(got, "capped\t") || !strings.Contains(got, "the codex harness") {
		t.Errorf("tick text %q", got)
	}
	if got, _ := tickData(r).Get("capped"); got != r.Capped {
		t.Errorf("tick data capped %v, want %q", got, r.Capped)
	}
}
