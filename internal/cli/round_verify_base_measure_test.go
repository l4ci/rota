package cli

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/l4ci/rota/internal/gittest"
	"github.com/l4ci/rota/internal/worker"
)

// This fixture also compiles against the pre-feature original archive.
func TestVerifyBaseCulpritMeasurement(t *testing.T) {
	root := workerProject(t, `{"test":{"full":["base-command"]}}`)
	for i := 1; i <= 5; i++ {
		branch := fmt.Sprintf("side-%d", i)
		gittest.Run(t, root, "checkout", "-qb", branch)
		write(t, filepath.Join(root, "version"), strconv.Itoa(i))
		gittest.Run(t, root, "add", "version")
		gittest.Run(t, root, "commit", "-qm", "side")
		gittest.Run(t, root, "checkout", "-q", "main")
		gittest.Run(t, root, "merge", "--no-ff", "-qm", fmt.Sprintf("Merge pull request #%d from topic", 200+i), branch)
	}
	deps := testDeps()
	deps.WorkerEnv = func() worker.Env {
		return worker.Env{Shell: func(_ context.Context, dir, cmd string) (string, int) {
			b, _ := os.ReadFile(filepath.Join(dir, "version"))
			n, _ := strconv.Atoi(string(b))
			if n >= 3 {
				return "persistent red", 1
			}
			return "ok", 0
		}}
	}
	code, out, stderr := rotaInWith(t, deps, root, "round", "verify-base", "--base", "main")
	count := strings.Count(out, "culprit #203")
	want := 1
	if os.Getenv("ROTA_MEASURE_ORIGINAL_BASE") == "1" {
		want = 0
		if code != 2 || !strings.Contains(stderr, "unknown command") {
			t.Fatalf("original feature-absent result: %d %s %s", code, out, stderr)
		}
	} else if code != 1 {
		t.Fatalf("red command must exit 1: %d %s %s", code, out, stderr)
	}
	t.Logf("persistent-red culprit-count=%d exit=%d feature-present=%v stdout=%q stderr=%q", count, code, code != 2, out, stderr)
	if count != want {
		t.Fatalf("culprit-count=%d want=%d", count, want)
	}
}
