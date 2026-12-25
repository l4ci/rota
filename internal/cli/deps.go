package cli

import (
	"context"
	"errors"
	"github.com/l4ci/rota/internal/landing"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/l4ci/rota/internal/backlog"
	"github.com/l4ci/rota/internal/cfgdir"
	"github.com/l4ci/rota/internal/config"
	"github.com/l4ci/rota/internal/connections"
	"github.com/l4ci/rota/internal/doctor"
	"github.com/l4ci/rota/internal/escalation"
	"github.com/l4ci/rota/internal/exitmap"
	"github.com/l4ci/rota/internal/git"
	"github.com/l4ci/rota/internal/harness"
	"github.com/l4ci/rota/internal/host"
	"github.com/l4ci/rota/internal/issues"
	"github.com/l4ci/rota/internal/migrate"
	"github.com/l4ci/rota/internal/orchestrate"
	"github.com/l4ci/rota/internal/pidlive"
	"github.com/l4ci/rota/internal/proc"
	"github.com/l4ci/rota/internal/reap"
	"github.com/l4ci/rota/internal/round"
	"github.com/l4ci/rota/internal/roundlease"
	"github.com/l4ci/rota/internal/tracker"
	"github.com/l4ci/rota/internal/update"
	"github.com/l4ci/rota/internal/version"
	"github.com/l4ci/rota/internal/worker"
)

// Deps is everything a verb reaches outside its own memory: forges, hosts,
// the terminal, the clock of the meters. Ctx carries one, so a test builds
// its own with defaultDeps and swaps a field instead of writing a package
// variable. Fields read each other through the Deps, so a swapped
// TrackerOptions reaches the round environment too.
type Deps struct {
	// Git runs git for every verb that reads a repository; Proc runs any
	// other binary. A test swaps in a fake instead of reaching the machine.
	Git  git.Runner
	Proc proc.Runner
	// Procs reads the process table (a pid's working directory, parent, start
	// time); nil means this machine's. A test swaps in a recorded table.
	Procs pidlive.Source

	// ProcessUses lists the paths every live process of the user uses, for the
	// tmp kind of reap; an error means the table could not be fully read. A
	// test swaps it.
	ProcessUses func() ([]pidlive.ProcUse, error)
	// EndProcess sends sig to pid only while it is the process started at
	// start (pidlive.Signal), for reap's process kind. Nil turns that kind
	// off: it lists nothing and ends nothing. Tests leave it nil or swap in a
	// recorder, so no test reads a real orphan or signals a real process.
	EndProcess func(pid int, start uint64, sig syscall.Signal) error

	// ReviewRemoveAll is the filesystem boundary for disposable review cleanup.
	ReviewRemoveAll func(string) error

	// Getwd and UserHomeDir are the one working-directory and home reads;
	// Toplevel asks Git from the working directory. A test swaps them to run
	// in a temp dir with a fake git.
	Getwd       func() (string, error)
	UserHomeDir func() (string, error)
	// TempDir and UserCacheDir resolve the OS temporary and user cache roots.
	TempDir      func() string
	UserCacheDir func() (string, error)
	// PID is this CLI process, unlike HolderPID which may name an ancestor.
	PID func() int
	// TempDirs supplies OS temporary roots to the project registry; nil uses
	// the platform locations and TMPDIR through Getenv.
	TempDirs func() []string

	// Config returns the merged project config of root: the one read the worker
	// and escalation envs, the knowledge store, the gate and the host decision
	// take. A test swaps in an in-memory config.
	Config func(root string) any

	// Now is the one clock. Today is the day date-stamped output and age
	// checks use; it is Now unless a test pins the day alone. HolderPID names
	// the process that holds a round lease, 0 meaning find it from the process
	// table. defaultDeps describes the real machine; only a rotatest build
	// (invocationDeps) reads ROTA_TEST_* overrides into these. ClockErr is a
	// malformed override, raised by the verbs that read Today.
	Now       func() time.Time
	Today     func() time.Time
	HolderPID func() int
	ClockErr  error

	// Signals is the invocation's signal state: the Notify seam and whether a
	// verb-local context saw SIGINT or SIGTERM.
	Signals *Signals

	// Getenv is the one environment reader; the clock overrides, the worker
	// env, the accounts and every cli env read go through it. A test swaps it.
	Getenv  func(string) string
	Environ func() []string
	// RecordMistakes makes an internal error or panic write a record to the
	// bug log (#1175). A test leaves it off so a failing fixture does not write
	// into the enclosing checkout's .rota/.
	RecordMistakes bool
	// DroppedData hears of every exit-5 failure that carries data the error
	// does not keep (see failWith): data is the verb's result data, which may
	// be nil when only e.Data holds some. Nil outside tests.
	DroppedData func(path string, data any, e *Error)
	// LookPath is the one PATH lookup the host decision reads, beside Getenv.
	LookPath func(string) (string, error)

	// DiskUsage reads the free space of the volume holding a directory.
	DiskUsage func(dir string) *doctor.Disk
	// SameVolume says whether two paths are on one device (see sameVolume); a
	// test swaps it, as it cannot mount a second volume.
	SameVolume func(a, b string) bool
	// WorkerPoll classifies panes through the worker environment. Tests can
	// replace the adapter without adding fixture switches to the CLI.
	WorkerPoll func(context.Context, string, worker.PollOpts) (worker.PollResult, error)
	// TrainPlan previews a train of PRs on a base (the `worker train --plan`
	// answer) for the train nudge. Nil skips the preview and the nudge stays
	// as it was; an error also leaves the nudge unchanged.
	TrainPlan func(c *Ctx, root, base string, prs []string) (*landing.TrainPlan, error)

	// SpawnLanding starts the process that owns background landing id for the
	// autopilot watch and returns its pid (see round_landing.go). Nil lands
	// inside the watch.
	SpawnLanding func(root, commonDir, id, base string, holderPID int) (int, error)

	// TrackerOptions apply to every forge CLI the verbs build; a test swaps
	// in a fake executor here.
	TrackerOptions []tracker.Option
	// IssuesForge, when set, stands in for the forge `rota issues` verbs build;
	// a test uses it for a key-based tracker.
	IssuesForge func(ctx context.Context, provider, dir string) (issues.Forge, error)

	// ReadCache is the invocation's read cache. An adapter built under
	// cachedReads shares it, so the same read is made once; one built under
	// uncachedReads(why) never sees it. Nil turns the cache off everywhere.
	ReadCache *tracker.ReadCache

	NewTracker     func(ctx context.Context, root string, cfg any) (backlog.Tracker, error)
	MigrateTracker func(ctx context.Context, root string, cfg any) (migrate.Tracker, error)
	MigrateSleep   func(d time.Duration)

	// RoundEnv is the one builder hook: opts carry the worker env and the
	// account option, so one swap covers plain and accounted envs.
	RoundEnv func(ctx context.Context, root string, opts RoundOpts) round.Env
	// RoundEnvLocal is RoundEnv without a forge, for a caller that reads only
	// the host and worktree sources and must not build one.
	RoundEnvLocal func(ctx context.Context, root string) round.Env
	ReapEnv       func(ctx context.Context, root string) (round.Env, reap.HostOps)
	EscalationEnv func() escalation.Env
	// LeaseEnv is the one route to the round lease's process and clock reads;
	// the real machine by default, a fake in tests.
	LeaseEnv       func() roundlease.Env
	OrchestrateEnv func() orchestrate.Env

	WorkerEnv      func() worker.Env
	WorkerAccounts func() *worker.Accounts
	AccountQuotas  func() *worker.Quotas
	// quotas is the process-wide reader meterQuotas hands out.
	quotasOnce sync.Once
	quotas     *worker.Quotas
	// QuotaExchange is a bounded duplex process boundary, separate from one-shot Proc.
	QuotaExchange proc.Exchange

	// Host is the one place a verb gets a pane host: it builds the host for a
	// kind ("herdr", "tmux"). The env hooks above leave their host fields nil
	// and are filled from it, so a test swaps this one field to fake every host.
	Host func(kind host.Kind) host.Host

	UpdateEnv        func() update.Env
	InstalledVersion func() string
	SeedBase         func(root string) (bool, error)
	IsTerminal       func(f any) bool
	// Keychain is the OS keychain `rota connect` stores secrets in; nil means
	// none on this machine. ConnTesters make the authenticated read of a
	// connection kind; a kind with none reports unsupported. Tests swap both.
	Keychain    func() connections.Store
	ConnTesters map[string]connections.Tester
}

// defaultDeps is the real machine: git, the forge CLIs, tmux or herdr.
func defaultDeps() *Deps {
	d := &Deps{
		Git:              git.Exec,
		Proc:             proc.Run,
		QuotaExchange:    proc.Duplex,
		ReviewRemoveAll:  os.RemoveAll,
		Getenv:           os.Getenv,
		Getwd:            os.Getwd,
		UserHomeDir:      os.UserHomeDir,
		TempDir:          os.TempDir,
		UserCacheDir:     os.UserCacheDir,
		PID:              os.Getpid,
		LookPath:         exec.LookPath,
		DiskUsage:        statDisk,
		SameVolume:       sameVolume,
		Host:             func(kind host.Kind) host.Host { return host.New(kind, host.Deps{}) },
		InstalledVersion: installedVersion,
		Environ:          os.Environ,
		SeedBase:         seedProject,
		IsTerminal:       defaultIsTerminal,
		ReadCache:        tracker.NewReadCache(),
		RecordMistakes:   true,
		Now:              time.Now,
		Today:            time.Now,
		HolderPID:        func() int { return 0 }, // 0: find the holder from the process table
		Signals:          newSignals(),
	}
	d.TrainPlan = planTrainNudge
	d.SpawnLanding = spawnLanding
	d.ProcessUses = func() ([]pidlive.ProcUse, error) {
		return pidlive.ReadPathUses(context.Background(), d.Proc, os.Getuid())
	}
	d.EndProcess = func(pid int, start uint64, sig syscall.Signal) error {
		return pidlive.Signal(d.procs(), pid, start, sig)
	}
	d.Config = func(root string) any { return config.Load(d.projectsEnv(), root) }
	// The defaults carry the disk loader themselves, so a direct caller of the
	// hook never sees a nil Config.
	d.WorkerEnv = func() worker.Env { return worker.Env{Config: d.Config} }
	d.EscalationEnv = func() escalation.Env { return escalation.Env{Config: d.Config} }
	d.Keychain = func() connections.Store { return connections.OSKeychain(d.Proc, runtime.GOOS) }
	d.ConnTesters = tracker.ConnectionTesters()
	// The lease reads the same clock as the worker env, so pinning Deps.Now
	// pins its StartedAt; d.Now is read at call time, so a later swap counts.
	d.LeaseEnv = func() roundlease.Env {
		e := roundlease.DefaultEnv()
		e.Now = func() time.Time { return d.Now() }
		return e
	}
	d.UpdateEnv = func() update.Env {
		e := update.DefaultEnv(version.Get().Version, d.Proc)
		e.Commit = version.Commit // raw: Get shortens it, which hides a checkout build
		return e
	}
	d.WorkerPoll = func(ctx context.Context, root string, opts worker.PollOpts) (worker.PollResult, error) {
		return d.workerEnvFor(ctx).Poll(ctx, root, opts)
	}
	d.OrchestrateEnv = func() orchestrate.Env { return defaultOrchestrateEnv(d) }
	d.WorkerAccounts = func() *worker.Accounts {
		env := worker.Env{Now: d.Now, Getenv: d.Getenv, Home: d.UserHomeDir, Config: d.Config}
		return &worker.Accounts{Env: env, Login: d.credentials()}
	}
	d.AccountQuotas = func() *worker.Quotas {
		home, _ := d.UserHomeDir()
		return &worker.Quotas{Env: worker.Env{Now: d.Now, Getenv: d.Getenv, Home: d.UserHomeDir, Config: d.Config}, Options: harness.QuotaOptions{Exchange: d.QuotaExchange, Now: d.Now, UserHome: home}}
	}
	d.NewTracker = func(ctx context.Context, root string, cfg any) (backlog.Tracker, error) {
		return d.issueTracker(ctx, cfg, root)
	}
	// migrate issues onto a forge runs while issues.source is still file, so the
	// tracker it fills is not named yet: it is the host forge.provider or the
	// origin names (the legacy "issues, provider auto" resolution). It's a Plan
	// is no forge, so it cannot be told from the origin: that project sets
	// issues.source itsaplan (and its connection) first, and the run fills it.
	d.MigrateTracker = func(ctx context.Context, root string, cfg any) (migrate.Tracker, error) {
		s, err := tracker.ReadSettings(cfg)
		if err != nil {
			return nil, err
		}
		if tracker.MigratesToOwnTracker(s.Source) {
			return tracker.NewIssueTracker(ctx, s, s.Source, root, d.trackerOptions(cachedReads)...)
		}
		return tracker.NewIssueTracker(ctx, s, config.SourceIssues, root, d.trackerOptions(cachedReads)...)
	}
	d.RoundEnv = func(ctx context.Context, root string, o RoundOpts) round.Env {
		return buildRoundEnv(ctx, root, d, true, o.Worker, o.Accounts)
	}
	d.RoundEnvLocal = func(ctx context.Context, root string) round.Env {
		return buildRoundEnv(ctx, root, d, false, d.workerEnv(), nil)
	}
	d.ReapEnv = func(ctx context.Context, root string) (round.Env, reap.HostOps) {
		return defaultReapEnv(ctx, root, d)
	}
	return d
}

// procs is the process table: the injected one, else this machine's.
func (d *Deps) procs() pidlive.Source {
	if d.Procs != nil {
		return d.Procs
	}
	return pidlive.Real{Look: func(name string) (string, bool) {
		p, err := d.LookPath(name)
		return p, err == nil
	}}
}

// Toplevel is the toplevel of the git work tree around the working directory,
// "" outside one or when git cannot run.
func (d *Deps) Toplevel(ctx context.Context) string {
	dir, err := d.Getwd()
	if err != nil {
		return ""
	}
	res, err := d.Git(ctx, dir, "rev-parse", "--show-toplevel")
	if err != nil || res.ExitCode != 0 {
		return ""
	}
	return strings.TrimSpace(res.Stdout)
}

// WorkerSlot is the round slot this process runs as: the ROTA_SLOT the
// dispatcher exports into a worker's session, empty for the maintainer, the
// orchestrator and any solo session. Every "am I a round worker" question goes
// through it, so the rule has one definition.
func (c *Ctx) WorkerSlot() string { return c.deps().Getenv("ROTA_SLOT") }

// deps is the invocation's dependencies. A Ctx built by hand, without run,
// gets the real ones.
func (c *Ctx) deps() *Deps {
	if c.Deps == nil {
		c.Deps = defaultDeps()
	}
	return c.Deps
}

// Repo is the git handle for dir, running through Deps.Git, so every cli
// repository read follows the one seam a test swaps.
func (d *Deps) Repo(dir string) git.Repo {
	return git.Repo{Dir: dir, Runner: d.Git}
}

// projectsEnv is the environment the global dir lookups read: Deps.Getenv and
// Deps.UserHomeDir, so nothing under internal/projects reads the process.
func (d *Deps) projectsEnv() cfgdir.Env {
	return cfgdir.Env{Getenv: d.Getenv, Home: d.UserHomeDir, TempDirs: d.TempDirs}
}

// resolveHost is worker.ResolveHost over Deps' own getenv and lookPath, so the
// decision and the handle from Host come from the same injected sources.
func (d *Deps) resolveHost(root string) host.Kind {
	return worker.ResolveHost(root, worker.ParseHostConfig(d.Config(root)), d.Getenv, d.LookPath)
}

// resolvePaneHost is worker.ResolvePaneHost over Deps' own getenv and lookPath.
func (d *Deps) resolvePaneHost(root string, cfg any) host.Kind {
	return worker.ResolvePaneHost(root, worker.ParseHostConfig(cfg), d.Getenv, d.LookPath)
}

// credentials is harness.SystemCredentials with the home and clock read off Deps.
func (d *Deps) credentials() harness.Credentials {
	return harness.SystemCredentials(d.Proc, d.UserHomeDir, d.Now)
}

// homeOf reads a home seam; "" when it has none or fails.
func homeOf(f func() (string, error)) string {
	if f == nil {
		return ""
	}
	h, _ := f()
	return h
}

// workerEnv is the WorkerEnv hook with its host filled from Host, under no
// invocation context (the hook's own, else Background).
func (d *Deps) workerEnv() worker.Env { return d.workerEnvFor(nil) }

// workerEnvFor is workerEnv bound to ctx before the tracker factories capture
// it, so a cancelled invocation reaches the connection lookup they start with.
// A nil ctx keeps what the hook set.
func (d *Deps) workerEnvFor(ctx context.Context) worker.Env {
	e := d.WorkerEnv()
	if ctx != nil {
		e.Ctx = ctx
	}
	if e.Config == nil {
		e.Config = d.Config
	}
	if e.Git == nil {
		e.Git = d.Git
	}
	if e.NewHost == nil {
		e.NewHost = func(kind host.Kind) host.Host { return d.Host(kind) }
	}
	if e.Now == nil {
		e.Now = d.Now
	}
	if e.Getenv == nil {
		e.Getenv = d.Getenv
	}
	if e.Home == nil {
		e.Home = d.UserHomeDir
	}
	if e.Procs == nil {
		e.Procs = d.procs()
	}
	if e.Getwd == nil {
		e.Getwd = d.Getwd
	}
	if e.LookPath == nil {
		e.LookPath = d.LookPath
	}
	if e.Lease == nil {
		e.Lease = d.LeaseEnv
	}
	if e.Accounts == nil && d.WorkerAccounts != nil {
		e.Accounts = d.WorkerAccounts()
	}
	issueCtx := e.Ctx
	if issueCtx == nil {
		issueCtx = context.Background()
	}
	if e.Issues == nil {
		// the gate's issue source gets the TrackerOptions too (a jira or
		// linear test points its connection at a fake site).
		e.Issues = func(dir string, s tracker.Settings) (worker.Issues, error) {
			it, err := tracker.NewIssueTracker(issueCtx, s, "", dir, d.trackerOptions(cachedReads)...)
			if err != nil {
				return nil, err
			}
			return it, nil
		}
	}
	if e.IssueComments == nil {
		e.IssueComments = func(dir string, s tracker.Settings) (worker.IssueComments, error) {
			return tracker.NewIssueTracker(issueCtx, s, "", dir, d.trackerOptions(uncachedReads(
				"the bounce store reads its count back after writing it"))...)
		}
	}
	if e.Forge == nil {
		e.Forge = func(provider, dir string, s tracker.Settings) (worker.Forge, error) {
			return tracker.NewForge(issueCtx, s, provider, dir, d.trackerOptions(uncachedReads(
				"the gate re-reads the forge in loops that need a fresh answer each time "+
					"(PRMergeable retries, CommitChecks polls, PRView after a push), and nothing in a gate run calls freshReads"))...)
		}
	}
	return e
}

// escalationEnv fills the hook's missing dependencies, including the uncached
// forge used to reconcile delivery and answers.
func (d *Deps) escalationEnv() escalation.Env {
	e := d.EscalationEnv()
	if e.Config == nil {
		e.Config = d.Config
	}
	if e.Host == nil {
		e.Host = d.Host
	}
	if e.Now == nil {
		e.Now = d.Now
	}
	if e.Forge == nil {
		e.Forge = func(ctx context.Context, root string) (escalation.Forge, error) {
			return d.forgeAndIssues(ctx, d.Config(root), root, uncachedReads(
				"delivery reconciliation must see comments accepted since an earlier read, including within a single watch pass"))
		}
	}
	return e
}

// orchestrateEnv is the OrchestrateEnv hook with its host filled from Host.
func (d *Deps) orchestrateEnv() orchestrate.Env {
	e := d.OrchestrateEnv()
	if e.Host == nil {
		e.Host = func(kind host.Kind) host.Host { return d.Host(kind) }
	}
	return e
}

// forge is the one place a verb builds its forge (pull requests, checks,
// releases): settings from cfg, forge.provider resolution (a local forge is
// tracker.ErrLocalForge) and the TrackerOptions a test swaps the executor
// through. Reads are cachedReads; a reader that must see fresh state builds
// through forgeAndIssues or trackerOptions with uncachedReads(why).
func (d *Deps) forge(ctx context.Context, cfg any, provider, dir string) (tracker.Forge, error) {
	return tracker.NewForgeFromConfig(ctx, cfg, provider, dir, d.trackerOptions(cachedReads)...)
}

// issueTracker is the one place a verb builds its issue tracker: issues.source
// from cfg (file is tracker.ErrNoIssueTracker), with cachedReads.
func (d *Deps) issueTracker(ctx context.Context, cfg any, dir string) (tracker.IssueTracker, error) {
	return tracker.NewIssueTrackerFromConfig(ctx, cfg, dir, d.trackerOptions(cachedReads)...)
}

// issuesOrNone is issueTracker with the file source answered by
// tracker.NoIssues, for a verb that reads issues when there are any and works
// without. Any other failure is returned. Reads follow reads.
func (d *Deps) issuesOrNone(ctx context.Context, cfg any, dir string, reads ReadPolicy) (tracker.IssueTracker, error) {
	it, err := tracker.NewIssueTrackerFromConfig(ctx, cfg, dir, d.trackerOptions(reads)...)
	if errors.Is(err, tracker.ErrNoIssueTracker) {
		return tracker.NewNoIssues(), nil
	}
	return it, err
}

// bothSides is a forge and an issue tracker handed to a consumer that needs
// both (the round and the escalations read PRs and claim labels). The methods
// both sides have are routed by what they mean.
type bothSides struct {
	tracker.Forge
	tracker.IssueTracker
}

// LabelMatcher belongs to issue reads even though Provider identifies the PR forge.
func (b bothSides) LabelMatcher() tracker.LabelMatcher { return b.IssueTracker.LabelMatcher() }

func (b bothSides) Provider() string                    { return b.Forge.Provider() }
func (b bothSides) CheckAuth(ctx context.Context) error { return b.Forge.CheckAuth(ctx) }

// ListLabels is the issue side's labels. A tracker that lists none, as
// issues.source file has no tracker, has none.
func (b bothSides) ListLabels(ctx context.Context) ([]tracker.Label, error) {
	if l, ok := b.IssueTracker.(tracker.LabelLister); ok {
		return l.ListLabels(ctx)
	}
	return nil, nil
}

// PrefersOneClosedList passes on how the issue side is cheapest to sweep.
func (b bothSides) PrefersOneClosedList() bool {
	t, ok := b.IssueTracker.(interface{ PrefersOneClosedList() bool })
	return ok && t.PrefersOneClosedList()
}

var (
	_ tracker.OneClosedList = bothSides{}
	_ tracker.LabelLister   = trustedSides{}
)

// forgeIssues is what forgeAndIssues hands back: bothSides or trustedSides.
type forgeIssues interface {
	tracker.Forge
	tracker.IssueTracker
	tracker.LabelLister
}

// trustedSides is bothSides whose issue side says who wrote an issue, so the
// round can tell whether an issue's Try it steps may go into a brief (#899).
// Embedding hides the issue side's own methods; these two hand them through.
type trustedSides struct {
	bothSides
	trust tracker.IssueTrust
}

func (t trustedSides) IssueAuthorship(ctx context.Context, key tracker.IssueKey) (tracker.Authorship, error) {
	return t.trust.IssueAuthorship(ctx, key)
}

func (t trustedSides) CanPush(ctx context.Context, login string) (bool, error) {
	return t.trust.CanPush(ctx, login)
}

// forgeAndIssues builds both seams for a consumer that needs them. A forge
// failure (a local forge included) fails it; the file source's issue side is
// tracker.NoIssues. The result is a tracker.IssueTrust exactly when the issue
// side is. Reads follow reads.
func (d *Deps) forgeAndIssues(ctx context.Context, cfg any, dir string, reads ReadPolicy) (forgeIssues, error) {
	f, err := tracker.NewForgeFromConfig(ctx, cfg, "", dir, d.trackerOptions(reads)...)
	if err != nil {
		return nil, err
	}
	it, err := d.issuesOrNone(ctx, cfg, dir, reads)
	if err != nil {
		return nil, err
	}
	both := bothSides{f, it}
	if t, ok := it.(tracker.IssueTrust); ok {
		return trustedSides{both, t}, nil
	}
	return both, nil
}

// trackerGit is the git seam TrackerOptions install (Deps.Git unless a test
// swapped it for the tracker alone), for a verb that reads the origin through
// tracker.ResolveProvider.
func (d *Deps) trackerGit() git.Runner {
	cl := &tracker.CLI{}
	for _, o := range d.trackerOptions(noForgeReads) {
		o(cl)
	}
	return cl.Git
}

// freshReads drops the invocation's cached forge reads. A loop that reads the
// forge again inside one process (round watch, the autopilot) calls it at the
// start of each pass, so a pass sees what changed since the last one.
func (d *Deps) freshReads() {
	if d.ReadCache != nil {
		d.ReadCache.Clear()
	}
}

// ReadPolicy is the one explicit choice of whether a forge or tracker read
// may be served from the invocation's ReadCache. Build it with cachedReads or
// uncachedReads(why); the zero value is refused so no site picks by accident.
type ReadPolicy struct {
	set      bool
	uncached bool
	why      string
}

// cachedReads shares the invocation's ReadCache: the same read is made once.
// It is right for a reader that tolerates a read made earlier in the process.
var cachedReads = ReadPolicy{set: true}

// uncachedReads never sees the ReadCache. why is required and states what the
// site would get wrong from a cached answer, so a reader can tell a deliberate
// uncached call from a forgotten one.
func uncachedReads(why string) ReadPolicy {
	if why == "" {
		panic("cli: uncachedReads needs a reason")
	}
	return ReadPolicy{set: true, uncached: true, why: why}
}

// noForgeReads is for a caller that applies the options only to read the
// executor or git seam out of them, so no forge read is ever made.
var noForgeReads = uncachedReads("the options are applied only to read the executor and git seam; no forge read is made")

// trackerOptions is the options every forge and tracker adapter is built with:
// the machine the default connection lookup reads (Deps' own env and keychain),
// the git seam, and TrackerOptions (a test's WithConnections still wins), plus
// the invocation's ReadCache when reads is cachedReads.
func (d *Deps) trackerOptions(reads ReadPolicy) []tracker.Option {
	if !reads.set {
		panic("cli: trackerOptions needs a ReadPolicy: cachedReads or uncachedReads(why)")
	}
	opts := append([]tracker.Option{tracker.WithMachine(d.projectsEnv(), d.Keychain), tracker.WithGit(d.Git)}, d.TrackerOptions...)
	if reads.uncached || d.ReadCache == nil {
		return opts
	}
	return append(opts, tracker.WithReadCache(d.ReadCache))
}

// actorForge is the provider an actor verb (ship pr, release) acts on in
// dir: tracker.ResolveProvider as a tracker.ForgeActor under cfg's
// forge.provider, reading origin through Deps.Git. An origin naming no forge
// is the exit-4 refusal whose data is blockedBy forge (failData lifts it into
// the Result); a corrupt config is exit 70, as in every forge constructor.
func actorForge(c *Ctx, cfg any, dir string) (string, error) {
	s, err := tracker.ReadSettings(cfg)
	if err != nil {
		return "", trackerErr(err)
	}
	r, err := tracker.ResolveProvider(c.Context(), tracker.ForgeActor, "", s.Provider, dir, c.deps().Git)
	if err != nil {
		return "", trackerRefusal(err)
	}
	return r.Provider, nil
}

// trackerRefusal is err translated under the tracker class, its failure data
// (blockedBy forge for an origin naming no forge) lifted onto the error where
// failData reads it.
func trackerRefusal(err error) error {
	data, out := translate(err, exitmap.Options{Classes: exitmap.Tracker})
	var e *Error
	if errors.As(out, &e) {
		e.Data = data
	}
	return out
}
