// Package hook is the logic behind D1 (#65): the statusline state dump, the
// Stop hook that makes a long-running orchestrator hand off before its
// context runs out, the SessionStart hook that delivers the handoff, and the
// merge of those entries into Claude Code settings files.
//
// Everything here is pure or takes its clock, environment, lease and file
// paths from the caller, so tests need no real process table, git or Claude.
package hook

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/l4ci/rota/internal/config"
	"github.com/l4ci/rota/internal/jsonx"
	"github.com/l4ci/rota/internal/shlex"
)

// Settings are the orchestrator.* config keys (the contract's Config section).
type Settings struct {
	Threshold      int // handoffThreshold, percent 1..100
	StateMaxAge    int // StateMaxAgeSeconds
	HandoffMaxAge  int // config.HandoffMaxAgeSeconds
	HandoffMaxBlks int // HandoffMaxBlocks

	SwitchOnUsage  bool // switchOnUsage (D4, #206)
	UsageThreshold int  // usageThreshold, percent 1..100
}

// StateMaxAgeSeconds is how old the statusline state file may be and still
// count as current.
const StateMaxAgeSeconds = 120

// HandoffMaxBlocks is how many times the Stop hook blocks a stop to ask for a
// handoff before it lets the session end.
const HandoffMaxBlocks = 2

// LoadContextSettings validates only the settings used by the context guard.
func LoadContextSettings(cfg any) (Settings, error) {
	s := Settings{StateMaxAge: StateMaxAgeSeconds, HandoffMaxAge: config.HandoffMaxAgeSeconds, HandoffMaxBlks: HandoffMaxBlocks}
	var err error
	s.Threshold, err = config.Int(cfg, "orchestrator.handoffThreshold", 1, 100)
	return s, err
}

// LoadSettings validates the orchestrator handoff's context and usage settings.
// A caller fails open for that rule on error, leaving unrelated rules available.
func LoadSettings(cfg any) (Settings, error) {
	s, err := LoadContextSettings(cfg)
	if err != nil {
		return s, err
	}
	if s.SwitchOnUsage, err = config.SwitchOnUsage(cfg); err != nil {
		return s, err
	}
	if s.SwitchOnUsage {
		// An unused usage threshold cannot disable context handoff.
		s.UsageThreshold, err = config.UsageThreshold(cfg)
	}
	return s, err
}

// Scope is where a settings file lives; the order below is Claude Code's
// precedence, highest first.
type Scope string

const (
	ScopeProjectLocal Scope = "project-local" // <root>/.claude/settings.local.json
	ScopeProject      Scope = "project"       // <root>/.claude/settings.json
	ScopeUser         Scope = "user"          // <configDir>/settings.json
)

// Scopes is the precedence order, highest first.
var Scopes = []Scope{ScopeProjectLocal, ScopeProject, ScopeUser}

// Valid reports whether s names a scope.
func (s Scope) Valid() bool { return s.rank() >= 0 }

func (s Scope) rank() int {
	for i, v := range Scopes {
		if v == s {
			return i
		}
	}
	return -1
}

// ReachesWorkers reports whether this scope is read in worker worktrees.
// Project-local settings are untracked and do not travel to those worktrees.
func (s Scope) ReachesWorkers() bool { return s == ScopeProject || s == ScopeUser }

// GuardReachesWorkers reports whether a marked guard is installed in a scope
// workers read. Missing or unreadable scopes provide no evidence of a guard.
func GuardReachesWorkers(files map[Scope]*jsonx.Object) bool {
	for _, scope := range Scopes {
		if scope.ReachesWorkers() {
			if _, ok := MarkedEvents(files[scope])[EventGuard]; ok {
				return true
			}
		}
	}
	return false
}

// SettingsPath is the settings file for scope under base: the project root
// for the project scopes, the Claude config directory for ScopeUser. It is ""
// for an empty base or an unknown scope. Every reader of these files goes
// through it, so the layout lives here alone.
func SettingsPath(scope Scope, base string) string {
	if base == "" {
		return ""
	}
	switch scope {
	case ScopeProjectLocal:
		return filepath.Join(base, ".claude", "settings.local.json")
	case ScopeProject:
		return filepath.Join(base, ".claude", "settings.json")
	case ScopeUser:
		return filepath.Join(base, "settings.json")
	}
	return ""
}

// Entries the installer writes. The marker in a hook command is how a re-run
// and uninstall find what rota wrote.
const (
	Marker           = "# rota-hook"
	StopCommand      = "rota hook stop " + Marker
	StartCommand     = "rota hook session-start " + Marker
	StartMatcher     = "^(startup|clear)$"
	PromptCommand    = "rota hook prompt " + Marker
	GuardCommand     = "rota hook guard " + Marker
	GuardMatcher     = "Bash|Edit|Write"
	StatuslineCmd    = "rota statusline dump"
	keyWrapped       = "rotaWrapped"
	keyWrappedScope  = "rotaWrappedFrom"
	statusLineKey    = "statusLine"
	hooksKey         = "hooks"
	eventStop        = "Stop"
	eventSessionBeg  = "SessionStart"
	eventPrompt      = "UserPromptSubmit"
	eventPreTool     = "PreToolUse"
	hookEntryType    = "command"
	statusLineType   = "command"
	statusLinePadKey = "padding"
)

// managedHooks is the ordered list installed, reported and removed by rota.
var managedHooks = []struct {
	event, matcher, command string
}{
	{eventStop, "", StopCommand},
	{eventSessionBeg, StartMatcher, StartCommand},
	{eventPrompt, "", PromptCommand},
	{eventPreTool, GuardMatcher, GuardCommand},
}

// Exported spellings of the statusline wrap keys, for `rota migrate hv`, which
// renames the hv-era keys to these.
const (
	WrappedKey     = keyWrapped
	WrappedFromKey = keyWrappedScope
)

// ReadSettings parses a settings file. A missing file is (nil, nil). A file
// that does not parse as a JSON object is an error.
func ReadSettings(path string) (*jsonx.Object, error) {
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	v, err := jsonx.Decode(b)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	o, ok := v.(*jsonx.Object)
	if !ok {
		return nil, fmt.Errorf("%s: not a JSON object", path)
	}
	return o, nil
}

// StatusLine returns the statusLine entry of a settings object and its
// command ("" when it has none).
func StatusLine(o *jsonx.Object) (entry any, command string, ok bool) {
	if o == nil {
		return nil, "", false
	}
	v, ok := o.Get(statusLineKey)
	if !ok || v == nil {
		return nil, "", false
	}
	if so, isObj := v.(*jsonx.Object); isObj {
		if c, has := so.Get("command"); has {
			command, _ = c.(string)
		}
	}
	return v, command, true
}

// EntryKind names the settings entry a command belongs to.
type EntryKind int

const (
	// StatusLineEntry is a statusLine command.
	StatusLineEntry EntryKind = iota
	// HookEntry is a command inside a hooks group.
	HookEntry
)

// IsOurs is the one ownership rule for install, uninstall and doctor: does
// this command belong to rota. Both kinds require rota to be the command word
// itself, so text inside another command's argument ("echo 'rota statusline
// dump'", "other --note '# rota-hook'") is never ours.
//
// A statusLine is `rota statusline dump`, plain or with arguments such as the
// generated --then wrapper; a longer subcommand ("dumpling") is not it. A hook
// is `[path/]rota hook <event> # rota-hook`: the marker must be the trailing
// comment, and the command word may carry a path because existing installs
// were written that way.
func IsOurs(kind EntryKind, command string) bool {
	command = strings.TrimSpace(command)
	switch kind {
	case StatusLineEntry:
		rest, ok := strings.CutPrefix(command, StatuslineCmd)
		return ok && (rest == "" || rest[0] == ' ' || rest[0] == '\t')
	case HookEntry:
		head, ok := strings.CutSuffix(command, Marker)
		if !ok || head == "" || (head[len(head)-1] != ' ' && head[len(head)-1] != '\t') {
			return false
		}
		word, _, _ := strings.Cut(strings.TrimSpace(head), " ")
		return word == "rota" || strings.HasSuffix(word, "/rota")
	}
	return false
}

// IsOurStatusLine reports whether a statusLine command is rota's dump.
func IsOurStatusLine(command string) bool { return IsOurs(StatusLineEntry, command) }

// HasMarker reports whether a hook command is one rota wrote.
func HasMarker(command string) bool { return IsOurs(HookEntry, command) }

// EventGuard is the event the worker guard (`rota hook guard`) runs on.
const EventGuard = eventPreTool

// MarkedEvents lists the managed events that hold a marked hook command,
// with that command.
func MarkedEvents(o *jsonx.Object) map[string]string {
	out := map[string]string{}
	if o == nil {
		return out
	}
	rota, _ := o.Get(hooksKey)
	hooks, _ := rota.(*jsonx.Object)
	if hooks == nil {
		return out
	}
	for _, spec := range managedHooks {
		arr, _ := getAny(hooks, spec.event).([]any)
		for _, g := range arr {
			for _, h := range groupHooks(g) {
				if c, _ := getAny(h, "command").(string); HasMarker(c) {
					out[spec.event] = c
				}
			}
		}
	}
	return out
}

func getAny(o *jsonx.Object, key string) any {
	if o == nil {
		return nil
	}
	v, _ := o.Get(key)
	return v
}

func groupHooks(g any) []*jsonx.Object {
	go1, _ := g.(*jsonx.Object)
	arr, _ := getAny(go1, "hooks").([]any)
	var out []*jsonx.Object
	for _, h := range arr {
		if ho, ok := h.(*jsonx.Object); ok {
			out = append(out, ho)
		}
	}
	return out
}

// Statusline results of Install.
const (
	SLInstalled = "installed"
	SLWrapped   = "wrapped"
	SLKept      = "kept"
	SLPresent   = "present"
)

// InstallIn is what Install works on. Files holds the parsed settings of
// every scope (nil for a missing file); Files[Scope] is mutated, and must be
// non-nil: the caller passes an empty object for a file that does not exist.
type InstallIn struct {
	Scope Scope
	Wrap  bool
	Files map[Scope]*jsonx.Object
}

// InstallOut is the outcome. Blocked means nothing was changed because a
// statusline would be replaced without --wrap-statusline.
type InstallOut struct {
	Hooks      []string
	Statusline string
	Changed    bool
	Blocked    bool
}

// Install merges the hooks and the statusline into Files[Scope]. It never
// removes or replaces an entry rota did not write.
func Install(in InstallIn) (InstallOut, error) {
	out := InstallOut{Hooks: make([]string, 0, len(managedHooks))}
	for _, spec := range managedHooks {
		out.Hooks = append(out.Hooks, spec.event)
	}
	target := in.Files[in.Scope]
	if target == nil {
		return out, errors.New("no target settings object")
	}

	// Statusline first: it can block, and a block writes nothing.
	ownEntry, ownCmd, hasOwn := StatusLine(target)
	effScope, effEntry, effCmd, hasEff := Scope(""), any(nil), "", false
	for _, sc := range Scopes {
		if e, c, ok := StatusLine(in.Files[sc]); ok {
			effScope, effEntry, effCmd, hasEff = sc, e, c, true
			break
		}
	}
	var apply func()
	switch {
	case hasOwn && IsOurStatusLine(ownCmd):
		out.Statusline = SLKept
	case !hasOwn && hasEff && IsOurStatusLine(effCmd):
		out.Statusline = SLPresent
	case !hasOwn && !hasEff:
		out.Statusline = SLInstalled
		apply = func() {
			o := jsonx.NewObject()
			o.Set("type", statusLineType)
			o.Set("command", StatuslineCmd)
			target.Set(statusLineKey, o)
		}
	case !in.Wrap:
		if hasOwn || in.Scope.rank() <= effScope.rank() {
			// Plain install would replace or shadow a statusline.
			out.Blocked = true
			out.Statusline = ""
			return out, nil
		}
		out.Statusline = SLPresent // a higher scope's statusline wins; hooks still install
	case effScope.rank() < in.Scope.rank():
		out.Statusline = SLPresent // a wrapper here would be shadowed and never run
	default:
		orig, origCmd, from := effEntry, effCmd, effScope
		if hasOwn {
			orig, origCmd, from = ownEntry, ownCmd, in.Scope
		}
		oo, isObj := orig.(*jsonx.Object)
		if !isObj || origCmd == "" {
			out.Blocked = true
			return out, nil
		}
		out.Statusline = SLWrapped
		wrapper := StatuslineCmd + " --then " + shlex.QuoteAlways(origCmd)
		apply = func() {
			if from == in.Scope {
				oo.Set("command", wrapper)
				oo.Set(keyWrapped, origCmd)
				return
			}
			n := jsonx.NewObject()
			n.Set("type", statusLineType)
			n.Set("command", wrapper)
			if p, ok := oo.Get(statusLinePadKey); ok {
				n.Set(statusLinePadKey, p)
			}
			n.Set(keyWrapped, origCmd)
			n.Set(keyWrappedScope, string(from))
			target.Set(statusLineKey, n)
		}
	}

	hooks, err := childObject(target, hooksKey)
	if err != nil {
		return out, err
	}
	changed := false
	for _, spec := range managedHooks {
		c, err := ensureHook(hooks, spec.event, spec.matcher, spec.command)
		if err != nil {
			return out, err
		}
		changed = changed || c
	}
	out.Changed = changed
	if apply != nil {
		apply()
		out.Changed = true
	}
	return out, nil
}

// childObject returns o[key] as an object, creating it when absent.
func childObject(o *jsonx.Object, key string) (*jsonx.Object, error) {
	v, ok := o.Get(key)
	if !ok || v == nil {
		c := jsonx.NewObject()
		o.Set(key, c)
		return c, nil
	}
	c, isObj := v.(*jsonx.Object)
	if !isObj {
		return nil, fmt.Errorf("settings %q is not an object; not touching it", key)
	}
	return c, nil
}

// ensureHook makes the event hold exactly one marked entry with command (and
// matcher, when set): it updates a marked entry in place, else appends a group.
func ensureHook(hooks *jsonx.Object, event, matcher, command string) (bool, error) {
	v, ok := hooks.Get(event)
	var arr []any
	if ok && v != nil {
		var isArr bool
		if arr, isArr = v.([]any); !isArr {
			return false, fmt.Errorf("settings hooks.%s is not an array; not touching it", event)
		}
	}
	for _, g := range arr {
		for _, h := range groupHooks(g) {
			c, _ := getAny(h, "command").(string)
			if !HasMarker(c) {
				continue
			}
			changed := false
			if c != command {
				h.Set("command", command)
				changed = true
			}
			if gobj, _ := g.(*jsonx.Object); matcher != "" && gobj != nil {
				if m, _ := getAny(gobj, "matcher").(string); m != matcher {
					if hasUnmarked(gobj) {
						// The group's matcher also governs commands rota did not
						// write; give the managed command its own group instead.
						detachHook(gobj, h)
						ng := jsonx.NewObject()
						ng.Set("matcher", matcher)
						ng.Set("hooks", []any{h})
						hooks.Set(event, append(arr, ng))
					} else {
						gobj.Set("matcher", matcher)
					}
					changed = true
				}
			}
			return changed, nil
		}
	}
	entry := jsonx.NewObject()
	entry.Set("type", hookEntryType)
	entry.Set("command", command)
	group := jsonx.NewObject()
	if matcher != "" {
		group.Set("matcher", matcher)
	}
	group.Set("hooks", []any{entry})
	hooks.Set(event, append(arr, group))
	return true, nil
}

// hasUnmarked reports whether the group holds a command rota did not write.
func hasUnmarked(g *jsonx.Object) bool {
	arr, _ := getAny(g, "hooks").([]any)
	for _, h := range arr {
		ho, _ := h.(*jsonx.Object)
		if c, _ := getAny(ho, "command").(string); ho == nil || !HasMarker(c) {
			return true
		}
	}
	return false
}

// detachHook removes h from the group's inner hooks.
func detachHook(g, h *jsonx.Object) {
	arr, _ := getAny(g, "hooks").([]any)
	kept := make([]any, 0, len(arr))
	for _, x := range arr {
		if xo, _ := x.(*jsonx.Object); xo != h {
			kept = append(kept, x)
		}
	}
	g.Set("hooks", kept)
}

// Uninstall removes exactly what Install marked from o and restores a wrapped
// statusline. It returns what it removed (event names, and "statusLine").
func Uninstall(o *jsonx.Object) []string {
	var removed []string
	if o == nil {
		return removed
	}
	if rota, ok := o.Get(hooksKey); ok {
		if hooks, isObj := rota.(*jsonx.Object); isObj {
			for _, spec := range managedHooks {
				arr, isArr := getAny(hooks, spec.event).([]any)
				if !isArr {
					continue
				}
				kept := []any{}
				did := false
				for _, g := range arr {
					gobj, isG := g.(*jsonx.Object)
					inner, _ := getAny(gobj, "hooks").([]any)
					if !isG || inner == nil {
						kept = append(kept, g)
						continue
					}
					keepInner := []any{}
					for _, h := range inner {
						ho, _ := h.(*jsonx.Object)
						if c, _ := getAny(ho, "command").(string); ho != nil && HasMarker(c) {
							did = true
							continue
						}
						keepInner = append(keepInner, h)
					}
					if len(keepInner) == 0 && len(inner) > 0 {
						continue
					}
					gobj.Set("hooks", keepInner)
					kept = append(kept, g)
				}
				if !did {
					continue
				}
				removed = append(removed, spec.event)
				if len(kept) == 0 {
					hooks.Delete(spec.event)
				} else {
					hooks.Set(spec.event, kept)
				}
			}
			if hooks.Len() == 0 {
				o.Delete(hooksKey)
			}
		}
	}
	if entry, cmd, ok := StatusLine(o); ok {
		so, _ := entry.(*jsonx.Object)
		if orig, has := getAny(so, keyWrapped).(string); has && so != nil {
			if _, shadow := so.Get(keyWrappedScope); shadow {
				o.Delete(statusLineKey)
			} else {
				so.Set("command", orig)
				so.Delete(keyWrapped)
			}
			removed = append(removed, statusLineKey)
		} else if IsOurStatusLine(cmd) {
			o.Delete(statusLineKey)
			removed = append(removed, statusLineKey)
		}
	}
	return removed
}
