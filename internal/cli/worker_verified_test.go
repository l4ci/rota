package cli

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/l4ci/rota/internal/git"
	"github.com/l4ci/rota/internal/gittest"
	"github.com/l4ci/rota/internal/worker"
)

func verifiedWorkerProject(t *testing.T) string {
	t.Helper()
	dir := workerProject(t, `{"git":{"baseBranch":"main"},"test":{"full":["true"]}}`)
	gittest.Run(t, dir, "add", ".rota/config.json")
	gittest.Run(t, dir, "commit", "-qm", "config")
	rec := worker.VerifiedBase{Base: "main", Commit: gittest.Run(t, dir, "rev-parse", "HEAD"), Tree: gittest.Run(t, dir, "rev-parse", "HEAD^{tree}"), By: "gate", Target: "12", At: "2026-12-04T20:00:00Z", Commands: []string{"true"}}
	if err := worker.RecordVerifiedBase(context.Background(), git.Exec, dir, rec); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestWorkerVerifiedExitsThreeOnMovedBase(t *testing.T) {
	dir := verifiedWorkerProject(t)
	write(t, filepath.Join(dir, "moved"), "new tree")
	gittest.Run(t, dir, "add", "moved")
	gittest.Run(t, dir, "commit", "-qm", "move base")
	code, out, errOut := rotaIn(t, dir, "worker", "verified", "--json")
	if code != 3 {
		t.Fatalf("want exit 3 for moved base, got %d: %s %s", code, out, errOut)
	}
	if d := data(t, out); d["verified"] != false || d["reason"] != "tree-moved" {
		t.Fatalf("mismatch: %v", d)
	}
}

func TestWorkerVerifiedMatchAndGuards(t *testing.T) {
	for _, tc := range []struct {
		name, reason string
		mutate       func(*testing.T, string)
	}{
		{"match", "", func(*testing.T, string) {}},
		{"dirty", "dirty-base", func(t *testing.T, dir string) {
			write(t, filepath.Join(dir, ".rota/config.json"), `{"git":{"baseBranch":"main"},"test":{"full":["true"]},"extra":true}`)
		}},
		{"staged", "dirty-base", func(t *testing.T, dir string) {
			write(t, filepath.Join(dir, "new"), "staged")
			gittest.Run(t, dir, "add", "new")
		}},
		{"wrong branch", "base-not-checked-out", func(t *testing.T, dir string) { gittest.Run(t, dir, "checkout", "-qb", "other") }},
		{"detached", "base-not-checked-out", func(t *testing.T, dir string) { gittest.Run(t, dir, "checkout", "--detach", "-q") }},
		{"commands", "commands-changed", func(t *testing.T, dir string) {
			write(t, filepath.Join(dir, ".rota/config.json"), `{"git":{"baseBranch":"main"},"test":{"full":["echo changed"]}}`)
			gittest.Run(t, dir, "add", ".rota/config.json")
			gittest.Run(t, dir, "commit", "-qm", "commands")
		}},
		{"support", "", func(t *testing.T, dir string) {
			write(t, filepath.Join(dir, ".rota/config.local.json"), `{"round":{"role":"support"}}`)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := verifiedWorkerProject(t)
			tc.mutate(t, dir)
			before := gittest.Run(t, dir, "status", "--porcelain")
			code, out, errOut := rotaIn(t, dir, "worker", "verified", "--json")
			want := 0
			if tc.reason != "" {
				want = 3
			}
			if code != want {
				t.Fatalf("exit %d want %d: %s %s", code, want, out, errOut)
			}
			d := data(t, out)
			if d["verified"] != (want == 0) || d["base"] != "main" {
				t.Fatalf("data %v", d)
			}
			if tc.reason != "" && d["reason"] != tc.reason {
				t.Fatalf("reason %v want %s", d, tc.reason)
			}
			if want == 0 && (d["by"] != "gate" || d["target"] != "12" || d["tree"] == nil) {
				t.Fatalf("record missing: %v", d)
			}
			if after := gittest.Run(t, dir, "status", "--porcelain"); after != before {
				t.Fatalf("read-only verb changed worktree: %s -> %s", before, after)
			}
		})
	}
}

func TestWorkerVerifiedExplicitAndConfiguredBase(t *testing.T) {
	dir := verifiedWorkerProject(t)
	gittest.Run(t, dir, "branch", "release/x")
	for _, args := range [][]string{{"--base", "release/x"}, {"--base", "missing"}} {
		code, out, errOut := rotaIn(t, dir, append([]string{"worker", "verified", "--json"}, args...)...)
		if code != 3 || data(t, out)["verified"] != false || data(t, out)["base"] != args[1] {
			t.Fatalf("%v: %d %s %s", args, code, out, errOut)
		}
	}
	// An untracked file does not invalidate a tracked-tree verification.
	if err := os.WriteFile(filepath.Join(dir, "scratch"), []byte("untracked"), 0644); err != nil {
		t.Fatal(err)
	}
	code, out, errOut := rotaIn(t, dir, "worker", "verified", "--json")
	if code != 0 {
		t.Fatalf("untracked: %d %s %s", code, out, errOut)
	}
}

func TestWorkerVerifiedHumanRecord(t *testing.T) {
	dir := verifiedWorkerProject(t)
	code, out, errOut := rotaIn(t, dir, "worker", "verified")
	if code != 0 {
		t.Fatalf("exit %d: %s %s", code, out, errOut)
	}
	for _, fact := range []string{"main", gittest.Run(t, dir, "rev-parse", "HEAD"), gittest.Run(t, dir, "rev-parse", "HEAD^{tree}"), "gate", "12", "2026-12-04T20:00:00Z", "true"} {
		if !strings.Contains(out, fact) {
			t.Errorf("human output missing %q: %s", fact, out)
		}
	}
}

func TestWorkerVerifiedConfiguredNonMainBase(t *testing.T) {
	dir := verifiedWorkerProject(t)
	gittest.Run(t, dir, "checkout", "-qb", "release/x")
	write(t, filepath.Join(dir, ".rota/config.json"), `{"git":{"baseBranch":"release/x"},"test":{"full":["true"]}}`)
	gittest.Run(t, dir, "add", ".rota/config.json")
	gittest.Run(t, dir, "commit", "-qm", "release config")
	rec := worker.VerifiedBase{Base: "release/x", Commit: gittest.Run(t, dir, "rev-parse", "HEAD"), Tree: gittest.Run(t, dir, "rev-parse", "HEAD^{tree}"), By: "train", Target: "51,52", At: "2026-12-04T20:00:00Z", Commands: []string{"true"}}
	if err := worker.RecordVerifiedBase(context.Background(), git.Exec, dir, rec); err != nil {
		t.Fatal(err)
	}
	code, out, errOut := rotaIn(t, dir, "worker", "verified", "--json")
	if code != 0 || data(t, out)["base"] != "release/x" {
		t.Fatalf("configured base: %d %s %s", code, out, errOut)
	}
}
