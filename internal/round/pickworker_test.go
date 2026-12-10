package round

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"os"
	"path/filepath"

	"github.com/l4ci/rota/internal/blockedby"
	"github.com/l4ci/rota/internal/cfgdir"
	"github.com/l4ci/rota/internal/config"
	"github.com/l4ci/rota/internal/harness"
	"github.com/l4ci/rota/internal/limits"
	"github.com/l4ci/rota/internal/proc"
	"github.com/l4ci/rota/internal/roundcfg"
	"github.com/l4ci/rota/internal/worker"
)

// poolCfg is a pool of one Claude and two codex accounts, and a codex tier map.
const poolCfg = `{"round":{"dispatch":"herdr","harnesses":["claude","codex"],"accounts":[{"name":"a","configDir":"/nowhere"},{"kind":"codex","name":"c1","dir":"/h1"},{"kind":"codex","name":"c2","dir":"/h2"}],"tiers":{"codex":{"light":"c-l","standard":"c-s","heavy":"c-h"}}}}`

// poolRig fakes the meters of both kinds: used is each account's highest used
// percent (Claude's five-hour window, codex's weekly one), 100 = spent with a
// reset an hour ahead, a missing account reads as unknown.
type poolRig struct {
	used  map[string]float64
	reads atomic.Int32
	// skew moves the clock the readers and the env share. A reading is reused
	// for five minutes, so a test that changes used after a first read moves
	// the clock past that to see the change.
	skew time.Duration
}

func (f *assignFixture) pool(t *testing.T, cfg string, used map[string]float64) *poolRig {
	t.Helper()
	f.config(t, cfg)
	f.env.Forge = f.be.asForge()
	(&codexRig{version: "codex-cli 0.159.2\n", loggedIn: true}).install(f)
	f.host.name = "herdr"
	r := &poolRig{used: used}
	now := func() time.Time { return quotaNow.Add(r.skew) }
	withNow(&f.env, now)
	f.env = f.env.WithAccounts(&worker.Accounts{Env: worker.Env{Config: diskConfig, Now: now},
		Login: harness.Credentials{GOOS: "darwin", Run: func(context.Context, proc.Cmd) (proc.Result, error) {
			return proc.Result{Stdout: `{"claudeAiOauth":{"accessToken":"t"}}`}, nil
		}},
		Read: func(_ context.Context, _ harness.QuotaReporter, req harness.QuotaRequest, _ harness.QuotaOptions) harness.QuotaSnapshot {
			u, ok := r.used[req.Name]
			if !ok {
				return unreadable
			}
			var reset *time.Time
			if u >= 100 {
				at := quotaNow.Add(time.Hour)
				reset = &at
			}
			return fiveHourOf(u, reset)
		}})
	f.env.Quotas = &worker.Quotas{Env: worker.Env{Config: diskConfig, Now: now, Home: func() (string, error) { return "/home/x", nil }},
		Options: harness.QuotaOptions{Now: now},
		Read: func(_ context.Context, _ harness.QuotaReporter, req harness.QuotaRequest, _ harness.QuotaOptions) harness.QuotaSnapshot {
			r.reads.Add(1)
			s := harness.QuotaSnapshot{Kind: harness.Codex, Name: req.Name, Status: "unavailable", Reason: "fake: unreadable", Windows: []harness.QuotaWindow{}}
			name := req.Name
			if req.Ambient {
				name = ""
			}
			if u, ok := r.used[name]; ok {
				mins, reset := 10080, quotaNow.Add(time.Hour)
				s.Status, s.Reason = "available", ""
				s.Windows = []harness.QuotaWindow{{DurationMins: &mins, UsedPercent: &u, ResetsAt: &reset, Status: "available"}}
			}
			return s
		}}
	return r
}

// place runs the shared preflight for item 12 on slot ben, which ran under
// claude account a (or none when cur is "").
func (f *assignFixture) place(t *testing.T, mod func(*preflightIn)) (preflightOut, error) {
	t.Helper()
	in := preflightIn{Item: f.be.items["12"], Settings: f.set, Tier: "standard", Slot: "ben", SlotKind: harness.Claude, SlotAccount: "a"}
	if mod != nil {
		mod(&in)
	}
	return f.env.preflight(bg, f.root, f.be, in)
}

func wantPlacement(t *testing.T, pf preflightOut, err error, kind, account string, kept bool) {
	t.Helper()
	if err != nil {
		t.Fatalf("preflight: %v", err)
	}
	if pf.Placement == nil || pf.Kind != kind || pf.Placement.Account != account || pf.Placement.Kept != kept {
		t.Fatalf("kind %q placement %+v, want %s/%s kept=%v", pf.Kind, pf.Placement, kind, account, kept)
	}
}

// AC-1: with no pick the account with the most headroom wins across harnesses,
// and the slot moves when it is ahead by the margin.
func TestPlaceMovesToTheBestAccountOfAnotherHarness(t *testing.T) {
	f := newAssignFixture(t)
	f.pool(t, poolCfg, map[string]float64{"a": 70, "c1": 20, "c2": 60})
	pf, err := f.place(t, nil)
	wantPlacement(t, pf, err, harness.Codex, "c1", false)
	if pf.KindSource != KindFromUsage || pf.Model != "c-s" {
		t.Errorf("source %q model %q", pf.KindSource, pf.Model)
	}
	if h := pf.Placement.Headroom; h == nil || *h != 80 {
		t.Errorf("headroom %v", h)
	}
	if got := pf.Placement.String(); !strings.Contains(got, "c1 (codex, headroom 80%) moved") {
		t.Errorf("output %q", got)
	}
}

// AC-3: a gap below the margin keeps the account; an unknown best never wins;
// a cooling current moves.
func TestPlaceKeepsAnAccountWithinTheMargin(t *testing.T) {
	for name, c := range map[string]struct {
		used     map[string]float64
		kind, to string
		kept     bool
	}{
		"gap 15 at margin 20 keeps":    {map[string]float64{"a": 40, "c1": 25, "c2": 90}, harness.Claude, "a", true},
		"unknown best keeps":           {map[string]float64{"a": 90}, harness.Claude, "a", true},
		"cooling current moves":        {map[string]float64{"a": 100, "c1": 90, "c2": 95}, harness.Codex, "c1", false},
		"best known beats unknown cur": {map[string]float64{"c1": 10, "c2": 10}, harness.Claude, "a", true},
	} {
		t.Run(name, func(t *testing.T) {
			f := newAssignFixture(t)
			f.pool(t, poolCfg, c.used)
			pf, err := f.place(t, nil)
			wantPlacement(t, pf, err, c.kind, c.to, c.kept)
		})
	}
}

// AC-4: margin 0 never moves a usable account.
func TestPlaceMarginZeroKeeps(t *testing.T) {
	f := newAssignFixture(t)
	f.pool(t, strings.Replace(poolCfg, `"round":{`, `"round":{"accountRebalanceMargin":0,`, 1), map[string]float64{"a": 99, "c1": 1, "c2": 1})
	pf, err := f.place(t, nil)
	wantPlacement(t, pf, err, harness.Claude, "a", true)
}

// AC-2: a harness: label or --kind leaves one kind's accounts; none usable is
// a quota refusal naming the restriction. A model names the kind whose tiers hold it.
func TestPlaceRestrictions(t *testing.T) {
	t.Run("harness label", func(t *testing.T) {
		f := newAssignFixture(t)
		f.pool(t, poolCfg, map[string]float64{"a": 90, "c1": 5, "c2": 5})
		f.labelled("12", "harness:claude")
		pf, err := f.place(t, nil)
		wantPlacement(t, pf, err, harness.Claude, "a", true)
		if pf.KindSource != KindFromLabel {
			t.Errorf("source %q", pf.KindSource)
		}
	})
	t.Run("--kind", func(t *testing.T) {
		f := newAssignFixture(t)
		f.pool(t, poolCfg, map[string]float64{"a": 5, "c1": 95, "c2": 50})
		pf, err := f.place(t, func(in *preflightIn) { in.FlagKind = harness.Codex })
		wantPlacement(t, pf, err, harness.Codex, "c2", false)
	})
	t.Run("every account of the kind cooling refuses", func(t *testing.T) {
		f := newAssignFixture(t)
		f.pool(t, poolCfg, map[string]float64{"a": 100, "c1": 5, "c2": 5})
		f.labelled("12", "harness:claude")
		_, err := f.place(t, nil)
		if by := blockedBy(t, err); by != blockedby.Quota || !strings.Contains(err.Error(), "cooling down") || !strings.Contains(err.Error(), "the claude harness") {
			t.Fatalf("err %v", err)
		}
	})
	t.Run("model label names the owning kind", func(t *testing.T) {
		f := newAssignFixture(t)
		f.pool(t, poolCfg, map[string]float64{"a": 5, "c1": 95, "c2": 40})
		f.labelled("12", "model:c-s")
		pf, err := f.place(t, nil)
		wantPlacement(t, pf, err, harness.Codex, "c2", false)
		if pf.Model != "c-s" {
			t.Errorf("model %q", pf.Model)
		}
	})
	t.Run("--model of the claude tier map", func(t *testing.T) {
		f := newAssignFixture(t)
		f.pool(t, poolCfg, map[string]float64{"a": 95, "c1": 5, "c2": 5})
		claudeModel := f.set.Model(harness.Claude, "standard")
		pf, err := f.place(t, func(in *preflightIn) { in.FlagModel = claudeModel })
		wantPlacement(t, pf, err, harness.Claude, "a", true)
	})
}

// One tick fills several slots off one reading: equal accounts take one slot
// each instead of all landing on the first.
func TestPlaceSpreadsFreshSlotsAcrossEqualAccounts(t *testing.T) {
	f := newAssignFixture(t)
	f.pool(t, poolCfg, map[string]float64{"a": 50, "c1": 50, "c2": 50})
	got := map[string]int{}
	for _, slot := range []string{"ben", "dana"} {
		res, err := f.assign("12", slot, func(o *AssignOpts) { o.ID = map[string]string{"ben": "12", "dana": "13"}[slot] })
		if err != nil {
			t.Fatalf("assign on %s: %v", slot, err)
		}
		got[res.Placement.Kind+"/"+res.Account]++
	}
	if len(got) != 2 {
		t.Fatalf("both slots on one account: %v", got)
	}
}

// AC-5: a slot moved to codex starts on codex's tier model, and the account is
// the slot's home account for the dispatch.
func TestAssignMovesTheSlotToCodex(t *testing.T) {
	f := newAssignFixture(t)
	f.pool(t, poolCfg, map[string]float64{"a": 90, "c1": 10, "c2": 40})
	res, err := f.assign("12", "ben", nil)
	if err != nil {
		t.Fatal(err)
	}
	if res.Kind != harness.Codex || res.KindSource != KindFromUsage || res.Model != "c-s" || res.Account != "c1" {
		t.Fatalf("%+v", res)
	}
	s := worker.LoadRegistryTolerant(f.root).Slot("ben")
	if s.Kind() != harness.Codex || s.AccountFor("") != "c1" {
		t.Errorf("slot kind %q home account %q", s.Kind(), s.AccountFor(""))
	}
	if f.be.items["12"].Labels != nil && len(f.be.items["12"].Labels) > 0 {
		for _, l := range f.be.items["12"].Labels {
			if strings.HasPrefix(l, "harness:") {
				t.Errorf("a usage pick must not pin the issue: %v", f.be.items["12"].Labels)
			}
		}
	}
}

// AC-6: a slot resuming its issue is not re-placed (it keeps its harness and
// account); a transfer keeps the receiver's.
func TestPlaceResumeAndTransferKeepTheAccount(t *testing.T) {
	for name, mod := range map[string]func(*preflightIn){
		"resuming": func(in *preflightIn) { in.Resuming = true },
		"transfer": func(in *preflightIn) { in.NoFallback = true },
	} {
		t.Run(name, func(t *testing.T) {
			f := newAssignFixture(t)
			// b is far ahead of a within the same kind: only Keep stops the move.
			f.pool(t, strings.Replace(poolCfg, `"accounts":[`, `"accounts":[{"name":"b","configDir":"/nowhere"},`, 1), map[string]float64{"a": 95, "b": 1, "c1": 1, "c2": 1})
			pf, err := f.place(t, mod)
			if name == "resuming" {
				if err != nil || pf.Placement != nil || pf.Kind != harness.Claude {
					t.Fatalf("%v %+v", err, pf)
				}
				return
			}
			wantPlacement(t, pf, err, harness.Claude, "a", true)
		})
	}
}

// Codex readings are cached: a second placement does not read the accounts again.
func TestCodexReadingsAreCached(t *testing.T) {
	f := newAssignFixture(t)
	r := f.pool(t, poolCfg, map[string]float64{"a": 50, "c1": 50, "c2": 50})
	for range 3 {
		if _, err := f.place(t, nil); err != nil {
			t.Fatal(err)
		}
	}
	if n := r.reads.Load(); n != 2 {
		t.Fatalf("%d codex reads for two accounts over three placements", n)
	}
}

// A failed read is unknown: it never beats a known account and never refuses.
func TestPlaceTreatsAFailedCodexReadAsUnknown(t *testing.T) {
	f := newAssignFixture(t)
	f.pool(t, poolCfg, map[string]float64{"a": 90})
	pf, err := f.place(t, func(in *preflightIn) { in.SlotKind, in.SlotAccount = "", "" })
	wantPlacement(t, pf, err, harness.Claude, "a", false)
}

func TestAssignLoggedLimitsRefuseAsQuota(t *testing.T) {
	f := newAssignFixture(t)
	f.pool(t, poolCfg, map[string]float64{"a": 10})
	f.labelled("12", "harness:codex")
	logCodexPoolLimits(t, f.root)
	if c := f.env.QuotaCap(bg, f.root, f.set); c.Reduced() {
		t.Fatalf("Claude still has headroom: %+v", c)
	}
	_, err := f.assign("12", "ben", nil)
	if by := blockedBy(t, err); by != blockedby.Quota {
		t.Fatalf("blockedBy %q, want quota: %v", by, err)
	}
	for _, want := range []string{"the codex harness", "round.accounts", "slots fill again at 2026-10-08 13:00 UTC", "c1", "c2"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("refusal %q lacks %q", err, want)
		}
	}
	if len(f.be.claims) != 0 || len(f.host.spawned) != 0 {
		t.Fatalf("refusal claimed or dispatched: claims %v, spawns %v", f.be.claims, f.host.spawned)
	}
}

func logCodexPoolLimits(t *testing.T, root string) {
	t.Helper()
	for i, account := range []string{"c1", "c2"} {
		if _, err := limits.Append(root, limits.Entry{Kind: harness.Codex, Account: account, Status: limits.StatusWaiting,
			ResetsAt: limits.Time(quotaNow.Add(time.Duration(2-i) * time.Hour))}); err != nil {
			t.Fatal(err)
		}
	}
}

func TestAssignLoggedLimitsKeepLoginProblems(t *testing.T) {
	f := newAssignFixture(t)
	f.pool(t, poolCfg, map[string]float64{"a": 10})
	f.env.Worker = loggedOut{f.env.Worker, "/h"}
	f.labelled("12", "harness:codex")
	logCodexPoolLimits(t, f.root)
	_, err := f.assign("12", "ben", nil)
	if by := blockedBy(t, err); by != blockedby.NoLogin {
		t.Fatalf("blockedBy %q, want no login: %v", by, err)
	}
	for _, want := range []string{"codex c1: no login (not logged in)", "codex c2: no login (not logged in)"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("refusal %q lacks %q", err, want)
		}
	}
	if strings.Contains(err.Error(), "cooling") || strings.Contains(err.Error(), "limited until") {
		t.Errorf("login problems hidden by limit log: %v", err)
	}
}

func TestAssignIgnoresInapplicableLoggedLimits(t *testing.T) {
	for _, tc := range []struct {
		name, kind, account string
		reset               time.Time
	}{
		{"usage meter wins", harness.Claude, "a", quotaNow.Add(time.Hour)},
		{"expired limit", harness.Codex, "c1", quotaNow.Add(-time.Hour)},
		{"unnamed limit", harness.Codex, "", quotaNow.Add(time.Hour)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newAssignFixture(t)
			f.pool(t, poolCfg, map[string]float64{"a": 10})
			f.labelled("12", "harness:"+tc.kind)
			if _, err := limits.Append(f.root, limits.Entry{Kind: tc.kind, Account: tc.account, Status: limits.StatusWaiting,
				ResetsAt: limits.Time(tc.reset)}); err != nil {
				t.Fatal(err)
			}
			res, err := f.assign("12", "ben", nil)
			if err != nil || res.Kind != tc.kind {
				t.Fatalf("assign: %+v, %v", res, err)
			}
		})
	}
}

// No pool configured: nothing to balance, the slot's kind (else claude) runs.
func TestPlaceWithoutAPoolChangesNothing(t *testing.T) {
	f := newAssignFixture(t)
	f.config(t, `{"round":{"dispatch":"herdr"}}`)
	pf, err := f.place(t, func(in *preflightIn) { in.SlotKind, in.SlotAccount = harness.Codex, "" })
	if err != nil || pf.Placement != nil || pf.Kind != harness.Codex || pf.KindSource != KindFromSlot {
		t.Fatalf("%v %+v", err, pf)
	}
}

// With every Claude account cooling and codex free, the tick must not stop:
// the cap stays open while another harness the round may use has headroom.
func TestQuotaCapStaysOpenWhileAnotherHarnessHasHeadroom(t *testing.T) {
	f := newAssignFixture(t)
	f.pool(t, poolCfg, map[string]float64{"a": 100, "c1": 10, "c2": 10})
	if c := f.env.QuotaCap(bg, f.root, f.set); c.Reduced() {
		t.Fatalf("cap %+v", c)
	}
}

// Transfer keeps the receiver's kind: with its accounts cooling it refuses,
// whatever another harness has.
func TestTransferKeepsItsQuotaRefusal(t *testing.T) {
	f := newMoveFx(t)
	if err := os.WriteFile(filepath.Join(f.root, ".rota", "config.json"), []byte(poolCfg), 0o644); err != nil {
		t.Fatal(err)
	}
	set, err := roundcfg.FromConfig(config.Load(cfgdir.OSEnv(), f.root))
	if err != nil {
		t.Fatal(err)
	}
	f.set, f.env.Round = set, set
	withNow(&f.env, func() time.Time { return quotaNow })
	f.env.Worker = f.env.Worker.WithAccounts(&worker.Accounts{Env: worker.Env{Config: diskConfig, Now: func() time.Time { return quotaNow }},
		Read: func(context.Context, harness.QuotaReporter, harness.QuotaRequest, harness.QuotaOptions) harness.QuotaSnapshot {
			reset := quotaNow.Add(time.Hour)
			return fiveHourOf(100, &reset)
		}})
	_, err = f.transfer("12", "dana", func(o *TransferOpts) { o.Kind = harness.Claude })
	if by := blockedBy(t, err); by != blockedby.Quota {
		t.Fatalf("err %v", err)
	}
}

// A slot resuming its own issue keeps the kind it was assigned with.
func TestResumeKeepsTheSlotKind(t *testing.T) {
	for name, c := range map[string]struct {
		labels   []string
		wantKind string
		wantSrc  string
	}{
		"no label":     {wantKind: harness.Codex, wantSrc: KindFromSlot + " (resume)"},
		"claude label": {labels: []string{"harness:claude"}, wantKind: harness.Claude, wantSrc: KindFromLabel},
	} {
		t.Run(name, func(t *testing.T) {
			f := newAssignFixture(t)
			f.pool(t, poolCfg, map[string]float64{"a": 50, "c1": 50, "c2": 50})
			if _, err := f.assign("12", "ben", func(o *AssignOpts) { o.Kind = harness.Codex }); err != nil {
				t.Fatalf("first assign: %v", err)
			}
			f.labelled("12", c.labels...)
			res, err := f.assign("12", "ben", nil)
			if err != nil {
				t.Fatalf("resume: %v", err)
			}
			if res.Kind != c.wantKind || res.KindSource != c.wantSrc {
				t.Fatalf("kind %q (%s), want %q (%s)", res.Kind, res.KindSource, c.wantKind, c.wantSrc)
			}
		})
	}
}

// A transfer keeps a codex receiver on codex and on its account under
// [claude, codex], whatever claude has.
func TestTransferKeepsACodexReceiver(t *testing.T) {
	f := newAssignFixture(t)
	f.pool(t, poolCfg, map[string]float64{"a": 1, "c1": 1, "c2": 90})
	pf, err := f.place(t, func(in *preflightIn) { in.NoFallback, in.SlotKind, in.SlotAccount = true, harness.Codex, "c2" })
	wantPlacement(t, pf, err, harness.Codex, "c2", true)
	if pf.KindSource != KindFromUsage && pf.KindSource != KindFromSlot {
		t.Errorf("source %q", pf.KindSource)
	}
}

// A logged-out codex account is dropped before the claim, not at dispatch.
func TestPlaceDropsALoggedOutCodexAccount(t *testing.T) {
	f := newAssignFixture(t)
	f.pool(t, poolCfg, map[string]float64{"a": 90, "c1": 1, "c2": 1})
	f.env.Worker = loggedOut{f.env.Worker, "c1"}
	f.labelled("12", "harness:codex")
	pf, err := f.place(t, nil)
	wantPlacement(t, pf, err, harness.Codex, "c2", false)
	f.env.Worker = loggedOut{f.env.Worker, "/h2"}
	if _, err := f.place(t, nil); blockedBy(t, err) != blockedby.NoLogin {
		t.Fatalf("every codex account logged out: %v", err)
	}
}

// loggedOut fails the login probe of codex homes whose dir contains the text.
type loggedOut struct {
	Worker
	dir string
}

func (l loggedOut) LoginProblem(ctx context.Context, kind, home string) string {
	if kind == harness.Codex && (l.dir == "c1" && home == "/h1" || strings.Contains(home, l.dir)) {
		return "not logged in"
	}
	return l.Worker.LoginProblem(ctx, kind, home)
}

// A model no allowed harness's tiers name is refused before the claim; one a
// tier names narrows to that harness.
func TestPlaceModelNamedByNoTierIsRefused(t *testing.T) {
	f := newAssignFixture(t)
	f.pool(t, poolCfg, map[string]float64{"a": 50, "c1": 50, "c2": 50})
	f.labelled("12", "model:nobody-owns-this")
	if _, err := f.place(t, nil); blockedBy(t, err) != blockedby.ModelLabel {
		t.Fatalf("err %v", err)
	}
}

// Ruling 6: an allowed harness with no round.accounts entry is one ambient
// candidate; placing a slot there drops the account it recorded, so dispatch
// does not launch under the old config dir.
func TestAmbientPlacementClearsTheSlotAccount(t *testing.T) {
	f := newAssignFixture(t)
	f.pool(t, `{"round":{"dispatch":"herdr","harnesses":["claude","codex"],"tiers":{"codex":{"light":"c-l","standard":"c-s","heavy":"c-h"}}}}`, map[string]float64{})
	f.env.Login = harness.Credentials{GOOS: "darwin", Run: func(context.Context, proc.Cmd) (proc.Result, error) {
		return proc.Result{Stdout: `{"claudeAiOauth":{"accessToken":"t"}}`}, nil
	}}
	worker.UpdateSlot(f.root, "ben", func(s *worker.Slot) { s.SetAccountFor("", "old", "/old/dir") })
	pf, err := f.place(t, func(in *preflightIn) { in.SlotKind, in.SlotAccount = harness.Claude, "old" })
	if err != nil || pf.Placement == nil || pf.Placement.Account != "" || pf.Kind != harness.Claude {
		t.Fatalf("%v %+v", err, pf)
	}
	res, err := f.assign("12", "ben", nil)
	if err != nil {
		t.Fatal(err)
	}
	if res.Kind != harness.Claude || res.Account != "" {
		t.Fatalf("%+v", res)
	}
	if s := worker.LoadRegistryTolerant(f.root).Slot("ben"); s.AccountFor(harness.Claude) != "" || s.ConfigDir() != "" || s.AccountFor(harness.Codex) != "" {
		t.Errorf("slot still records %q %q %q", s.AccountFor(harness.Claude), s.ConfigDir(), s.AccountFor(harness.Codex))
	}
}

// A slot's first placement is placed, never moved.
func TestFirstPlacementIsPlaced(t *testing.T) {
	f := newAssignFixture(t)
	f.pool(t, poolCfg, map[string]float64{"a": 50, "c1": 50, "c2": 50})
	pf, err := f.place(t, func(in *preflightIn) { in.SlotKind, in.SlotAccount = "", "" })
	if err != nil || !strings.Contains(pf.Placement.String(), "placed") {
		t.Fatalf("%v %v", err, pf.Placement)
	}
}

// --kind claude with a model only codex's tiers name is refused before the claim.
func TestPlacePinnedKindRefusesAModelOfAnotherHarness(t *testing.T) {
	for name, mod := range map[string]func(*preflightIn){
		"--kind and --model": func(in *preflightIn) { in.FlagKind, in.FlagModel = harness.Claude, "c-s" },
	} {
		t.Run(name, func(t *testing.T) {
			f := newAssignFixture(t)
			f.pool(t, poolCfg, map[string]float64{"a": 50, "c1": 50, "c2": 50})
			if _, err := f.place(t, mod); blockedBy(t, err) != blockedby.ModelLabel {
				t.Fatalf("err %v", err)
			}
		})
	}
	t.Run("harness and model labels", func(t *testing.T) {
		f := newAssignFixture(t)
		f.pool(t, poolCfg, map[string]float64{"a": 50, "c1": 50, "c2": 50})
		f.labelled("12", "harness:claude", "model:c-s")
		if _, err := f.place(t, nil); blockedBy(t, err) != blockedby.ModelLabel {
			t.Fatalf("err %v", err)
		}
	})
}

// The login that counts is the account the slot is placed on: a logged-out
// previous account does not block a healthy replacement.
func TestAssignPlacesOffALoggedOutPreviousAccount(t *testing.T) {
	f := newAssignFixture(t)
	f.pool(t, poolCfg, map[string]float64{"a": 90, "c1": 1, "c2": 40})
	(&codexRig{version: "codex-cli 0.159.2\n", loggedIn: true, badHomes: []string{"/h1"}}).install(f)
	worker.UpdateSlot(f.root, "ben", func(s *worker.Slot) { s.Raw().Set("kind", "codex"); s.SetAccountFor("", "c1", "") })
	f.labelled("12", "harness:codex")
	res, err := f.assign("12", "ben", nil)
	if err != nil {
		t.Fatalf("assign: %v", err)
	}
	if res.Kind != harness.Codex || res.Account != "c2" {
		t.Fatalf("%+v", res)
	}
	if s := worker.LoadRegistryTolerant(f.root).Slot("ben"); s.AccountFor("") != "c2" {
		t.Errorf("slot account %q", s.AccountFor(""))
	}
}

// AC-2 holds without a pool and for a resuming slot: --kind claude with a
// model only codex's tiers name is refused before the claim.
func TestModelOfAnotherHarnessIsRefusedOnEveryPath(t *testing.T) {
	f := newAssignFixture(t)
	f.pool(t, poolCfg, map[string]float64{"a": 50, "c1": 50, "c2": 50})
	t.Run("resuming", func(t *testing.T) {
		_, err := f.place(t, func(in *preflightIn) { in.Resuming, in.FlagModel = true, "c-s" })
		if blockedBy(t, err) != blockedby.ModelLabel {
			t.Fatalf("err %v", err)
		}
	})
	t.Run("no pool", func(t *testing.T) {
		g := newAssignFixture(t)
		g.config(t, `{"round":{"dispatch":"herdr","tiers":{"codex":{"light":"c-l","standard":"c-s","heavy":"c-h"}}}}`)
		_, err := g.place(t, func(in *preflightIn) { in.FlagKind, in.FlagModel = harness.Claude, "c-s" })
		if blockedBy(t, err) != blockedby.ModelLabel {
			t.Fatalf("err %v", err)
		}
		if _, err := g.place(t, func(in *preflightIn) { in.FlagKind, in.FlagModel = harness.Codex, "c-s" }); err != nil {
			t.Fatalf("the owning harness takes it: %v", err)
		}
	})
}
