package roundtick

import (
	"context"
	"reflect"
	"testing"

	"github.com/l4ci/rota/internal/landing"
	"github.com/l4ci/rota/internal/postgate"
)

type cleanupWorld struct {
	*fakeWorld
	env      postgate.Env
	warnings []string
}

func (w *cleanupWorld) Landing(_ context.Context, r postgate.Request) (postgate.Env, postgate.Request, error) {
	return w.env, r, nil
}
func (w *cleanupWorld) Warn(s string) { w.warnings = append(w.warnings, s) }

type cleanupRunner struct{ postgate.Runner }

func (cleanupRunner) Gate(context.Context, string, postgate.GateOpts) (landing.GateResult, error) {
	return landing.GateResult{Verdict: landing.GatePass, Issue: "12", PR: "20", Branch: "topic", Base: "main", MergeCommit: "merge"}, nil
}

func TestLandedCleanupTickWarningParity(t *testing.T) {
	w := &cleanupWorld{fakeWorld: &fakeWorld{}}
	w.env = postgate.Env{Book: cleanupBook{}}
	w.env.Runner = cleanupRunner{}
	w.env.CaptureCleanup = func(context.Context, string, []string) ([]postgate.CleanupRequest, error) {
		return []postgate.CleanupRequest{{Round: 1, Issue: "12", PR: "20", Branch: "topic", Head: "head"}}, nil
	}
	want := postgate.CleanupResult{Request: postgate.CleanupRequest{Branch: "topic"}, Removed: []postgate.CleanupEntry{{Kind: "branch", Name: "topic"}}, Warnings: []string{"advisory"}}
	w.env.CleanupLanded = func(context.Context, string, postgate.CleanupRequest) postgate.CleanupResult { return want }
	run := NewEnv(w, Config{}).RunGate(context.Background(), "ben", "main")
	if !reflect.DeepEqual(w.warnings, run.Warnings) || !reflect.DeepEqual(run.Warnings, want.Lines()) {
		t.Fatalf("tick warnings %v run %+v", w.warnings, run)
	}
}

type cleanupBook struct{ postgate.Book }

func (cleanupBook) ClearItemStart(string, string) error       { return nil }
func (cleanupBook) ClearBestOf(string, string) error          { return nil }
func (cleanupBook) ClearBounces(string, string) error         { return nil }
func (cleanupBook) ReleaseSlice(string, string, string) error { return nil }
