// Package testiso keeps a test binary off the developer's real global rota
// config. Import it blank from a package whose tests load config: its init
// drops an exported ROTA_CONFIG_DIR and points XDG_CONFIG_HOME at a path that
// does not exist, so the global config loads as absent (a no-op by design).
// The path hangs off a private MkdirTemp dir that is removed at once, so the
// name is unguessable (no pre-planted config in shared tmp) and nothing leaks.
// A test that needs a global config sets ROTA_CONFIG_DIR (or XDG_CONFIG_HOME)
// itself with t.Setenv.
//
// The same init scrubs the host-session variables (HERDR_*, HC_*, ORCA_*, TMUX*) by prefix, and the harness config dirs (CLAUDE_CONFIG_DIR, CODEX_HOME),
// so a test never inherits the herdr or tmux pane a round runs in. Tripwire
// (tripwire.go) puts fake host binaries first on PATH for TestMains.
//
// It also sets GIT_CEILING_DIRECTORIES to the temp root. A worker slot's TMPDIR
// sits inside the main checkout, so a test project under t.TempDir() would let
// git walk up to the real checkout and write its .rota/ (#3478, #3508). Git
// never looks at or above a ceiling, so a worktree cwd outside it is unaffected.
//
// Finally it drops inherited command-scope Git config and points
// GIT_CONFIG_GLOBAL and GIT_CONFIG_SYSTEM at /dev/null in the
// process environment, so a git child of the code under test (which inherits
// it) ignores the developer's signing key, hooksPath and ~/.gitconfig just as
// gittest.Run does for fixture setup. A test of git configuration itself
// selects its own file or environment entries with t.Setenv after init.
package testiso

import (
	"os"
	"path/filepath"

	"github.com/l4ci/rota/internal/gitiso"
	"github.com/l4ci/rota/internal/hostenv"
)

func init() {
	hostenv.Scrub()
	os.Setenv("GIT_CEILING_DIRECTORIES", os.TempDir())
	gitiso.Scrub()
	d, err := os.MkdirTemp("", "rota-test-no-global-")
	if err != nil {
		panic(err)
	}
	os.Remove(d)
	os.Unsetenv("ROTA_CONFIG_DIR")
	os.Unsetenv("GOTMPDIR")                     // t.TempDir prefers it to TMPDIR; the gate points it into the checkout
	os.Setenv("TEST_TELEMETRY_DIR", os.DevNull) // a go child would write telemetry under XDG_CONFIG_HOME
	os.Setenv("XDG_CONFIG_HOME", filepath.Join(d, "nonexistent"))
}
