package cli

import (
	"errors"
	"flag"
	"fmt"
	"strings"

	"github.com/l4ci/rota/internal/blockedby"
	"github.com/l4ci/rota/internal/cfgdir"
	"github.com/l4ci/rota/internal/config"
	"github.com/l4ci/rota/internal/exitmap"
	"github.com/l4ci/rota/internal/harness"
	"github.com/l4ci/rota/internal/jsonx"
	"github.com/l4ci/rota/internal/pystr"
	"github.com/l4ci/rota/internal/repos"
	"github.com/l4ci/rota/internal/rotatree"
	"github.com/l4ci/rota/internal/roundcfg"
	"github.com/l4ci/rota/internal/status"
	"github.com/l4ci/rota/internal/strutil"
	"github.com/l4ci/rota/internal/update"
)

// The `rota update`, `rota config show|set|edit|check` and `rota repo which|resolve|
// umbrella` verbs. Shapes, flags and exits are the verb contract's
// (docs/contributing/contract/version-config-repo.md); the old helpers named in
// each `old:` line are the behaviour to match.

func configCommands() []*Command {
	return []*Command{
		{Name: "update", Fence: fenceAllowed, ReadOnly: true, Summary: "check for a newer rota release", Verb: updateVerb},
		{Name: "config", Summary: "read and write .rota/config.json", UISub: "show", Subs: []*Command{
			{Name: "show", Fence: fenceAllowed, ReadOnly: true, Summary: "effective value and source of config keys (--global: the global config)", Repo: true, Verb: configShow, View: configView},
			{Name: "edit", Fence: fenceInVerb, Summary: "change keys interactively (needs a terminal; --global: the global config)", Repo: true, Verb: configEdit},
			{Name: "set", Fence: fenceInVerb, Summary: "set one key in .rota/config.json (--global: the global config)", Repo: true, Verb: configSet},
			{Name: "unset", Fence: fenceInVerb, Summary: "remove one key so it falls back to its default (--global: the global config)", Repo: true, Verb: configUnset},
			{Name: "check", Fence: fenceAllowed, ReadOnly: true, Summary: "compare .rota/config.json with the schema", Repo: true, Verb: configCheck},
			{Name: "fill", Fence: fenceRefused, Summary: "write the default of every missing required key", Repo: true, Verb: configFill},
			{Name: "save-global", Fence: fenceAllowed, Summary: "merge .rota/config.json into the machine-wide global config", Repo: true, Verb: configSaveGlobal},
		}},
		{Name: "repo", Summary: "umbrella sub-repo registry", Subs: []*Command{
			{Name: "which", Fence: fenceAllowed, ReadOnly: true, Summary: "the registered sub-repo the working directory is in", Verb: repoWhich},
			{Name: "resolve", Fence: fenceAllowed, ReadOnly: true, Summary: "names to registered sub-repo paths", Verb: repoResolve},
			{Name: "umbrella", Fence: fenceAllowed, ReadOnly: true, Summary: "is this an umbrella project", Verb: repoUmbrella},
			{Name: "add", Fence: fenceAllowed, Summary: "register one sub-repo in the umbrella registry", Verb: repoAdd},
			{Name: "rm", Fence: fenceAllowed, Summary: "unregister one sub-repo from the umbrella registry", Verb: repoRm},
		}},
	}
}

// ---- update ----------------------------------------------------------------------

func updateVerb(fs *flag.FlagSet) RunFunc {
	return func(c *Ctx, args []string) (Result, error) {
		if err := argCount(args, 0, 0, "update takes no arguments"); err != nil {
			return Result{}, err
		}
		env := c.deps().UpdateEnv()
		if env.SkillsNeedUpdate == nil {
			env.SkillsNeedUpdate = func() bool { return skillsNeedUpdate(c) }
		}
		r := update.Check(env)
		data := jsonx.Obj("installType", r.InstallType, "installRoot", r.InstallRoot,
			"currentVersion", r.CurrentVersion, "latestVersion", r.LatestVersion,
			"status", r.Status, "updateCommand", r.UpdateCommand)
		text := fmt.Sprintf("rota %s (%s), latest %s: %s", strutil.OrDefault(r.CurrentVersion, "-"), r.InstallType, strutil.OrDefault(r.LatestVersion, "-"), r.Status)
		if r.Status == "behind" {
			text += "\nupdate with: " + r.UpdateCommand
		}
		return Result{Data: data, Text: text}, nil
	}
}

// ---- config ----------------------------------------------------------------------

// globalDir is the rota config dir the global config lives in. --global verbs
// use it instead of a project root, so they work outside any project.
func globalDir(c *Ctx) (string, error) {
	if c.Repo != "" {
		return "", Usage("--repo cannot be combined with the global config")
	}
	dir, err := cfgdir.Dir(c.deps().projectsEnv())
	if err != nil {
		return "", Resolution("%v", err)
	}
	return dir, nil
}

func configShow(fs *flag.FlagSet) RunFunc {
	global := fs.Bool("global", false, "show the global config's own values instead of the project's")
	local := fs.Bool("local", false, "show .rota/config.local.json's own values instead of the merged ones")
	return func(c *Ctx, args []string) (Result, error) {
		if err := argCount(args, 0, 1, "config show takes at most one key"); err != nil {
			return Result{}, err
		}
		if *global && *local {
			return Result{}, Usage("--global and --local are separate layers: pass one")
		}
		key := ""
		if len(args) == 1 {
			key = args[0]
		}
		if *local {
			root, err := backlogScope(c)
			if err != nil {
				return Result{}, err
			}
			if err := config.CheckLayer(root, config.LayerLocal); err != nil {
				return Result{}, configFail(err, exitmap.ConfigInternal)
			}
			entries, err := config.ShowLocal(root, key, len(args) == 1)
			if err != nil {
				return Result{}, Resolution("unknown config key '%s'", key)
			}
			rows, lines := showRows(entries)
			return Result{Data: jsonx.Obj("scope", "local", "entries", rows), Text: strings.Join(lines, "\n")}, nil
		}
		if *global || atHome(c) {
			dir, err := globalDir(c)
			if err != nil {
				return Result{}, err
			}
			entries, err := config.ShowGlobal(dir, key, len(args) == 1)
			if errors.Is(err, config.ErrUnknownKey) {
				return Result{}, Resolution("unknown config key '%s'", key)
			}
			if err != nil {
				// A corrupt global is the user's file (exit 5); anything else stays internal.
				if out := configFail(err, exitmap.ConfigCorrupt|exitmap.ConfigInternal); out != err {
					return Result{}, out
				}
				return Result{}, &Error{Exit: ExitInternal, Message: err.Error()}
			}
			rows, lines := showRows(entries)
			return Result{Data: jsonx.Obj("scope", "global", "entries", rows), Text: strings.Join(lines, "\n")}, nil
		}
		root, err := backlogScope(c)
		if err != nil {
			return Result{}, err
		}
		if err := checkProjectLayers(root); err != nil {
			return Result{}, err
		}
		entries, err := config.Show(c.deps().projectsEnv(), root, key, len(args) == 1)
		if err != nil {
			return Result{}, Resolution("unknown config key '%s'", key)
		}
		rows, lines := showRows(entries)
		annotateTierModels(c.projectConfig(root), entries, rows, lines)
		return Result{Data: jsonx.Obj("entries", rows), Text: strings.Join(lines, "\n")}, nil
	}
}

// showRows is `config show`'s Data rows and text lines for entries.
func showRows(entries []config.Entry) (rows []any, lines []string) {
	rows = make([]any, 0, len(entries))
	lines = make([]string, 0, len(entries))
	for _, e := range entries {
		row := jsonx.Obj("key", e.Key, "value", e.Value, "source", e.Source)
		if e.HasGlobal {
			row.Set("global", e.Global)
		}
		if sk := e.Schema; sk != nil {
			row.Set("scope", string(sk.Scope))
			row.Set("default", config.Default(*sk))
			row.Set("type", string(sk.Type))
			row.Set("group", sk.Group)
			row.Set("desc", sk.Desc)
			if len(sk.Choices) > 0 {
				row.Set("choices", jsonx.Strings(sk.Choices))
			}
		}
		rows = append(rows, row)
		lines = append(lines, e.Line())
	}
	return rows, lines
}

// annotateTierModels adds the effective model and its source to every
// round.tiers.<kind>.<tier> row: after the profile and the tier default,
// so an empty raw value no longer hides what a worker launches with.
func annotateTierModels(cfg any, entries []config.Entry, rows []any, lines []string) {
	for i, e := range entries {
		kind, tier, ok := harness.ParseTierKey(e.Key)
		if !ok {
			continue
		}
		model, source := roundcfg.Effective(cfg, kind, tier)
		rows[i].(*jsonx.Object).Set("effective", model)
		rows[i].(*jsonx.Object).Set("effectiveSource", source)
		shown := model
		if shown == "" {
			shown = "-"
		}
		lines[i] += fmt.Sprintf("  effective %s (%s)", shown, source)
	}
}

// configSaveGlobal merges the project's config.json keys (not config.local.json)
// into the global config, the runtime layer under every project.
func configSaveGlobal(fs *flag.FlagSet) RunFunc {
	return func(c *Ctx, args []string) (Result, error) {
		if err := argCount(args, 0, 0, "config save-global takes no arguments"); err != nil {
			return Result{}, err
		}
		root, err := backlogScope(c)
		if err != nil {
			return Result{}, err
		}
		dir, err := cfgdir.Dir(c.deps().projectsEnv())
		if err != nil {
			return Result{}, Resolution("%v", err)
		}
		saved, changed, am, err := config.SaveGlobal(root, dir)
		if err != nil {
			return Result{}, configFail(err, exitmap.ConfigCorrupt|exitmap.ConfigInternal)
		}
		path := config.GlobalPath(dir)
		data := jsonx.Obj("path", path, "saved", jsonx.Strings(saved), "changed", changed)
		text := fmt.Sprintf("saved %d keys to %s", len(saved), path)
		if lines := autonomyLines(am); len(lines) > 0 {
			data.Set("autonomy", jsonx.Obj("rewrote", true))
			text += "\n" + strings.Join(lines, "\n")
		}
		return Result{Data: data, Text: text}, nil
	}
}

// guardConfigWrite is every project-scope config write's guard, shared by
// `config set` and the config screen: it picks the layer the key lands in and
// refuses what a support machine or file mode may not write. what names the
// write in the refusal.
func guardConfigWrite(c *Ctx, root, what, key, raw string, project, local bool) (config.Layer, Result, error) {
	if key == config.RoundRoleKey && project {
		return config.LayerProject, Result{}, Usage("round.role belongs to one machine: set it without --project")
	}
	layer := config.LayerFor(key, project, local)
	if layer == config.LayerProject {
		// A tracked key goes to main through config.json; a support machine writes none.
		if res, err := supportRefusal(c, root, what); err != nil {
			return config.LayerProject, res, err
		}
	}
	if supportKeyNonDefault(key, raw) && config.Validate(key, raw) == nil {
		issue, err := c.issueBackend(root)
		if err != nil {
			return config.LayerProject, Result{}, err
		}
		if !issue {
			res, err := supportFileModeStop()
			return config.LayerProject, res, err
		}
	}
	return layer, Result{}, nil
}

func configSet(fs *flag.FlagSet) RunFunc {
	global := fs.Bool("global", false, "write the global config")
	local := fs.Bool("local", false, "write .rota/config.local.json, this machine only (the default for a machine key)")
	project := fs.Bool("project", false, "write the tracked .rota/config.json (the default for a project or taste key)")
	return func(c *Ctx, args []string) (Result, error) {
		if err := argCount(args, 2, 2, "config set takes a key and a value"); err != nil {
			return Result{}, err
		}
		if (*global && *local) || (*global && *project) || (*local && *project) {
			return Result{}, Usage("--global, --local and --project each name one layer: pass at most one")
		}
		var res config.SetResult
		var err error
		var layer config.Layer
		scope := "project"
		keyScope := config.ScopeOf(args[0])
		routed := false // a machine key sent to the local file by its scope, not by --local
		pinned := false // a machine key pinned in the tracked file by --project
		if *global || (atHome(c) && !*local && !*project) {
			scope = "global"
			var dir string
			if dir, err = globalDir(c); err != nil {
				return Result{}, err
			}
			res, err = config.SetGlobal(dir, args[0], args[1])
		} else {
			var root string
			if root, err = backlogScope(c); err != nil {
				return Result{}, err
			}
			var gres Result
			layer, gres, err = guardConfigWrite(c, root, "rota config set "+args[0], args[0], args[1], *project, *local)
			if err != nil {
				return gres, err
			}
			if layer == config.LayerLocal {
				scope = "local"
				routed = !*local
			} else if keyScope == config.ScopeMachine {
				pinned = true
			}
			res, err = config.SetIn(root, args[0], args[1], layer)
			c.configWritten()
			if err == nil && layer == config.LayerLocal {
				if warning := config.LocalListMaskWarning(c.deps().projectsEnv(), root, args[0], res.Value); warning != "" {
					c.Warn("%s", warning)
				}
			}
		}
		if err != nil {
			// A failed set may follow a rewrite that already hit disk (#1524).
			for _, line := range autonomyLines(res.Migration) {
				c.Warn("%s", line)
			}
		}
		switch {
		case err == nil:
			if pinned {
				c.Warn("%s is a machine key: --project pinned it in the tracked .rota/config.json, where it shadows every developer's global config", args[0])
			}
		case args[0] == config.GitRemoteKey && errors.Is(err, config.ErrBadValue):
			e := Refused("%s", err.Error())
			e.Hint = "name a remote that `git remote` lists, for example origin"
			return Result{}, e
		default:
			return Result{}, configFail(err, exitmap.ConfigUsage|exitmap.ConfigInternal)
		}
		data := jsonx.Obj("key", args[0], "value", res.Value)
		if res.HadPrevious {
			data.Set("previous", res.Previous)
		}
		data.Set("changed", res.Changed)
		if keyScope != "" {
			data.Set("keyScope", string(keyScope))
		}
		b, _ := jsonx.MarshalCompact(res.Value)
		text := args[0] + " = " + string(b)
		if scope == "local" {
			data.Set("scope", "local")
			if routed {
				text = "local: " + text + " (.rota/config.local.json: a machine key, this machine only; --project writes the tracked config)"
			} else {
				text = "local: " + text + " (.rota/config.local.json, this machine only)"
			}
		}
		if scope == "global" {
			data.Set("scope", "global")
			text = "global: " + text + " (global config, applies to every project that does not override it)"
		}
		if lines := autonomyLines(res.Migration); len(lines) > 0 {
			data.Set("autonomy", jsonx.Obj("rewrote", true))
			text += "\n" + strings.Join(lines, "\n")
		}
		return Result{Data: data, Text: text}, nil
	}
}

// configUnset removes one key. With --global it leaves the global config; with
// --local or --project it leaves that one layer; with no flag it resets the key
// in the project: the local override goes, then the project value falls back
// to the schema default (config.Reset). A key that is not set is a no-op.
func configUnset(fs *flag.FlagSet) RunFunc {
	global := fs.Bool("global", false, "remove from the global config")
	local := fs.Bool("local", false, "remove from .rota/config.local.json only")
	project := fs.Bool("project", false, "remove from the tracked .rota/config.json only")
	return func(c *Ctx, args []string) (Result, error) {
		if err := argCount(args, 1, 1, "config unset takes a key"); err != nil {
			return Result{}, err
		}
		if (*global && *local) || (*global && *project) || (*local && *project) {
			return Result{}, Usage("--global, --local and --project each name one layer: pass at most one")
		}
		key := args[0]
		if err := config.ValidateKey(key); err != nil {
			return Result{}, configFail(err, exitmap.ConfigUsage|exitmap.ConfigInternal)
		}
		var removed bool
		var err error
		scope := ""
		if *global || (atHome(c) && !*local && !*project) {
			scope = "global"
			var dir string
			if dir, err = globalDir(c); err != nil {
				return Result{}, err
			}
			removed, err = config.UnsetGlobal(dir, key)
		} else {
			var root string
			if root, err = backlogScope(c); err != nil {
				return Result{}, err
			}
			if !*local {
				// Every path but --local rewrites the tracked file.
				if res, err := supportRefusal(c, root, "rota config unset "+key); err != nil {
					return res, err
				}
			}
			switch {
			case *local:
				scope = "local"
				removed, err = config.Unset(root, key, config.LayerLocal)
			case *project:
				removed, err = config.Unset(root, key, config.LayerProject)
			default:
				removed, err = config.ResetKey(root, c.deps().projectsEnv(), key)
			}
			c.configWritten()
		}
		if err != nil {
			return Result{}, configFail(err, exitmap.ConfigUsage|exitmap.ConfigInternal)
		}
		data := jsonx.Obj("key", key, "changed", removed)
		if ks := config.ScopeOf(key); ks != "" {
			data.Set("keyScope", string(ks))
		}
		where := "the project config"
		switch scope {
		case "local":
			where = "the local config"
		case "global":
			where = "the global config"
		}
		if scope != "" {
			data.Set("scope", scope)
		}
		if !removed {
			return Result{Data: data, Text: key + " is not set in " + where + ": nothing to unset"}, nil
		}
		return Result{Data: data, Text: "unset " + key + " in " + where + " (reads as its default again unless another layer sets it)"}, nil
	}
}

// globalCorruptLine is the one wording `config check` and `config fill` share
// when the global config cannot be read.
func globalCorruptLine(gerr error) string {
	return "GLOBAL CORRUPT: " + gerr.Error() + " (inherited keys read as missing; repair the global config, do not run fill)"
}

func configCheck(fs *flag.FlagSet) RunFunc {
	return func(c *Ctx, args []string) (Result, error) {
		if err := argCount(args, 0, 0, "config check takes no arguments"); err != nil {
			return Result{}, err
		}
		root, err := backlogScope(c)
		if err != nil {
			return Result{}, err
		}
		if err := config.CheckLayer(root, config.LayerLocal); err != nil {
			return Result{}, configFail(err, exitmap.ConfigInternal)
		}
		cfg := c.projectConfig(root)
		diag := config.Diagnose(c.deps().projectsEnv(), root, cfg)
		status, missing := diag.Status, diag.Missing
		data := jsonx.Obj("status", status, "upToDate", status == config.UpToDate, "missing", jsonx.Strings(missing))
		token := map[string]string{config.UpToDate: "UP_TO_DATE", config.Fresh: "FRESH", config.Corrupt: "CORRUPT"}[status]
		if status == config.Stale {
			token = "STALE:" + strings.Join(missing, ",")
		}
		removed := diag.Removed
		data.Set("removed", jsonx.Strings(removed))
		res := Result{Data: data, Text: token}
		if len(removed) > 0 {
			res.Text += "\nREMOVED: " + strings.Join(removed, ", ") + removedKeysHint(removed)
		}
		old := diag.OldRoundKeys
		if len(old) > 0 {
			data.Set("unknown", jsonx.Strings(old))
			var names []string
			for _, k := range old {
				names = append(names, k+" (now "+config.RenamedRoundKey(k)+")")
			}
			res.Text += "\nUNKNOWN: " + strings.Join(names, ", ") + " (nothing reads the old names; run: rota migrate config --apply, or rota config fill)"
		}
		unknown := append(old, diag.Unknown...)
		if len(unknown) > len(old) {
			data.Set("unknown", jsonx.Strings(unknown))
			for _, k := range unknown[len(old):] {
				res.Text += "\nunknown: " + k + " (not a config key; nothing reads it)"
			}
		}
		if legacy := diag.Legacy; len(legacy) > 0 {
			data.Set("legacy", jsonx.Strings(legacy))
			res.Text += "\nLEGACY: " + strings.Join(legacy, ", ") + " (replaced by issues.source and forge.provider; run: rota migrate source --apply, or rota config fill)"
		}
		warnings := diag.Warnings
		data.Set("warnings", jsonx.Strings(warnings))
		for _, w := range warnings {
			res.Text += "\nwarn: " + w
		}
		if gerr := diag.GlobalCorrupt; gerr != nil {
			data.Set("globalCorrupt", gerr.Error())
			res.Text += "\n" + globalCorruptLine(gerr)
		}
		if invalid := diag.Invalid; len(invalid) > 0 {
			data.Set("invalid", jsonx.Strings(invalid))
			data.Set("upToDate", false)
			res.Text = "INVALID: " + strings.Join(invalid, "; ")
			return res, Failed("%s", invalid[0])
		}
		if retired := diag.Retired; len(retired) > 0 {
			data.Set("retired", jsonx.Strings(retired))
			res.Text = "RETIRED: " + strings.Join(retired, "; ")
			return res, Failed("%s", retired[0])
		}
		role, roleErr := roundcfg.MachineRole(cfg)
		if roleErr != nil {
			return blockedRefusal(data, blockedby.Config, roleErr.Error(), "set round.role to main or support")
		}
		if err := roundcfg.CheckMachineName(roundcfg.SupportName(cfg), role); err != nil {
			return blockedRefusal(data, blockedby.Config, err.Error(), "set round.support to this machine's name")
		}
		switch status {
		case config.UpToDate:
			// The old work.* round names are a known rename, reported but not failed.
			if fresh := unknown[len(old):]; len(fresh) > 0 {
				return res, Failed("config holds %d unknown keys: %s", len(fresh), strings.Join(fresh, ", "))
			}
			return res, nil
		case config.Stale:
			return res, Failed("config is stale: %d required keys missing", len(missing))
		case config.Fresh:
			return res, Failed("no .rota/config.json yet")
		}
		return res, Failed(".rota/config.json is not a valid JSON object")
	}
}

// configFill is the A9 `rota config fill` (contract G1): `config check`'s
// missing keys get their schema defaults.
func configFill(fs *flag.FlagSet) RunFunc {
	return func(c *Ctx, args []string) (Result, error) {
		if err := argCount(args, 0, 0, "config fill takes no arguments"); err != nil {
			return Result{}, err
		}
		root, err := backlogScope(c)
		if err != nil {
			return Result{}, err
		}
		rec, err := config.Reconcile(c.deps().projectsEnv(), root, c.deps().originProvider(c.Context(), root))
		if err != nil {
			return roundMigrationFail(err)
		}
		filled := rec.Filled
		const upToDate = "config up to date; nothing to fill"
		text := upToDate
		if len(filled) > 0 {
			text = "filled: " + strings.Join(filled, ", ")
		} else if rec.GlobalCorrupt != nil {
			text = "nothing filled. " + globalCorruptLine(rec.GlobalCorrupt)
		}
		rep := reportReconciliation(rec)
		data := jsonx.Obj("filled", jsonx.Strings(filled), "removed", jsonx.Strings(rec.Removed), "changed", len(filled) > 0 || rep.changed)
		rep.addData(data)
		for _, line := range rep.lines {
			if text == upToDate {
				text = line
			} else {
				text += "\n" + line
			}
		}
		for _, w := range rep.warnings {
			c.Warn("%s", w)
		}
		return Result{Data: data, Text: text}, nil
	}
}

// reconcileReport is how one reconciliation reads to a caller: the lines and
// warnings that name what it removed, renamed, migrated or rewrote, and
// whether any of that counts as a change. `config fill` and `rota init` both
// render it, so a rewrite is never silent in one and reported in the other.
type reconcileReport struct {
	rec      config.Reconciliation
	lines    []string
	warnings []string
	changed  bool
}

func reportReconciliation(rec config.Reconciliation) reconcileReport {
	r := reconcileReport{rec: rec}
	sm, rm := rec.Source, rec.Round
	if len(rec.Removed) > 0 {
		r.lines = append(r.lines, "removed: "+strings.Join(rec.Removed, ", "))
	}
	r.lines = append(r.lines, autonomyLines(rec.Autonomy)...)
	if rm.Changed() {
		var moved []string
		for _, rn := range append(append([]config.Rename{}, rm.Config...), rm.Local...) {
			moved = append(moved, rn.Old+" -> "+rn.New)
		}
		r.lines = append(r.lines, "renamed: "+strings.Join(moved, ", "))
	}
	if sm.Changed {
		line := "migrated: " + strings.Join(sm.Removed, ", ") + " -> issues.source " + sm.Source
		if sm.Forge != "" {
			line += ", forge.provider " + sm.Forge
		}
		r.lines = append(r.lines, line)
	} else if sm.Unresolved {
		r.warnings = append(r.warnings, "backlog.backend is issues and issues.provider is auto, but the origin remote names neither github nor gitlab: set issues.source by hand")
	}
	r.changed = len(rec.Removed) > 0 || sm.Changed || rm.Changed() || rec.Rewrote()
	return r
}

// addData sets the fields `config fill` and `rota init` share beside their own.
func (r reconcileReport) addData(data *jsonx.Object) {
	rec := r.rec
	data.Set("autonomy", jsonx.Obj("rewrote", rec.Rewrote(), "autopilotWasOn", rec.Autonomy.AutopilotWasOn))
	if rec.Round.Changed() {
		data.Set("renamed", jsonx.Obj("config", renameList(rec.Round.Config), "local", renameList(rec.Round.Local)))
	}
	if rec.Source.Changed {
		data.Set("migrated", jsonx.Obj("source", rec.Source.Source, "forge", rec.Source.Forge, "removed", jsonx.Strings(rec.Source.Removed)))
	}
}

// autonomyLines are what `config fill` and `rota init` say about the autonomy
// migration (#1101): an old one-hop auto rewritten to roundtrip, and a
// round.autopilot true that no longer turns anything on by itself.
func autonomyLines(am config.AutonomyMigration) []string {
	var out []string
	if am.Rewrite || am.LocalRewrite || am.GlobalRewrite {
		var files []string
		if am.Rewrite {
			files = append(files, "config.json")
		}
		if am.LocalRewrite {
			files = append(files, "config.local.json")
		}
		if am.GlobalRewrite {
			files = append(files, "the global config")
		}
		set := "rota config set autonomy.level auto"
		if am.GlobalRewrite {
			set += ", with --global for the global config"
		}
		out = append(out, "rewrote: autonomy.level auto -> roundtrip in "+strings.Join(files, " and ")+" (auto used to mean one hop; it now keeps taking the next ready item: "+set+")")
	}
	if am.AutopilotWasOn {
		out = append(out, "round.autopilot was true and is removed: the round autopilot now runs only under autonomy.level auto (rota config set autonomy.level auto)")
	}
	return out
}

// ---- repo ------------------------------------------------------------------------

func repoWhich(fs *flag.FlagSet) RunFunc {
	return func(c *Ctx, args []string) (Result, error) {
		if err := argCount(args, 0, 0, "repo which takes no arguments"); err != nil {
			return Result{}, err
		}
		cwd, err := c.deps().Getwd()
		if err != nil {
			return Result{}, err
		}
		r, err := repos.Which(c.deps().Git, cwd)
		var masked *rotatree.MaskedError
		switch {
		case err == nil:
			return Result{Data: jsonx.Obj("name", r.Name, "path", r.Path), Text: r.Name}, nil
		case errors.Is(err, repos.ErrGitMissing):
			return Result{}, Unavailable("git is not installed")
		case errors.As(err, &masked):
			return Result{}, Resolution("%s", masked.Error()).WithHint("remove " + masked.Stray + " or run from the umbrella root")
		case errors.Is(err, repos.ErrNotGit):
			return Result{}, Resolution("not inside a git repo")
		case errors.Is(err, rotatree.ErrNoRoot):
			return Result{}, Resolution("no umbrella: no .rota/ here or in any parent")
		}
		return Result{}, Resolution("not inside a registered sub-repo")
	}
}

func repoResolve(fs *flag.FlagSet) RunFunc {
	return func(c *Ctx, args []string) (Result, error) {
		names := pystr.SplitCSV(strings.Join(args, ","))
		if len(names) == 0 {
			return Result{Data: jsonx.Obj("repos", []any{})}, nil
		}
		root, err := c.Root()
		if err != nil {
			return Result{}, err
		}
		registry := repos.Load(root)
		if missing := status.Missing(registry, names); len(missing) > 0 {
			e := Resolution("unregistered sub-repo(s): %s", strings.Join(missing, ", "))
			if len(registry) == 0 {
				e.WithHint("not an umbrella project: .rota/repos.json registers no sub-repos")
			}
			return Result{}, e
		}
		path := map[string]string{}
		for _, r := range registry {
			path[r.Name] = r.Path
		}
		rows := make([]any, 0, len(names))
		lines := make([]string, 0, len(names))
		for _, n := range names {
			rows = append(rows, jsonx.Obj("name", n, "path", path[n]))
			lines = append(lines, n+" "+path[n])
		}
		return Result{Data: jsonx.Obj("repos", rows), Text: strings.Join(lines, "\n")}, nil
	}
}

func repoUmbrella(fs *flag.FlagSet) RunFunc {
	return func(c *Ctx, args []string) (Result, error) {
		if err := argCount(args, 0, 0, "repo umbrella takes no arguments"); err != nil {
			return Result{}, err
		}
		on := false
		if root, err := c.Root(); err == nil {
			on = repos.Umbrella(root)
		}
		if on {
			return Result{Data: jsonx.Obj("umbrella", true), Text: "yes"}, nil
		}
		return Result{Data: jsonx.Obj("umbrella", false), Text: "no"}, Failed("not an umbrella project")
	}
}

// removedKeysHint keeps the legacy source label available until tracker migration succeeds.
func removedKeysHint(keys []string) string {
	for _, key := range keys {
		if strings.TrimSuffix(key, config.LocalMark) == "issues.labels.support" {
			return " (run: rota migrate labels --apply for issues.labels.support; rota config fill for other removed keys)"
		}
	}
	return " (nothing reads them; run: rota config fill)"
}
