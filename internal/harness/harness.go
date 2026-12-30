// Package harness is the seam between rota and the coding agents it starts. A
// harness is one agent CLI: it owns its launch line and model placeholder, the
// flag that would resume an old session, how a payload sent into its pane is
// signed, its account model (CLAUDE_CONFIG_DIR, CODEX_HOME or OPENCODE_CONFIG_DIR) and its
// readiness check. Callers (worker dispatch, round assign, the herdr host,
// doctor, the orchestrator launcher) pick an adapter once and call it; none of
// them branches on a kind string.
//
// Three harnesses run workers (Claude, Codex and OpenCode). The orchestrator
// can also run in Hermes, which only has the orchestrator facet: the worker
// and orchestrator sets differ (#33), and both are views over this package.
//
// It imports only leaf rota packages (config, fsio, jsonx, labels, proc,
// shlex and the like, never worker, host or doctor), so those can all depend
// on it.
package harness

import (
	"context"
	"fmt"
	"strings"

	"github.com/l4ci/rota/internal/config"
	"github.com/l4ci/rota/internal/labels"
)

// Harness kinds of a worker.
const (
	Claude = "claude"
	Codex  = "codex"
	// OpenCode has no lower-case sibling: the binary and the kind are both
	// "opencode".
	OpenCode = "opencode"
	// Default is the kind of a slot that records none.
	Default = Claude
)

// kinds is the worker harness kinds, in the order messages list them.
var kinds = []string{Claude, Codex, OpenCode}

// LabelPrefix starts a label that names the harness an issue runs on.
const LabelPrefix = labels.HarnessPrefix

// FromLabels is the kind the first valid harness:<kind> label names, "" when
// none does. Worker picking and the review depth both read labels through it,
// so they agree on what counts as a harness label.
func FromLabels(labels []string) string {
	for _, l := range labels {
		if k, ok := strings.CutPrefix(l, LabelPrefix); ok && Valid(k) {
			return k
		}
	}
	return ""
}

// Kinds lists the worker harness kinds. Every list of kinds outside this
// package (the first round.harnesses entry, the harness: label check, herdr's
// binary-to-kind map, usage errors) reads it.
func Kinds() []string { return append([]string(nil), kinds...) }

// ModelPlaceholder marks where a custom launch command takes the model.
const ModelPlaceholder = "{model}"

// Valid reports whether s is a worker harness kind.
func Valid(s string) bool {
	for _, k := range kinds {
		if k == s {
			return true
		}
	}
	return false
}

// KindList is Kinds as prose for a usage error: "claude, codex or opencode".
func KindList() string {
	if len(kinds) < 2 {
		return strings.Join(kinds, "")
	}
	return strings.Join(kinds[:len(kinds)-1], ", ") + " or " + kinds[len(kinds)-1]
}

// lookup returns the worker adapter for kind; "" is Default.
func lookup(kind string) (adapter, bool) {
	if kind == "" {
		kind = Default
	}
	switch kind {
	case Claude:
		return claude{}, true
	case Codex:
		return codex{}, true
	case OpenCode:
		return opencode{}, true
	}
	return nil, false
}

// resolve is lookup for a kind that must have an adapter: "" and a kind that is
// not a worker harness (a corrupt slot or ledger record) resolve to the
// Default one, the way those records always read.
func resolve(kind string) adapter {
	if h, ok := lookup(kind); ok {
		return h
	}
	h, _ := lookup(Default)
	return h
}

// IsDefault reports whether kind is the Default one ("" is).
func IsDefault(kind string) bool { return kind == "" || kind == Default }

// DefaultOrchestrator is the orchestrator harness of a project that sets none.
const DefaultOrchestrator = Claude

// ForBinary selects the pane capability for the basename of a launch binary: the herdr host
// starts an agent by the kind its binary is.
func ForBinary(base string) (Pane, bool) {
	for _, k := range kinds {
		if k == base {
			return LookupPane(k)
		}
	}
	return nil, false
}

// Class is how a Refusal maps onto a caller's exit.
type Class int

const (
	// Usage: the configuration or flags are wrong.
	Usage Class = iota
	// Unavailable: a tool, login or file the harness needs is missing.
	Unavailable
	// Refused: the harness will not start in this state; BlockedBy says why.
	Refused
	// Resolution: something the call names does not exist.
	Resolution
)

// Refusal is a harness that cannot start or send, in a form each caller maps
// onto its own exit codes.
type Refusal struct {
	Class     Class
	BlockedBy string
	Msg, Hint string
}

func (r *Refusal) Error() string { return r.Msg }

func refuse(c Class, format string, a ...any) *Refusal {
	return &Refusal{Class: c, Msg: fmt.Sprintf(format, a...)}
}

// Result is what a finished command left behind.
type Result struct {
	Stdout, Stderr string
	ExitCode       int
}

// Probe is how a harness reaches the outside world, so tests need no real
// binary. Run reports a command that ran and failed as a Result with ExitCode
// set; an error means it could not run at all.
type Probe struct {
	Look func(name string) (string, bool)
	Run  func(ctx context.Context, bin string, args, env []string) (Result, error)
}

// AccountEntry is one configured account of a kind: its name and the
// directory that holds its login (a Claude config dir, a Codex home).
type AccountEntry struct{ Name, Dir string }

// AccountList is a kind's configured accounts and the config key they are
// read from.
type AccountList struct {
	Key     string
	Entries []AccountEntry
}

// In returns the list with a leading ~ of each entry's Dir expanded against
// home and the path cleaned. An empty Dir stays empty (the kind's default
// home), and an empty home leaves a ~ path as written. Every consumer of a
// list reads it through In, so a ~/.codex reaches CODEX_HOME as a real path.
func (l AccountList) In(home string) AccountList {
	out := AccountList{Key: l.Key, Entries: make([]AccountEntry, len(l.Entries))}
	for i, e := range l.Entries {
		e.Dir = config.ExpandDir(e.Dir, home)
		out.Entries[i] = e
	}
	return out
}

// PaneVocab is a kind's own pane texts, as regex sources. Every field is read
// case-insensitively except BadModel (a dialog whose model id is captured as
// written) and Gutter (not a regex). The zero value is a kind that reads like Claude Code.
type PaneVocab struct {
	// Retry marks a retry in flight (busy, checked before limits); Busy marks a
	// turn running (busy, checked after limits and dialogs).
	Retry, Busy []string
	// Waiting marks an internal tool wait that a host may mistake for a
	// blocked dialog. Pane approval prompts and terminal failures still win.
	Waiting []string
	// Background marks work the session waits on while its pane sits still (a
	// shell or monitor it started): busy, with evidence that ignores the count.
	Background []string
	// Limits are usage-limit messages beyond the shared ones. AuthDead is the
	// one of them that a human must fix (a dead key): no reset clock exists.
	Limits   []string
	AuthDead string
	// LoggedOut is the pane text of a session that is not logged in: the slot
	// can do nothing until a human fixes its account. The pane is BLOCKED.
	LoggedOut string
	// LoggedOutAdvice is the remedy the BLOCKED evidence prints after the
	// matched text: what a human does for this kind's account. Required when
	// LoggedOut is set, so the shared classifier names no kind's env var.
	LoggedOutAdvice string
	// BadModel is the dialog for a tier model the provider refuses; group 1 is
	// the model id. The pane is BLOCKED.
	BadModel string
	// Gutter: the TUI echoes user text under a "┃" gutter and may gutter its own
	// reply, so a sentinel may follow it.
	Gutter bool
}

// PromptAcknowledgement describes the evidence a harness needs after a send.
// Some TUIs can report activity while their prompt still holds no brief.
type PromptAcknowledgement struct {
	RequireEcho bool
	EmptyPrompt string
}

// RequiresPromptEcho applies the known harness's policy. If an older host
// omits its kind, a harness's empty-prompt text still identifies an unsent
// brief without teaching the host any harness names or UI vocabulary.
func RequiresPromptEcho(kind, pane string) bool {
	if kind != "" {
		if h, ok := LookupPane(kind); ok {
			return h.PromptAcknowledgement().RequireEcho
		}
	}
	for _, k := range Kinds() {
		p := ResolvePane(k).PromptAcknowledgement()
		if p.RequireEcho && p.EmptyPrompt != "" && strings.Contains(pane, p.EmptyPrompt) {
			return true
		}
	}
	return false
}

// TierRule is how a kind's round.tiers.<kind> map is read.
type TierRule struct {
	// Required: the tier map must be configured (a kind that has no model of
	// its own to fall back on).
	Required bool
	// Profile: round.profile fills this kind's tier map (Claude only).
	Profile bool
}

// AgentRole is one rota subagent role as a harness renders it.
type AgentRole struct {
	Name, Description, Instructions, Effort string
}

// agentHeaderText is the generated-file notice every adapter writes into its
// role file, in the comment syntax of its own format.
func agentHeaderText(role string) string {
	return AgentMarker + " (rota agents write) from roles." + role + " in .rota/config.json; do not edit"
}

// AgentFile is one file `rota agents write` emits, relative to the project
// root.
type AgentFile struct{ Path, Content string }

// AgentMarker is the phrase every generated agent file's header holds. A file
// without it was written by hand and is left alone.
const AgentMarker = "generated by rota"

// Doctor says what `rota doctor` probes for a kind. The zero value means the
// kind has no check of its own (Claude's are the accounts, hook and statusline
// checks). It carries presence and launch probes only: no version is compared
// (DECISIONS, "No harness version pins").
type Doctor struct {
	// Check names the report line, Binary is looked up on PATH and
	// InstallHint is the fix when it is absent.
	Check, Binary, InstallHint string
	// Title is the kind as prose in a report line ("Codex").
	Title string
	// Runnable runs the binary's own version probe against a home and returns
	// the version it printed for display; ok is false when it cannot run.
	Runnable func(ctx context.Context, p Probe, bin, home string) (version string, ok bool)
	// Home probes one account home: its login and, under herdr, the
	// integration. Nil: the kind has no per-home state.
	Home func(ctx context.Context, p Probe, bin, herdr string, h Home) []Finding
	// LoginFix and IntegrationFix are the commands that cure the findings of
	// Home, run under HomeEnv (`CODEX_HOME=<dir> `) when the home is named.
	LoginFix, IntegrationFix string
	HomeEnv                  string
	// Unguarded: rota's PreToolUse guard hook does not cover the kind's
	// workers.
	Unguarded bool
}

// Account is the per-slot account a launch can carry: a Claude config dir, or
// the home of a kind with its own account model (CODEX_HOME,
// OPENCODE_CONFIG_DIR).
type Account struct{ ConfigDir, Home string }

// ResumeHit is a token of a launch command that reopens an earlier session.
// Noun prefixes it in a message ("the subcommand ").
type ResumeHit struct{ Token, Noun string }

// HostTraits are the facts about a round's terminal host a harness reads, so
// it never names a host. The zero value is a host with none of them.
type HostTraits struct {
	// CodexHost: codex workers can run on the host.
	CodexHost bool
	// OpenCodeHost: opencode workers can run on the host.
	OpenCodeHost bool
	// HerdrIntegration: the host is herdr proper, whose per-agent integrations
	// are installed and probed.
	HerdrIntegration bool
	// CoreIdentity: the host reports natively over an app-associated endpoint
	// and needs per-launch shell-tool identity configuration.
	CoreIdentity bool
}

// PreflightOpts are what a worker harness needs to check a slot before
// anything is marked or killed.
type PreflightOpts struct {
	Slot string
	// Launch is the launch line the slot will run; a harness probes the flags
	// it holds.
	Launch string
	// Host is what the round's terminal host offers a harness.
	Host HostTraits
	// Worktree is the folder the session starts in, which a seeded home must trust.
	Worktree string
	// CommonDir is the git common dir, asked for only by a harness that keeps
	// per-slot state beside it.
	CommonDir func() (string, error)
	// Accounts are the kind's configured homes (the codex or opencode
	// entries of round.accounts); none means the default home. Account is the one
	// the slot ran under last, Load how many other slots of the kind hold each.
	Accounts []HomeAccount
	Account  string
	Load     map[string]int
}

// HomeAccount is one named account home of a kind: a CODEX_HOME of
// a codex entry of round.accounts, an OPENCODE_CONFIG_DIR of an opencode one.
type HomeAccount struct{ Name, Home string }

// Setup is what a passed preflight leaves for the dispatch. A non-empty Home
// means the slot's account is that home and the claude config dir is not its
// business; a codex slot on the default home leaves it empty.
type Setup struct {
	// HerdrCore enables per-launch native shell-tool identity configuration.
	HerdrCore bool
	Home      string
	// Account names the configured Codex account the slot got ("" on the
	// default home); the dispatch records it so the next pick keeps it.
	Account string
	// StateDir is the slot's own state directory (the codex prompt key).
	StateDir string
	// Worktree is the folder the session starts in, trusted on a codex launch line.
	Worktree string
	Version  string
	Warnings []string
}

// Launcher is the adapter capability for launch commands, model policy and readiness checks.
type Launcher interface {
	Kind() string
	// CommandKey is the config key that overrides the launch line.
	CommandKey() string
	// Launch is the launch line for a chosen model ("" keeps the default).
	// A *Refusal of class Usage means the configuration cannot launch.
	Launch(cfg Config, model string) (string, error)
	// NeedsModel reports whether a launch needs a tier model.
	NeedsModel(cfg Config) bool
	// ModelApplies reports whether a chosen model reaches the launch line.
	ModelApplies(cfg Config) bool
	// Resume finds a token of launch that reopens the previous session, which
	// a task dispatch must not do. An error means launch cannot be parsed.
	Resume(launch string) (ResumeHit, error)
	// SoloRefusal is why the harness cannot run as a subagent of a solo
	// round, "" when it can.
	SoloRefusal() string
	// Tiers is how the kind's round.tiers map is read.
	Tiers() TierRule
	// CheckLaunch refuses a launch line the harness cannot run safely.
	CheckLaunch(launch string) error
	// Preflight checks, and prepares, a slot before its old session is killed.
	Preflight(ctx context.Context, p Probe, o PreflightOpts) (Setup, error)
}

// Accounts is the adapter capability for account selection and environment.
type Accounts interface {
	Kind() string
	// WorkAccounts reports whether round.accounts (Anthropic's) rotates the
	// slot's account; a harness with its own account model says no.
	WorkAccounts() bool
	// AccountEnv is the environment that selects the slot's account.
	AccountEnv(a Account) []string
	// AmbientAccount is the account the orchestrator's own environment
	// selects (its CLAUDE_CONFIG_DIR, CODEX_HOME, OPENCODE_CONFIG_DIR). A slot
	// with no account of its own inherits it: a herdr pane starts from the
	// herdr server's environment, not the orchestrator's.
	AmbientAccount(getenv func(string) string) Account
	// Accounts is the kind's configured accounts and the config key they come
	// from (the entries of round.accounts).
	Accounts(cfg Config) AccountList
	// UsageMeter reports whether accounts expose a built-in scheduling usage
	// meter (Claude's). A kind without one is still balanced by round assign:
	// from its optional QuotaReporter facet read as a meter (worker.QuotaMeter)
	// and from the limits the watcher logged.
	UsageMeter() bool
}

// Pane is the adapter capability for terminal input and classification policy.
type Pane interface {
	Kind() string
	// RawPaste reports whether a brief pasted into the kind's pane must keep
	// its line feeds as they are: tmux pastes a CR for each, which the TUI
	// drops and the brief arrives as one line.
	RawPaste() bool
	// PromptAcknowledgement is the evidence required before a host may
	// report that a submitted brief was accepted.
	PromptAcknowledgement() PromptAcknowledgement
	// PaneVocab is what the kind's pane says that no other kind's does. The
	// classifier applies it to that kind's slots only: a worker of another kind
	// that echoes the text (reading this repo's source) must not read as limited.
	PaneVocab() PaneVocab
}

// Prompt is the adapter capability for payload preparation and signing.
type Prompt interface {
	// Prepare is the last edit of the launch line (a hook) and the key that
	// signs the session's payloads; a nil key means payloads go unsigned.
	Prepare(launch string, exe func() (string, error), s Setup) (string, []byte, error)
	// RelayKey loads the key of a running session, nil when it signs nothing.
	RelayKey(commonDir func() (string, error), slot string) ([]byte, error)
	// Sign ends payload with its signature; a nil key returns it unchanged.
	Sign(key []byte, payload string) string
}

// AgentWriter is the adapter capability for generated subagent files and their configuration.
type AgentWriter interface {
	// Configured is whether the project uses the kind at all.
	Configured(cfg Config) bool
	// AgentFiles are the files `rota agents write` emits for a role: none for
	// a kind without a subagent format. model is "" when the kind has no tier
	// map. An error is a role the kind cannot express.
	AgentFiles(r AgentRole, model string) ([]AgentFile, error)
}

// Reviewer is the adapter capability for cross-harness review availability.
type Reviewer interface {
	// CrossReviewer reports whether the kind can run the one-shot read-only
	// cross-harness review of another kind's PR (#1612).
	CrossReviewer() bool
}

// Diagnoser is the adapter capability for readiness diagnostics.
type Diagnoser interface {
	// Doctor is what `rota doctor` probes for the kind.
	Doctor() Doctor
}

// adapter composes capabilities only inside the registry. Consumers receive
// a concern interface through Lookup/Resolve helpers below.
type adapter interface {
	Launcher
	Accounts
	Pane
	Prompt
	AgentWriter
	Reviewer
	Diagnoser
}

// LookupLauncher selects the Launcher capability; an empty kind is Default.
func LookupLauncher(kind string) (Launcher, bool) {
	h, ok := lookup(kind)
	return h, ok
}

// ResolveLauncher falls back to Default for an unknown recorded kind.
func ResolveLauncher(kind string) Launcher { return resolve(kind) }

// LookupAccounts selects the Accounts capability; an empty kind is Default.
func LookupAccounts(kind string) (Accounts, bool) {
	h, ok := lookup(kind)
	return h, ok
}

// ResolveAccounts falls back to Default for an unknown recorded kind.
func ResolveAccounts(kind string) Accounts { return resolve(kind) }

// AccountsFor is the account list of a kind read from the raw config, with a
// leading ~ of each entry's Dir expanded against home. It owns the chain every
// reader needs: resolve the kind's Accounts, read them through ConfigFor with
// that same kind, then expand through In. A caller that only needs capability
// bits (UsageMeter, WorkAccounts) still uses ResolveAccounts.
// An empty home leaves a ~ in an entry's Dir as written: a caller passing ""
// must read only Name, Key or the entry count, never Dir.
func AccountsFor(raw any, kind, home string) AccountList {
	return ResolveAccounts(kind).Accounts(ConfigFor(raw, kind)).In(home)
}

// OrchestratorAccounts is the Accounts capability of the default orchestrator
// harness: the owner of the config-dir variable the orchestrator and its
// keepalive supervisor read and set, so neither names it.
func OrchestratorAccounts() Accounts { return resolve(DefaultOrchestrator) }

// LookupPane selects the Pane capability; an empty kind is Default.
func LookupPane(kind string) (Pane, bool) {
	h, ok := lookup(kind)
	return h, ok
}

// ResolvePane falls back to Default for an unknown recorded kind.
func ResolvePane(kind string) Pane { return resolve(kind) }

// LookupPrompt selects the Prompt capability; an empty kind is Default.
func LookupPrompt(kind string) (Prompt, bool) {
	h, ok := lookup(kind)
	return h, ok
}

// ResolvePrompt falls back to Default for an unknown recorded kind.
func ResolvePrompt(kind string) Prompt { return resolve(kind) }

// LookupAgentWriter selects the AgentWriter capability; an empty kind is Default.
func LookupAgentWriter(kind string) (AgentWriter, bool) {
	h, ok := lookup(kind)
	return h, ok
}

// ResolveAgentWriter falls back to Default for an unknown recorded kind.
func ResolveAgentWriter(kind string) AgentWriter { return resolve(kind) }

// ResolveReviewer falls back to Default for an unknown recorded kind.
func ResolveReviewer(kind string) Reviewer { return resolve(kind) }

// ResolveDiagnoser falls back to Default for an unknown recorded kind.
func ResolveDiagnoser(kind string) Diagnoser { return resolve(kind) }

// Orchestrator is one agent the orchestrator can run in.
type Orchestrator interface {
	Name() string
	// WorkAccounts reports whether round.accounts (Anthropic's) names the
	// account the agent starts under.
	WorkAccounts() bool
	// Command is the argv that starts the agent, without its first prompt.
	Command(cfg Config) ([]string, error)
	// Prompt starts the orchestrate skill in the harness's own invocation
	// syntax: Claude Code takes a slash command, Codex a `$skill` mention.
	Prompt() string
}

// sharedLimitPhrases are the usage-limit messages of the harnesses that have
// no wording of their own. The worker poll and the usage-limit watcher match
// the same list, so there is one source.
var sharedLimitPhrases = []string{
	`reached your usage limit`,
	`usage limit reached`,
	`You'?ve hit your (?:usage )?limit`,
	`limit (?:will )?reset[s]? at`,
}

// SharedLimitPhrases returns the common usage-limit messages. Kind-specific
// wording lives in PaneVocab.Limits and is applied only to that kind's slots.
func SharedLimitPhrases() []string { return append([]string(nil), sharedLimitPhrases...) }

// AllPaneLimits is the union of every kind's PaneVocab.Limits, without repeats:
// a prefilter for a pane watcher that cannot know a pane's kind.
func AllPaneLimits() []string {
	var out []string
	seen := map[string]bool{}
	for _, k := range kinds {
		for _, p := range ResolvePane(k).PaneVocab().Limits {
			if !seen[p] {
				seen[p] = true
				out = append(out, p)
			}
		}
	}
	return out
}

// Orchestrators is the launch table, in the order the error message lists it.
func Orchestrators() []Orchestrator {
	return []Orchestrator{claude{}, codex{}, hermes{}, opencode{}}
}

// Core support requires native reporting and harness-specific composer guards.
// Other harnesses remain unsupported until verified; legacy integration is not a substitute.
func coreUnsupported(kind string) error {
	r := refuse(Unavailable, "%s workers on herdr-core have no verified native status/composer support; use Codex or Claude on herdr-core or select a supported legacy host", kind)
	r.Hint = "configure Codex or Claude workers for herdr-core, or change round.dispatch to a supported host"
	return r
}
