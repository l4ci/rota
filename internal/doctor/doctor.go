// Package doctor is the logic behind `rota doctor`: one read-only preflight
// check per thing a parallel round depends on (git, jq, the dispatch host, the
// forge CLI, the worker accounts, herdr's agent integration, the installed skills).
//
// Nothing here reaches os/exec or the real PATH directly: the caller injects
// Exec and Look, so tests need no real herdr, gh or tmux. A missing tool is a
// failed check, never an error.
package doctor

import (
	"context"
	"net"
	"time"

	"github.com/l4ci/rota/internal/config"
	"github.com/l4ci/rota/internal/harness"
	"github.com/l4ci/rota/internal/hook"
	"github.com/l4ci/rota/internal/host"
	"github.com/l4ci/rota/internal/pidlive"
	"github.com/l4ci/rota/internal/proc"
	"github.com/l4ci/rota/internal/repoconfig"
	"github.com/l4ci/rota/internal/skills"
	"github.com/l4ci/rota/internal/stalebin"
	"github.com/l4ci/rota/internal/tracker"
)

// Check statuses.
const (
	Pass = "pass"
	Fail = "fail"
	Skip = "skip"
	// Warn is a finding that does not fail the report: the round can run, but
	// the machine is about to make it fail (low disk).
	Warn = "warn"
)

// Check is one line of the report.
type Check struct {
	Name   string
	Status string
	Detail string
	Hint   string // set on every Fail
}

// Report is every check, in order.
type Report struct{ Checks []Check }

// OK is true when no check failed.
func (r Report) OK() bool {
	for _, c := range r.Checks {
		if c.Status == Fail {
			return false
		}
	}
	return true
}

// CallTimeout bounds each tool call, so a hung herdr cannot hang the verb.
const CallTimeout = 20 * time.Second

// StaleClaim is a remote claim with no recent branch or PR activity.
type StaleClaim struct {
	Issue, Holder string
	Last          time.Time
}

// Input is everything Run needs from the outside.
type Input struct {
	// Getenv and Dial identify the app-associated Core without executable probes.
	Getenv func(string) string
	Dial   func(context.Context, string) (net.Conn, error)

	// Labels is the remote label scan (one open-issue list); nil outside an issue backend.
	Labels *LabelState
	// StaleClaims are remote claims past their activity threshold; empty adds no rows.
	StaleClaims []StaleClaim
	// StaleClaimWarnings explain why the remote scan could not finish.
	//
	// Status rule for every check: a check that could not observe its subject
	// reports Warn with a retry Hint (see unobserved), whatever the cause.
	// Skip is only for a subject out of scope (nothing configured, wrong host).
	StaleClaimWarnings []string

	Dir  string // working directory: where git runs
	Home string // expands a leading "~/" in a configDir

	// From the project config when .rota/ exists; zero values otherwise.
	Dispatch     string           // round.dispatch
	RegistrySolo bool             // the recorded round runs on the solo host (worker.IsSolo)
	RoundHost    host.Kind        // the host the round's verbs drive (worker.ResolveHost), resolved with no project too
	Tracker      tracker.Settings // tracker.SettingsFromConfig over the project config
	// Tracker.Source is issues.source, "" outside a rota project (an unmigrated
	// legacy config reads as config.SourceIssues). SourceProblem is the reason
	// forge.provider or issues.source holds an invalid value ("" when valid);
	// the settings are then left zero. TeamProblem is why the Linear team or
	// It's a Plan project could not be read through a working connection ("" when
	// it was, or was not tried).
	SourceProblem string
	TeamProblem   string
	Accounts      []config.Account
	// Credentials reads each account's login; the zero value reads files only.
	Credentials harness.Credentials
	// OrchestratorConfigDir is the orchestrator's CLAUDE_CONFIG_DIR, "" when unset.
	OrchestratorConfigDir string
	SwitchOnUsage         bool // orchestrator.switchOnUsage (D4)
	// ConfigErrors are the config reads that failed while the input was
	// gathered (a value that does not parse); each fails the config check.
	ConfigErrors []string
	// Kinds is what each worker harness with a check of its own (Doctor) has
	// configured, by kind.
	Kinds map[string]KindInput

	// Connection is the project's issues.connection and what checking it
	// found; nil (no connection named) adds no line.
	Connection *ConnCheck

	// AgentProblems are the generated subagent files that are missing or have
	// drifted from config (agents.Problems); empty adds no line.
	AgentProblems []string
	// AgentStoreFault is set when AgentProblems comes from the saved prompt
	// store (damaged or from a newer rota), which `rota agents write` cannot fix.
	AgentStoreFault bool

	// Gitignore is the project's .gitignore text; nil when the file does not
	// exist, which is not drift (init creates it) and adds no line.
	Gitignore *string

	// Skills is the state of the installed skill sets (skills.Set.Status);
	// nil when nothing was read.
	Skills *skills.Report
	// SkillsErr is a failure resolving or reading the installed skill sets;
	// it must not be interpreted as an absent installation.
	SkillsErr error

	// StaleMilestoneFiles are the .rota/milestones/*.md names left over while
	// milestones live on the tracker; empty adds no line.
	StaleMilestoneFiles []string

	// StateDir is the rota state dir (the project registry lives there); ""
	// adds no line.
	StateDir string

	// LegacyDir is the directory that still holds the old state folder with no .rota/ (a
	// project `rota migrate hv` has not moved); "" otherwise.
	LegacyDir string

	// ConfigDir is the global rota config dir in use and why ("override",
	// "xdg" or "default"); ConfigDirWarning says a relative ROTA_CONFIG_DIR
	// was ignored. Empty ConfigDir adds no line.
	ConfigDir, ConfigDirSource, ConfigDirWarning string

	// ProjectRoot is the directory holding .rota/, "" outside a rota project:
	// the orchestrator checks (statusline, stop-hook) skip without it.
	ProjectRoot string
	// DefaultConfigDir is the user's Claude config dir; the orchestrator checks
	// read it when no account names a configDir of its own.
	DefaultConfigDir string

	// TempRoot is the main checkout temp root, resolved without creating it.
	TempRoot string

	// Disk is the free space of the volume the round writes to; nil when it
	// could not be read (no check then). MinFreeDiskPercent is the
	// doctor.minFreeDiskPercent threshold; 0 turns the check off.
	// ScanLeftovers names what rota left behind that would give space back
	// (stale scratch worktrees, leaked temp dirs); it walks the disk, so it
	// runs only once Disk is low. Nil adds no leftovers. Its second result is
	// census and preflight warnings (cleanup unavailable): they are not leftovers.
	Disk               *Disk
	MinFreeDiskPercent int
	ScanLeftovers      func() (leftovers, warnings []string)
	// CacheDisk is the volume holding the Go build cache when it is not the
	// one Disk reads (the gate's builds grow it); nil adds no line.
	CacheDisk *Disk

	// RepoConfig is how the repo-scope git config differs from the baseline a
	// round recorded; nil adds no line, as does a clean or missing baseline.
	RepoConfig *repoconfig.Drift
	// RepoConfigErr is set when the repo-scope config could not be checked; it
	// adds a warning line in place of the drift.
	RepoConfigErr error

	// RegistryErr is worker.CheckRegistry over the project's workers.json: nil
	// for a missing or readable registry. An unreadable one reads as an empty
	// pool elsewhere, so it fails the registry check, as reap refuses it.
	RegistryErr error

	// AgentSessions reads the host snapshot and the round's recorded slots.
	// Nil outside a project; an unavailable observation must report skip.
	AgentSessions func(context.Context) (SessionState, error)
	// ProcessUses is the shared pidlive path/identity table; ProcessAge converts
	// its source-specific Start to an age without reading another process table.
	ProcessUses func() ([]pidlive.ProcUse, error)
	ProcessAge  func(uint64) (time.Duration, bool)

	// StaleBinary is set when the installed rota is behind the rota source
	// checkout Dir is in (stalebin.Check); nil adds no line.
	StaleBinary *stalebin.Finding

	// NothingToVerify is set when test.full and test.e2e are both empty under a
	// local verify, so the merge gate would refuse; false adds no line.
	NothingToVerify bool

	// TrainMax and TrainFillMinutes are round.trainMax and
	// round.trainFillMinutes; trainFill warns on a count with no age.
	TrainMax, TrainFillMinutes int

	// TestSlots is test.slots, the width of the test lock; 0 (no project)
	// skips the test line. SmokeShards is the shard count test/gate.sh would
	// use on this machine, SmokeShardsSource what decided it.
	TestSlots         int
	SmokeShards       int
	SmokeShardsSource string
	// RoundRosterSize counts the configured round roster; 0 means missing
	// or unreadable round settings, so testLock makes no roster comparison.
	RoundRosterSize int

	// Slots are the live worker slots with a reserved port block; empty skips
	// the ports check. Procs lists the listeners and answers a process's
	// working directory; nil skips the ports check as unscannable.
	Slots []SlotBlock
	Procs pidlive.Source

	// ExternalKnowledge is the state of the configured external knowledge
	// clone (knowledge.external); the zero value, no Path, is the feature off.
	ExternalKnowledge ExternalKnowledge

	Exec proc.Runner
	// Look resolves a tool name, or a path with a slash, to an executable path, or
	// false when it is not found. It is the only filesystem and PATH read for tools.
	Look func(name string) (string, bool)
}

// checkEntry is one row of Run's table. run returns the lines the check adds:
// none when an optional check has nothing to say, several for a check that
// reports per finding. leads puts the lines ahead of the whole report.
type checkEntry struct {
	run   func() []Check
	leads bool
}

// always wraps a check that reports exactly one line.
func always(fn func() Check) func() []Check {
	return func() []Check { return []Check{fn()} }
}

// optional wraps a check that adds no line when its second result is false.
func optional(fn func() (Check, bool)) func() []Check {
	return func() []Check {
		if c, ok := fn(); ok {
			return []Check{c}
		}
		return nil
	}
}

// checkTable is the report in order. Adding a check is one row here.
func (d *runner) checkTable() []checkEntry {
	return []checkEntry{
		// legacy-state only fires for a project that still holds the old state
		// folder; it leads the report.
		{optional(d.legacyState), true},
		{always(d.git), false},
		{always(d.jq), false},
		{always(d.host), false},
		{always(d.tracker), false},
		{optional(d.configValues), false},
		{always(d.accounts), false},
		{always(d.hook), false},
		{always(d.statusline), false},
		{always(d.stopHook), false},
		{always(d.guardHook), false},
		{always(d.switchCheck), false},
		{always(d.skills), false},
		{d.harnessChecks, false},
		{optional(d.decisions), false},
		{optional(d.connection), false},
		// External knowledge unset adds no line: the feature is off, like a
		// healthy disk.
		{d.externalKnowledgeChecks, false},
		{optional(d.tempRoot), false},
		// Only a volume below the threshold adds a disk line.
		{optional(d.disk), false},
		{optional(d.cacheDisk), false},
		{optional(d.configDir), false},
		{optional(d.agents), false},
		{optional(d.gitignore), false},
		{optional(d.labels), false},
		{d.staleClaims, false},
		{optional(d.staleMilestones), false},
		{optional(d.registry), false},
		{d.agentSessions, false},
		{optional(d.ports), false},
		{optional(d.repoConfig), false},
		{optional(d.staleBinary), false},
		{optional(d.verify), false},
		{optional(d.trainFill), false},
		{optional(d.testLock), false},
		{optional(d.stateDir), false},
	}
}

// Run executes every check in the table's order.
func Run(ctx context.Context, in Input) Report {
	d := &runner{in: in, ctx: ctx}
	var lead, checks []Check
	for _, e := range d.checkTable() {
		if e.leads {
			lead = append(lead, e.run()...)
			continue
		}
		checks = append(checks, e.run()...)
	}
	return Report{Checks: append(lead, checks...)}
}

type runner struct {
	tempRootWarning string // already reported by the dedicated check
	in              Input
	ctx             context.Context
	settings        *hook.View // read once per run
}

func pass(name, detail string) Check { return Check{Name: name, Status: Pass, Detail: detail} }

// unobserved is the one status for a check that could not observe its
// subject: Warn with a retry hint. Skip is only for a subject out of scope
// (nothing configured, wrong host). A state that was read and found corrupt is
// not an observe failure and may Fail (see registry).
func unobserved(name, detail string) Check {
	return Check{Name: name, Status: Warn, Detail: detail, Hint: "retry rota doctor once the cause is fixed"}
}

func skip(name, detail string) Check { return Check{Name: name, Status: Skip, Detail: detail} }

func fail(name, detail, hint string) Check {
	return Check{Name: name, Status: Fail, Detail: detail, Hint: hint}
}
