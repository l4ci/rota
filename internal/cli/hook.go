package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"github.com/l4ci/rota/internal/keepstate"
	"io"
	"strings"
	"time"

	"github.com/l4ci/rota/internal/backlog"
	"github.com/l4ci/rota/internal/bugreport"
	"github.com/l4ci/rota/internal/config"
	"github.com/l4ci/rota/internal/hook"
	"github.com/l4ci/rota/internal/knowledge"
	"github.com/l4ci/rota/internal/ledger"
	"github.com/l4ci/rota/internal/proc"
	"github.com/l4ci/rota/internal/repos"
	"github.com/l4ci/rota/internal/roundhook"
	"github.com/l4ci/rota/internal/roundlease"
	"github.com/l4ci/rota/internal/roundwatch"
)

// D1 (#65): `rota statusline dump` and the `rota hook` verbs. The logic is
// internal/hook; this file is the process side: stdin, the environment, the
// lease and the settings files.

func statuslineCommands() *Command {
	return &Command{Name: "statusline", Summary: "statusline command that records session state for the orchestrator hooks", Subs: []*Command{
		{Name: "dump", Fence: fenceAllowed, Summary: "record the session state from stdin, then run --then with the same input", Verb: statuslineDump},
	}}
}

func hookCommands() *Command {
	return &Command{Name: "hook", Summary: "Claude Code hooks that hand the orchestrator off before its context runs out", Subs: []*Command{
		{Name: "pre-push", Fence: fenceAllowed, Summary: "git pre-push hook: enforce worker ref policy then run the project hook", Verb: noFlags(hookPrePush)},
		{Name: "stop", Fence: fenceAllowed, Summary: "Stop hook: block above the context threshold until a handoff is written, or while workers run with no watch armed", Verb: noFlags(hookVerb(hookStop))},
		{Name: "prompt", Fence: fenceAllowed, Summary: "UserPromptSubmit hook: one-line round digest and a missing-watch reminder", Verb: noFlags(hookVerb(hookPrompt))},
		{Name: "guard", Fence: fenceAllowed, Summary: "PreToolUse hook: recall path-scoped context before Edit/Write; deny destructive git for workers", Verb: noFlags(hookVerb(hookGuard))},
		{Name: "session-start", Fence: fenceAllowed, Summary: "SessionStart hook: inject and consume the handoff", Verb: noFlags(hookVerb(hookSessionStart))},
		{Name: "install", Fence: fenceAllowed, Summary: "merge the hooks and the statusline into a Claude Code settings file", Verb: hookInstall},
		{Name: "uninstall", Fence: fenceAllowed, Summary: "remove what install wrote and restore a wrapped statusline", Verb: hookUninstall},
	}}
}

// hookVerb keeps protocol stdout free of CLI envelopes and passes on a panic.
// Debug diagnostics go to stderr so a hook malfunction never blocks a build.
func hookVerb(run RunFunc) RunFunc {
	return func(c *Ctx, args []string) (res Result, err error) {
		c.JSON = false
		debug := false
		defer func() {
			if r := recover(); r != nil {
				res, err = Result{}, nil
				if debug {
					fmt.Fprintf(c.Stderr, "rota hook: panic: %v\n", r)
				}
			}
		}()
		debug = c.deps().Getenv("ROTA_HOOK_DEBUG") != ""
		return run(c, args)
	}
}

const maxHookInput = 8 << 20

func readInput(c *Ctx) []byte {
	b, _ := io.ReadAll(io.LimitReader(c.Stdin, maxHookInput))
	return b
}

func statuslineDump(fs *flag.FlagSet) RunFunc {
	then := fs.String("then", "", "shell command to run with the same input (the statusline being wrapped)")
	return func(c *Ctx, args []string) (Result, error) {
		if c.JSON {
			c.JSON = false // stdout belongs to the wrapped command: no envelope, not even for this error
			return Result{}, Usage("statusline dump does not take --json: stdout belongs to the wrapped command")
		}
		debug := c.deps().Getenv("ROTA_STATUSLINE_DEBUG") != ""
		input := readInput(c)
		if err := dumpState(c, input, c.deps().Now()); err != nil && debug {
			fmt.Fprintf(c.Stderr, "rota statusline dump: %v\n", err)
		}
		if *then != "" {
			// Inherited stdio and no timeout on purpose: the statusline runs on
			// every redraw, so proc must not buffer its output or wait out a
			// background job the wrapped script left behind.
			r, err := c.deps().Proc(c.Context(), proc.Cmd{
				Name: "sh", Args: []string{"-c", *then}, Timeout: proc.NoTimeout,
				Stdio: &proc.Stdio{In: bytes.NewReader(input), Out: c.Stdout, Err: c.Stderr},
			})
			if err == nil && r.ExitCode != 0 {
				err = fmt.Errorf("exit status %d", r.ExitCode)
			}
			if err != nil && debug {
				fmt.Fprintf(c.Stderr, "rota statusline dump: --then: %v\n", err)
			}
		}
		return Result{}, nil
	}
}

func dumpState(c *Ctx, input []byte, now time.Time) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("panic: %v", r)
		}
	}()
	p, err := hook.ParsePayload(input)
	if err != nil {
		return err
	}
	cwd := p.Cwd
	if cwd == "" {
		cwd, _ = c.deps().Getwd()
	}
	cd, err := c.CommonDir(cwd)
	if err != nil {
		return err
	}
	noteSlotSession(c, cd, p, now)
	return hook.Dump(cd, p, now)
}

// noteSlotSession records the session a worker's harness reports, so the
// round ledger can name it when the issue ends. Only a slot's own session
// (ROTA_SLOT set) is recorded; a failure is silent, the hook never blocks.
func noteSlotSession(c *Ctx, commonDir string, p hook.Payload, now time.Time) {
	slot := c.WorkerSlot()
	if slot == "" || p.SessionID == "" {
		return
	}
	_ = ledger.RecordSession(commonDir, ledger.Session{Slot: slot, ID: p.SessionID, Transcript: p.TranscriptPath, UpdatedAt: now})
}

// hookPrint is a hook's stdout: one JSON line, no HTML escaping.
func hookPrint(v any) Result {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if enc.Encode(v) != nil {
		return Result{}
	}
	return Result{Text: strings.TrimSuffix(b.String(), "\n")}
}

// hookSpecificOutput is a hook's additionalContext reply for one hook event.
func hookSpecificOutput(event, context string) Result {
	return hookPrint(map[string]any{"hookSpecificOutput": map[string]any{
		"hookEventName":     event,
		"additionalContext": context,
	}})
}

// hookContext is one hook call's resolved session project and identity.
type hookContext struct {
	payload   hook.Payload
	cwd       string
	slot      string
	commonDir string
	who       hookWho
	root      string
	cfg       any
	handoff   string // absolute path
	now       func() time.Time
	lease     roundlease.Env
}

// hookSetup returns false for every reason the hook should pass silently.
// needLeaseFree additionally accepts a session with no live lease (the
// SessionStart fallback), using the project root found from its cwd.
func hookSetup(c *Ctx, needLeaseFree bool) (hc hookContext, ok bool) {
	return hookSetupFor(c, needLeaseFree, false)
}

// hookSetupFor is hookSetup; anySession additionally accepts a session that is
// not the orchestrator (the context guard), using the project root found from
// its cwd. The caller tells the two apart by hc.who.Orchestrator.
func hookSetupFor(c *Ctx, needLeaseFree, anySession bool) (hc hookContext, ok bool) {
	hc, ok = hookReadContext(c)
	if !ok || hc.commonDir == "" || hc.root == "" {
		return hc, false
	}
	if !hc.who.Orchestrator && !anySession && !(needLeaseFree && hc.who.LeaseFree) {
		return hc, false
	}
	switch {
	case hc.who.Orchestrator || !anySession:
		hc.handoff = hook.ResolveHandoff(orchestratorFacts(c.deps(), hc.root, hc.cfg))
	case config.ContextGuard(hc.cfg) == hook.GuardAuto || config.ContextGuard(hc.cfg) == hook.GuardWarn:
		// A work session pauses to .rota/handoff/<its branch>[@<repo>].md, where
		// /rota-pause writes it; both guard modes ask only when it resolves.
		hc.handoff = hook.ResolveHandoff(workSessionFacts(c.deps(), hc.root, hc.cwd))
	}
	return hc, true
}

// hookReadContext is shared by the handoff hooks and the tool guard. Missing
// project or git state stays in the value: Bash must still guard a worker's
// commands outside an initialized project. Only unreadable payloads fail.
func hookReadContext(c *Ctx) (hc hookContext, ok bool) {
	var err error
	if hc.payload, err = hook.ParsePayload(readInput(c)); err != nil {
		return hc, false
	}
	hc.cwd = hc.payload.Cwd
	if hc.cwd == "" {
		hc.cwd, _ = c.deps().Getwd()
	}
	hc.slot = c.WorkerSlot()
	hc.commonDir, _ = c.CommonDir(hc.cwd)
	hc.now = c.deps().Now
	hc.lease = c.deps().LeaseEnv()
	if hc.commonDir != "" {
		hc.who = hookIdentify(hc.lease, c.deps().HolderPID(), c.deps().Getenv, hc.commonDir)
	}
	if hc.who.Orchestrator {
		hc.root = hc.who.Lease.Root
	} else {
		hc.root, _ = findRoot(hc.cwd, false)
	}
	if hc.root != "" {
		hc.cfg = c.deps().Config(hc.root)
	}
	return hc, true
}

// hookGuardBases resolves the branches the guard protects besides main and
// master from this payload's snapshot: the slot's protected bases (the list the
// pre-push hook reads) and the project base. The registry may sit in the main
// checkout when the session runs in a worker worktree. It costs git runs, so
// the guard calls it only when a line needs it.
func hookGuardBases(c *Ctx, hc hookContext) []string {
	var bases []string
	if hc.slot != "" {
		if _, s, _ := findSlot(c, hc.root, hc.commonDir, hc.slot); s != nil {
			bases = s.ProtectedBases()
		}
	}
	if b := hookBase(c.deps(), hc.cwd, hc.cfg); b != "" {
		bases = append(bases, b)
	}
	return bases
}

// workSessionFacts reads the branch checked out in cwd ("" on a detached HEAD)
// and the registered sub-repo that holds cwd.
func workSessionFacts(d *Deps, root, cwd string) hook.HandoffFacts {
	branch, _ := d.Repo(cwd).CurrentBranch(context.Background())
	repo := backlog.CwdSubRepo(d.Git, cwd, repos.Load(root))
	return hook.HandoffFacts{Role: hook.RoleWorkSession, Root: root, Branch: branch, Repo: repo}
}

// noHandoffBaseMsg says why the orchestrator handoff resolved no path: the named key when
// git.baseBranch is set but missing, else the shared candidate list.
func noHandoffBaseMsg(cfg any) string {
	if configured := baseBranchOf(cfg); configured != "" {
		return fmt.Sprintf("git.baseBranch %q does not resolve to a branch", configured)
	}
	return noBaseMsg
}

// orchestratorFacts reads the base the orchestrator's handoff is filed under;
// Base is "" when none resolves.
func orchestratorFacts(d *Deps, root string, cfg any) hook.HandoffFacts {
	return hook.HandoffFacts{Role: hook.RoleOrchestrator, Root: root, Base: hookBase(d, root, cfg)}
}

func hookBase(d *Deps, dir string, cfg any) string {
	base, ok, _ := d.Repo(dir).Base(context.Background(), baseBranchOf(cfg))
	if !ok {
		return ""
	}
	return base
}

func hookStop(c *Ctx, args []string) (Result, error) {
	hc, ok := hookSetupFor(c, false, true)
	if !ok {
		return Result{}, nil
	}
	sid := hc.payload.SessionID
	active, _ := hc.payload.Fields["stop_hook_active"].(bool)
	if !hc.who.Orchestrator {
		if d, ok := guardStop(hc, sid); ok && d.Block {
			return hookPrint(hook.StopOutput(d.Reason)), nil
		}
		if !active {
			if msg := bugreportStopOffer(c, hc.root, sid); msg != "" {
				return hookPrint(map[string]string{"systemMessage": msg}), nil
			}
		}
		return Result{}, nil
	}
	home, _ := c.deps().UserHomeDir()
	autoCompact := hook.AutoCompactOn(c.deps().Getenv, settingsPaths(hc.root, home, c.deps().Getenv))
	if d, ok := stopHandoff(hc, sid, active, autoCompact); ok && d.Block {
		return hookPrint(hook.StopOutput(d.Reason)), nil
	}
	// A second stop in the same turn passes, so a refused watch cannot loop.
	if !active {
		if reason, block := roundhook.StopBlock(workerEnvCtx(c, c.Context()), hc.lease, hc.root, hc.commonDir); block {
			return hookPrint(hook.StopOutput(reason)), nil
		}
	}
	return Result{}, nil
}

// stopHandoff applies the orchestrator's context/usage handoff rule.
func stopHandoff(hc hookContext, sid string, active, autoCompact bool) (hook.SessionDecision, bool) {
	set, err := hook.LoadSettings(hc.cfg)
	if err != nil {
		return hook.SessionDecision{}, false // fail open for handoff only
	}
	in := hook.StopIn{StopHookActive: active, AutoCompact: autoCompact}
	if set.SwitchOnUsage {
		// Policy: an unreadable keepalive.json leaves Supervised false, so the
		// hook skips the usage handoff only (fail open, as for settings above).
		in.Supervised, in.HoldUntil, _ = keepstate.SupervisedHold(hc.lease, hc.commonDir, hc.now())
	}
	return hook.ApplySession(hook.SessionIn{Action: hook.StopHandoff, CommonDir: hc.commonDir, SessionID: sid,
		Settings: set, HandoffPath: hc.handoff, Stop: in, Now: hc.now})
}

// guardStop applies the auto context guard to a non-orchestrator session.
func guardStop(hc hookContext, sid string) (hook.SessionDecision, bool) {
	if config.ContextGuard(hc.cfg) != hook.GuardAuto {
		return hook.SessionDecision{}, false
	}
	set, err := hook.LoadContextSettings(hc.cfg)
	if err != nil {
		return hook.SessionDecision{}, false
	}
	return hook.ApplySession(hook.SessionIn{Action: hook.GuardStop, CommonDir: hc.commonDir, SessionID: sid,
		Settings: set, HandoffPath: hc.handoff, Now: hc.now})
}

// guardPrompt applies the warn context guard to a non-orchestrator session.
func guardPrompt(hc hookContext, sid string) string {
	if config.ContextGuard(hc.cfg) != hook.GuardWarn {
		return ""
	}
	set, err := hook.LoadContextSettings(hc.cfg)
	if err != nil {
		return ""
	}
	d, _ := hook.ApplySession(hook.SessionIn{Action: hook.GuardPrompt, CommonDir: hc.commonDir, SessionID: sid,
		Settings: set, HandoffPath: hc.handoff, Now: hc.now})
	return d.Line
}

// hookPrompt is the UserPromptSubmit hook: a one-line round digest on every
// maintainer message, so an answer always comes with the slot state and, when
// a watch is needed, a reminder that none is armed. Any other session gets only the context
// guard line (work.contextGuard=warn); the orchestrator is silent when nothing
// is active.
func hookPrompt(c *Ctx, args []string) (Result, error) {
	hc, ok := hookSetupFor(c, false, true)
	if !ok {
		return Result{}, nil
	}
	if !hc.who.Orchestrator {
		sid := hc.payload.SessionID
		line := guardPrompt(hc, sid)
		if line == "" {
			return Result{}, nil
		}
		return hookSpecificOutput("UserPromptSubmit", line), nil
	}
	digest, speak := roundhook.Prompt(workerEnvCtx(c, c.Context()), hc.lease, roundhook.PromptIn{
		Root: hc.root, CommonDir: hc.commonDir, Round: hc.who.Lease.Round,
		DefaultHeartbeat: roundwatch.DefaultHeartbeat,
		WaitLine: func(interval time.Duration) string {
			return roundwatch.MaintainerSnapshotLine(hc.commonDir, c.deps().Now(), interval)
		},
	})
	if !speak {
		return Result{}, nil
	}
	return hookSpecificOutput("UserPromptSubmit", digest), nil
}

func hookSessionStart(c *Ctx, args []string) (Result, error) {
	hc, ok := hookSetup(c, true)
	if !ok {
		return Result{}, nil
	}
	source := hc.payload.String("source")
	note, err := hook.ReadNote(hc.handoff)
	if err != nil || !note.Exists {
		return Result{}, nil
	}
	maxAge := time.Duration(config.HandoffMaxAgeSeconds) * time.Second
	if !hook.ShouldInject(source, hc.who.Orchestrator, hc.who.LeaseFree, note, maxAge, hc.now()) {
		return Result{}, nil
	}
	body, err := note.Consume()
	if err != nil {
		return Result{}, nil
	}
	return hookSpecificOutput("SessionStart", hook.InjectPrefix+"\n\n"+body), nil
}

// hookGuard recalls path-scoped context before Edit/Write for any session.
// For Bash it exits 2 when a worker runs a command its contract forbids (#702).
// Unreadable payloads pass silently.
func hookGuard(c *Ctx, args []string) (Result, error) {
	hc, ok := hookReadContext(c)
	if !ok {
		return Result{}, nil
	}
	return hookGuardFor(c, hc)
}

// hookGuardFor consumes the setup snapshot without re-reading cwd or identity.
func hookGuardFor(c *Ctx, hc hookContext) (Result, error) {
	st := knowledge.Store{Root: hc.root, Repos: repos.Paths(hc.root), Git: c.deps().Git, Config: func(root string) any {
		if root == hc.root {
			return hc.cfg
		}
		return c.deps().Config(root)
	}}
	gitOut := func(dir string, a ...string) (string, error) {
		r, err := c.deps().Git(c.Context(), dir, a...)
		if err != nil {
			return "", err
		}
		if r.ExitCode != 0 {
			return "", fmt.Errorf("git %s: exit %d", strings.Join(a, " "), r.ExitCode)
		}
		return strings.TrimSpace(r.Stdout), nil
	}
	d := hook.DecidePreTool(hook.PreToolRequest{
		Payload:    hc.payload,
		DefaultCwd: hc.cwd,
		CanRecall:  hc.root != "" && hc.commonDir != "",
		Recall: hook.RecallRequest{
			Entries:   st.PathEntries,
			CommonDir: func() (string, error) { return hc.commonDir, nil },
			Now:       hc.now,
		},
		GuardWorker: hc.slot != "",
		// An unresolved base ("") leaves only main/master guarded: the guard
		// never blocks on its own malfunction.
		Guard: hook.GuardRequest{
			Slot: hc.slot, Git: gitOut,
			Bases: func() []string { return hookGuardBases(c, hc) },
		},
	})
	if d.Deny != "" {
		return Result{}, &Error{Exit: ExitUsage, Message: "rota guard: " + d.Deny}
	}
	if d.Context == "" {
		return Result{}, nil
	}
	return hookSpecificOutput("PreToolUse", d.Context), nil
}

// bugreportStopOffer is the solo session's end-of-turn offer (#1175): one
// non-blocking line, at most once per session, naming the open records. An
// unanswered record is offered again by the next session. A round worker stays
// silent (wind-down offers for the round).
func bugreportStopOffer(c *Ctx, root, sid string) string {
	if c.WorkerSlot() != "" {
		return ""
	}
	if sid == "" {
		sid = "-"
	}
	open, err := bugreport.Open(c.Context(), c.deps().Git, root)
	if err != nil {
		return ""
	}
	var fresh []bugreport.Record
	for _, r := range open {
		if r.OfferedSession != sid {
			fresh = append(fresh, r)
		}
	}
	if len(fresh) == 0 {
		return ""
	}
	for _, r := range fresh {
		_, _ = bugreport.Update(c.Context(), c.deps().Git, root, r.ID, func(r *bugreport.Record) { r.OfferedSession = sid })
	}
	return bugreportOffer(fresh)
}
