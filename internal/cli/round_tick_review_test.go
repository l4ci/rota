package cli

import (
	"context"
	"fmt"
	"github.com/l4ci/rota/internal/gittest"
	"github.com/l4ci/rota/internal/landing"
	"io"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/l4ci/rota/internal/git"
	"github.com/l4ci/rota/internal/proc"
	"github.com/l4ci/rota/internal/tracker"
	"github.com/l4ci/rota/internal/verdict"
	"github.com/l4ci/rota/internal/worker"
)

func reviewVerdictsMissing(c *Ctx, root, slot, base string) string {
	why, _, _ := (&tickWorld{c: c, root: root}).ReviewReadiness(slot, base)
	return why
}

func TestAutopilotReviewProbeLetsPRStateReachGate(t *testing.T) {
	for _, state := range []string{"CLOSED", "MERGED", "OPEN"} {
		t.Run(state, func(t *testing.T) {
			const branch = "ben/2185-x"
			dir := nudgeProject(t, []string{branch}, nil)
			remote := t.TempDir()
			gittest.Run(t, remote, "init", "--bare", "-q")
			gittest.Run(t, dir, "remote", "add", "origin", remote)
			gittest.Run(t, dir, "push", "-q", "origin", "main", branch)
			write(t, filepath.Join(dir, ".rota", "config.json"), `{"forge":{"provider":"github"},"ship":{"review":"full"}}`)
			addRegistryRows(t, dir, map[string][]map[string]any{
				"slots": {{"name": "ben", "state": "done", "branch": branch, "pr": "#11", "task": "2185"}},
			})
			deps := testDeps()
			// An open PR targeting another base is also an identity refusal,
			// not evidence that the head is waiting for review.
			deps.TrackerOptions = []tracker.Option{tracker.WithExec(func(context.Context, proc.Cmd) (proc.Result, error) {
				return proc.Result{Stdout: fmt.Sprintf(`{"state":%q,"headRefName":%q,"baseRefName":"other"}`, state, branch)}, nil
			}, func(n string) (string, error) { return "/fake/" + n, nil })}
			c := &Ctx{Deps: deps, ctx: context.Background(), Stderr: io.Discard}
			probe, err := workerEnvCtx(c, c.Context()).Gate(c.Context(), dir, worker.GateOpts{Slot: "ben", Base: "main", ReviewsOnly: true})
			if err != nil || probe.Verdict != landing.GatePRMismatch {
				t.Fatalf("fixture did not reach PR state refusal: %+v %v", probe, err)
			}
			if why := reviewVerdictsMissing(c, dir, "ben", "main"); why != "" {
				t.Fatalf("PR state refusal must reach the real gate, got review wait: %s", why)
			}
		})
	}
}

func TestAutopilotReviewProbeMustConfirmReadiness(t *testing.T) {
	dir := nudgeProject(t, []string{"ben/2175-x"}, nil)
	addRegistryRows(t, dir, map[string][]map[string]any{
		"slots": {{"name": "ben", "state": "done", "branch": "ben/2175-x", "pr": "#11", "task": "2175"}},
	})
	c := &Ctx{Deps: testDeps(), ctx: context.Background(), Stderr: io.Discard}
	// No origin: the probe stops before it can read the head's reviews.
	// That cannot grant the autopilot permission to run a real gate.
	if why := reviewVerdictsMissing(c, dir, "ben", "main"); why == "" {
		t.Fatal("autopilot treated an incomplete review probe as ready to gate")
	}
}

func TestAutopilotWaitsForEveryReviewAtHead(t *testing.T) {
	dir := nudgeProject(t, []string{"ben/2175-x"}, nil)
	write(t, filepath.Join(dir, ".rota", "config.json"), `{"ship":{"review":"full"}}`)
	addRegistryRows(t, dir, map[string][]map[string]any{
		"slots": {{"name": "ben", "state": "done", "branch": "ben/2175-x", "task": "2175"}},
	})
	deps := testDeps()
	c := &Ctx{Deps: deps, ctx: context.Background(), Stderr: io.Discard}
	res, err := deps.Git(c.Context(), dir, "rev-parse", "ben/2175-x")
	if err != nil || res.ExitCode != 0 {
		t.Fatalf("head: %+v %v", res, err)
	}
	head := strings.TrimSpace(res.Stdout)
	add := func(kind, sha string) {
		t.Helper()
		if _, err := verdict.AddBranch(dir, "ben/2175-x", verdict.NewRecord(kind, verdict.Pass, sha, verdict.Body{}, time.Now())); err != nil {
			t.Fatal(err)
		}
	}
	check := func(wait bool) {
		t.Helper()
		why := reviewVerdictsMissing(c, dir, "ben", "main")
		if (why != "") != wait {
			t.Fatalf("waiting = %t, want %t: %s", why != "", wait, why)
		}
	}
	check(true)
	add(verdict.ReviewSpec, head)
	check(true)
	add(verdict.ReviewQuality, strings.Repeat("0", 40))
	check(true)
	add(verdict.ReviewQuality, head)
	check(false)
}

// In an umbrella the reviews sit under "<repo>:<branch>": the tick's readiness
// gate must read that key, or it waits forever for reviews the gate already has.
func TestAutopilotReadinessReadsTheSubRepoKey(t *testing.T) {
	const branch = "ben/2175-x"
	dir := nudgeProject(t, []string{branch}, nil)
	write(t, filepath.Join(dir, ".rota", "config.json"), `{"ship":{"review":"full"}}`)
	addRegistryRows(t, dir, map[string][]map[string]any{
		"slots": {{"name": "ben", "state": "done", "branch": branch, "task": "2175"}},
	})
	deps := testDeps()
	c := &Ctx{Repo: "sub", Deps: deps, ctx: context.Background(), Stderr: io.Discard}
	res, err := deps.Git(c.Context(), dir, "rev-parse", branch)
	if err != nil || res.ExitCode != 0 {
		t.Fatalf("head: %+v %v", res, err)
	}
	head := strings.TrimSpace(res.Stdout)
	for _, kind := range []string{verdict.ReviewSpec, verdict.ReviewQuality} {
		if _, err := verdict.AddBranch(dir, verdict.BranchKey("sub", branch), verdict.NewRecord(kind, verdict.Pass, head, verdict.Body{}, time.Now())); err != nil {
			t.Fatal(err)
		}
	}
	if why := reviewVerdictsMissing(c, dir, "ben", "main"); why != "" {
		t.Fatalf("readiness ignored the sub-repo key: %s", why)
	}
}

// An observing world asks the gate for its no-write variant: no fetch. The
// applying world fetches, which is the positive control.
func TestTickWorldReviewReadinessObserveSkipsFetch(t *testing.T) {
	for _, observe := range []bool{false, true} {
		const branch = "ben/2185-x"
		dir := nudgeProject(t, []string{branch}, nil)
		remote := t.TempDir()
		gittest.Run(t, remote, "init", "--bare", "-q")
		gittest.Run(t, dir, "remote", "add", "origin", remote)
		gittest.Run(t, dir, "push", "-q", "origin", "main", branch)
		write(t, filepath.Join(dir, ".rota", "config.json"), `{"forge":{"provider":"github"},"ship":{"review":"full"}}`)
		addRegistryRows(t, dir, map[string][]map[string]any{
			"slots": {{"name": "ben", "state": "done", "branch": branch, "pr": "#11", "task": "2185"}},
		})
		deps := testDeps()
		deps.TrackerOptions = []tracker.Option{tracker.WithExec(func(context.Context, proc.Cmd) (proc.Result, error) {
			return proc.Result{Stdout: fmt.Sprintf(`{"state":"OPEN","headRefName":%q,"baseRefName":"main"}`, branch)}, nil
		}, func(n string) (string, error) { return "/fake/" + n, nil })}
		real, fetches := deps.Git, 0
		deps.Git = func(ctx context.Context, d string, args ...string) (git.Result, error) {
			if len(args) > 0 && args[0] == "fetch" {
				fetches++
			}
			return real(ctx, d, args...)
		}
		c := &Ctx{Deps: deps, ctx: context.Background(), Stderr: io.Discard}
		(&tickWorld{c: c, root: dir, observe: observe}).ReviewReadiness("ben", "main")
		if want := !observe; (fetches > 0) != want {
			t.Errorf("observe=%v: fetches=%d, want fetch=%v", observe, fetches, want)
		}
	}
}

// An observing world's reviewer reads architecture facts without seeding the
// review timestamp; the applying reviewer is the positive control.
func TestTickWorldReviewObserveIsInspecting(t *testing.T) {
	w := &tickWorld{observe: true}
	if _, ok := w.Review().(inspectingReviewer); !ok {
		t.Fatalf("observing world's Review() is %T, want inspectingReviewer", w.Review())
	}
	w.observe = false
	if _, ok := w.Review().(reviewAdapter); !ok {
		t.Fatalf("applying world's Review() is %T, want reviewAdapter", w.Review())
	}
}
