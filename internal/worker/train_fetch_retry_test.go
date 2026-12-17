package worker

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/l4ci/rota/internal/git"
	"github.com/l4ci/rota/internal/landing"
)

// afterVerifyFetchEnv fails the first `failures` fetches made once the verify
// command has run (it leaves a marker file) and counts every such fetch.
func afterVerifyFetchEnv(w *world, marker string, failures int, fetches *int) Env {
	return fetchEnvFrom(w, marker, 0, failures, fetches)
}

// fetchEnvFrom lets the first `skip` fetches after the marker through, then
// fails the next `failures` of them.
func fetchEnvFrom(w *world, marker string, skip, failures int, fetches *int) Env {
	return fetchEnvWhen(w, marker, skip, failures, fetches, func() bool { return true })
}

// fetchEnvWhen is fetchEnvFrom that counts a fetch only while when() holds.
func fetchEnvWhen(w *world, marker string, skip, failures int, fetches *int, when func() bool) Env {
	e := w.env(false)
	run := git.Exec
	e.Git = func(ctx context.Context, dir string, args ...string) (git.Result, error) {
		if _, err := os.Stat(marker); err == nil && len(args) > 0 && args[0] == "fetch" && when() {
			if *fetches++; *fetches > skip && *fetches <= skip+failures {
				return git.Result{ExitCode: 128, Stderr: "fatal: unable to access the remote\n"}, nil
			}
		}
		return run(ctx, dir, args...)
	}
	return e
}

// prTrainWorld is a one-PR train (slot w1, PR #7) whose verify leaves marker,
// so the train takes its remote path.
func prTrainWorld(t *testing.T, marker string) *world {
	t.Helper()
	w := newWorld(t, "https://github.com/o/r/pull/7")
	w.setConfig(fmt.Sprintf(`{"test":{"full":[%q]}}`, "printf r >> "+marker))
	return w
}

// AC-2: one transient fetch failure after a green verify still lands, and the
// verify ran once.
func TestTrainFetchAfterVerifyIsRetried(t *testing.T) {
	marker := filepath.Join(t.TempDir(), "ran")
	w := prTrainWorld(t, marker)
	fetches := 0
	res, err := afterVerifyFetchEnv(w, marker, 1, &fetches).Train(bg, w.dir, TrainOpts{Base: "main", Targets: []string{"w1"}})
	if err != nil || res.Verdict != landing.GatePass || len(res.Landed) != 1 {
		t.Fatalf("a retried fetch lands the train: %+v %v", res, err)
	}
	if fetches < 2 {
		t.Errorf("fetches after verify = %d, want a retry", fetches)
	}
	if got, _ := os.ReadFile(marker); string(got) != "r" {
		t.Errorf("verify ran %q, want exactly once", got)
	}
}

// AC-3: when every retry fails the train is CHECK-BROKE and the hint says a
// rerun with the same base and heads reuses the green verify.
func TestTrainFetchAfterVerifyHint(t *testing.T) {
	marker := filepath.Join(t.TempDir(), "ran")
	w := prTrainWorld(t, marker)
	fetches := 0
	res, err := afterVerifyFetchEnv(w, marker, 1000, &fetches).Train(bg, w.dir, TrainOpts{Base: "main", Targets: []string{"w1"}})
	if err != nil || res.Verdict != landing.GateCheckBroke || len(res.Landed) != 0 {
		t.Fatalf("want CHECK-BROKE landing nothing: %+v %v", res, err)
	}
	if fetches != trainFetchTries {
		t.Errorf("fetch attempts = %d, want %d", fetches, trainFetchTries)
	}
	if !strings.Contains(res.Hint, "same base and heads") || !strings.Contains(res.Hint, "reuses the green verify") {
		t.Errorf("hint should say a same-heads rerun reuses the verify: %q", res.Hint)
	}
}

// A fetch that fails between landings leaves a landed member: the base moved,
// so a rerun misses the cache and the hint must not promise reuse.
// Fetches fail only once w1 is on the local main: the one between landings.
func TestTrainFetchBetweenLandingsHasNoReuseHint(t *testing.T) {
	marker := filepath.Join(t.TempDir(), "ran")
	w := slicePRTrain(t)
	w.setConfig(fmt.Sprintf(`{"test":{"full":[%q]}}`, "printf r >> "+marker))
	fetches := 0
	res, err := fetchEnvWhen(w, marker, 0, 1000, &fetches, func() bool { return w.onMain("work.txt") }).Train(bg, w.dir, TrainOpts{Base: "main", Targets: []string{"w1", "w2"}, FinalSlice: []string{"w1", "w2"}})
	if err != nil || res.Verdict != landing.GateCheckBroke || len(res.Landed) != 1 {
		t.Fatalf("want CHECK-BROKE after one landing (fetches=%d): %+v %v", fetches, res, err)
	}
	if !strings.Contains(res.Err, "between landings") || res.Hint != "" {
		t.Errorf("no reuse hint after a landing: err=%q hint=%q", res.Err, res.Hint)
	}
}

// A verify that was not stored (no commands run) leaves nothing to reuse, so
// the hint must not promise it.
func TestTrainFetchUncachedVerifyHasNoReuseHint(t *testing.T) {
	marker := filepath.Join(t.TempDir(), "ran")
	if err := os.WriteFile(marker, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	w := prTrainWorld(t, marker)
	w.setConfig(`{"test":{"full":[]}}`)
	fetches := 0
	res, err := afterVerifyFetchEnv(w, marker, 1000, &fetches).Train(bg, w.dir, TrainOpts{Base: "main", Targets: []string{"w1"}})
	if err != nil || res.Verdict != landing.GateCheckBroke {
		t.Fatalf("want CHECK-BROKE: %+v %v", res, err)
	}
	if res.Hint != "" {
		t.Errorf("no reuse hint without a cached verify: %q", res.Hint)
	}
}
