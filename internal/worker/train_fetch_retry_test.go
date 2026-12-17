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
	e := w.env(false)
	run := git.Exec
	e.Git = func(ctx context.Context, dir string, args ...string) (git.Result, error) {
		if _, err := os.Stat(marker); err == nil && len(args) > 0 && args[0] == "fetch" {
			if *fetches++; *fetches <= failures {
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
// rerun with the same heads reuses the green verify.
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
	if !strings.Contains(res.Hint, "same heads") || !strings.Contains(res.Hint, "reuses the green verify") {
		t.Errorf("hint should say a same-heads rerun reuses the verify: %q", res.Hint)
	}
}
