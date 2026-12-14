package cli

import (
	"context"
	"errors"
	"fmt"
	"github.com/l4ci/rota/internal/migrate"
	"github.com/l4ci/rota/internal/tracker"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/l4ci/rota/internal/gittest"
	"github.com/l4ci/rota/internal/host"
	"github.com/l4ci/rota/internal/proc"
	"github.com/l4ci/rota/internal/pushhooktest"
	"github.com/l4ci/rota/internal/pystr"
	"github.com/l4ci/rota/internal/testiso"
)

// goldenDay is the day the goldens in testdata/golden were recorded from the
// retired helpers. The knowledge, glossary, decisions and migrate verbs stamp
// the day on what they write, so testDeps pins Deps.Today to that day.
const goldenDay = "2026-10-03"

// TestMain puts tripwire gh and glab
// first on PATH: issue mode builds the real tracker unless a test injects one,
// and no test may reach a forge.
func TestMain(m *testing.M) {
	tw, err := testiso.NewTripwire("cli-tripwire", "gh", "glab", "codex")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	dir := tw.Dir
	// The usage-limit watcher (D3) types into panes: no test may reach the
	// real tmux or herdr this round runs in. The default host is a fake that
	// records; testiso scrubs the pane variables.
	os.Unsetenv("ROTA_TEST_LOCK_HELD")
	// Retry and bulk-write pauses would only slow the tests down.
	tracker.RetryPause = 0
	migrate.BulkPace = 0
	// `rota init` registers the project in the global registry (#24): no test
	// may write the developer's real ~/.local/state/rota.
	os.Setenv("XDG_CONFIG_HOME", filepath.Join(dir, "xdg"))
	os.Setenv("XDG_STATE_HOME", filepath.Join(dir, "xstate"))
	// `rota init` seeds an unset global test.slots from the roster (#4092).
	// Pin it here so no init in this process rewrites the shared global config
	// that later tests read; the seeding test uses its own XDG_CONFIG_HOME.
	if err := os.MkdirAll(filepath.Join(dir, "xdg", "rota"), 0o755); err == nil {
		os.WriteFile(filepath.Join(dir, "xdg", "rota", "config.json"), []byte(`{"test":{"slots":1}}`), 0o644)
	}
	// Fixture repos commit and merge: the identity comes from here, not from
	// the developer's (or CI's missing) global git config. t@x, not gittest's
	// default: the goldens hold commit hashes made under it.
	gittest.SetIdentity(gittest.CLIGoldenIdentity...)
	if err := pushhooktest.BuildRota(tw.Dir); err != nil {
		fmt.Fprintln(os.Stderr, err)
		tw.Close()
		os.Exit(1)
	}
	code := m.Run()
	if hit := tw.Check(); hit != "" {
		fmt.Fprintf(os.Stderr, "FAIL: tests exec'd the forge CLI from PATH:\n%s", hit)
		code = 1
	}
	if lost := droppedReport(); lost != "" {
		fmt.Fprintf(os.Stderr, "FAIL: an exit-5 failure dropped data without Error.KeepData:\n%s\n", lost)
		code = 1
	}
	tw.Close()
	os.Exit(code)
}

// testDeps is what a test's invocation reaches: the real machine, except the
// usage-limit watcher's host, which is a fake that records. A test swaps a
// field on its own copy and runs through mainWith, so nothing leaks across
// tests.
func testDeps() *Deps {
	d := defaultDeps()
	d.RecordMistakes = false
	d.DroppedData = recordDrop
	d.QuotaExchange = func(context.Context, proc.Cmd, func(io.Reader, io.Writer) error) error {
		return errors.New("offline quota source")
	}
	pinDay(d, goldenDay)
	// doctor's disk check reads the real volume: pin a healthy one so a full
	// developer disk does not add a line to every doctor golden (#85).
	d.DiskUsage = fixedDisk(50, 100)
	// No test reads a real orphan or signals a real process (#5462): the
	// process kind of reap is off unless a test swaps in a recorder.
	d.EndProcess = nil
	d.Host = func(kind host.Kind) host.Host {
		if kind == "herdr" {
			return &absentHerdr{}
		}
		return &limFake{}
	}
	return d
}

// pinNow fixes the clock Deps.Now reads (RFC 3339). Today stays as pinned.
func pinNow(d *Deps, rfc3339 string) {
	t, err := time.Parse(time.RFC3339, rfc3339)
	if err != nil {
		panic(err)
	}
	d.Now = func() time.Time { return t }
}

// pinDay fixes the day Deps.Today reads (YYYY-MM-DD).
func pinDay(d *Deps, day string) {
	t, ok := pystr.ParseDate(day)
	if !ok {
		panic("bad day " + day)
	}
	d.Today = func() time.Time { return t }
}

// pinHolder names pid as the process holding the round lease.
func pinHolder(d *Deps, pid int) { d.HolderPID = func() int { return pid } }

// dirPins are per-project Deps pins: a helper that builds a project (orchProject)
// registers them, and ONLY rotaIn/rotaStdin (via depsIn) apply them, and only
// when they run in exactly that dir. Helpers that take explicit Deps (rotaInWith,
// rotaRunWith, runMain, runMainWith, mainWith(testDeps())) and runs in a subdir
// of the pinned dir get the real clock and holder with no error: pass
// depsIn(dir) as their Deps, or pin the Deps yourself.
// Keys are unique temp dirs, removed at test cleanup.
var dirPins sync.Map // dir -> []func(*Deps)

// pinDir adds pins to rotaIn/rotaStdin runs in dir (see dirPins for what it misses).
func pinDir(t *testing.T, dir string, pins ...func(*Deps)) {
	t.Helper()
	old, _ := dirPins.Load(dir)
	prev, _ := old.([]func(*Deps))
	dirPins.Store(dir, append(slices.Clone(prev), pins...))
	t.Cleanup(func() { dirPins.Delete(dir) })
}

// depsIn is testDeps with the pins registered for dir.
func depsIn(dir string) *Deps {
	d := testDeps()
	v, _ := dirPins.Load(dir)
	pins, _ := v.([]func(*Deps))
	for _, p := range pins {
		p(d)
	}
	return d
}

// absentHerdr is herdr on a machine without it: Require fails, so the verbs
// that need it report it unavailable instead of reaching a real one.
type absentHerdr struct{ cliHost }

func (*absentHerdr) Kind() host.Kind { return host.Herdr }

func (a *absentHerdr) Capabilities() host.Capabilities { return host.CapabilitiesOf(a) }
func (*absentHerdr) Require() error                    { return errors.New("herdr is not installed") }

// mainWith is Main with the given Deps.
func mainWith(d *Deps, args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	return run(Tree(), d, args, stdin, stdout, stderr)
}
