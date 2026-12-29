package roundwatch

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/l4ci/rota/internal/gittest"
	"github.com/l4ci/rota/internal/host"
	"github.com/l4ci/rota/internal/round"
	"github.com/l4ci/rota/internal/roundtick"
	"github.com/l4ci/rota/internal/stamp"
	"github.com/l4ci/rota/internal/worker"
)

type questionHost struct{ host.Host }

func (questionHost) Kind() host.Kind                 { return "tmux" }
func (questionHost) Require() error                  { return nil }
func (questionHost) Capabilities() host.Capabilities { return host.Capabilities{} }
func (questionHost) ReadPane(context.Context, string, string, int) (host.PaneRead, error) {
	return host.PaneRead{Text: "ROTA-DONE ben https://github.com/o/r/pull/7\n"}, nil
}
func (questionHost) Status(context.Context, string, string) host.AgentStatus {
	return host.AgentStatus{State: "idle"}
}

func TestWatchWorkerQuestions(t *testing.T) {
	for _, autopilot := range []bool{false, true} {
		for _, kind := range []string{worker.EventQuestion, worker.EventBlocked} {
			for _, before := range []bool{false, true} {
				t.Run(fmt.Sprintf("auto=%v/%s/before=%v", autopilot, kind, before), func(t *testing.T) {
					root := gittest.Project(t, `{}`)
					now := time.Date(2026, 12, 29, 4, 0, 0, 0, time.UTC)
					s := worker.NewSlot("ben", "ben/12-work", root, "main", "")
					s.Dispatch("session", "12", "", stamp.Format(now))
					s.SetPR("https://github.com/o/r/pull/7")
					s.SetPRMerged(true)
					s.SetRelayPending(1, stamp.Format(now))
					if err := worker.Update(root, func(d *worker.Doc) { d.SetHost("tmux"); d.SetSlots([]*worker.Slot{s}) }); err != nil {
						t.Fatal(err)
					}
					w := worker.Env{Config: worker.NoConfig, NewHost: func(host.Kind) host.Host { return questionHost{} }, Now: func() time.Time { return now }, Sleep: func(time.Duration) {}}
					r := (round.Env{}).WithWorkerEnv(w)
					send := func() {
						t.Helper()
						if _, err := r.ReportSlot(context.Background(), root, round.ReportOpts{Slot: "ben", Event: kind, Body: "Which next?"}); err != nil {
							t.Fatal(err)
						}
					}
					if before {
						send()
					}
					polls := 0
					env := Env{Now: func() time.Time { return now }, Local: func() Snapshot { return LocalSnapshot(w, root) }, Sleep: func(_ context.Context, d time.Duration) { now = now.Add(d) }}
					env.Wait = func(ctx context.Context, d time.Duration) (*SlotNews, error) {
						polls++
						if !before && polls == 1 {
							send()
						}
						res, err := w.Wait(ctx, root, worker.WaitOpts{Timeout: 100 * time.Millisecond, RememberPrompts: true})
						if err != nil {
							return nil, err
						}
						if res.TimedOut {
							now = now.Add(d)
							return nil, nil
						}
						return &SlotNews{Slot: res.Slot, State: strings.ToLower(res.State), Evidence: res.Evidence, Source: res.Source}, nil
					}
					env = withQuestionRegistry(env, root)
					run := func() Result {
						t.Helper()
						o := Opts{Heartbeat: time.Minute, Poll: time.Minute}
						if autopilot {
							res, err := RunAutopilot(context.Background(), env, o, AutopilotOpts{Tick: func() (roundtick.Result, error) {
								if worker.LoadRegistryTolerant(root).Slot("ben").Event() == nil {
									return roundtick.Result{}, nil
								}
								return roundtick.Result{New: []roundtick.Item{{Kind: "blocked", Target: "ben", Why: "blocked on 12"}}}, nil
							}, Poll: time.Minute})
							if err != nil {
								t.Fatal(err)
							}
							return res.Result
						}
						res, err := Run(context.Background(), env, o)
						if err != nil {
							t.Fatal(err)
						}
						return res
					}
					check := func(res Result) {
						t.Helper()
						if res.Reason != ReasonSlot || res.Slot == nil || res.Slot.Slot != "ben" || res.Slot.State != "blocked" || res.Slot.Evidence != "Which next?" {
							t.Fatalf("question lost: %+v", res)
						}
					}
					check(run())
					if polls > 1 {
						t.Fatalf("question required %d polls, want at most 1", polls)
					}
					if res := run(); res.Reason != ReasonHeartbeat {
						t.Fatalf("already delivered question woke again: %+v", res)
					}
					// A new event with identical state and text is news again.
					send()
					check(run())
					// A question returned by round wait is also seen by the next watch.
					send()
					if res, err := w.Wait(context.Background(), root, worker.WaitOpts{Timeout: time.Second}); err != nil || res.Evidence != "Which next?" {
						t.Fatalf("round wait: %+v %v", res, err)
					}
					if res := run(); res.Reason != ReasonHeartbeat {
						t.Fatalf("round wait arrival replayed: %+v", res)
					}
				})
			}
		}
	}
}

type deadBeforeQuestionHost struct{ questionHost }

func (deadBeforeQuestionHost) Status(_ context.Context, slot, _ string) host.AgentStatus {
	if slot == "dead" {
		return host.AgentStatus{State: host.StatusGone}
	}
	return host.AgentStatus{State: host.StatusIdle}
}

func TestAutopilotDeliversQuestionsWithoutPaneOrBehindDeadSlot(t *testing.T) {
	for _, mode := range []string{"external", "dead-first"} {
		t.Run(mode, func(t *testing.T) {
			root := gittest.Project(t, `{}`)
			now := time.Now().UTC()
			s := worker.NewSlot("ben", "ben/12-work", root, "main", "")
			s.SetEvent(worker.EventQuestion, "Which next?", stamp.Format(now))
			s.MarkState("blocked", stamp.Format(now))
			slots := []*worker.Slot{s}
			if mode == "external" {
				s.Raw().Set("provenance", "external")
			} else {
				s.SetHandle("live-session")
				dead := worker.NewSlot("dead", "dead/11-work", root, "main", "")
				dead.SetHandle("dead-session")
				dead.MarkState("busy", stamp.Format(now))
				slots = []*worker.Slot{dead, s}
			}
			if err := worker.Update(root, func(d *worker.Doc) { d.SetHost("tmux"); d.SetSlots(slots) }); err != nil {
				t.Fatal(err)
			}
			w := worker.Env{Config: worker.NoConfig, NewHost: func(host.Kind) host.Host { return deadBeforeQuestionHost{} }, Now: func() time.Time { return now }, Sleep: func(time.Duration) {}}
			env := Env{Now: func() time.Time { return now }, Local: empty, Sleep: func(_ context.Context, d time.Duration) { now = now.Add(d) }}
			env.Wait = func(ctx context.Context, d time.Duration) (*SlotNews, error) {
				res, err := w.Wait(ctx, root, worker.WaitOpts{Timeout: 20 * time.Millisecond})
				if err != nil {
					return nil, ErrNothingToWatch
				}
				if res.TimedOut {
					now = now.Add(d)
					return nil, nil
				}
				return &SlotNews{Slot: res.Slot, State: strings.ToLower(res.State), Evidence: res.Evidence}, nil
			}
			env = withQuestionRegistry(env, root)
			ticks := 0
			res, err := RunAutopilot(context.Background(), env, Opts{Heartbeat: time.Minute, Poll: time.Minute}, AutopilotOpts{Tick: func() (roundtick.Result, error) {
				ticks++
				if ticks == 1 {
					return roundtick.Result{New: []roundtick.Item{{Kind: "blocked", Target: "ben", Why: "Which next?"}}}, nil
				}
				return roundtick.Result{}, nil
			}, Poll: time.Minute})
			if err != nil || res.Slot == nil || res.Slot.Slot != "ben" || res.Slot.Evidence != "Which next?" {
				t.Fatalf("%s question was starved: %+v %v", mode, res, err)
			}
		})
	}
}

func withQuestionRegistry(env Env, root string) Env {
	env.Questions = func() (*SlotNews, []string, error) {
		news, typed, err := worker.TakeQuestion(root, nil)
		if news == nil {
			return nil, typed, err
		}
		return &SlotNews{Slot: news.Slot, State: strings.ToLower(news.State), Evidence: news.Evidence, Source: news.Source}, typed, err
	}
	return env
}
