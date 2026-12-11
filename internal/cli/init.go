package cli

import (
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/l4ci/rota/internal/agents"
	"github.com/l4ci/rota/internal/cfgdir"
	"github.com/l4ci/rota/internal/config"
	"github.com/l4ci/rota/internal/initproj"
	"github.com/l4ci/rota/internal/jsonx"
	"github.com/l4ci/rota/internal/projects"
	"github.com/l4ci/rota/internal/rotatree"
)

// The `rota init` group (A9): `init` seeds .rota/, `init check` is the preflight.
// They act on the working directory after -C, with no walk-up, because they run
// before a project root exists.

func initCommands() *Command {
	return &Command{Name: "init", Fence: fenceRefused, Summary: "seed .rota/ in this directory", Verb: initVerb, Subs: []*Command{
		{Name: "check", Fence: fenceAllowed, Summary: "is .rota/ initialized here", Verb: noFlags(initCheck)},
		{Name: "umbrella", Fence: fenceRefused, Summary: "register the git repos below this directory as an umbrella", Verb: initUmbrella},
	}}
}

// initDir is the directory init acts on: the working directory, symlinks resolved.
func initDir(c *Ctx) (string, error) {
	dir, err := c.deps().Getwd()
	if err != nil {
		return "", Resolution("cannot read the working directory: %v", err)
	}
	return dir, nil
}

// atHome is whether the working directory is the user's home with no .rota/
// here or above: the place config verbs read the global config, not a project.
func atHome(c *Ctx) bool {
	if _, err := c.Root(); err == nil {
		return false
	}
	dir, err := initDir(c)
	if err != nil {
		return false
	}
	home, err := c.deps().UserHomeDir()
	if err != nil || home == "" {
		return false
	}
	return sameDir(dir, home)
}

// sameDir is whether a and b are one directory, symlinks resolved.
func sameDir(a, b string) bool {
	resolve := func(p string) string {
		if r, err := filepath.EvalSymlinks(p); err == nil {
			return r
		}
		return filepath.Clean(p)
	}
	return resolve(a) == resolve(b)
}

// refuseHomeInit stops init and setup from seeding the home directory, which
// one Enter on the old default made easy. --force still allows it.
func refuseHomeInit(c *Ctx, verb string, force bool) error {
	if force || !atHome(c) {
		return nil
	}
	return Refused("rota %s would seed your home directory", verb).
		WithHint("run: rota projects to list your projects, then cd into one, or pass --force to init here")
}

func initErr(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, initproj.ErrSeed):
		return &Error{Exit: ExitInternal, Message: strings.TrimPrefix(err.Error(), initproj.ErrSeed.Error()+": ")}
	}
	return knErr(err)
}

func initVerb(fs *flag.FlagSet) RunFunc {
	noBlocks := fs.Bool("no-blocks", false, "seed .rota/ only; skip AGENTS.md and the managed blocks")
	// Removed by F6a; kept as flags so they exit 2 with a hint, not "unknown flag".
	codex := fs.Bool("codex", false, "removed: use rota skills install --scope project --agent codex")
	skillsDir := fs.String("skills-dir", "", "removed: use rota skills install --scope project --agent codex")
	force := fs.Bool("force", false, "init even in your home directory")
	return func(c *Ctx, args []string) (Result, error) {
		if err := noArgs(args); err != nil {
			return Result{}, err
		}
		if *codex || *skillsDir != "" {
			return Result{}, Usage("--codex and --skills-dir were removed").WithHint("run: rota skills install --scope project --agent codex")
		}
		if err := refuseHomeInit(c, "init", *force); err != nil {
			return Result{}, err
		}
		return runInit(c, *noBlocks, true)
	}
}

// runInit is `rota init` on the working directory: seed, then finishInit.
// `rota setup` runs it too. seedSlots is `rota init` only: setup asks before
// it writes the global config, so it never seeds.
func runInit(c *Ctx, noBlocks, seedSlots bool) (Result, error) {
	dir, err := initDir(c)
	if err != nil {
		return Result{}, err
	}
	res, err := initproj.Init(dir)
	if err != nil {
		return Result{}, initErr(err)
	}
	data := jsonx.Obj("root", dir, "created", jsonx.Strings(res.Created))
	var lines []string
	for _, p := range res.Created {
		lines = append(lines, "created: "+p)
	}
	return finishInit(c, dir, initFinish{data: data, lines: lines, changed: res.Changed(), noBlocks: noBlocks, seedSlots: seedSlots})
}

// initFinish is what a seeding verb hands to finishInit.
type initFinish struct {
	data                *jsonx.Object
	lines               []string
	changed             bool // the seeding changed something
	noBlocks, seedSlots bool
	// afterConfig, when set, runs between the config step and the blocks; it
	// reports its own line ("" for none), which also marks a change.
	afterConfig func() (line string, err error)
}

// finishInit is everything after the seeding, shared by `rota init`, `rota
// setup` and `rota init umbrella`, so whatever init gains (the project
// registry, #24) reaches all three (#4684): fill and stamp the config, seed
// test.slots, run the managed blocks, write the agent files, register the
// project and report.
func finishInit(c *Ctx, dir string, f initFinish) (Result, error) {
	data, lines, changed, noBlocks := f.data, f.lines, f.changed, f.noBlocks
	var warnings []string
	cfg, err := initConfig(c, dir)
	if err != nil {
		return Result{}, err
	}
	warnings = append(warnings, cfg.warnings...)
	if f.seedSlots {
		cfg.slotsSeeded = seedTestSlots(c, dir)
	}
	changed = changed || cfg.changed()
	cfg.report(data, &lines)
	if f.afterConfig != nil {
		line, err := f.afterConfig()
		if err != nil {
			return Result{}, err
		}
		if line != "" {
			changed = true
			lines = append(lines, line)
		}
	}
	if !noBlocks {
		b := initproj.Blocks(dir, func() (bool, error) { return initMilestoneIndex(c) })
		changed = changed || b.Changed()
		warnings = append(warnings, b.Warnings...)
		entries := []any{}
		for _, e := range b.Blocks {
			entries = append(entries, jsonx.Obj("key", e.Key, "status", e.Status, "changed", e.Changed))
			lines = append(lines, fmt.Sprintf("block %s: %s", e.Key, e.Status))
		}
		data.Set("blocks", entries)
		data.Set("instructions", initInstructionsData(b))
	}
	if !noBlocks {
		// Ruling (#405): init writes the agent files, best effort. A foreign
		// file or a bad role config must not fail the seed; it warns.
		var es []agents.Entry
		var err error
		// Saved team prompts activate only on an explicit agents write. An init
		// rerun must neither activate a pending save nor erase active output, but
		// it creates files that are missing (a fresh clone has no gitignored
		// .codex files) from the saved prompts.
		if _, statErr := os.Lstat(rotatree.Prompts(dir)); errors.Is(statErr, os.ErrNotExist) {
			es, err = agents.WriteWithPrompts(dir, c.deps().Config(dir), nil)
		} else if statErr != nil {
			err = statErr
		} else {
			es, err = agents.WriteMissingWithPrompts(dir, c.deps().Config(dir))
			if err == nil {
				warnings = append(warnings, "saved prompt history: existing agent files kept; run rota agents write to activate")
			}
		}
		if err != nil {
			warnings = append(warnings, "agent files not written: "+err.Error())
		}
		for _, e := range es {
			if err == nil && e.Status != agents.StatusCurrent {
				changed = true
				lines = append(lines, "agent: "+e.Path)
			}
		}
	}
	// The machine-wide registry is not the project's state: a failure to write
	// it warns, and neither it nor a first registration counts as `changed`.
	added := false
	if projects.Temporary(c.deps().projectsEnv(), dir) {
		lines = append(lines, "project not registered: temporary directory")
	} else {
		added, err = projects.Register(c.deps().projectsEnv(), dir, c.deps().Now())
		if err != nil {
			warnings = append(warnings, "could not register the project in the global registry: "+err.Error())
		}
	}
	data.Set("projectRegistered", added)
	for _, w := range warnings {
		c.Warn("%s", w)
	}
	if len(warnings) > 0 {
		data.Set("warnings", jsonx.Strings(warnings))
	}
	data.Set("changed", changed)
	if !changed {
		lines = append(lines, "noop: already initialized")
	}
	noVerify := c.deps().workerEnv().NothingToVerify(dir)
	data.Set("noVerify", noVerify)
	if noVerify {
		lines = append(lines, noVerifyWarning)
	}
	return Result{Data: data, Text: strings.Join(lines, "\n")}, nil
}

// initConfigResult is what init's config step did: the required keys it
// filled and the version it stamped ("" when the stamp already matched or the
// binary has no release version).
type initConfigResult struct {
	filled   []string
	removed  []string
	stamped  string
	warnings []string
	// report is the shared rendering of the reconciliation (#5044).
	recon reconcileReport
	// slotsSeeded is the global test.slots init wrote, 0 when it wrote none.
	slotsSeeded int
}

func (r initConfigResult) changed() bool {
	return len(r.filled) > 0 || r.recon.changed || r.stamped != ""
}

func (r initConfigResult) report(data *jsonx.Object, lines *[]string) {
	data.Set("configFilled", jsonx.Strings(r.filled))
	data.Set("configRemoved", jsonx.Strings(r.removed))
	r.recon.addData(data)
	data.Set("versionStamped", r.stamped)
	data.Set("testSlotsSeeded", r.slotsSeeded)
	if r.slotsSeeded > 0 {
		*lines = append(*lines, fmt.Sprintf("seeded global test.slots: %d (round roster size)", r.slotsSeeded))
	}
	if len(r.filled) > 0 {
		*lines = append(*lines, "config filled: "+strings.Join(r.filled, ", "))
	}
	*lines = append(*lines, r.recon.lines...)
	if r.stamped != "" {
		*lines = append(*lines, "stamped rota.version: "+r.stamped)
	}
}

// initConfig is the config half of the old init skill: fill every missing
// required key with its schema default (never touching a present key), then
// stamp rota.version with the binary's version, which clears the drift
// nudge. Idempotent; an unreleased (dev) binary stamps nothing. The global
// config is not copied in: a new project inherits it at runtime.
func initConfig(c *Ctx, root string) (initConfigResult, error) {
	var r initConfigResult
	rec, err := config.Reconcile(c.deps().projectsEnv(), root, c.deps().originProvider(c.Context(), root))
	if err != nil {
		_, err = roundMigrationFail(err)
		return r, err
	}
	r.filled = rec.Filled
	r.removed = rec.Removed
	r.recon = reportReconciliation(rec)
	r.warnings = append(r.warnings, r.recon.warnings...)
	if rec.GlobalCorrupt != nil && len(rec.Filled) == 0 {
		r.warnings = append(r.warnings, "nothing filled. "+globalCorruptLine(rec.GlobalCorrupt))
	}
	if err := initIssueSource(c, root); err != nil {
		return r, err
	}
	if v := c.deps().InstalledVersion(); v != "" {
		stamped := config.StampedVersion(c.deps().Config(root))
		if stamped != v && !config.LowersGatedStamp(stamped, v) {
			_, err := config.Set(root, config.VersionKey, v)
			c.configWritten()
			if err != nil {
				return r, err
			}
			r.stamped = v
		}
	}
	return r, nil
}

// initMilestoneIndex runs `milestone index`, which handles issue mode, now
// that init has created the .rota/ it finds the project root by.
func initMilestoneIndex(c *Ctx) (bool, error) {
	res, err := runMilestoneIndex(c, nil)
	if err != nil {
		return false, err
	}
	if o, ok := res.Data.(*jsonx.Object); ok {
		if v, ok := o.Get("changed"); ok {
			b, _ := v.(bool)
			return b, nil
		}
	}
	return false, nil
}

func initInstructionsData(b initproj.BlocksResult) []any {
	acts := []any{}
	for _, a := range b.Instructions {
		o := jsonx.Obj("action", a.Action, "file", a.File)
		if len(a.Keys) > 0 {
			o.Set("keys", jsonx.Strings(a.Keys))
		}
		acts = append(acts, o)
	}
	return acts
}

func initCheck(c *Ctx, args []string) (Result, error) {
	if err := noArgs(args); err != nil {
		return Result{}, err
	}
	dir, err := initDir(c)
	if err != nil {
		return Result{}, err
	}
	res := initproj.Check(dir, c.deps().Config(dir), func() string { return versionDriftLine(c, dir) })
	data := jsonx.Obj("initialized", res.Initialized, "missing", jsonx.Strings(res.Missing))
	if !res.Initialized {
		return Result{Data: data}, Failed("not initialized: %s missing", strings.Join(res.Missing, ", ")).WithHint("run: rota init")
	}
	for _, w := range res.Warnings {
		c.Warn("%s", w)
	}
	return Result{Data: data, Text: "initialized"}, nil
}

// initIssueSource writes an explicit issues.source when the project has none:
// the origin's provider for a backlog already moved onto the tracker (it holds
// .rota/issue-map.json), else file. forge.provider stays auto, and jira and
// linear are never detected. A config that still carries the legacy keys, or
// already names a source, is left alone.
func initIssueSource(c *Ctx, root string) error {
	cfg := c.deps().Config(root)
	if _, set := config.Lookup(cfg, config.IssuesSourceKey); set || len(config.Legacy(root)) > 0 {
		return nil
	}
	source := config.SourceFile
	if _, err := os.Stat(rotatree.IssueMap(root)); err == nil {
		if p := c.deps().originProvider(c.Context(), root)(); p != "" {
			source = p
		}
	}
	_, err := config.Set(root, config.IssuesSourceKey, source)
	c.configWritten()
	return err
}

const testSlotsKey = "test.slots"

// seedTestSlots fills an unset global test.slots with the effective roster
// size, so the roster's workers do not queue on a single test slot (#4092).
// The key is machine scope while the roster is the project's, so this writes
// outside the project: it only fills a missing value, any present one (1
// included) is the machine's call. A roster of one matches the key default and
// writes nothing. Best effort: an unreadable global config or round config
// leaves the key alone. It returns the value written, 0 for none.
func seedTestSlots(c *Ctx, root string) int {
	dir, n := pendingTestSlots(c, root)
	if n == 0 {
		return 0
	}
	if _, err := config.SetGlobal(dir, testSlotsKey, strconv.Itoa(n)); err != nil {
		return 0
	}
	return n
}

// pendingTestSlots is the value seedTestSlots would write and the global
// config dir it would write to: 0 when the key is set, the roster has fewer
// than two workers or a config file is unreadable. It writes nothing, so
// `rota setup` can offer the same value before it asks (#4241).
func pendingTestSlots(c *Ctx, root string) (dir string, n int) {
	dir, err := cfgdir.Dir(c.deps().projectsEnv())
	if err != nil {
		return "", 0
	}
	vals, err := config.LoadGlobal(dir)
	if err != nil {
		return "", 0
	}
	if _, set := vals[testSlotsKey]; set {
		return "", 0
	}
	settings, ok := c.deps().tolerantRoundSettings(root)
	if !ok || len(settings.Roster) < 2 {
		return "", 0
	}
	_, maxSlots := config.Bounds(testSlotsKey)
	return dir, min(len(settings.Roster), maxSlots)
}
