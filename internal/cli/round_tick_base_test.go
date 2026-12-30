package cli

import (
	"context"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/l4ci/rota/internal/config"
	"github.com/l4ci/rota/internal/gittest"
	"github.com/l4ci/rota/internal/proc"
	"github.com/l4ci/rota/internal/rotastatetest"
	"github.com/l4ci/rota/internal/roundwatch"
	"github.com/l4ci/rota/internal/tracker"
	"github.com/l4ci/rota/internal/verdict"
)

// With --base, the tick and the train nudge in the same output agree on the
// base a PR lands on and on whether it moved (#5979). The slot records none
// and the project base is main.
func TestTickNudgeUsesTheTicksBase(t *testing.T) {
	for _, tc := range []struct {
		name, forgeBase, want string
		holding               bool
	}{
		{"PR targets the override: held, no land-now line", "cycle/x", "", true},
		{"PR targets another base: moved, gate names the override", "main", "rota worker gate 11 --base cycle/x", false},
	} {
		for _, verb := range []struct {
			name string
			run  func(*testing.T, *Ctx, string) string
		}{{"tick", tickOnBase}, {"watch", watchOnBase}} {
			t.Run(verb.name+": "+tc.name, func(t *testing.T) {
				c, root, _ := fillTickFixture(t, `"light"`, true, true)
				gittest.Run(t, root, "branch", "cycle/x", "main")
				gittest.Run(t, root, "push", "origin", "cycle/x")
				write(t, filepath.Join(root, ".rota", "workers.json"), `{"round":1,"slots":[{"name":"ben","task":"1","branch":"ben/1-fill","base":"main","state":"done","pr":"#11","event":{"kind":"done","ts":"2026-10-27T08:54:00Z"}}]}`)
				previous := trackerExec(c.deps())
				c.Deps.TrackerOptions = append(c.Deps.TrackerOptions, tracker.WithExec(func(ctx context.Context, cmd proc.Cmd) (proc.Result, error) {
					res, err := previous(ctx, cmd)
					res.Stdout = strings.ReplaceAll(res.Stdout, `"baseRefName":"main"`, `"baseRefName":"`+tc.forgeBase+`"`)
					return res, err
				}, func(name string) (string, error) { return "/fake/" + name, nil }))

				out := verb.run(t, c, root)
				if got := strings.Contains(out, "holding train for cycle/x"); got != tc.holding {
					t.Errorf("holding = %v, want %v:\n%s", got, tc.holding, out)
				}
				if strings.Contains(out, "--base main") {
					t.Errorf("a command names the project base:\n%s", out)
				}
				if tc.want == "" && strings.Contains(out, "rota worker gate 11") {
					t.Errorf("held PR got a land command:\n%s", out)
				}
				if !strings.Contains(out, tc.want) {
					t.Errorf("missing %q:\n%s", tc.want, out)
				}
			})
		}
	}
}

// With train fill off, the line for two reviewed PRs on the override is one
// train that names it (#5979).
func TestTickNudgeTrainsOnTheTicksBase(t *testing.T) {
	for _, verb := range []struct {
		name string
		run  func(*testing.T, *Ctx, string) string
	}{{"tick", tickOnBase}, {"watch", watchOnBase}} {
		t.Run(verb.name, func(t *testing.T) {
			c, root, _ := fillTickFixture(t, `"light"`, true, true)
			for _, key := range []string{config.RoundTrainMaxKey, "round.trainFillMinutes"} {
				if _, err := config.Set(root, key, "0"); err != nil {
					t.Fatal(err)
				}
			}
			gittest.Run(t, root, "branch", "cycle/x", "main")
			gittest.Run(t, root, "push", "origin", "cycle/x")
			head := queueSecondPR(t, c, root, "ben/1-fill")
			if _, err := verdict.AddBranch(root, "dana/2-fill", verdict.NewRecord(verdict.ReviewSpec, verdict.Pass, head, verdict.Body{}, nudgeReviewedAt)); err != nil {
				t.Fatal(err)
			}
			previous := trackerExec(c.deps())
			c.Deps.TrackerOptions = append(c.Deps.TrackerOptions, tracker.WithExec(func(ctx context.Context, cmd proc.Cmd) (proc.Result, error) {
				res, err := previous(ctx, cmd)
				res.Stdout = strings.ReplaceAll(res.Stdout, `"baseRefName":"main"`, `"baseRefName":"cycle/x"`)
				return res, err
			}, func(name string) (string, error) { return "/fake/" + name, nil }))

			out := verb.run(t, c, root)
			if !strings.Contains(out, "rota worker train 11 12 --base cycle/x") || strings.Contains(out, "--base main") {
				t.Errorf("want one train on cycle/x:\n%s", out)
			}
		})
	}
}

func tickOnBase(t *testing.T, c *Ctx, root string) string {
	t.Helper()
	code, out, errs := rotaInWith(t, c.deps(), root, "round", "tick", "--base", "cycle/x", "--holder-pid", strconv.Itoa(scopePID))
	if code != 0 {
		t.Fatalf("tick: %d %s %s", code, out, errs)
	}
	return out
}

// watchOnBase runs the autopilot watch up to its first return, on a clock the
// waits advance.
func watchOnBase(t *testing.T, c *Ctx, root string) string {
	t.Helper()
	cd, err := rotastatetest.CommonDir(root)
	if err != nil {
		t.Fatal(err)
	}
	now := c.deps().Now()
	c.deps().Now = func() time.Time { return now }
	lenv := c.deps().LeaseEnv()
	lenv.Now = func() time.Time { return now }
	env := roundwatch.Env{
		Now:   func() time.Time { return now },
		Local: func() roundwatch.Snapshot { return roundwatch.Snapshot{} },
		Wait: func(_ context.Context, d time.Duration) (*roundwatch.SlotNews, error) {
			now = now.Add(d)
			return nil, nil
		},
		Sleep: func(_ context.Context, d time.Duration) { now = now.Add(d) },
	}
	set, err := c.deps().roundSettings(root, roundConfigRequired)
	if err != nil {
		t.Fatal(err)
	}
	res, err := autopilotWatch(c, context.Background(), env, roundwatch.Opts{Heartbeat: 2 * time.Minute, Poll: time.Minute}, set, root, cd, lenv, "cycle/x", scopePID, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	return res.Text
}
