package cli

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/l4ci/rota/internal/bugreport"
	"github.com/l4ci/rota/internal/connections"
	"github.com/l4ci/rota/internal/fsio"
	"github.com/l4ci/rota/internal/git"
	"github.com/l4ci/rota/internal/gittest"
	"github.com/l4ci/rota/internal/proc"
	"github.com/l4ci/rota/internal/tracker"
)

// An unparseable user file is the user's to fix: exit 5 naming it, no rota
// mistake recorded, the file left as it was (#4691).
func TestUnparseableUserFileIsNotARotaBug(t *testing.T) {
	const bad = "{not json\n"
	connectFile := func(xdg string) string { return filepath.Join(xdg, "rota", "connections.json") }
	settingsFile := func(dir string) string { return filepath.Join(dir, ".claude", "settings.local.json") }
	for _, tc := range []struct {
		name, stdin, hint string
		settings          bool
		args              []string
	}{
		{name: "connect list", args: []string{"connect", "list"}},
		{name: "connect add", stdin: "tok\n", args: []string{"connect", "add", "work", "--kind", "jira", "--site", "https://acme.atlassian.net", "--user", "me@acme.com", "--token-stdin"}},
		{name: "connect remove", args: []string{"connect", "remove", "work"}},
		{name: "hook install", settings: true, hint: "fix or move the settings file", args: []string{"hook", "install"}},
		{name: "hook uninstall", settings: true, hint: "fix or move the settings file", args: []string{"hook", "uninstall"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newConnectEnv(t)
			e.d.RecordMistakes = true
			dir := orchProject(t, false)
			t.Setenv("CLAUDE_CONFIG_DIR", t.TempDir())
			path := connectFile(e.xdg)
			if tc.settings {
				path = settingsFile(dir)
			}
			write(t, path, bad)
			o := trRunWith(t, e.d, dir, tc.stdin, tc.args...)
			if o.code != ExitUnavailable {
				t.Errorf("exit %d, want %d; %q %q", o.code, ExitUnavailable, o.stdout, o.stderr)
			}
			if !strings.Contains(o.stderr, filepath.Base(path)) {
				t.Errorf("stderr does not name the file: %q", o.stderr)
			}
			if !strings.Contains(o.stderr, tc.hint) {
				t.Errorf("stderr lacks the hint %q: %q", tc.hint, o.stderr)
			}
			// A settings file is the user's own: one next step, and never
			// "remove it" or "state file".
			if tc.settings && (strings.Contains(o.stderr, "remove it") || strings.Contains(o.stderr, "state file")) {
				t.Errorf("settings file message: %q", o.stderr)
			}
			if got, _ := os.ReadFile(path); string(got) != bad {
				t.Errorf("file changed: %q", got)
			}
			if recs, _ := bugreport.Load(context.Background(), git.Exec, dir); len(recs) != 0 {
				t.Errorf("recorded a rota mistake: %+v", recs)
			}
		})
	}
}

// A busy lock is a retry (exit 6). The case waits out fsio.LockTimeout, so
// there is only one.
func TestBusyLockExitsRetry(t *testing.T) {
	e := newConnectEnv(t)
	path := filepath.Join(e.xdg, "rota", "connections.json")
	write(t, path, "{}\n")
	var o trOut
	if err := fsio.Locked(path, fsio.LockTimeout, func() error {
		o = trRunWith(t, e.d, t.TempDir(), "", "connect", "remove", "work")
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if o.code != ExitRetry {
		t.Errorf("exit %d, want %d; %q", o.code, ExitRetry, o.stderr)
	}
}

// A verb that keeps its own class still yields to a signal only a verb-local
// context saw, as interrupted does.
func TestUnlessClassifiedHonoursSeenSignal(t *testing.T) {
	d := testDeps()
	d.Signals = newSignals()
	c := &Ctx{Deps: d}
	err, own := fmt.Errorf("read: %w", context.Canceled), Failed("no")
	if got := c.unlessClassified(err, own); got != error(own) {
		t.Errorf("no signal: got %v, want the verb's own class", got)
	}
	d.Signals.mark()
	if got := c.unlessClassified(err, own); got != err {
		t.Errorf("signal seen: got %v, want the cancellation", got)
	}
}

// cancelKeychain delivers the interrupt from inside the secret store.
type cancelKeychain struct {
	fakeKeychain
	cancel context.CancelFunc
}

func (k *cancelKeychain) Delete(context.Context, string) error {
	k.cancel()
	return context.Canceled
}

func TestInterruptedConnectRemoveExits130(t *testing.T) {
	e := newConnectEnv(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	e.d.Keychain = func() connections.Store { return &cancelKeychain{cancel: cancel} }
	chdirForTest(t, t.TempDir())
	var so, se bytes.Buffer
	if code := runWithContext(ctx, Tree(), e.d, []string{"connect", "remove", "work"}, strings.NewReader(""), &so, &se); code != ExitInterrupted {
		t.Errorf("exit %d, want %d; %q", code, ExitInterrupted, se.String())
	}
}

// An interrupt while review depth reads the issue stays an interrupt, not a "no".
func TestInterruptedReviewDepthExits130(t *testing.T) {
	root := newRepo(t, t.TempDir(), "proj", "main")
	gittest.Run(t, root, "checkout", "-q", "-b", "nia/6-small")
	write(t, filepath.Join(root, "x.txt"), "x\n")
	gittest.Run(t, root, "add", "x.txt")
	gittest.Run(t, root, "commit", "-q", "-m", "small change")
	write(t, filepath.Join(root, ".rota", "config.json"),
		`{"forge": {"provider": "github"}, "issues": {"source": "github"},"ship":{"review":{"default":"full","lightBelow":100000,"labels":{"risk:high":"full"}}}}`)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	deps := testDeps()
	deps.TrackerOptions = []tracker.Option{tracker.WithExec(func(_ context.Context, cmd proc.Cmd) (proc.Result, error) {
		if len(cmd.Args) > 2 && cmd.Args[0] == "issue" && cmd.Args[1] == "view" {
			cancel()
			return proc.Result{}, context.Canceled
		}
		return proc.Result{Stdout: "[]"}, nil
	}, func(n string) (string, error) { return "/fake/" + n, nil })}
	chdirForTest(t, root)
	var so, se bytes.Buffer
	if code := runWithContext(ctx, Tree(), deps, []string{"review", "depth", "nia/6-small", "--json"}, strings.NewReader(""), &so, &se); code != ExitInterrupted {
		t.Errorf("exit %d, want %d; %q %q", code, ExitInterrupted, so.String(), se.String())
	}
}
