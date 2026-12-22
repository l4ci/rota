package worker

import (
	"context"
	"errors"
	"fmt"
	"github.com/l4ci/rota/internal/pidlive"
	"github.com/l4ci/rota/internal/roundlease"
	"io"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"time"

	"github.com/l4ci/rota/internal/cfgdir"
	"github.com/l4ci/rota/internal/config"
	"github.com/l4ci/rota/internal/connections"
	"github.com/l4ci/rota/internal/git"
	"github.com/l4ci/rota/internal/host"
	"github.com/l4ci/rota/internal/proc"
	"github.com/l4ci/rota/internal/rotatree"
	"github.com/l4ci/rota/internal/tracker"
)

// Remote is the git remote the worker verbs fetch from and push to (git.remote,
// origin when unset), read from root's config.
func (e Env) Remote(root string) (string, error) {
	return config.GitRemote(e.WithDefaults().Config(root))
}

// withContext binds implicit helpers to an invocation without changing the caller's
// Env or the context already captured by its tracker factories.
func (e Env) withContext(ctx context.Context) Env {
	e.Ctx = ctx
	return e
}

// git runs git and trims one trailing newline from stdout, like $(...).
func (e Env) git(dir string, args ...string) (string, int) {
	return e.runGit(e.Ctx, dir, args...)
}

// isAncestor asks git.IsAncestorWith through the worker's git adapter: a git that
// did not run or could not read a ref is an error, never "not an ancestor".
func (e Env) isAncestor(dir, ancestor, descendant string) (bool, error) {
	return git.IsAncestorWith(func(args ...string) (int, error) {
		_, code := e.git(dir, args...)
		return code, nil
	}, ancestor, descendant)
}

// Exit codes a command runner reports when the command did not run to an exit.
const (
	// ExitNotStarted is the shell convention for a command that could not start.
	ExitNotStarted = 127
	// ExitTimedOut is the code `timeout(1)` uses; the context ran out or was cancelled.
	ExitTimedOut = 124
)

// StartFailure folds the error of a command that did not run to an exit into
// the (output, code) pair the runners return: a spent context is ExitTimedOut
// and says so, any other failure to start is ExitNotStarted with its message.
func StartFailure(err error) (string, int) {
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		return "timed out: " + err.Error(), ExitTimedOut
	}
	return err.Error(), ExitNotStarted
}

// runGit is the one git adapter of package worker: git on ctx, stdout trimmed
// of one trailing newline. A git that did not run returns StartFailure's
// message as the output: "timed out: ..." with 124 for a spent context, else
// 127 (git missing).
func (e Env) runGit(ctx context.Context, dir string, args ...string) (string, int) {
	out, code, err := e.runGitErr(ctx, dir, args...)
	if err != nil {
		return StartFailure(err)
	}
	return out, code
}

// runGitErr is runGit with the typed start failure kept: err is git.ErrNoGit
// or the context's error when git did not run (code is then StartFailure's), nil when it
// ran, whatever its exit status. Callers that must tell "no git" or a
// cancelled run from a git exit status use this one.
func (e Env) runGitErr(ctx context.Context, dir string, args ...string) (string, int, error) {
	res, err := e.Git(ctx, dir, args...)
	if err != nil {
		_, code := StartFailure(err)
		return "", code, err
	}
	return strings.TrimRight(res.Stdout, "\n"), res.ExitCode, nil
}

// remoteExists is the one probe for "does this repo have remote name". Only
// exit 2 ("No such remote") means absent, with a nil error. A git that cannot
// run (its directory gone, a signal, a timeout) or fails any other way says
// nothing about the remote, so it is an error: callers refuse or report a
// broken check rather than treat it as no remote, which fails open into a
// local merge of a branch whose PR may be open.
func (e Env) remoteExists(ctx context.Context, dir, name string) (bool, error) {
	res, err := (git.Repo{Dir: dir, Runner: e.Git}).Run(ctx, "remote", "get-url", name)
	switch {
	case err != nil:
		return false, fmt.Errorf("could not run git in %s to read the %s remote: %v", dir, name, err)
	case res.ExitCode == 2:
		return false, nil
	case res.ExitCode != 0:
		return false, fmt.Errorf("git remote get-url %s failed in %s (exit %d): %s", name, dir, res.ExitCode, strings.TrimSpace(res.Stderr))
	}
	return true, nil
}

// Env is what the worker operations touch outside their own memory. Every
// field has a production default; tests replace them, and NewHost above all:
// this round runs inside herdr and tmux, so no test may reach the real ones.
type Env struct {
	scratchOwners []rotatree.ScratchOwner
	scratchRoot   string
	// Ctx supplies the implicit helpers and default tracker factories. Gate
	// and train git work use their invocation context. Nil means Background.
	Ctx context.Context
	Git git.Runner
	// NewHost returns the host for a kind; nil means host.New with the real runners.
	NewHost func(kind host.Kind) host.Host
	// Sleep defaults to time.Sleep. Polls use an interruptible timer for
	// the default and share any injected clock with other operations.
	Sleep        func(time.Duration)
	defaultSleep bool
	// Stderr defaults to os.Stderr (round wait's one-line fallback notice).
	Stderr io.Writer
	// Now defaults to time.Now (relay timestamps, ledger rows).
	Now func() time.Time
	// Home defaults to os.UserHomeDir (the ~/ of an account's configDir).
	Home func() (string, error)
	// Getwd defaults to os.Getwd (the directory a handoff hint names).
	Getwd func() (string, error)
	// Lease reads the round lease the ledger stamps its rows with; nil means
	// roundlease.DefaultEnv.
	Lease func() roundlease.Env
	// Getenv defaults to os.Getenv (ROTA_GATE_SHA_WAIT).
	Getenv func(string) string
	// Procs reads the process table the gate and landing markers are checked
	// against; nil means this machine's.
	Procs pidlive.Source
	// Forge returns the forge a provider ("github" or "gitlab") runs in dir.
	// Every forge call goes through internal/tracker, never an exec of gh or
	// glab from here. Tests inject a fake Forge.
	Forge func(provider, dir string, s tracker.Settings) (Forge, error)
	// Issues returns the issue tracker issues.source names when it is not the
	// forge's own (jira, linear, or github on a gitlab forge). Nil builds it with
	// tracker.NewIssueTracker (no tracker is nil, nil); tests inject a fake.
	Issues func(dir string, s tracker.Settings) (Issues, error)
	// IssueComments returns the issue tracker issues.source names, for the
	// issue bounce store (round.support set) and writer trust. Nil builds it
	// with tracker.NewIssueTracker when needed; tests inject a fake.
	IssueComments func(dir string, s tracker.Settings) (IssueComments, error)
	// Proc runs the processes behind the default Shell and ShellEnv.
	Proc proc.Runner
	// Shell runs one verification command through `sh -c` in dir and returns
	// its combined output (capped at 4 MiB) and exit code.
	Shell func(ctx context.Context, dir, command string) (output string, code int)
	// ShellEnv is Shell with the whole environment replaced by environ: the
	// behaviour run's steps see nothing of the gate's own environment.
	ShellEnv func(ctx context.Context, dir, command string, environ []string) (output string, code int)
	// Run runs one tool with extra environment (CODEX_HOME) and returns what
	// it left behind; a command that ran and failed is a Result with ExitCode
	// set, an error means it could not run at all. Every codex and herdr call
	// of the codex preflight goes through it, so tests need no real binary.
	Run func(ctx context.Context, name string, args, env []string) (host.Result, error)
	// Executable is the running rota binary, which a codex worker's prompt-check
	// hook calls back; nil means os.Executable.
	Executable func() (string, error)
	// LookPath reports whether a binary is installed; nil means exec.LookPath.
	LookPath func(string) (string, error)
	// Config returns the merged project config every worker verb reads (dispatch,
	// pool init, preflight, account meters, the operator command, the gate). It is
	// required: WithDefaults panics on nil rather than fall back to defaults. The
	// disk loader is cli's Deps.Config, which every production Env carries; this
	// package reads no config file itself. A test hands an in-memory config, a
	// disk reader, or NoConfig for the schema defaults. Harness
	// adapters receive a typed harness.ConfigFor view at their call boundary.
	Config func(root string) any
	// Accounts reads the usage meters; poll and wait use it to record the
	// account's headroom when a pane reports done. Nil records none.
	Accounts *Accounts
	// GateInput loads what the gate and the train verify with: config, verify
	// and e2e commands, test ledger. Defaults to reading root's .rota.
	GateInput func(root string) (gateInput, error)
	// Registry reads the slot registry for the passive readers (the watch
	// snapshot, the digest, the stop hook); nil means LoadRegistryTolerant.
	// Tests hand it an in-memory registry (ParseRegistry).
	Registry func(root string) Registry
}

// NoConfig is the Config of an Env that wants the schema defaults: no config
// at all. It is a named choice (a test hands it in); an Env that sets no Config
// is refused by WithDefaults, so a production Env cannot silently ignore the
// project's config.
func NoConfig(string) any { return nil }

// procs is the process table: the injected one, else this machine's.
func (e Env) procs() pidlive.Source {
	if e.Procs != nil {
		return e.Procs
	}
	return pidlive.Real{}
}

// WithDefaults is the one defaulting mechanism of Env: every nil seam gets its
// production value. Each verb entry calls it once and then reads the fields
// directly; code outside the package calls it to read the clock or environment.
// Idempotent, so a defaulted Env passes through unchanged.
func (e Env) WithDefaults() Env {
	if e.Ctx == nil {
		e.Ctx = context.Background()
	}
	if e.Git == nil {
		e.Git = git.Exec
	}
	if e.NewHost == nil {
		e.NewHost = func(kind host.Kind) host.Host { return host.New(kind, host.Deps{}) }
	}
	if e.Sleep == nil {
		e.Sleep = time.Sleep
		e.defaultSleep = true
	}
	if e.Stderr == nil {
		e.Stderr = os.Stderr
	}
	if e.Now == nil {
		e.Now = time.Now
	}
	if e.Home == nil {
		e.Home = os.UserHomeDir
	}
	if e.Getwd == nil {
		e.Getwd = os.Getwd
	}
	if e.Getenv == nil {
		e.Getenv = os.Getenv
	}
	e.Procs = e.procs()
	if e.Lease == nil {
		e.Lease = roundlease.DefaultEnv
	}
	if e.Forge == nil {
		e.Forge = func(provider, dir string, s tracker.Settings) (Forge, error) {
			return tracker.NewForge(e.Ctx, s, provider, dir, machineOption())
		}
	}
	if e.Config == nil {
		panic("worker.Env: Config is required: set it to cli's Deps.Config (the disk loader), or worker.NoConfig for the schema defaults")
	}
	if e.Issues == nil {
		e.Issues = func(dir string, s tracker.Settings) (Issues, error) {
			it, err := tracker.NewIssueTracker(e.Ctx, s, "", dir, machineOption())
			if errors.Is(err, tracker.ErrNoIssueTracker) {
				return nil, nil
			}
			if err != nil {
				return nil, err
			}
			return it, nil
		}
	}
	if e.Proc == nil {
		e.Proc = proc.Run
	}
	if e.Shell == nil {
		e.Shell = shellRunner(e.Proc, nil, shellMaxOutput)
	}
	if e.ShellEnv == nil {
		e.ShellEnv = func(ctx context.Context, dir, command string, environ []string) (string, int) {
			if environ == nil {
				environ = []string{}
			}
			return shellRunner(e.Proc, environ, shellMaxOutput)(ctx, dir, command)
		}
	}
	if e.Run == nil {
		e.Run = execRun
	}
	if e.Executable == nil {
		e.Executable = os.Executable
	}
	if e.LookPath == nil {
		e.LookPath = exec.LookPath
	}
	if e.GateInput == nil {
		e.GateInput = e.loadGateInput
	}
	if e.Registry == nil {
		e.Registry = LoadRegistryTolerant
	}
	return e
}

// machineOption points a default-built tracker at this machine's connections,
// as cli's trackerOptions(uncachedReads) does for the production Env.
func machineOption() tracker.Option {
	return tracker.WithMachine(cfgdir.OSEnv(), func() connections.Store {
		return connections.OSKeychain(proc.Run, runtime.GOOS)
	})
}

// execRun is the production Env.Run. It bounds the call like the host runner.
func execRun(ctx context.Context, name string, args, env []string) (host.Result, error) {
	return proc.Run(ctx, proc.Cmd{Name: name, Args: args, Env: env, Timeout: host.CallTimeout})
}

// killTree is the cancel of a verification command: its process group and
// every descendant, so a test server in its own session does not outlive a
// cancelled or timed-out gate or train (#2751).
func killTree(pid int) error { return pidlive.KillTree(pidlive.Real{}, pid) }

// shellRunner runs verification commands under environ (nil inherits). Only the
// caller's context bounds the run; cancelled commands keep their partial output.
func shellRunner(run proc.Runner, environ []string, maxOutput int) func(context.Context, string, string) (string, int) {
	return func(ctx context.Context, dir, command string) (string, int) {
		var extra []string
		if owners, ok := ctx.Value(scratchOwnersKey{}).(string); ok {
			extra = []string{"ROTA_SCRATCH_OWNERS=" + owners}
		}
		res, err := run(ctx, proc.Cmd{
			Env:  extra,
			Name: "sh", Args: []string{"-c", command}, Dir: dir, Environ: environ,
			Timeout: proc.NoTimeout, Combined: true, Group: true, Kill: killTree, MaxOutput: maxOutput,
		})
		out := res.Stdout
		if res.Truncated {
			out = strings.TrimSuffix(out, "\n") + "\n" + outputTruncatedMarker + "\n"
		}
		if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
			if out != "" && !strings.HasSuffix(out, "\n") {
				out += "\n"
			}
			return out + "[timed out: " + err.Error() + "]\n", ExitTimedOut
		}
		if err != nil {
			return StartFailure(err)
		}
		return out, res.ExitCode
	}
}

// shellMaxOutput caps the combined output every verification command keeps.
const shellMaxOutput = 4 << 20

// outputTruncatedMarker is the last line of output that hit the cap, followed
// by the timeout diagnostic if the command also ran out of context.
const outputTruncatedMarker = "[output truncated at 4 MiB]"
