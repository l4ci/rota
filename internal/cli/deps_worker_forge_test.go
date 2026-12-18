package cli

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/l4ci/rota/internal/land/forgeconfirm"
	"github.com/l4ci/rota/internal/proc"
	"github.com/l4ci/rota/internal/tracker"
)

// workerForge builds the forge of Deps.workerEnv over an executor fake that
// counts its calls. The Deps carry a read cache, as in production.
func workerForge(t *testing.T, calls *[]string) *Deps {
	t.Helper()
	d := testDeps()
	d.TrackerOptions = []tracker.Option{tracker.WithExec(func(_ context.Context, cmd proc.Cmd) (proc.Result, error) {
		*calls = append(*calls, cmd.Name+" "+strings.Join(cmd.Args, " "))
		return proc.Result{Stdout: `{"headRefName":"dana/7-x","state":"OPEN","title":"t","mergeable":"UNKNOWN"}`}, nil
	}, func(n string) (string, error) { return "/fake/" + n, nil })}
	if d.ReadCache == nil {
		t.Fatal("testDeps has no ReadCache: the test would not prove the forge skips it")
	}
	return d
}

// TestWorkerEnvForgeUsesTrackerOptions pins the one forge build site: the forge
// the worker env builds (gate, train and poll) runs through the TrackerOptions
// executor.
func TestWorkerEnvForgeUsesTrackerOptions(t *testing.T) {
	var calls []string
	d := workerForge(t, &calls)
	e := d.workerEnv()
	if e.Forge == nil {
		t.Fatal("workerEnv leaves Forge nil: the gate falls back to a forge without TrackerOptions")
	}
	f, err := e.Forge("github", t.TempDir(), tracker.Settings{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.PRView(context.Background(), 7); err != nil {
		t.Fatal(err)
	}
	if len(calls) != 1 {
		t.Fatalf("PRView did not reach the TrackerOptions executor once: %v", calls)
	}
}

// TestWorkerEnvForgeSkipsReadCache pins that the gate's forge reads are never
// served from memory: forgeRefuses retries PRMergeable until GitHub has
// computed it, the CI verifier polls CommitChecks until the checks settle and
// the gate re-reads PRView after a push. A cached first answer would end each
// loop early or never.
func TestWorkerEnvForgeSkipsReadCache(t *testing.T) {
	var calls []string
	d := workerForge(t, &calls)
	f, err := d.workerEnv().Forge("github", t.TempDir(), tracker.Settings{})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	reads := map[string]func() error{
		"PRMergeable": func() error { _, err := f.PRMergeable(ctx, 7); return err },
		"PRView":      func() error { _, err := f.PRView(ctx, 7); return err },
		"CommitChecks": func() error {
			_, err := f.CommitChecks(ctx, "abc123")
			return err
		},
	}
	for name, read := range reads {
		calls = nil
		if err := read(); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		first := len(calls)
		if err := read(); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if second := len(calls) - first; second != first {
			t.Errorf("%s: the repeat made %d forge calls, the first %d: it was served from the read cache", name, second, first)
		}
	}
}

// A real CLI worker forge must observe a merge SHA that appears after its
// first read even though Deps has the invocation's shared ReadCache.
func TestWorkerEnvForgeWaitsForLaggingMergeSHA(t *testing.T) {
	d := testDeps()
	if d.ReadCache == nil {
		t.Fatal("fixture must carry the production read cache")
	}
	reads := 0
	d.TrackerOptions = []tracker.Option{tracker.WithExec(func(_ context.Context, cmd proc.Cmd) (proc.Result, error) {
		if !strings.HasPrefix(strings.Join(cmd.Args, " "), "pr view 7 ") {
			t.Fatalf("unexpected forge call: %v", cmd.Args)
		}
		reads++
		out := `{"headRefName":"dana/7-x","state":"MERGED","mergeCommit":null}`
		if reads >= 2 {
			out = `{"headRefName":"dana/7-x","state":"MERGED","mergeCommit":{"oid":"bbbb2222"}}`
		}
		return proc.Result{Stdout: out}, nil
	}, func(string) (string, error) { return "/fake/gh", nil })}
	f, err := d.workerEnv().Forge("github", t.TempDir(), tracker.Settings{})
	if err != nil {
		t.Fatal(err)
	}
	var elapsed time.Duration
	sha, err := forgeconfirm.Await(func() (string, string, error) {
		info, err := f.PRView(context.Background(), 7)
		return info.State, info.MergeSHA, err
	}, func() error { elapsed += 2 * time.Second; return nil })
	if err != nil || sha != "bbbb2222" {
		t.Fatalf("sha=%q err=%v reads=%d; want the merge commit visible on the second read", sha, err, reads)
	}
	if reads != 2 || elapsed != 2*time.Second {
		t.Errorf("reads=%d elapsed=%v, want 2/2s", reads, elapsed)
	}
}
