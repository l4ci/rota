package cli

import (
	"context"
	"encoding/json"
	"github.com/l4ci/rota/internal/gittest"
	"io"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/l4ci/rota/internal/config"
	"github.com/l4ci/rota/internal/proc"
	"github.com/l4ci/rota/internal/roundtick"
	"github.com/l4ci/rota/internal/tracker"
	"github.com/l4ci/rota/internal/verdict"
)

// The real tick runs against git, a round lease and a fake forge. With no full
// tier configured a real gate can report its refusal, but cannot land anything.
func fillTickFixture(t *testing.T, review string, reviewed, clocked bool) (*Ctx, string, func() roundtick.Result) {
	t.Helper()
	f := newScopeFx(t, "warn", "")
	gittest.Run(t, f.root, "branch", "-M", "main")
	gittest.Run(t, f.root, "checkout", "-b", "ben/1-fill")
	write(t, filepath.Join(f.root, "feature.txt"), "feature")
	gittest.Run(t, f.root, "add", "feature.txt")
	gittest.Run(t, f.root, "commit", "-m", "feature")
	gittest.Run(t, f.root, "checkout", "main")
	origin := filepath.Join(t.TempDir(), "origin.git")
	gittest.Run(t, f.root, "init", "--bare", origin)
	gittest.Run(t, f.root, "remote", "add", "origin", origin)
	gittest.Run(t, f.root, "push", "origin", "main", "ben/1-fill")
	r, err := f.deps.Git(context.Background(), f.root, "rev-parse", "ben/1-fill")
	if err != nil || r.ExitCode != 0 {
		t.Fatalf("head: %+v %v", r, err)
	}
	head := strings.TrimSpace(r.Stdout)
	body := "## Acceptance\n- [ ] x\n\n## Files\n- feature.txt\n"
	issue, _ := json.Marshal(map[string]any{"number": 1, "title": "Feature", "body": body, "labels": []string{}, "state": "OPEN"})
	f.issues["1"] = string(issue)
	write(t, filepath.Join(f.root, ".rota", "config.json"), `{"forge":{"provider":"github"},"issues":{"source":"github"},"ship":{"review":`+review+`,"mergeApproval":"none"},"autonomy":{"level":"auto"},"round":{"scope":"open","batch":1,"architectureEvery":0,"trainMax":4,"trainFillMinutes":20}}`)
	event := ""
	if clocked {
		event = `,"event":{"kind":"done","ts":"2026-10-27T08:54:00Z"}`
	}
	write(t, filepath.Join(f.root, ".rota", "workers.json"), `{"round":1,"slots":[{"name":"ben","task":"1","branch":"ben/1-fill","base":"main","state":"done","pr":"#11"`+event+`}]}`)
	previous := trackerExec(f.deps)
	f.deps.TrackerOptions = append(f.deps.TrackerOptions, tracker.WithExec(func(ctx context.Context, cmd proc.Cmd) (proc.Result, error) {
		if len(cmd.Args) >= 2 && cmd.Args[0] == "pr" && (cmd.Args[1] == "view" || cmd.Args[1] == "list") {
			pr := map[string]any{"number": 11, "headRefName": "ben/1-fill", "headRefOid": head, "baseRefName": "main", "state": "OPEN", "body": "Closes #1\n\nDoor: two-way.\n\n## Assumptions\nNone\n\n## Rulings\nNone", "url": "https://github.com/o/r/pull/11"}
			var value any = pr
			if cmd.Args[1] == "list" {
				value = []any{pr}
				for i := 2; i+1 < len(cmd.Args); i++ {
					if cmd.Args[i] == "--head" && cmd.Args[i+1] != "ben/1-fill" || cmd.Args[i] == "--state" && cmd.Args[i+1] != "open" && cmd.Args[i+1] != "all" {
						value = []any{}
					}
				}
			}
			b, err := json.Marshal(value)
			return proc.Result{Stdout: string(b)}, err
		}
		return previous(ctx, cmd)
	}, func(name string) (string, error) { return "/fake/" + name, nil }))
	f.deps.Getwd = func() (string, error) { return f.root, nil }
	f.deps.Getenv = func(string) string { return "" }
	pinNow(f.deps, "2026-10-27T09:00:00Z")
	if reviewed {
		at, _ := time.Parse(time.RFC3339, "2026-10-27T08:54:00Z")
		if _, err := verdict.AddBranch(f.root, "ben/1-fill", verdict.NewRecord(verdict.ReviewSpec, verdict.Pass, head, verdict.Body{}, at)); err != nil {
			t.Fatal(err)
		}
	}
	set, err := f.deps.roundSettings(f.root, roundConfigRequired)
	if err != nil {
		t.Fatal(err)
	}
	c := &Ctx{Deps: f.deps, ctx: context.Background(), Stderr: io.Discard, Path: "rota round tick"}
	return c, f.root, func() roundtick.Result {
		t.Helper()
		r, err := runAutopilotTick(c, f.root, set, "", scopePID, false)
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
}

func TestAutopilotTrainFillReadinessGlue(t *testing.T) {
	for _, tc := range []struct {
		name, policy                     string
		reviewed, clocked, holding, gate bool
	}{
		{"review disabled with done clock", `false`, false, true, true, false},
		{"reviewed fresh PR", `"light"`, true, true, true, false},
		{"missing required review", `"light"`, false, true, false, false},
		{"review disabled without clock", `false`, false, false, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, _, tick := fillTickFixture(t, tc.policy, tc.reviewed, tc.clocked)
			r := tick()
			if (len(r.Holding) == 1) != tc.holding {
				t.Fatalf("holding=%q, needs=%+v, want holding=%t", r.Holding, r.NeedsYou, tc.holding)
			}
			if tc.holding && r.Holding[0] != "holding train for main: 1/4 ready, oldest waited 6m of 20m" {
				t.Fatalf("holding=%q", r.Holding)
			}
			attempted := false
			for _, it := range r.NeedsYou {
				attempted = attempted || it.Kind == "gate-failed" && !strings.Contains(it.Why, "cannot read PR head")
			}
			for _, a := range r.Did {
				attempted = attempted || a.Action == "merge"
			}
			if attempted != tc.gate {
				t.Fatalf("gate attempted=%t, want %t; result=%+v", attempted, tc.gate, r)
			}
			if tc.holding {
				if r := tick(); len(r.Holding) != 0 {
					t.Fatalf("unchanged hold repeated: %q", r.Holding)
				}
			}
		})
	}
}

func TestAutopilotTrainFillRejectsQueuedMissingReview(t *testing.T) {
	c, root, _ := fillTickFixture(t, `"light"`, true, true)
	if _, err := config.Set(root, config.RoundTrainMaxKey, "2"); err != nil {
		t.Fatal(err)
	}
	queueSecondPR(t, c, root, "ben/1-fill")
	set, err := c.deps().roundSettings(root, roundConfigRequired)
	if err != nil {
		t.Fatal(err)
	}
	result, err := runAutopilotTick(c, root, set, "", scopePID, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Holding) != 1 || result.Holding[0] != "holding train for main: 1/2 ready, oldest waited 6m of 20m" {
		t.Fatalf("queued missing review contributed to train: holding=%q needs=%+v", result.Holding, result.NeedsYou)
	}
	waiting := false
	for _, it := range result.NeedsYou {
		waiting = waiting || it.Kind == "awaiting-review" && it.Target == "#12"
	}
	if !waiting {
		t.Fatalf("missing queued review was not reported: %+v", result)
	}
}

// With train fill off a PR with a FAIL verdict is due on every tick. The real
// train names it, and the other PR gets its own gate in the same tick unless it
// carries the refused commits.
func TestAutopilotGatesTheRestOfARefusedTrain(t *testing.T) {
	for _, tc := range []struct {
		from  string
		gated bool
	}{{"main", true}, {"ben/1-fill", false}} {
		t.Run("cut from "+tc.from, func(t *testing.T) {
			c, root, _ := fillTickFixture(t, `"light"`, true, true)
			for _, key := range []string{config.RoundTrainMaxKey, "round.trainFillMinutes"} {
				if _, err := config.Set(root, key, "0"); err != nil {
					t.Fatal(err)
				}
			}
			head := queueSecondPR(t, c, root, tc.from)
			at, _ := time.Parse(time.RFC3339, "2026-10-27T08:55:00Z")
			ben, err := c.deps().Git(context.Background(), root, "rev-parse", "ben/1-fill")
			if err != nil {
				t.Fatal(err)
			}
			for branch, rec := range map[string]verdict.Record{
				"ben/1-fill":  verdict.NewRecord(verdict.ReviewQuality, verdict.Fail, strings.TrimSpace(ben.Stdout), verdict.Body{}, at),
				"dana/2-fill": verdict.NewRecord(verdict.ReviewSpec, verdict.Pass, head, verdict.Body{}, at),
			} {
				if _, err := verdict.AddBranch(root, branch, rec); err != nil {
					t.Fatal(err)
				}
			}
			set, err := c.deps().roundSettings(root, roundConfigRequired)
			if err != nil {
				t.Fatal(err)
			}
			r, err := runAutopilotTick(c, root, set, "", scopePID, false)
			if err != nil {
				t.Fatal(err)
			}
			said := func(items []roundtick.Item, target, why string) bool {
				return slices.ContainsFunc(items, func(it roundtick.Item) bool { return it.Target == target && strings.HasPrefix(it.Why, why) })
			}
			if !said(r.NeedsYou, "ben", "verdict-blocked: ") {
				t.Fatalf("ben is not reported as refused: %+v", r.NeedsYou)
			}
			// The fixture has no full tier, so the lone gate ends on no-verify.
			if gated, held := said(r.NeedsYou, "#12", "no-verify: "), said(r.Holds, "#12", "cannot land without the commits of ben"); gated != tc.gated || held == tc.gated {
				t.Fatalf("gated %t held %t, want gated %t: needsYou %+v holds %+v", gated, held, tc.gated, r.NeedsYou, r.Holds)
			}
		})
	}
}

// queueSecondPR adds dana/2-fill, cut from from, as queued PR #12, unreviewed, to a
// fillTickFixture and returns its head.
func queueSecondPR(t *testing.T, c *Ctx, root, from string) string {
	t.Helper()
	gittest.Run(t, root, "branch", "dana/2-fill", from)
	gittest.Run(t, root, "push", "origin", "dana/2-fill")
	r, err := c.deps().Git(context.Background(), root, "rev-parse", "dana/2-fill")
	if err != nil || r.ExitCode != 0 {
		t.Fatalf("head: %+v %v", r, err)
	}
	head := strings.TrimSpace(r.Stdout)
	addRegistryRows(t, root, map[string][]map[string]any{"prs": {{"branch": "dana/2-fill", "pr": "#12", "base": "main", "issue": "2"}}})
	previous := trackerExec(c.deps())
	c.Deps.TrackerOptions = append(c.Deps.TrackerOptions, tracker.WithExec(func(ctx context.Context, cmd proc.Cmd) (proc.Result, error) {
		pr := map[string]any{"number": 12, "headRefName": "dana/2-fill", "headRefOid": head, "baseRefName": "main", "state": "OPEN", "body": "Closes #2\n\n## Assumptions\nNone\n\n## Rulings\nNone", "url": "https://github.com/o/r/pull/12"}
		if len(cmd.Args) >= 3 && cmd.Args[0] == "pr" && cmd.Args[1] == "view" && (cmd.Args[2] == "12" || cmd.Args[2] == "dana/2-fill") {
			b, err := json.Marshal(pr)
			return proc.Result{Stdout: string(b)}, err
		}
		res, err := previous(ctx, cmd)
		b := []byte(res.Stdout)
		if err == nil && res.ExitCode == 0 && len(cmd.Args) >= 2 && cmd.Args[0] == "pr" && cmd.Args[1] == "list" {
			include := true
			for i := 2; i+1 < len(cmd.Args); i++ {
				if cmd.Args[i] == "--head" && cmd.Args[i+1] != "dana/2-fill" || cmd.Args[i] == "--state" && cmd.Args[i+1] != "open" && cmd.Args[i+1] != "all" {
					include = false
				}
			}
			if include {
				var rows []map[string]any
				if err := json.Unmarshal(b, &rows); err != nil {
					t.Fatal(err)
				}
				rows = append(rows, pr)
				b, err = json.Marshal(rows)
			}
		}
		res.Stdout = string(b)
		return res, err
	}, func(name string) (string, error) { return "/fake/" + name, nil }))
	return head
}
