package hook

import (
	"errors"
	"fmt"
	"strings"

	"github.com/l4ci/rota/internal/jsonx"
	"github.com/l4ci/rota/internal/shlex"
)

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
		walkMarked(arr, func(_, _ *jsonx.Object, cmd string) walkVerdict {
			out[spec.event] = cmd
			return walkKeep
		})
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

// walkVerdict is what a walkMarked visitor decides about one marked hook.
type walkVerdict int

const (
	walkKeep walkVerdict = iota // leave the hook in place
	walkDrop                    // remove the hook
)

// walkMarked visits every marked command of an event's group list, with its
// group, and returns the list without the hooks the visitor dropped. It is the
// one place that knows the settings shape: a group that is not an object, one
// without an inner list (absent, null or not an array) and an inner entry that
// is not an object hold no hook rota wrote, so they are never visited and never
// touched. A group left with no inner hook by a drop goes too; a group that held
// none to begin with stays.
func walkMarked(arr []any, visit func(g, h *jsonx.Object, cmd string) walkVerdict) []any {
	kept := make([]any, 0, len(arr))
	for _, g := range arr {
		gobj, _ := g.(*jsonx.Object)
		inner, _ := getAny(gobj, "hooks").([]any)
		if inner == nil {
			kept = append(kept, g)
			continue
		}
		keepInner := make([]any, 0, len(inner))
		for _, x := range inner {
			if ho, _ := x.(*jsonx.Object); ho != nil {
				if cmd, _ := getAny(ho, "command").(string); IsOurs(HookEntry, cmd) {
					if visit(gobj, ho, cmd) == walkDrop {
						continue
					}
				}
			}
			keepInner = append(keepInner, x)
		}
		if len(keepInner) == len(inner) {
			kept = append(kept, g)
			continue
		}
		if len(keepInner) == 0 {
			continue
		}
		gobj.Set("hooks", keepInner)
		kept = append(kept, g)
	}
	return kept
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
	case hasOwn && IsOurs(StatusLineEntry, ownCmd):
		out.Statusline = SLKept
	case !hasOwn && hasEff && IsOurs(StatusLineEntry, effCmd):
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
				oo.Set(WrappedKey, origCmd)
				oo.Delete(WrappedFromKey) // a changed shadow entry now wraps its own command
				return
			}
			n := jsonx.NewObject()
			n.Set("type", statusLineType)
			n.Set("command", wrapper)
			if p, ok := oo.Get(statusLinePadKey); ok {
				n.Set(statusLinePadKey, p)
			}
			n.Set(WrappedKey, origCmd)
			n.Set(WrappedFromKey, string(from))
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
// matcher, when set): it prefers the first current entry, falling back to the
// first marked entry, and drops other copies. It appends a group when absent
// or detached from a foreign matcher.
func ensureHook(hooks *jsonx.Object, event, matcher, command string) (bool, error) {
	v, ok := hooks.Get(event)
	var arr []any
	if ok && v != nil {
		var isArr bool
		if arr, isArr = v.([]any); !isArr {
			return false, fmt.Errorf("settings hooks.%s is not an array; not touching it", event)
		}
	}
	// Select before mutating: repairing a stale first entry to the bare
	// command must not discard a later current path-qualified executable.
	var first, retained *jsonx.Object
	walkMarked(arr, func(_ *jsonx.Object, h *jsonx.Object, c string) walkVerdict {
		if first == nil {
			first = h
		}
		if retained == nil && sameHookCommand(c, command) {
			retained = h
		}
		return walkKeep
	})
	if retained == nil {
		retained = first
	}
	found, changed := false, false
	var detached *jsonx.Object
	arr = walkMarked(arr, func(gobj, h *jsonx.Object, c string) walkVerdict {
		if found || h != retained {
			changed = true
			return walkDrop
		}
		found = true
		if !sameHookCommand(c, command) {
			h.Set("command", command)
			changed = true
		}
		if m, _ := getAny(gobj, "matcher").(string); matcher != "" && m != matcher {
			if hasUnmarked(gobj) {
				// The group's matcher also governs commands rota did not
				// write; give the managed command its own group instead.
				detached = jsonx.NewObject()
				detached.Set("matcher", matcher)
				detached.Set("hooks", []any{h})
				changed = true
				return walkDrop
			} else {
				gobj.Set("matcher", matcher)
			}
			changed = true
		}
		return walkKeep
	})
	if found {
		if detached != nil {
			arr = append(arr, detached)
		}
		hooks.Set(event, arr)
		return changed, nil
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

// sameHookCommand reports whether the stored hook command is current: equal to
// the canonical one, or the same command with a path-qualified rota word (a
// GUI-launched Claude has no rota on PATH). Rewriting that to the bare form
// would leave a hook that no longer resolves.
func sameHookCommand(stored, canonical string) bool {
	stored = strings.TrimSpace(stored)
	if stored == canonical {
		return true
	}
	_, sTail, _ := strings.Cut(stored, " ")
	_, cTail, _ := strings.Cut(canonical, " ")
	return IsOurs(HookEntry, stored) && sTail == cTail
}

// hasUnmarked reports whether the group holds a command rota did not write.
func hasUnmarked(g *jsonx.Object) bool {
	arr, _ := getAny(g, "hooks").([]any)
	for _, h := range arr {
		ho, _ := h.(*jsonx.Object)
		if c, _ := getAny(ho, "command").(string); ho == nil || !IsOurs(HookEntry, c) {
			return true
		}
	}
	return false
}

// Uninstall removes exactly what Install marked from o and restores a wrapped
// statusline; one the user changed since the wrap keeps its command. It returns
// what it removed (event names, "statusLine", or "rotaWrapped" when only the
// saved original went).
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
				did := false
				kept := walkMarked(arr, func(_, _ *jsonx.Object, _ string) walkVerdict {
					did = true
					return walkDrop
				})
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
		orig, wrapped := getAny(so, WrappedKey).(string)
		_, shadow := getAny(so, WrappedFromKey).(string)
		switch {
		case !IsOurs(StatusLineEntry, cmd):
			// Changed since the wrap: the entry is the user's, only the saved
			// original in it is rota's.
			if wrapped {
				so.Delete(WrappedKey)
				so.Delete(WrappedFromKey)
				removed = append(removed, WrappedKey)
			}
		case wrapped && !shadow:
			so.Set("command", orig)
			so.Delete(WrappedKey)
			removed = append(removed, statusLineKey)
		default:
			o.Delete(statusLineKey)
			removed = append(removed, statusLineKey)
		}
	}
	return removed
}
