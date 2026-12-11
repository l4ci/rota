package cli

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/l4ci/rota/internal/gittest"
)

// A refused round start leaves the repo-config baseline alone, so the drift
// stays reported; only a start that succeeds records a new one (#4699).
// rota:tree-scan
func TestRoundStartRecordsRepoConfigBaselineOnlyOnSuccess(t *testing.T) {
	dir := orchProject(t, false)
	write(t, filepath.Join(dir, ".rota", "BACKLOG.md"), "# TODO\n\n## Bugs\n\n## Features\n\n## Tasks\n\n## Completed\n")
	baseline := filepath.Join(dir, ".git", "rota", "repo-config-baseline")
	pid := strconv.Itoa(os.Getpid())
	start := func(args ...string) (int, string) {
		t.Helper()
		code, out, errOut := rotaStdin(t, dir, "", append([]string{"round", "start", "--holder-pid", pid, "--base", "feat/x", "--slots", "1"}, args...)...)
		return code, out + errOut
	}
	read := func() string {
		t.Helper()
		b, err := os.ReadFile(baseline)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	if code, out := start(); code != 0 {
		t.Fatalf("first start: %d %s", code, out)
	}
	before := read()
	gittest.Run(t, dir, "config", "--local", "core.hooksPath", "/x")

	refused := func(name string, args ...string) {
		t.Helper()
		code, out := start(args...)
		if code == 0 {
			t.Fatalf("%s: start succeeded: %s", name, out)
		}
		if got := read(); got != before {
			t.Errorf("%s: refused start (exit %d) changed the baseline:\n%s", name, code, out)
		}
	}
	refused("slot count", "--slots", "99")
	refused("slate without items", "--scope", "slate")
	refused("items without slate", "--scope", "open", "--items", "1")

	// The lease belongs to this process; another live pid is a second holder.
	refused("held lease", "--holder-pid", strconv.Itoa(os.Getppid()))

	code, out := start()
	if code != 0 {
		t.Fatalf("start after refusals: %d %s", code, out)
	}
	if n := strings.Count(out, "added: core.hookspath"); n != 1 {
		t.Errorf("drift warning count = %d, want 1:\n%s", n, out)
	}
	if read() == before {
		t.Error("successful start recorded no new baseline")
	}
	if _, out := start(); strings.Contains(out, "core.hookspath") {
		t.Errorf("drift still warned after the recording start:\n%s", out)
	}
}
