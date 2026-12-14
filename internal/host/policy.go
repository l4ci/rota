package host

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os/exec"
	"strings"
	"sync/atomic"
	"time"

	"github.com/l4ci/rota/internal/harness"
	"github.com/l4ci/rota/internal/proc"
)

// This file is where a host kind's policy lives: facts callers used to infer
// by comparing a Kind. A caller asks CapabilitiesForKind(k) (or a host's
// Capabilities()) and reads a field.
//
// New-host registration checklist, in addition to the adapter and its tests:
//   - host.go: Kind constant and KindOf.
//   - policy.go: one kindSpecs entry (binary, pane env, pickup policy, build,
//     policy overlay). Everything below reads it; no other switch on Kind.
//   - launch preference: the autoLaunch and inPaneNeedsBinary fields. A kind
//     with autoLaunch is picked outside any pane, in table order; ResolveLaunch
//     walks the table and holds no per-kind case.
//   - setup suggestion: internal/cli/setup_signals.go and
//     TestSetupDispatchSuggestions in internal/cli/setup_signals_test.go. Decide
//     explicitly whether to suggest the kind and add its input/evidence cases.
//     Setup has its own preference: Core markers, then herdr on PATH, then tmux
//     on PATH inside a session; Orca is not suggested. Do not substitute Resolve
//     or ResolveLaunch: their session and installation requirements differ.
//   - panes.go: CurrentPaneAny, if the host supports detection without a kind.
//   - internal/config/keys.go: round.dispatch choices; internal/config/schema.go:
//     setup help for that choice. Regenerate the config reference and update
//     the public configuration docs when adding the choice.
//   - internal/hostenv/hostenv.go: session environment prefixes; regenerate
//     test/lib/host-env-prefixes via internal/hostenv/gen when adding a prefix.

// kindSpec is one pane host kind's descriptor: the facts that used to be a
// switch on Kind in host.go, policy.go, pickup.go and resolve.go.
type kindSpec struct {
	kind    Kind
	binary  string // executable; "" when the kind has none
	paneEnv string // env var naming the pane a process runs in; "" for none
	pickup  pickupPolicy
	// autoLaunch: a launcher with no pane and no explicit round.dispatch starts
	// a session of this kind when its binary is installed. The first such kind
	// in table order wins, and it is also checked first for a launcher already
	// in one of its panes.
	autoLaunch bool
	// inPaneNeedsBinary: being in this kind's pane only counts when its binary
	// is on PATH.
	inPaneNeedsBinary bool
	// runtimeBound: the kind is a connected runtime named by terminal markers,
	// not an installed binary; a launch that finds its markers or names it must
	// have the whole runtime (the herdr-core context rule).
	runtimeBound bool
	// build returns the adapter. It never reads d's defaults; New fills them.
	build func(d Deps) Host
	// policy overlays the kind's fields that no optional interface carries.
	policy func(c Capabilities) Capabilities
}

// kindSpecs are the pane kinds in resolution order. It is built in init, not
// a var literal: Diagnose calls New, which reads this table, and a literal
// would make that an initialization cycle. Solo is not here: it has no
// adapter, and KindOf accepts it on its own.
var kindSpecs []kindSpec

// PaneKinds are the host kinds that have panes, in resolution order.
var PaneKinds []Kind

func init() {
	kindSpecs = []kindSpec{
		{
			kind:              Herdr,
			binary:            "herdr",
			paneEnv:           envHerdrPane,
			pickup:            pickupPolicy{attempts: 3, probeFirst: true, probeTimeout: 10 * time.Second},
			autoLaunch:        true,
			inPaneNeedsBinary: true,
			build:             func(d Deps) Host { return &herdr{d: d, noted: new(atomic.Bool)} },
			policy: func(c Capabilities) Capabilities {
				c.InSessionRule = &InSessionRule{Pane: "herdr pane", Env: envHerdrEnv + "=1"}
				c.LaunchKindBound = true
				c.NoNominalHandle = true
				c.Harness = harness.HostTraits{CodexHost: true, OpenCodeHost: true, HerdrIntegration: true}
				c.Server = ServerProc{Comm: Herdr.Binary()}
				c.Attach = func(session, _, _, _ string) []string {
					return []string{Herdr.Binary(), "session", "attach", session}
				}
				c.Diagnose = diagnoseHerdr
				return c
			},
		},
		{
			kind:         HerdrCore,
			paneEnv:      envCoreTerm,
			runtimeBound: true,
			build:        func(d Deps) Host { return &coreHost{d: d} },
			policy: func(c Capabilities) Capabilities {
				c.NoNominalHandle = true
				c.InPlace = true
				c.RuntimeScopedHandles = true
				c.TreeKillClose = true
				c.Harness = harness.HostTraits{CodexHost: true, CoreIdentity: true}
				c.Diagnose = diagnoseCore
				return c
			},
		},
		{
			kind:       Tmux,
			binary:     "tmux",
			paneEnv:    envTmuxPane,
			pickup:     pickupPolicy{attempts: 4, beforeNudge: time.Second, beforeProbe: 2 * time.Second},
			autoLaunch: true,
			build:      func(d Deps) Host { return &tmux{d: d} },
			policy: func(c Capabilities) Capabilities {
				c.Harness = harness.HostTraits{OpenCodeHost: true}
				c.Server = ServerProc{Comm: Tmux.Binary(), Renames: true}
				// -A attaches when the session exists; its command is then ignored.
				// The shell after the command keeps a failure message on screen.
				c.Attach = func(session, cwd, label, line string) []string {
					return []string{Tmux.Binary(), "new-session", "-A", "-s", session, "-c", cwd, "-n", label, line + `; exec "${SHELL:-sh}"`}
				}
				c.Diagnose = diagnoseTmux
				return c
			},
		},
		{
			kind:    Orca,
			binary:  "orca",
			paneEnv: envOrcaPane,
			// Orca only polls: no beforeNudge, no probe-first.
			pickup: pickupPolicy{attempts: 4, beforeProbe: time.Second},
			build:  func(d Deps) Host { return &orca{d: d} },
			policy: func(c Capabilities) Capabilities {
				// An Orca runtime restart orphans handles whose processes survive,
				// and its terminals own agents that can outlive the handle.
				c.RuntimeScopedHandles = true
				c.TreeKillClose = true
				c.NoNominalHandle = true
				c.Harness = harness.HostTraits{CodexHost: true}
				c.Diagnose = diagnoseOrca
				return c
			},
		},
	}
	PaneKinds = make([]Kind, 0, len(kindSpecs))
	for _, s := range kindSpecs {
		PaneKinds = append(PaneKinds, s.kind)
	}
}

// specOf is the descriptor for a pane kind; false for Solo and unknown kinds.
func specOf(k Kind) (kindSpec, bool) {
	for _, s := range kindSpecs {
		if s.kind == k {
			return s, true
		}
	}
	return kindSpec{}, false
}

// InSessionRule is a host that only works from inside one of its own panes.
type InSessionRule struct {
	// Pane names the pane in a refusal ("herdr pane").
	Pane string
	// Env is the marker the host injects into every pane ("HERDR_ENV=1").
	Env string
}

// ServerProc names a host's server process, for the round lease: every pane
// shares that ancestor, so it can never be the holder (#205).
type ServerProc struct {
	// Comm is the process name.
	Comm string
	// Renames: the server and its clients rename themselves "<Comm>: <role>".
	Renames bool
}

// Match reports whether comm is this server process.
func (s ServerProc) Match(comm string) bool {
	return s.Comm != "" && (comm == s.Comm || (s.Renames && strings.HasPrefix(comm, s.Comm+":")))
}

// ServerComm reports whether comm is a terminal host's server process
// (Capabilities.Server of any pane kind). Every pane on it shares that
// ancestor, so it is never a round lease holder (#205), and a process under
// it has a live parent, never an orphan (#5462).
func ServerComm(comm string) bool {
	for _, k := range PaneKinds {
		if CapabilitiesForKind(k).Server.Match(comm) {
			return true
		}
	}
	return false
}

// Probe is what a host's Diagnose may touch; the caller fills every field.
type Probe struct {
	Getenv func(string) string
	Look   func(name string) (string, bool)
	Exec   proc.Runner
	Dial   func(ctx context.Context, path string) (net.Conn, error)
}

// HealthStatus is the outcome of a host's Diagnose.
type HealthStatus int

// The outcomes of a host check.
const (
	HealthOK HealthStatus = iota
	HealthWarn
	HealthFail
)

// Health is what a host's Diagnose found.
type Health struct {
	Status HealthStatus
	Detail string
	Hint   string
}

// SessionAttach builds the command that starts (or attaches to) a named
// session of the host running line in cwd. argv[0] is the binary.
type SessionAttach func(session, cwd, label, line string) []string

// The env var each host injects to name the pane a process runs in. This is
// the one place those names live; adapters and CurrentPane read them here.
const (
	envHerdrPane  = "HERDR_PANE_ID"
	envTmuxPane   = "TMUX_PANE"
	envOrcaPane   = "ORCA_TERMINAL_HANDLE"
	envCoreTerm   = "HC_TERMINAL_ID"
	envCoreSocket = "HC_TERMINAL_SOCKET"
	// envHerdrWorkspace names the herdr workspace; envHerdrEnv is the marker
	// herdr injects (value "1") into every pane it manages.
	envHerdrWorkspace = "HERDR_WORKSPACE_ID"
	envHerdrEnv       = "HERDR_ENV"
)

// knownKind: k is a pane kind or Solo, the one kind with no row.
func knownKind(k Kind) bool {
	_, ok := specOf(k)
	return ok || k == Solo
}

// paneEnv is the env var naming the current pane under k, "" for Solo and
// unknown kinds (no pane to name).
func paneEnv(k Kind) string {
	if s, ok := specOf(k); ok {
		return s.paneEnv
	}
	return ""
}

// kindPolicy overlays k's policy on c: the fields no optional interface
// carries. Solo and unknown kinds have none.
func kindPolicy(k Kind, c Capabilities) Capabilities {
	if s, ok := specOf(k); ok {
		return s.policy(c)
	}
	return c
}

func diagnoseCore(p Probe) Health {
	const hint = "open the associated Herdr App project terminal and check " + envCoreTerm + " and " + envCoreSocket
	get := p.Getenv
	if get == nil {
		get = func(string) string { return "" }
	}
	if get(envCoreTerm) == "" || get(envCoreSocket) == "" {
		return Health{HealthFail, "Herdr Core terminal identity/endpoint is missing", hint}
	}
	h := New(HerdrCore, Deps{Getenv: get, Dial: p.Dial})
	if err := h.Require(); err != nil {
		return Health{HealthFail, err.Error(), hint}
	}
	detail := "Herdr Core associated endpoint verified"
	if identity := h.Capabilities().CoreIdentity; identity != nil {
		id, version := identity.CoreIdentity()
		detail += "; id=" + id
		if version != "" {
			detail += "; version=" + version
		}
	}
	return Health{Status: HealthOK, Detail: detail}
}

func diagnoseHerdr(p Probe) Health {
	want := supportedHerdr + ".x"
	bin, ok := p.Look(Herdr.Binary())
	if !ok {
		return Health{HealthFail, "herdr not found on PATH", "install herdr " + want + " (https://herdr.dev)"}
	}
	r, err := p.Exec(context.Background(), proc.Cmd{Name: bin, Args: []string{"--version"}})
	out := strings.TrimSpace(r.Stdout + " " + r.Stderr)
	v, verr := herdrVersion(out)
	if err != nil || r.ExitCode != 0 || v == "" {
		return Health{HealthFail, "herdr version unreadable", "reinstall herdr " + want + " (https://herdr.dev)"}
	}
	if verr != nil {
		return Health{HealthFail, fmt.Sprintf("herdr %s, need %s", v, want), "install herdr " + want + " (https://herdr.dev)"}
	}
	return Health{Status: HealthOK, Detail: "herdr " + v}
}

func diagnoseTmux(p Probe) Health {
	if _, ok := p.Look(Tmux.Binary()); !ok {
		return Health{HealthFail, "tmux not found on PATH", "install tmux"}
	}
	return Health{Status: HealthOK, Detail: "tmux on PATH"}
}

func diagnoseOrca(p Probe) Health {
	var statusJSON string
	h := New(Orca, Deps{
		LookPath: func(name string) (string, error) {
			bin, ok := p.Look(name)
			if !ok {
				return "", exec.ErrNotFound
			}
			return bin, nil
		},
		Run: func(ctx context.Context, c proc.Cmd) (Result, error) {
			bin, ok := p.Look(c.Name)
			if !ok {
				return Result{}, exec.ErrNotFound
			}
			c.Name = bin
			r, err := p.Exec(ctx, c)
			statusJSON = r.Stdout
			return r, err
		},
	})
	if err := h.Require(); err != nil {
		return Health{HealthFail, err.Error(), "put orca on PATH and open the Orca app"}
	}
	var status struct {
		AutoRename bool `json:"autoRenameBranchFromWork"`
		Settings   struct {
			AutoRename bool `json:"autoRenameBranchFromWork"`
		} `json:"settings"`
	}
	// The setting is optional status evidence, not a documented settings API.
	// Dispatch checks the saved branch after pickup even when it is absent.
	if json.Unmarshal([]byte(statusJSON), &status) == nil && (status.AutoRename || status.Settings.AutoRename) {
		return Health{HealthWarn, "orca app running; autoRenameBranchFromWork is enabled", "disable autoRenameBranchFromWork before dispatching rota slots"}
	}
	return Health{Status: HealthOK, Detail: "orca on PATH; app running"}
}
