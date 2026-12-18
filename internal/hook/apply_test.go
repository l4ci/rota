package hook

import (
	"bytes"
	"encoding/json"
	"fmt"
	"github.com/l4ci/rota/internal/usagelimit"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/l4ci/rota/internal/fsio"
	"github.com/l4ci/rota/internal/keepstate"
)

func guardState(pct float64, updated string) State {
	return State{UpdatedAt: updated, ContextPct: &pct}
}

// applyRule exercises decisions through their persisted session and a real
// handoff file. Every state-changing case also checks the stored result.
func applyRule(t *testing.T, action Action, in StopIn, st State, set Settings, ho keepstate.Handoff, now time.Time) SessionDecision {
	t.Helper()
	cd := t.TempDir()
	path, err := StatePath(cd, "session")
	if err != nil {
		t.Fatal(err)
	}
	if err := UpdateState(path, func(State, bool) State { return st }); err != nil {
		t.Fatal(err)
	}
	handoff := filepath.Join(cd, "h.md")
	if ho.Exists {
		if err := os.WriteFile(handoff, []byte("handoff"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(handoff, ho.ModTime, ho.ModTime); err != nil {
			t.Fatal(err)
		}
	}
	d, ok := ApplySession(SessionIn{Action: action, CommonDir: cd, SessionID: "session", HandoffPath: handoff,
		Stop: in, Settings: set, Now: func() time.Time { return now }})
	if !ok {
		t.Fatal("readable session did not reach a decision")
	}
	stored, found, err := ReadState(path)
	if err != nil || !found || !reflect.DeepEqual(stored, d.State) {
		t.Fatalf("stored state %+v, want %+v (found=%v, err=%v)", stored, d.State, found, err)
	}
	return d
}

func applyStop(t *testing.T, in StopIn, st State, set Settings, ho keepstate.Handoff, now time.Time) StopDecision {
	t.Helper()
	return applyRule(t, StopHandoff, in, st, set, ho, now).StopDecision
}

func applyGuardPrompt(t *testing.T, st State, set Settings, now time.Time) SessionDecision {
	t.Helper()
	return applyRule(t, GuardPrompt, StopIn{}, st, set, keepstate.Handoff{}, now)
}

// Two calls load the same snapshot before either proceeds to its decision.
// Real session files exercise the transaction rather than a counter merger.
func TestApplySessionConcurrentDecisions(t *testing.T) {
	for _, action := range []Action{GuardPrompt, GuardStop, StopHandoff} {
		t.Run(fmt.Sprint(action), func(t *testing.T) {
			cd := t.TempDir()
			path, _ := StatePath(cd, "session")
			initial := guardState(95, t0.Format(time.RFC3339))
			initial.OrchestratorUsageHandoff = HandoffState{HandoffBlocks: 7}
			initial.UsageHandoff = &keepstate.UsageHandoff{Window: usagelimit.WindowFiveHour, UsedPct: 99}
			if action != GuardStop {
				initial.GuardHandoff = HandoffState{HandoffBlocks: 8}
			}
			if action != StopHandoff {
				initial.OrchestratorHandoff = HandoffState{HandoffBlocks: 9}
			}
			if err := UpdateState(path, func(State, bool) State { return initial }); err != nil {
				t.Fatal(err)
			}
			var ready sync.WaitGroup
			ready.Add(2)
			release := make(chan struct{})
			type result struct {
				d  SessionDecision
				ok bool
			}
			results := make(chan result, 2)
			in := SessionIn{Action: action, CommonDir: cd, SessionID: "session", HandoffPath: filepath.Join(cd, "handoff.md"),
				Settings: Settings{Threshold: 75, StateMaxAge: 120, HandoffMaxBlks: 2}, Now: func() time.Time {
					ready.Done()
					<-release
					return t0
				}}
			for range 2 {
				go func() { d, ok := ApplySession(in); results <- result{d, ok} }()
			}
			ready.Wait()
			close(release)
			warnings, blocks := 0, 0
			for range 2 {
				r := <-results
				if !r.ok {
					t.Fatal("readable session did not reach a decision")
				}
				if r.d.Line != "" {
					warnings++
				}
				if r.d.Block {
					blocks++
				}
			}
			in.Now = func() time.Time { return t0 }
			stored, found, err := ReadState(path)
			if !found || err != nil {
				t.Fatalf("stored found=%v err=%v", found, err)
			}
			next, ok := ApplySession(in)
			if !ok {
				t.Fatal("next invocation did not reach a decision")
			}
			t.Logf("warnings=%d blocks=%d nextBlock=%v guardBlocks=%d orchestratorBlocks=%d", warnings, blocks, next.Block, stored.GuardHandoff.HandoffBlocks, stored.OrchestratorHandoff.HandoffBlocks)
			if action == GuardPrompt {
				if warnings != 1 || !stored.GuardWarned || next.Line != "" {
					t.Errorf("warnings=%d, stored warned=%v, next line=%q; want one persisted warning", warnings, stored.GuardWarned, next.Line)
				}
			} else {
				budget := stored.GuardHandoff
				if action == StopHandoff {
					budget = stored.OrchestratorHandoff
				}
				if blocks != 2 || budget.HandoffBlocks != 2 || next.Block {
					t.Errorf("blocks=%d, stored budget=%+v, next block=%v; want two blocks and cap release", blocks, budget, next.Block)
				}
				capped, found, err := ReadState(path)
				budget = capped.GuardHandoff
				if action == StopHandoff {
					budget = capped.OrchestratorHandoff
				}
				if !found || err != nil || budget.HandoffBlocks != 2 || !budget.HandoffFailed {
					t.Errorf("cap release not persisted: %+v found=%v err=%v", budget, found, err)
				}
			}
			if (action != GuardStop && stored.GuardHandoff != initial.GuardHandoff) ||
				(action != StopHandoff && stored.OrchestratorHandoff != initial.OrchestratorHandoff) ||
				stored.OrchestratorUsageHandoff != initial.OrchestratorUsageHandoff ||
				(action != GuardPrompt && stored.GuardWarned) ||
				(action != StopHandoff && !reflect.DeepEqual(stored.UsageHandoff, initial.UsageHandoff)) {
				t.Errorf("independent rule fields changed: %+v", stored)
			}
		})
	}
}

func TestApplySessionUnavailable(t *testing.T) {
	for _, action := range []Action{StopHandoff, GuardStop, GuardPrompt} {
		for _, fixture := range []string{"missing", "malformed", "invalid id", "no handoff"} {
			t.Run(fmt.Sprintf("%d/%s", action, fixture), func(t *testing.T) {
				cd := t.TempDir()
				in := SessionIn{Action: action, CommonDir: cd, SessionID: "session", HandoffPath: filepath.Join(cd, "h.md"),
					Now: func() time.Time { return t0 }}
				path, _ := StatePath(cd, in.SessionID)
				switch fixture {
				case "malformed":
					if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
						t.Fatal(err)
					}
					if err := os.WriteFile(path, []byte("{"), 0o600); err != nil {
						t.Fatal(err)
					}
				case "invalid id":
					in.SessionID = "../escape"
				case "no handoff":
					in.Settings = Settings{Threshold: 75, StateMaxAge: 120, HandoffMaxBlks: 2}
					if err := UpdateState(path, func(State, bool) State { return guardState(95, t0.Format(time.RFC3339)) }); err != nil {
						t.Fatal(err)
					}
					in.HandoffPath = ""
				}
				d, ok := ApplySession(in)
				if ok || d.Block || d.Line != "" || d.Persist {
					t.Fatalf("unavailable session acted on: %+v, ok=%v", d, ok)
				}
			})
		}
	}
}

func TestApplySessionPersistenceFailures(t *testing.T) {
	for _, action := range []Action{StopHandoff, GuardStop, GuardPrompt} {
		for _, failure := range []string{"lock", "write"} {
			t.Run(fmt.Sprintf("%d/%s", action, failure), func(t *testing.T) {
				if failure == "write" && os.Geteuid() == 0 {
					t.Skip("root bypasses directory write permissions")
				}
				cd := t.TempDir()
				path, _ := StatePath(cd, "session")
				initial := guardState(95, t0.Format(time.RFC3339))
				if err := UpdateState(path, func(State, bool) State { return initial }); err != nil {
					t.Fatal(err)
				}
				before, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				if failure == "lock" {
					if err := os.Remove(fsio.LockPath(path)); err != nil {
						t.Fatal(err)
					}
					if err := os.Mkdir(fsio.LockPath(path), 0700); err != nil {
						t.Fatal(err)
					}
				} else {
					if err := os.Chmod(filepath.Dir(path), 0500); err != nil {
						t.Fatal(err)
					}
					t.Cleanup(func() {
						if err := os.Chmod(filepath.Dir(path), 0700); err != nil {
							t.Error(err)
						}
					})
				}
				d, ok := ApplySession(SessionIn{Action: action, CommonDir: cd, SessionID: "session", HandoffPath: filepath.Join(cd, "h.md"),
					Settings: Settings{Threshold: 75, StateMaxAge: 120, HandoffMaxBlks: 2}, Now: func() time.Time { return t0 }})
				if !ok || !d.Persist || (action == GuardPrompt && d.Line == "") || (action != GuardPrompt && !d.Block) {
					t.Fatalf("persistence failure suppressed decision: %+v, ok=%v", d, ok)
				}
				after, err := os.ReadFile(path)
				if err != nil || !bytes.Equal(after, before) {
					t.Fatalf("failed persistence changed state: %s, err=%v", after, err)
				}
			})
		}
	}
}

func TestApplySessionRechecksState(t *testing.T) {
	for _, action := range []Action{StopHandoff, GuardStop, GuardPrompt} {
		for _, change := range []string{"low", "missing", "malformed"} {
			t.Run(fmt.Sprintf("%d/%s", action, change), func(t *testing.T) {
				cd := t.TempDir()
				path, _ := StatePath(cd, "session")
				if err := UpdateState(path, func(State, bool) State { return guardState(95, t0.Format(time.RFC3339)) }); err != nil {
					t.Fatal(err)
				}
				in := SessionIn{Action: action, CommonDir: cd, SessionID: "session", HandoffPath: filepath.Join(cd, "h.md"),
					Settings: Settings{Threshold: 75, StateMaxAge: 120, HandoffMaxBlks: 2}, Now: func() time.Time {
						var err error
						switch change {
						case "low":
							err = UpdateState(path, func(st State, _ bool) State { st.ContextPct = pf(20); return st })
						case "missing":
							err = os.Remove(path)
						case "malformed":
							err = os.WriteFile(path, []byte("{"), 0600)
						}
						if err != nil {
							t.Fatal(err)
						}
						if change != "missing" {
							if err := os.Chtimes(path, t0, t0); err != nil {
								t.Fatal(err)
							}
						}
						return t0
					}}
				d, ok := ApplySession(in)
				if d.Block || d.Line != "" || d.Persist || ok != (change == "low") {
					t.Fatalf("obsolete snapshot acted on: %+v ok=%v", d, ok)
				}
				fi, err := os.Stat(path)
				if change == "missing" {
					if !os.IsNotExist(err) {
						t.Fatalf("missing state recreated: %v", err)
					}
				} else if err != nil || !fi.ModTime().Equal(t0) {
					t.Fatalf("silent decision rewrote state: %v err=%v", fi, err)
				}
			})
		}
	}
}

func TestApplySessionKeepsConcurrentRefresh(t *testing.T) {
	for _, action := range []Action{StopHandoff, GuardStop, GuardPrompt} {
		t.Run(fmt.Sprint(action), func(t *testing.T) {
			cd := t.TempDir()
			path, _ := StatePath(cd, "session")
			if err := UpdateState(path, func(State, bool) State {
				return guardState(80, t0.Format(time.RFC3339))
			}); err != nil {
				t.Fatal(err)
			}
			var refreshed State
			d, ok := ApplySession(SessionIn{Action: action, CommonDir: cd, SessionID: "session", HandoffPath: filepath.Join(cd, "h.md"),
				Settings: Settings{Threshold: 75, StateMaxAge: 120, HandoffMaxBlks: 2}, Now: func() time.Time {
					// Refresh after the fallback snapshot, before the transaction.
					if err := UpdateState(path, func(cur State, _ bool) State {
						cur.Cwd, cur.UpdatedAt, cur.ContextPct = "/new", t0.Add(time.Second).Format(time.RFC3339), pf(85)
						cur.Raw, cur.RateLimits = json.RawMessage(`{"refresh":true}`), rl(10, 20, 123)
						// Other hook rules own these fields.
						if action == GuardPrompt {
							cur.OrchestratorHandoff = HandoffState{HandoffBlocks: 7, BlockedAt: "other", HandoffFailed: true}
							cur.GuardHandoff = HandoffState{HandoffBlocks: 8, BlockedAt: "guard", HandoffFailed: true}
						} else {
							cur.GuardWarned = true
							if action == StopHandoff {
								cur.GuardHandoff = HandoffState{HandoffBlocks: 8, BlockedAt: "guard", HandoffFailed: true}
							} else {
								cur.OrchestratorHandoff = HandoffState{HandoffBlocks: 7, BlockedAt: "other", HandoffFailed: true}
							}
						}
						if action != StopHandoff {
							cur.UsageHandoff = &keepstate.UsageHandoff{Window: usagelimit.WindowFiveHour, UsedPct: 99}
						}
						return cur
					}); err != nil {
						t.Fatal(err)
					}
					var err error
					refreshed, _, err = ReadState(path)
					if err != nil {
						t.Fatal(err)
					}
					return t0
				}})
			if !ok || !d.Persist {
				t.Fatalf("no persisted decision: %+v, ok=%v", d, ok)
			}
			got, found, err := ReadState(path)
			if err != nil || !found {
				t.Fatalf("read: found=%v, err=%v", found, err)
			}
			if got.Cwd != "/new" || got.UpdatedAt != t0.Add(time.Second).Format(time.RFC3339) || got.ContextPct == nil || *got.ContextPct != 85 || !reflect.DeepEqual(got.Raw, refreshed.Raw) || !reflect.DeepEqual(got.RateLimits, refreshed.RateLimits) {
				t.Fatalf("refresh overwritten: %+v", got)
			}
			if !got.GuardWarned || (action != StopHandoff && got.OrchestratorHandoff != refreshed.OrchestratorHandoff) ||
				(action != GuardStop && got.GuardHandoff != refreshed.GuardHandoff) ||
				(action != StopHandoff && (got.UsageHandoff == nil || got.UsageHandoff.UsedPct != 99)) {
				t.Fatalf("other hook's fields overwritten: %+v", got)
			}
		})
	}
}

func TestApplySessionStop(t *testing.T) {
	set := Settings{Threshold: 75, StateMaxAge: 120, HandoffMaxAge: 900, HandoffMaxBlks: 2}
	st := func(pct float64) State {
		return State{UpdatedAt: t0.Add(-10 * time.Second).Format(time.RFC3339), ContextPct: pf(pct)}
	}
	none := keepstate.Handoff{}
	for _, c := range []struct {
		pct   float64
		block bool
	}{{74, false}, {74.9, false}, {75, true}, {99, true}} {
		d := applyStop(t, StopIn{}, st(c.pct), set, none, t0)
		if d.Block != c.block {
			t.Errorf("pct %v: block=%v", c.pct, d.Block)
		}
	}
	d := applyStop(t, StopIn{}, st(80), set, none, t0)
	if !strings.Contains(d.Reason, "80%") || !strings.Contains(d.Reason, "75%") || !strings.Contains(d.Reason, "/h.md") || (strings.Contains(d.Reason, "/exit") || !strings.Contains(d.Reason, "Ask the maintainer to /clear or /compact and then run /rota-orchestrate.")) {
		t.Errorf("reason: %s", d.Reason)
	}
	// A stale reading or a missing percentage passes.
	old := st(99)
	old.UpdatedAt = t0.Add(-3 * time.Minute).Format(time.RFC3339)
	if applyStop(t, StopIn{}, old, set, none, t0).Block {
		t.Error("stale state blocked")
	}
	if applyStop(t, StopIn{}, State{UpdatedAt: st(0).UpdatedAt}, set, none, t0).Block {
		t.Error("no percentage blocked")
	}
}

func TestApplySessionGuardPromptReadings(t *testing.T) {
	now := time.Date(2026, 10, 3, 12, 0, 0, 0, time.UTC)
	set := Settings{Threshold: 75, StateMaxAge: 120, HandoffMaxBlks: 2}
	fresh := "2026-10-03T11:59:30Z"
	if d := applyGuardPrompt(t, guardState(74, fresh), set, now); d.Line != "" || d.Persist {
		t.Errorf("below: %+v", d)
	}
	low := guardState(10, fresh)
	low.GuardWarned = true
	if r := applyGuardPrompt(t, low, set, now); r.State.GuardWarned || !r.Persist {
		t.Errorf("reset: %+v", r)
	}
	if s := applyGuardPrompt(t, guardState(99, "2026-10-03T11:50:00Z"), set, now); s.Line != "" {
		t.Errorf("stale: %+v", s)
	}
	if n := applyGuardPrompt(t, State{UpdatedAt: fresh}, set, now); n.Line != "" {
		t.Errorf("no reading: %+v", n)
	}
}

func TestApplySessionStopUsage(t *testing.T) {
	set := Settings{Threshold: 75, StateMaxAge: 120, HandoffMaxAge: 900, HandoffMaxBlks: 2, SwitchOnUsage: true, UsageThreshold: 90}
	st := func(five, seven float64) State {
		return State{UpdatedAt: t0.Add(-10 * time.Second).Format(time.RFC3339), ContextPct: pf(10), RateLimits: rl(five, seven, t0.Unix()+3600)}
	}
	none := keepstate.Handoff{}
	sup := StopIn{Supervised: true}
	for _, c := range []struct {
		five, seven float64
		block       bool
	}{{89, 10, false}, {90, 10, true}, {10, 89.9, false}, {10, 95, true}} {
		if d := applyStop(t, sup, st(c.five, c.seven), set, none, t0); d.Block != c.block {
			t.Errorf("%v/%v: block=%v", c.five, c.seven, d.Block)
		}
	}
	d := applyStop(t, sup, st(91, 10), set, none, t0)
	if !strings.Contains(d.Reason, "91%") || !strings.Contains(d.Reason, "five_hour") || !strings.Contains(d.Reason, "90%") || !strings.Contains(d.Reason, "Then run /exit.") || strings.Contains(d.Reason, "/clear") {
		t.Errorf("reason: %s", d.Reason)
	}
	m := d.State.UsageHandoff
	if m == nil || m.Window != usagelimit.WindowFiveHour || m.UsedPct != 91 || m.At != t0.UTC().Format(time.RFC3339) || m.ResetsAt == "" {
		t.Errorf("marker: %+v", m)
	}

	// Off, unsupervised and held all pass; a hold in the past does not.
	off := set
	off.SwitchOnUsage = false
	if applyStop(t, sup, st(95, 95), off, none, t0).Block {
		t.Error("blocked with switchOnUsage off")
	}
	if applyStop(t, StopIn{}, st(95, 95), set, none, t0).Block {
		t.Error("blocked with no supervisor")
	}
	if applyStop(t, StopIn{Supervised: true, HoldUntil: t0.Add(time.Minute)}, st(95, 95), set, none, t0).Block {
		t.Error("blocked during a hold")
	}
	if !applyStop(t, StopIn{Supervised: true, HoldUntil: t0.Add(-time.Minute)}, st(95, 95), set, none, t0).Block {
		t.Error("a lapsed hold still held")
	}

	// A context-only block leaves no usage marker, and a hold does not stop it.
	ctx := st(10, 10)
	ctx.ContextPct = pf(80)
	d = applyStop(t, StopIn{Supervised: true, HoldUntil: t0.Add(time.Minute)}, ctx, set, none, t0)
	if !d.Block || d.State.UsageHandoff != nil || !strings.Contains(d.Reason, "Context is at") {
		t.Errorf("context block: %+v", d)
	}
	// No rateLimits (API billing) passes.
	noRL := st(0, 0)
	noRL.RateLimits = nil
	if applyStop(t, sup, noRL, set, none, t0).Block {
		t.Error("blocked with no rate limits")
	}
}
