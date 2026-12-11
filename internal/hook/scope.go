package hook

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/l4ci/rota/internal/fsio"
	"github.com/l4ci/rota/internal/jsonx"
)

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
func (s Scope) ReachesWorkers() bool { return slices.Contains(workerScopes, s) }

// workerScopes is the settings precedence order in worker worktrees.
var workerScopes = []Scope{ScopeProject, ScopeUser}

// GuardReachesWorkers reports whether a marked guard is installed in a scope
// workers read. Missing or unreadable scopes provide no evidence of a guard.
func GuardReachesWorkers(files map[Scope]*jsonx.Object) bool {
	for _, scope := range workerScopes {
		if _, ok := MarkedEvents(files[scope])[EventGuard]; ok {
			return true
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
		return nil, fsio.UnreadableOwn(err)
	}
	v, err := jsonx.Decode(b)
	if err != nil {
		return nil, fsio.UnreadableOwn(fmt.Errorf("%s: %w", path, err))
	}
	o, ok := v.(*jsonx.Object)
	if !ok {
		return nil, fsio.UnreadableOwn(fmt.Errorf("%s: not a JSON object", path))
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
