package cli

import (
	"context"
	"errors"
	"github.com/l4ci/rota/internal/prompts"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/l4ci/rota/internal/agents"
	"github.com/l4ci/rota/internal/cfgdir"
	"github.com/l4ci/rota/internal/config"
	"github.com/l4ci/rota/internal/connections"
	"github.com/l4ci/rota/internal/doctor"
	"github.com/l4ci/rota/internal/extknowledge"
	"github.com/l4ci/rota/internal/git"
	"github.com/l4ci/rota/internal/harness"
	"github.com/l4ci/rota/internal/jsonx"
	"github.com/l4ci/rota/internal/legacystate"
	"github.com/l4ci/rota/internal/migrate"
	"github.com/l4ci/rota/internal/pidlive"
	"github.com/l4ci/rota/internal/repoconfig"
	"github.com/l4ci/rota/internal/round"
	"github.com/l4ci/rota/internal/roundcfg"
	"github.com/l4ci/rota/internal/skills"
	"github.com/l4ci/rota/internal/stalebin"
	"github.com/l4ci/rota/internal/tracker"
	"github.com/l4ci/rota/internal/version"
	"github.com/l4ci/rota/internal/worker"
)

// doctorCommand is `rota doctor` (C6): a read-only preflight. It runs without
// .rota/ and reads the project config only when one is found.
func doctorCommand() *Command {
	return &Command{Name: "doctor", Fence: fenceAllowed, Summary: "preflight: git, host, forge, accounts, herdr hook, orchestrator hooks, skills, codex", Verb: noFlags(runDoctor)}
}

func runDoctor(c *Ctx, args []string) (Result, error) {
	if err := noArgs(args); err != nil {
		return Result{}, err
	}
	rep := doctor.Run(c.Context(), doctorInput(c.Context(), c.deps()))
	checks := make([]any, 0, len(rep.Checks))
	var lines []string
	for _, ch := range rep.Checks {
		o := jsonx.NewObject()
		o.Set("name", ch.Name)
		o.Set("status", ch.Status)
		o.Set("detail", ch.Detail)
		line := ch.Status + "\t" + ch.Name + "\t" + ch.Detail
		if ch.Hint != "" {
			o.Set("hint", ch.Hint)
			line += "\n\thint: " + ch.Hint
		}
		checks = append(checks, o)
		lines = append(lines, line)
	}
	data := jsonx.Obj("ok", rep.OK(), "checks", checks)
	res := Result{Data: data, Text: strings.Join(lines, "\n")}
	if !rep.OK() {
		return res, Failed("doctor: a check failed")
	}
	return res, nil
}

// doctorInput gathers the environment through the invocation dependencies.
func doctorInput(ctx context.Context, d *Deps) doctor.Input {
	// The disk census and session check share one invocation's observation,
	// including errors; neither silently replaces an unreadable table.
	invocation := *d
	if d.ProcessUses != nil {
		invocation.ProcessUses = sync.OnceValues(d.ProcessUses)
	}
	d = &invocation
	clock := sync.OnceValues(func() (pidlive.StartClock, error) {
		return pidlive.ReadStartClock(ctx, d.Proc, d.Now())
	})
	in := doctor.Input{ProcessUses: d.ProcessUses, ProcessAge: func(start uint64) (time.Duration, bool) {
		c, err := clock()
		if err != nil {
			return 0, false
		}
		return c.Age(start)
	}, Getenv: d.Getenv, Exec: d.Proc, Credentials: d.credentials(), Look: func(name string) (string, bool) {
		path, err := d.LookPath(name)
		return path, err == nil
	}}
	in.Dir, _ = d.Getwd()
	in.Home, _ = d.UserHomeDir()
	if dir, src, warn, err := cfgdir.Resolve(d.projectsEnv()); err == nil {
		in.ConfigDir, in.ConfigDirSource, in.ConfigDirWarning = dir, src, warn
	}
	in.StateDir, _ = cfgdir.StateDir(d.projectsEnv())
	in.ExternalKnowledge = doctorExternalKnowledge(ctx, d, in.Dir, in.Home)
	if f, ok := staleBinary(ctx, d.Git, in.Dir); ok {
		in.StaleBinary = &f
	}
	if abs, err := filepath.EvalSymlinks(in.Dir); err == nil {
		in.LegacyDir, _ = legacystate.LegacyState(abs)
	} else {
		in.LegacyDir, _ = legacystate.LegacyState(in.Dir)
	}
	// Outside a git repository there is no repo config to check: stay silent.
	top := d.Toplevel(ctx)
	if top != "" {
		in.RepoConfig, in.RepoConfigErr = doctorRepoConfig(ctx, d.Git, in.Dir)
	}
	root, _ := findRoot(in.Dir, false)
	in.Skills, in.SkillsErr = doctorSkills(d, d.Getenv, in.Home, root, top)
	if root == "" {
		in.RoundHost = worker.ResolveHost("", worker.HostConfig{}, d.Getenv, d.LookPath)
		d.doctorDiskInput(ctx, &in, nil, "")
		return in
	}
	cfg := d.Config(root)
	in.Dispatch = config.Dispatch(cfg)
	in.RegistrySolo = worker.IsSolo(root)
	in.RoundHost = worker.ResolveHost(root, worker.ParseHostConfig(cfg), d.Getenv, d.LookPath)
	if err := tracker.ValidateConfig(cfg); err != nil {
		in.SourceProblem = err.Error()
	}
	in.Tracker = tracker.SettingsFromConfig(cfg)
	in.Kinds = doctorKinds(cfg, in.Home)
	for _, a := range config.AccountsOf(cfg, config.KindClaude) {
		if a.Name != "" {
			in.Accounts = append(in.Accounts, a)
		}
	}
	in.OrchestratorConfigDir = harness.OrchestratorAccounts().AmbientAccount(d.Getenv).ConfigDir
	in.ProjectRoot = root
	if name := in.Tracker.Connection; name != "" {
		in.Connection = doctorConnection(ctx, d, name)
		if doctor.TeamProbeApplies(in.Tracker, in.Connection.State == string(connections.StateOK)) {
			in.TeamProblem = linearTeamProblem(ctx, d, cfg, root)
		}
	}
	in.RegistryErr = worker.CheckRegistry(root)
	in.Slots, in.Procs = doctorSlotBlocks(root), d.procs()
	in.AgentSessions = func(ctx context.Context) (doctor.SessionState, error) {
		return d.doctorSessions(ctx, root)
	}
	issue, issueErr := issueBackend(d, root)
	if issueErr != nil {
		in.StaleClaimWarnings = []string{issueErr.Error()}
	} else if issue {
		scan := doctor.RemoteScanner{
			NewTracker: func(ctx context.Context, dir string) (doctor.Tracker, error) { return d.NewTracker(ctx, dir, cfg) },
			NewForge:   func(ctx context.Context) (tracker.Forge, error) { return d.forge(ctx, cfg, "", root) },
			RoundEnv:   func(ctx context.Context) round.Env { return d.RoundEnvLocal(ctx, root) },
			Board: func(ctx context.Context, root string, tr func(context.Context, string) (doctor.Tracker, error)) (round.Board, error) {
				b, err := claimBoard(&Ctx{Deps: d, ctx: ctx, Stderr: io.Discard}, root, tr)
				if err == nil && b == nil {
					err = errors.New("tracker does not support claims")
				}
				return b, err
			},
		}.Scan(ctx, root, cfg)
		in.StaleClaims, in.StaleClaimWarnings, in.Labels = scan.StaleClaims, scan.Warnings, scan.Labels
	}
	in.NothingToVerify = d.workerEnv().NothingToVerify(root)
	if fill, err := roundcfg.TrainFillFromConfig(cfg); err == nil {
		in.TrainMax, in.TrainFillMinutes = fill.Max, fill.Minutes
	} else {
		in.ConfigErrors = append(in.ConfigErrors, err.Error())
	}
	if slots, err := d.workerEnv().GateConfig(root).TestSlots(); err == nil {
		in.TestSlots = slots
		in.SmokeShards, in.SmokeShardsSource = worker.SmokeShards(d.Getenv("ROTA_SMOKE_SHARDS"), runtime.NumCPU())
	} else {
		in.ConfigErrors = append(in.ConfigErrors, err.Error())
	}
	// Round settings supply a default roster even without round config. Only
	// compare an explicitly configured roster, and tolerate invalid settings.
	if roster, present := config.Lookup(cfg, config.RoundRosterKey); present && roster != nil {
		if settings, ok := d.tolerantRoundSettings(root); ok {
			in.RoundRosterSize = len(settings.Roster)
		}
	}
	// A support machine writes only the gitignored .codex files, so the tracked
	// ones are not its drift and `rota agents write` could not fix them.
	var keep func(string) bool
	if role, err := roundcfg.MachineRole(cfg); err != nil {
		in.ConfigErrors = append(in.ConfigErrors, err.Error())
	} else if role == roundcfg.RoleSupport {
		keep = agents.Untracked
	}
	in.AgentProblems = agents.ProblemsOnly(root, cfg, keep)
	if len(in.AgentProblems) > 0 {
		_, storeErr := prompts.Open(root, prompts.Catalog()).List()
		in.AgentStoreFault = storeErr != nil
	}
	if raw, err := os.ReadFile(filepath.Join(root, ".gitignore")); err == nil {
		text := string(raw)
		in.Gitignore = &text
	}
	if issueErr == nil && issue {
		in.StaleMilestoneFiles, _ = migrate.StaleMilestoneFiles(root)
	}
	d.doctorDiskInput(ctx, &in, cfg, root)
	if on, err := config.SwitchOnUsage(cfg); err == nil {
		in.SwitchOnUsage = on
	} else {
		in.ConfigErrors = append(in.ConfigErrors, err.Error())
	}
	in.DefaultConfigDir = skills.ClaudeDir(d.Getenv, in.Home)
	return in
}

// doctorRepoConfig reports drift from the baseline round start recorded, or
// the risky keys present when there is none, and the error when the check
// fails. It never writes. Both are nil when nothing is to report.
func doctorRepoConfig(ctx context.Context, run git.Runner, dir string) (*repoconfig.Drift, error) {
	dr, err := repoconfig.Check(ctx, run, dir)
	if err != nil {
		return nil, err
	}
	if dr.Clean() {
		return nil, nil
	}
	return &dr, nil
}

// staleBinary asks whether the running rota is behind the rota source checkout
// dir is in; it finds nothing anywhere else.
func staleBinary(ctx context.Context, run git.Runner, dir string) (stalebin.Finding, bool) {
	return stalebin.Check(ctx, run, dir, version.Get().Commit)
}

// doctorSkills reads the skill roots in both scopes, preserving read failures
// separately from roots with no installation.
func doctorSkills(d *Deps, getenv func(string) string, home, root, top string) (*skills.Report, error) {
	set, err := skills.Embedded()
	if err != nil {
		return nil, err
	}
	_, dirs, _ := skillsClaudeDirs(d, getenv, func() (string, error) { return home, nil }, root)
	roots, pluginErrs, err := skillsRootSet(getenv, home, dirs, "", "all", top, true)
	if err != nil {
		return nil, err
	}
	rep, err := set.Status(roots, nil, version.Get().Version)
	rep.Warnings = errStrings(pluginErrs)
	return &rep, err
}

// doctorKinds is what each worker harness with a doctor check has configured:
// its accounts as homes (else the default home) and whether a tier map is set.
func doctorKinds(cfg any, home string) map[string]doctor.KindInput {
	out := map[string]doctor.KindInput{}
	for _, k := range harness.Kinds() {
		h := harness.ResolveDiagnoser(k)
		if h.Doctor().Check == "" {
			continue
		}
		accts := harness.AccountsFor(cfg, k, home)
		in := doctor.KindInput{AccountsKey: accts.Key}
		for _, a := range accts.Entries {
			if a.Name != "" {
				in.Homes = append(in.Homes, doctor.Home{Slot: a.Name, Dir: a.Dir})
			}
		}
		if len(in.Homes) == 0 {
			in.Homes = []doctor.Home{{}}
		}
		in.Tiers, in.Models = roundcfg.TierSet(cfg, k)
		out[k] = in
	}
	return out
}

// doctorSlotBlocks lists the live slots (a session or a task) that hold a
// port block, each with the width it was allocated with.
func doctorSlotBlocks(root string) []doctor.SlotBlock {
	var out []doctor.SlotBlock
	// Tolerant: a diagnostic listing; a corrupt registry reads as no slots.
	for _, s := range worker.LoadRegistryTolerant(root).Slots() {
		if s.PortBase() > 0 && (s.PaneHandle() != "" || s.Task() != "") {
			out = append(out, doctor.SlotBlock{Name: s.Name(), Worktree: s.Worktree(), Base: s.PortBase(), Size: s.PortBlock()})
		}
	}
	return out
}

// doctorExternalKnowledge probes the clone knowledge.external points at.
func doctorExternalKnowledge(ctx context.Context, d *Deps, cwd, home string) doctor.ExternalKnowledge {
	path, _ := externalSettings(d, cwd)
	if path == "" {
		return doctor.ExternalKnowledge{}
	}
	path = config.ExpandDir(path, home)
	st := extknowledge.Clone{Dir: path, Env: extknowledge.Env{Git: d.Git}}.State(ctx)
	k := doctor.ExternalKnowledge{Path: path, Exists: st.Exists, IsGit: st.IsGit, HasRemote: st.HasRemote, HasPolicy: st.HasPolicy}
	if st.Exists {
		// Disk only: no fetch, so a stale clone is measured as it stands.
		k.Malformed = (extknowledge.Clone{Dir: path}).Malformed()
		stats, err := (extknowledge.Clone{Dir: path}).Stats()
		switch {
		case errors.Is(err, extknowledge.ErrNotFound):
			// No index yet: nothing to measure.
		case err != nil:
			k.Unmeasured = err.Error()
		default:
			k.Over = externalLimits(d, cwd).Over(stats)
			for _, st := range stats {
				if st.Stray {
					k.Stray = append(k.Stray, st.File)
				}
			}
		}
	}
	return k
}
