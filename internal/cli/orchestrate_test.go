package cli

import (
	"bytes"
	"context"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/l4ci/rota/internal/harness"
	"github.com/l4ci/rota/internal/host"
	"github.com/l4ci/rota/internal/orchestrate"
	"github.com/l4ci/rota/internal/proc"
	"github.com/l4ci/rota/internal/worker"
)

// launchRig replaces the launcher's outside world: no herdr, tmux or agent is
// reached, and Exec records instead of replacing the test process.
type launchRig struct {
	env       map[string]string
	installed []string
	runs      []string
	execs     [][]string
	panes     string // `herdr pane list` reply; empty means the call is not faked
}

func useLaunchRig(d *Deps, env map[string]string, installed ...string) *launchRig {
	r := &launchRig{env: env, installed: installed}
	d.OrchestrateEnv = func() orchestrate.Env {
		look := func(n string) (string, error) {
			for _, i := range r.installed {
				if i == n {
					return "/fake/" + n, nil
				}
			}
			return "", errors.New("not found")
		}
		run := func(_ context.Context, cmd proc.Cmd) (host.Result, error) {
			r.runs = append(r.runs, cmd.Name+" "+strings.Join(cmd.Args, " "))
			if cmd.Name == "herdr" && r.panes != "" {
				switch strings.Join(cmd.Args, " ") {
				case "pane list":
					return host.Result{Stdout: r.panes}, nil
				case "tab list":
					return host.Result{Stdout: `{"result":{"tabs":[]}}`}, nil
				case "workspace list":
					return host.Result{Stdout: `{"result":{"workspaces":[]}}`}, nil
				}
			}
			if cmd.Name == "herdr" && cmd.Args[0] == "tab" {
				return host.Result{Stdout: `{"result":{"tab":{"tab_id":"w1:t2"},"root_pane":{"pane_id":"w1:p2"}}}`}, nil
			}
			return host.Result{}, nil
		}
		get := func(k string) string { return r.env[k] }
		return orchestrate.Env{Getenv: get, LookPath: look, Self: "/bin/rota",
			Host: func(kind host.Kind) host.Host {
				return host.New(kind, host.Deps{Run: run, Getenv: get, LookPath: look})
			},
			Exec: func(path string, argv, _ []string) error {
				r.execs = append(r.execs, append([]string{path}, argv...))
				return nil
			}}
	}
	return r
}

func passingDoctor(t *testing.T, d *Deps) {
	t.Helper()
	d.LookPath = fakeToolLookup(doctorFakes(t, map[string]string{"git": `case "$1" in remote) exit 2;; esac; exit 0`}))
}

func TestOrchestrateDryRunPlansWithoutStarting(t *testing.T) {
	deps := testDeps()
	passingDoctor(t, deps)
	r := useLaunchRig(deps, nil)
	dir := trackerProject(t, "")
	code, env, errs := rotaRunWith(t, deps, "--json", "-C", dir, "orchestrate", "--dry-run")
	if code != 0 {
		t.Fatalf("exit %d: %v %s", code, env, errs)
	}
	d := umbData(env)
	if d["harness"] != harness.Claude || d["host"] != "solo" || d["mode"] != "inplace" || d["changed"] != false || d["dryRun"] != true {
		t.Errorf("data = %v", d)
	}
	if len(r.runs)+len(r.execs) != 0 {
		t.Errorf("dry run must start nothing: %v %v", r.runs, r.execs)
	}
}

func TestOrchestrateOpensATabInsideHerdr(t *testing.T) {
	deps := testDeps()
	passingDoctor(t, deps)
	r := useLaunchRig(deps, map[string]string{"HERDR_ENV": "1", "HERDR_WORKSPACE_ID": "w1"}, "herdr")
	dir := trackerProject(t, "")
	code, env, errs := rotaRunWith(t, deps, "--json", "-C", dir, "orchestrate")
	if code != 0 {
		t.Fatalf("exit %d: %v %s", code, env, errs)
	}
	if d := umbData(env); d["tab"] != "w1:t2" || d["changed"] != true || d["host"] != "herdr" {
		t.Errorf("data = %v", d)
	}
	if got := strings.Join(r.runs, "\n"); !strings.Contains(got, "herdr pane run w1:p2 /bin/rota keepalive run --first-prompt /rota-orchestrate -- claude") {
		t.Errorf("runs:\n%s", got)
	}
}

func TestOrchestrateRecordsItsPlainPaneAsTheCLIPane(t *testing.T) {
	for _, tc := range []struct{ name, pane, agent, want string }{
		{"plain pane", "w1:p1", "", "w1:p1"},
		{"agent pane", "w1:p1", "claude", ""},
		{"not in herdr", "", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			deps := testDeps()
			passingDoctor(t, deps)
			r := useLaunchRig(deps, map[string]string{"HERDR_ENV": "1", "HERDR_WORKSPACE_ID": "w1", "HERDR_PANE_ID": tc.pane}, "herdr")
			r.panes = `{"result":{"panes":[{"pane_id":"w1:p1","tab_id":"w1:t1","workspace_id":"w1","agent":"` + tc.agent + `"}]}}`
			dir := trackerProject(t, "")
			if code, env, errs := rotaRunWith(t, deps, "--json", "-C", dir, "orchestrate"); code != 0 {
				t.Fatalf("exit %d: %v %s", code, env, errs)
			}
			if got := worker.LoadRegistryTolerant(dir).CLIPane(); got != tc.want {
				t.Errorf("cliPane = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestOrchestrateHarnessComesFromConfig(t *testing.T) {
	deps := testDeps()
	passingDoctor(t, deps)
	useLaunchRig(deps, nil)
	dir := trackerProject(t, `{"orchestrator":{"harness":"codex"}}`)
	code, env, _ := rotaRunWith(t, deps, "--json", "-C", dir, "orchestrate", "--dry-run")
	cmd, _ := umbData(env)["command"].([]any)
	if code != 0 || len(cmd) < 3 || cmd[len(cmd)-1] != harness.Codex || cmd[4] != "$rota-orchestrate" {
		t.Errorf("exit %d, command %v", code, cmd)
	}
	dir = trackerProject(t, `{"orchestrator":{"harness":"emacs"}}`)
	if code, _, errs := rotaRunWith(t, deps, "-C", dir, "orchestrate", "--dry-run"); code != ExitInternal || !strings.Contains(errs, "claude, codex") {
		t.Errorf("unknown harness: exit %d %s", code, errs)
	}
}

func TestOrchestrateStopsOnADoctorFailureBeforeAnySession(t *testing.T) {
	deps := testDeps()
	deps.LookPath = fakeToolLookup(doctorFakes(t, map[string]string{"herdr": `echo "herdr 0.8.2"`})) // too old; no git on PATH
	r := useLaunchRig(deps, map[string]string{"HERDR_ENV": "1", "HERDR_WORKSPACE_ID": "w1"}, "herdr")
	dir := trackerProject(t, `{"round":{"dispatch":"herdr"}}`)
	code, out, errs := rotaInWith(t, deps, dir, "orchestrate")
	if code != ExitFailed || !strings.Contains(errs, "no session started") || !strings.Contains(out, "fail\thost") {
		t.Fatalf("exit %d: %s | %s", code, out, errs)
	}
	if len(r.runs)+len(r.execs) != 0 {
		t.Errorf("nothing may start: %v %v", r.runs, r.execs)
	}
}

func TestOrchestrateOutsideAMultiplexerAttachesARotaHerdrSession(t *testing.T) {
	deps := testDeps()
	deps.LookPath = fakeToolLookup(doctorFakes(t, map[string]string{"git": `case "$1" in remote) exit 2;; esac; exit 0`, "herdr": `echo "herdr 0.9.3"`}))
	r := useLaunchRig(deps, nil, "herdr", "tmux")
	dir := trackerProject(t, `{"round":{"dispatch":"herdr"}}`)
	// The fake herdr answers `status server`, so the session counts as running
	// and only the attach replaces this process.
	if code, out, errs := rotaInWith(t, deps, dir, "orchestrate"); code != 0 {
		t.Fatalf("exit %d: %s | %s", code, out, errs)
	}
	if len(r.execs) != 1 || r.execs[0][1] != "herdr" || r.execs[0][2] != "session" || r.execs[0][3] != "attach" {
		t.Errorf("execs = %q", r.execs)
	}
}

// Bare `rota` is a usage error whether or not a person is at the terminal: the
// skills are the entry point, so there is no launcher behind it.
func TestBareRotaIsAUsageErrorEvenOnATerminal(t *testing.T) {
	dir := trackerProject(t, "")
	for _, term := range []bool{false, true} {
		deps := testDeps()
		deps.IsTerminal = func(any) bool { return term }
		r := useLaunchRig(deps, nil)
		wd, _ := os.Getwd()
		if err := os.Chdir(dir); err != nil {
			t.Fatal(err)
		}
		var out, errb bytes.Buffer
		code := mainWith(deps, nil, strings.NewReader(""), &out, &errb)
		os.Chdir(wd)
		if code != ExitUsage || !strings.Contains(errb.String(), "missing command") || !strings.Contains(errb.String(), "rota --help") {
			t.Errorf("terminal=%v: exit %d, stderr %q", term, code, errb.String())
		}
		if len(r.execs) != 0 {
			t.Errorf("terminal=%v: bare rota launched %v", term, r.execs)
		}
	}
}

func TestBareRotaRefusesAnUnknownCommandAndTakesGlobalFlags(t *testing.T) {
	deps := testDeps()
	deps.IsTerminal = func(any) bool { return true }
	for _, args := range [][]string{{"bogus"}, {"--json"}, {"-C", t.TempDir()}} {
		var out, errb bytes.Buffer
		code := mainWith(deps, args, strings.NewReader(""), &out, &errb)
		want := "missing command"
		if args[0] == "bogus" {
			want = `unknown command "bogus"`
		}
		if code != ExitUsage || !strings.Contains(errb.String()+out.String(), want) {
			t.Errorf("%v: exit %d, out %q, err %q", args, code, out.String(), errb.String())
		}
	}
}
