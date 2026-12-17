package doctor

import (
	"fmt"
	"strings"

	"github.com/l4ci/rota/internal/harness"
	"github.com/l4ci/rota/internal/hook"
	"github.com/l4ci/rota/internal/host"
)

const hookHint = "herdr integration install claude"

const (
	statuslineHint = "rota hook install --wrap-statusline"
	stopHookHint   = "rota hook install"
	guardHookHint  = "rota hook install --scope project (or --scope user)"
)

func (d *runner) hook() Check {
	bin, applies, ok := d.herdrBinary()
	if !applies {
		return skip("hook", "host is not herdr")
	}
	if len(d.in.Accounts) == 0 {
		return skip("hook", "no accounts in round.accounts")
	}
	if !ok {
		return skip("hook", "herdr not on PATH (see host)")
	}
	var parts []string
	failed := false
	for _, a := range d.in.Accounts {
		if a.Dir == "" {
			continue // accounts() fails it; an empty CLAUDE_CONFIG_DIR would probe the default home
		}
		r, ran := d.run(bin, []string{"integration", "status"}, []string{"CLAUDE_CONFIG_DIR=" + d.expand(a.Dir)})
		if !ran || r.ExitCode != 0 {
			failed = true
			parts = append(parts, a.Name+": herdr integration status failed")
			continue
		}
		state := harness.ParseIntegration(r.Stdout, harness.ClaudeIntegration)
		if state != "current" {
			failed = true
		}
		parts = append(parts, a.Name+": "+state)
	}
	if len(parts) == 0 {
		return skip("hook", "no account in round.accounts has a dir")
	}
	if failed {
		return fail("hook", strings.Join(parts, "; "), hookHint)
	}
	return pass("hook", strings.Join(parts, "; "))
}

// herdrBinary looks up herdr for the checks that need its integration:
// applies is false when the round host has no herdr integration (nothing to
// look up), ok whether the binary is on PATH.
func (d *runner) herdrBinary() (bin string, applies, ok bool) {
	if !host.CapabilitiesForKind(d.in.RoundHost).Harness.HerdrIntegration {
		return "", false, false
	}
	bin, ok = d.in.Look(host.Herdr.Binary())
	return bin, true, ok
}

// unreadable lists the paths of the files whose settings could not be read.
func unreadable(files []hook.File) []string {
	var paths []string
	for _, f := range files {
		if f.Err != nil {
			paths = append(paths, f.Path)
		}
	}
	return paths
}

// userFile is one config dir's user settings file with the dir that labels it.
type userFile struct {
	Label string
	File  hook.File
}

// userFiles pairs each user settings file with its config dir, so no caller
// indexes one slice by the other's position. With no config dir it is empty.
func (d *runner) userFiles() []userFile {
	dirs := d.configDirs()
	var out []userFile
	for i, f := range d.hooks().Users {
		out = append(out, userFile{Label: dirs[i], File: f})
	}
	return out
}

// hooks returns the run's settings view, reading the files on first use.
func (d *runner) hooks() *hook.View {
	if d.settings == nil {
		var dirs []string
		for _, dir := range d.configDirs() {
			dirs = append(dirs, d.expand(dir))
		}
		d.settings = hook.LoadView(d.in.ProjectRoot, dirs)
	}
	return d.settings
}

// configDirs are the Claude config dirs whose settings.json counts for the
// orchestrator checks: each account's configDir, else the default user dir.
func (d *runner) configDirs() []string {
	var dirs []string
	for _, a := range d.in.Accounts {
		if a.Dir != "" {
			dirs = append(dirs, a.Dir)
		}
	}
	if len(dirs) == 0 && d.in.DefaultConfigDir != "" {
		dirs = []string{d.in.DefaultConfigDir}
	}
	return dirs
}

// optIn reports whether anything `rota hook install` writes is present in any
// settings file in scope: a `# rota-hook` entry for any event, or a statusLine
// that runs `rota statusline dump`. The hooks are opt-in, so with none of that
// the checks skip; they fail only on a broken or partial install. Unreadable
// files are returned so a skip can say it could not look there.
func (d *runner) optIn() (in bool, bad []string) {
	files := d.hooks().InScope()
	for _, f := range files {
		if len(f.Events) > 0 || (f.HasStatusLine && hook.IsOurs(hook.StatusLineEntry, f.StatusLineCmd)) {
			in = true
		}
	}
	return in, unreadable(files)
}

func notInstalled(name string, bad []string) Check {
	detail := "hooks not installed (opt-in)"
	if len(bad) > 0 {
		detail += "; cannot read " + strings.Join(bad, ", ")
	}
	return skip(name, detail+": rota hook install")
}

func (d *runner) statusline() Check {
	const name = "statusline"
	if d.in.ProjectRoot == "" {
		return skip(name, "not inside a rota project")
	}
	if in, bad := d.optIn(); !in {
		return notInstalled(name, bad)
	}
	h := d.hooks()
	proj := h.Project()
	users := d.userFiles()
	if len(users) == 0 {
		users = []userFile{{}}
	}
	anyFile := h.Local.Exists || h.Shared.Exists
	var parts, bad []string
	for _, u := range users {
		files := append([]hook.File{}, proj...)
		label := "project"
		if u.Label != "" {
			files = append(files, u.File)
			label = u.Label
			anyFile = anyFile || u.File.Exists
		}
		var eff *hook.File
		broken := ""
		for i := range files {
			if files[i].Err != nil {
				broken = files[i].Path
				break
			}
			if files[i].HasStatusLine {
				eff = &files[i]
				break
			}
		}
		switch {
		case broken != "":
			bad = append(bad, label+": cannot read "+broken)
		case eff == nil:
			bad = append(bad, label+": no statusLine")
		case !hook.IsOurs(hook.StatusLineEntry, eff.StatusLineCmd):
			bad = append(bad, label+": statusLine does not run rota statusline dump ("+eff.Path+")")
		default:
			parts = append(parts, label+": "+eff.Path)
		}
	}
	if !anyFile {
		return skip(name, "no Claude settings file in scope")
	}
	if len(bad) > 0 {
		return fail(name, strings.Join(bad, "; "), statuslineHint)
	}
	return pass(name, "rota statusline dump runs ("+strings.Join(parts, "; ")+")")
}

// switchCheck is D4's: with orchestrator.switchOnUsage on, the Stop hook must
// be installed and a second account must exist to move to. It reads config and
// settings files only.
func (d *runner) switchCheck() Check {
	const name = "switch"
	if !d.in.SwitchOnUsage {
		return skip(name, "orchestrator.switchOnUsage is off")
	}
	if d.in.ProjectRoot == "" {
		return skip(name, "not inside a rota project")
	}
	var with []string
	for _, a := range d.in.Accounts {
		if a.Dir != "" {
			with = append(with, a.Name)
		}
	}
	if len(with) < 2 {
		return fail(name, fmt.Sprintf("%d account with a dir in round.accounts, need 2 to move between", len(with)),
			"add a second account to round.accounts")
	}
	if h := d.stopHook(); h.Status != Pass {
		return fail(name, "the Stop hook is not installed: "+h.Detail, stopHookHint)
	}
	return pass(name, fmt.Sprintf("%d accounts, Stop hook installed", len(with)))
}

func (d *runner) stopHook() Check {
	const name = "stop-hook"
	events := []string{"Stop", "SessionStart"}
	c, ok := d.rotaHooks(name, stopHookHint, false, events, func(missing []string) string {
		return "no # rota-hook entry for " + strings.Join(missing, " and ")
	})
	if !ok {
		return c
	}
	return pass(name, "Stop and SessionStart hooks run rota")
}

// guardHook checks the worker guard (#702). It must sit in project or user
// scope: project-local is untracked, so a worker worktree never reads it.
func (d *runner) guardHook() Check {
	const name = "guard-hook"
	c, ok := d.rotaHooks(name, guardHookHint, true, []string{hook.EventGuard}, func([]string) string {
		return "no # rota-hook PreToolUse entry in project or user scope (project-local does not reach worker worktrees)"
	})
	if !ok {
		return c
	}
	for _, k := range harness.Kinds() {
		if plan := harness.ResolveDiagnoser(k).Doctor(); plan.Unguarded && d.kindInUse(plan, d.in.Kinds[k]) {
			return Check{Name: name, Status: Warn, Detail: "PreToolUse guard covers Claude workers only; " + plan.Title + " workers are not guarded"}
		}
	}
	return pass(name, "PreToolUse guard runs rota")
}

// hookScope is the settings files one account's Claude session reads: the
// project files plus that account's user file. label names the account; it is
// empty for the no-account default scope.
type hookScope struct {
	label string
	files []hook.File
}

// hookScopes returns one scope per account config dir, as statusline sees
// them. worktree keeps only the files a worker worktree reads.
func (d *runner) hookScopes(worktree bool) []hookScope {
	proj := d.hooks().Project()
	users := d.userFiles()
	if len(users) == 0 {
		users = []userFile{{}}
	}
	var scopes []hookScope
	for _, u := range users {
		files := append([]hook.File{}, proj...)
		label := ""
		if u.Label != "" {
			files = append(files, u.File)
			label = d.accountLabel(u.Label)
		}
		if worktree {
			var kept []hook.File
			for _, f := range files {
				if f.Scope.ReachesWorkers() {
					kept = append(kept, f)
				}
			}
			files = kept
		}
		scopes = append(scopes, hookScope{label: label, files: files})
	}
	return scopes
}

// accountLabel names the account whose config dir is dir, with the dir.
func (d *runner) accountLabel(dir string) string {
	for _, a := range d.in.Accounts {
		if a.Dir == dir {
			return "account " + a.Name + " (" + d.expand(dir) + ")"
		}
	}
	return dir
}

// rotaHooks is the skeleton of the hook checks: skip outside a project or
// without the opt-in, then in every account's scope each event needs a
// "# rota-hook" entry (the first file that has it wins) whose command
// resolves. ok is false when c is the skip or failure to report; noEntry
// words the missing events. A failure names each account that lacks one.
func (d *runner) rotaHooks(name, hint string, worktree bool, events []string, noEntry func(missing []string) string) (c Check, ok bool) {
	if d.in.ProjectRoot == "" {
		return skip(name, "not inside a rota project"), false
	}
	if in, bad := d.optIn(); !in {
		return notInstalled(name, bad), false
	}
	var problems []string
	for _, sc := range d.hookScopes(worktree) {
		if msg := d.scopeProblem(sc, events, noEntry); msg != "" {
			if sc.label != "" {
				msg = sc.label + ": " + msg
			}
			problems = append(problems, msg)
		}
	}
	if len(problems) > 0 {
		return fail(name, strings.Join(problems, "; "), hint), false
	}
	return Check{}, true
}

// scopeProblem is why a scope lacks a working entry for every event, or "".
func (d *runner) scopeProblem(sc hookScope, events []string, noEntry func(missing []string) string) string {
	found := map[string]string{}
	for _, f := range sc.files {
		for ev, cmd := range f.Events {
			if _, ok := found[ev]; !ok {
				found[ev] = cmd
			}
		}
	}
	var missing []string
	for _, ev := range events {
		if _, ok := found[ev]; !ok {
			missing = append(missing, ev)
		}
	}
	if len(missing) > 0 {
		detail := noEntry(missing)
		if bad := unreadable(sc.files); len(bad) > 0 {
			detail += " (cannot read " + strings.Join(bad, ", ") + ")"
		}
		return detail
	}
	for _, ev := range events {
		first := strings.Fields(found[ev])[0]
		if _, ok := d.resolve(first); !ok {
			return ev + " hook runs " + first + ", which is not found"
		}
	}
	return ""
}

// kindInUse is whether a project runs workers of a harness kind. The kind's
// own check skips when the binary is missing and no account is configured, so
// a binary on PATH or an account is use; a set tier map is an explicit opt-in.
// The tier map alone is not the signal: it is optional for Codex (#68).
func (d *runner) kindInUse(plan harness.Doctor, in KindInput) bool {
	if in.Tiers || hasAccounts(in.Homes) {
		return true
	}
	_, have := d.in.Look(plan.Binary)
	return have
}

// resolve finds the executable a hook command starts with; a path with a slash
// gets its ~ and $ expanded before Look sees it.
func (d *runner) resolve(word string) (string, bool) {
	if strings.Contains(word, "/") {
		word = d.expand(word)
	}
	return d.in.Look(word)
}
