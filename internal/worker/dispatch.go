package worker

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/l4ci/rota/internal/blockedby"
	"github.com/l4ci/rota/internal/exitcode"
	"github.com/l4ci/rota/internal/fsio"
	"github.com/l4ci/rota/internal/harness"
	"github.com/l4ci/rota/internal/host"
	"github.com/l4ci/rota/internal/layout"
	"github.com/l4ci/rota/internal/stamp"
	"github.com/l4ci/rota/internal/tracker"
	"github.com/l4ci/rota/internal/usagelimit"
)

// DispatchOpts are the flags of `rota worker dispatch`.
type DispatchOpts struct {
	Slot        string
	BodyFile    string
	Task        string
	Relay       bool
	PR          string // with Relay: explicit PR on the round's review list
	Round       *int
	BootTimeout int // seconds; 0 means 60
	// Model is the model this worker starts with ("" keeps round.tiers.claude.standard, or
	// launches without --model under round.profile=inherit); see round.commands.claude.
	Model string
	// Branch is the per-task branch the reset guard cuts; "" means
	// rota-worker/<slot>-<task>. A round slot works on <agent>/<issue>-<slug>.
	Branch string
	// Kind is the harness, "claude" or "codex" (E1); "" is the slot's
	// recorded kind, else claude. A relay ignores it.
	Kind string
}

// DispatchResult is what a successful dispatch did.
type DispatchResult struct {
	Slot   string
	Handle string
	Task   string
	Round  *int
	Relay  bool
	// RelayPR is the queued PR the relay was routed to; empty for slot routing.
	RelayPR  string
	Queued   bool
	Delivery string // Core: submitted, queued, picked-up or unknown
	// Kind is the harness the session runs; "" for a relay, which ignores it.
	Kind     string
	Warnings []string
	// Shared is what round.sharedDirs did for the slot's worktree.
	Shared []SharedDir
}

// RegistryHost is the round host `round start` recorded (C8), "" when no
// round is in flight.
//
// It tolerates a corrupt registry (reads as no host): callers pick a host to
// talk to and cannot refuse; the verbs that write the registry refuse it.
func RegistryHost(root string) host.Kind { return LoadRegistryTolerant(root).Host() }

// IsSoloHost reports whether k, a recorded round host, is the solo host:
// workers are in-harness subagents and no verb drives a pane. It is the one
// place a registry host is compared to host.Solo; a caller that already holds
// the host (one registry read) asks here instead of comparing.
func IsSoloHost(k host.Kind) bool { return k == host.Solo }

// IsSolo is IsSoloHost over root's recorded host. A missing or corrupt
// registry reads as no host, so not solo (RegistryHost tolerates both).
func IsSolo(root string) bool { return IsSoloHost(RegistryHost(root)) }

// ResolveHost is the host the project's round runs on: host.Resolve over the
// round's recorded host, round.dispatch and the environment. Every verb that
// needs the host asks here. getenv and lookPath default to the process's own;
// a caller that holds injected ones (cli's Deps, worker.Env) passes them, so
// the decision reads the same sources as the handle it then drives. cfg is the
// project's loaded config, which the caller owns.
func ResolveHost(root string, cfg HostConfig, getenv func(string) string, lookPath func(string) (string, error)) host.Kind {
	return host.Resolve(RegistryHost(root), cfg.Dispatch, getenv, lookPath)
}

// ResolvePaneHost is ResolveHost for a verb that must drive a pane host even
// with no round recorded: a bare environment reads as tmux, which reports
// unavailable if it is absent. A recorded solo round stays solo.
func ResolvePaneHost(root string, cfg HostConfig, getenv func(string) string, lookPath func(string) (string, error)) host.Kind {
	k := ResolveHost(root, cfg, getenv, lookPath)
	if k == host.Solo && !IsSolo(root) {
		return host.Tmux
	}
	return k
}

// hostKind is the host a pane verb drives: ResolvePaneHost, so a bare
// environment with no round recorded reads as tmux. A recorded solo round stays
// solo, which callers refuse first (SoloRefusal); host.New refuses it too.
func (e Env) hostKind(root string) host.Kind {
	return ResolvePaneHost(root, ParseHostConfig(e.Config(root)), e.Getenv, e.LookPath)
}

// SoloRefusal is the exit 2 a pane verb gives when the round's recorded host
// is solo, nil otherwise. equiv names the solo verb that does the same job.
func SoloRefusal(root, equiv string) error {
	if !IsSolo(root) {
		return nil
	}
	return &exitcode.Error{Exit: exitcode.ExitUsage, Message: "solo round: workers are subagents, there are no panes", Hint: equiv}
}

// clearHandle: the slot's session is gone, so drop its handle and mark it idle.
func clearHandle(root, slot, now string, res *DispatchResult) {
	_, err := UpdateSlot(root, slot, func(s *Slot) { s.Release(now) })
	res.warnWrite(slot, "clearing the dead session's handle", err)
}

// warnWrite records a failed registry write as a dispatch warning, the way the
// relay path does, instead of dropping it.
func (r *DispatchResult) warnWrite(slot, what string, err error) {
	if err != nil {
		r.Warnings = append(r.Warnings, fmt.Sprintf("slot '%s': %s failed: %v", slot, what, err))
	}
}

// recordDispatch writes the handle, state=busy, activeAt (the stall signal of
// `round reconcile`), the turn baseline (0 clears it) and, for a task, the
// task id (Slot.Dispatch says what a new task clears).
func recordDispatch(root, slot, handle, task, kind string, round *int, turnSeq int, now, spawnedAttempt string) error {
	return Update(root, func(d *Doc) {
		if round != nil {
			d.SetRound(*round)
		}
		for _, s := range d.Slots() {
			if s.Name() == slot {
				if task != "" {
					// A new task resets the relay log, but a PR parked in review
					// still needs it for its gate (#3266).
					d.KeepSlotRelays(s)
				}
				// Only a successful task spawn proves replacement. A relay or an
				// assignment reservation must never transfer this evidence.
				sameTask := task != "" && NormID(task) == NormID(s.Task())
				s.Dispatch(handle, task, kind, now)
				if sameTask && handle != "" && spawnedAttempt != "" && s.Attempt() == spawnedAttempt {
					s.o.Set("sessionAttempt", spawnedAttempt)
				}
				s.SetTurnSeq(turnSeq)
			}
		}
	})
}

// HandOffTask records a task the orchestrator hands to slot itself: a solo
// round's slot has no pane, so no handle and no turn baseline.
func HandOffTask(root, slot, task, kind, now string) error {
	return recordDispatch(root, slot, "", task, kind, nil, 0, now, "")
}

// Dispatch sends a brief into a worker slot's Claude Code session, on the host
// that round.dispatch selects.
//
// A task brief recreates the slot's session first: /clear does not reliably
// reset a Claude Code session (it can land as a literal chat message), so a
// fresh window or tab is the only trustworthy reset. A relay goes into the
// RUNNING session instead: it answers a question the worker asked, and a fresh
// session would have no idea what the answer is to.
//
// A task dispatch also guards the slot (the reset guard: refuse when the
// worktree holds uncommitted or unmerged work, else cut a fresh per-task branch
// from the cycle branch) and refuses to spawn unless the old session is
// provably gone. A round.commands.claude that resumes a previous conversation is
// rejected.
//
// Provenance: every payload, brief or relay, sits inside one
// `<rota-relay [n="K"] round="N" from="orchestrator">…</rota-relay>` element. A
// relay is also appended to the slot's relays[] as {round, ts, summary}; the
// gate checks the PR's approvals against it. That tag is forgeable text, so a codex payload also ends with
// a `--- ROTA-SIG <hmac> ---` trailer made with a key in the slot's codex home
// (rotated on every task dispatch), and the codex launch carries a
// UserPromptSubmit hook (`rota worker prompt-check`) that blocks any input
// without a valid trailer, bar a maintainer's `m:` answer. A codex task
// dispatch is refused (5) when round.commands.codex lacks
// --dangerously-bypass-hook-trust, without which Codex skips the hook; a
// codex relay is refused (5) when the key is gone.
//
// Exit mapping: 2 unparseable round.commands.<kind>; 3 missing pool, slot, worktree,
// body file or relay session; 4 the slot holds work or round.commands.<kind> resumes
// a conversation; 5 host unavailable, old session will not close, or a dialog
// refused input; 6 the brief was never submitted (safe to resend).
func (e Env) Dispatch(ctx context.Context, root string, o DispatchOpts) (DispatchResult, error) {
	if o.Relay {
		return e.DispatchRelay(ctx, root, o)
	}
	return e.DispatchTask(ctx, root, o)
}

// dispatchTarget is what both pipelines resolve before they touch the slot:
// the brief, the host, the registry and the slot's session coordinates.
type dispatchTarget struct {
	brief   []byte
	cfg     any
	hostCfg HostConfig
	h       host.Host
	reg     Registry
	slot    *Slot
	dir     string // Slot.ProjectDir
	handle  string
	session string
	timeout int
	relayPR string // explicit, validated review-list target; empty keeps slot routing
}

// prepareDispatch is the shared front of a task dispatch and a relay: refuse
// solo and external slots, read the brief, pick and check the host, and resolve
// the slot. res is returned filled even on failure.
func (e Env) prepareDispatch(root string, o DispatchOpts) (*dispatchTarget, error) {
	if err := SoloRefusal(root, "rota round assign hands a slot its brief and rota round report records the result"); err != nil {
		return nil, err
	}
	pre, err := LoadRegistry(root)
	if err != nil {
		return nil, err
	}
	if s := pre.Slot(o.Slot); s != nil && s.IsExternal() {
		e := fail(exitcode.ExitRefused, "external slot has no host")
		e.Data = BlockData{BlockedBy: blockedby.Host}
		return nil, e
	}
	brief, err := os.ReadFile(o.BodyFile)
	if err != nil {
		return nil, fail(exitcode.ExitResolution, "body file not found: "+o.BodyFile)
	}
	cfg := e.Config(root)
	hostCfg := ParseHostConfig(cfg)
	h := e.NewHost(ResolvePaneHost(root, hostCfg, e.Getenv, e.LookPath))
	if err := h.Require(); err != nil {
		return nil, fail(exitcode.ExitUnavailable, err.Error())
	}
	// herdr tabs are created in the caller's own workspace. Outside herdr there
	// is none, and driving the server anyway lands tabs wherever a human is
	// focused.
	if err := inSessionRefusal(h, false, ""); err != nil {
		return nil, err
	}
	reg, err := LoadRegistry(root)
	if err != nil {
		return nil, err
	}
	if !reg.Exists {
		return nil, fail(exitcode.ExitResolution, "no worker pool — run rota worker pool init first")
	}
	s := reg.Slot(o.Slot)
	if s == nil {
		return nil, fail(exitcode.ExitResolution, fmt.Sprintf("slot '%s' is not in the pool", o.Slot))
	}
	session := reg.Session()
	if session == "" {
		session = "rota"
	}
	timeout := o.BootTimeout
	if timeout <= 0 {
		timeout = 60
	}
	return &dispatchTarget{brief: brief, cfg: cfg, hostCfg: hostCfg, h: h, reg: reg, slot: s,
		dir: s.ProjectDir(root), handle: s.PaneHandle(), session: session, timeout: timeout}, nil
}

// checkWorktree refuses a slot whose worktree, or the project in it, is gone.
func (t *dispatchTarget) checkWorktree(slot string) error {
	if !fsio.IsDir(t.dir) {
		return fail(exitcode.ExitResolution, fmt.Sprintf("slot '%s' worktree missing: %s", slot, t.dir))
	}
	return nil
}

// baselineAndRecord reads the turn baseline, then records the dispatch. The
// baseline is read before the brief goes out: a turn finished after it is
// numbered past it, however fast the worker answers. 0 (no numbered host, a
// failing read) records none.
func (e Env) baselineAndRecord(ctx context.Context, root string, o DispatchOpts, t *dispatchTarget, recKind, spawnedAttempt string) error {
	turnSeq := 0
	if tr := t.h.Capabilities().TurnReader; tr != nil {
		if tn, ok := tr.Turn(ctx, o.Slot, t.handle); ok {
			turnSeq = tn.StateSeq
		}
	}
	return recordDispatch(root, o.Slot, t.handle, o.Task, recKind, o.Round, turnSeq, stamp.Format(e.Now()), spawnedAttempt)
}

// signBrief is the shared signing step. The payload is one rota-relay element
// (seq numbers a relay, 0 marks a task brief): its opening line, preamble (a
// relay's note, "" for a task), the brief and the closing line. The harness
// signs the whole, so the tag sits inside the signed text. A brief that already
// carries this element, or the legacy `--- ORCHESTRATOR (round N) ---` header,
// is not wrapped twice.
func signBrief(hz harness.Prompt, key []byte, round, seq int, preamble, brief string) string {
	open := harness.RelayOpen(round, seq)
	first, rest, _ := strings.Cut(brief, "\n")
	switch first {
	case open:
		body := strings.TrimRight(rest, "\n")
		if i := strings.LastIndex(body, "\n"); body == harness.RelayClose {
			body = ""
		} else if i >= 0 && body[i+1:] == harness.RelayClose {
			body = body[:i]
		}
		brief = body
	case fmt.Sprintf("--- ORCHESTRATOR (round %d) ---", round):
		brief = rest
	}
	// WrapRelay escapes any tag the preamble or brief quotes, so an inner
	// closing line (a pre-wrapped payload's, say) cannot end the element early.
	return hz.Sign(key, harness.WrapRelay(round, seq, preamble+brief))
}

// sessionSigner is the signer of the slot's recorded harness and the key its
// running session checks prompts with, nil for a harness that checks none.
func (e Env) sessionSigner(ctx context.Context, root string, s *Slot) (harness.Prompt, []byte, error) {
	hz, ok := harness.LookupPrompt(s.Kind())
	if !ok {
		hz = harness.ResolvePrompt("")
	}
	key, err := hz.RelayKey(func() (string, error) { return CommonDir(ctx, e.Git, root) }, s.Name())
	if err != nil {
		return nil, nil, asError(err)
	}
	return hz, key, nil
}

// SendResume sends rota's own usage-limit resume prompt into the session handle
// of a slot, wrapped and signed like a relay so the session accepts it. It
// answers no question and approves nothing, so it is not logged in relays[] and
// no done line waits for its echo. nil means the host confirmed the delivery.
func (e Env) SendResume(ctx context.Context, root string, h host.Host, slot, handle, prompt string) error {
	e = e.WithDefaults()
	reg, err := LoadRegistry(root)
	if err != nil {
		return err
	}
	s := reg.Slot(slot)
	if s == nil || s.PaneHandle() != handle {
		return fail(exitcode.ExitResolution, fmt.Sprintf("slot '%s' no longer runs session %s", slot, handle))
	}
	hz, key, err := e.sessionSigner(ctx, root, s)
	if err != nil {
		return err
	}
	// The number keeps the payloads of two cycles apart: a host would read the
	// echo of an identical earlier one as delivery.
	seq := 0
	if _, err := UpdateSlot(root, slot, func(s *Slot) { seq = s.takeRelaySeq() }); err != nil {
		return err
	}
	out := signBrief(hz, key, e.SigningRound(ctx, root, 0), seq, "", prompt)
	err = e.sendSigned(ctx, &dispatchTarget{h: h, handle: handle}, slot, out, false)
	if errors.Is(err, host.ErrQueued) || errors.Is(err, host.ErrSubmitted) {
		return nil
	}
	return err
}

// sendSigned writes the signed payload to a temp file and hands it to the host.
// resubmit, when the host can, submits a brief an earlier send left on the
// prompt line instead of typing a second copy.
func (e Env) sendSigned(ctx context.Context, t *dispatchTarget, slot, payload string, resubmit bool) error {
	path, cleanup, err := fsio.WriteTemp(e.Getenv("TMPDIR"), "rota-dispatch-*", []byte(payload))
	if err != nil {
		return err
	}
	defer cleanup()
	if rs := t.h.Capabilities().Resubmitter; rs != nil && resubmit {
		if handled, sendErr := rs.SubmitPending(ctx, slot, t.handle, path); handled {
			return sendErr
		}
	}
	return t.h.Send(ctx, slot, t.handle, path)
}

// sendFailure maps a failed send onto dispatch's exits. A queued send and a
// clean one are not failures: it returns res, nil for both. changed says the
// dispatch had already altered the slot before the send.
func sendFailure(h host.Host, slot string, res DispatchResult, changed bool, sendErr error) (DispatchResult, error) {
	if receipts(h) {
		res.Delivery = coreOutcome(sendErr)
		if errors.Is(sendErr, host.ErrDeliveryUnknown) {
			return res, &exitcode.Error{
				Exit:     exitcode.ExitUnavailable,
				Message:  fmt.Sprintf("slot '%s': Core cannot confirm whether the worker received the message (%v)", slot, sendErr),
				Hint:     "Inspect the original terminal with: herdr-core read " + host.HandleAddress(res.Handle) + ". Retrying the identical dispatch is safe: it reconciles the saved receipt without pasting another copy. Do not paste the brief by hand.",
				Cause:    sendErr,
				KeepData: true,
			}
		}
		if errors.Is(sendErr, host.ErrSubmitted) {
			res.Warnings = append(res.Warnings, "Core submitted the message; pickup remains unconfirmed. Monitor or retry the same message to reconcile; do not paste another copy.")
			return res, nil
		}
	}
	switch {
	case errors.Is(sendErr, host.ErrQueued):
		res.Queued = true
		return res, nil
	case sendErr == nil:
		return res, nil
	case errors.Is(sendErr, host.ErrDialogOpen):
		first := ""
		var de *host.DialogError
		if errors.As(sendErr, &de) {
			first = " (" + de.First + ")"
		}
		return res, &exitcode.Error{Exit: exitcode.ExitUnavailable, Data: BlockData{BlockedBy: blockedby.Dialog, Changed: changed},
			Message: fmt.Sprintf("slot '%s' has a dialog open%s and refused input — inspect it before resending", slot, first)}
	case errors.Is(sendErr, host.ErrDraftOnPrompt):
		return res, fail(exitcode.ExitUnavailable, fmt.Sprintf("slot '%s' has a human draft on its prompt line and nothing was sent — resend once it is submitted or cleared", slot))
	case errors.Is(sendErr, host.ErrMaybeSubmitted):
		// The host said delivery is unknown (Orca can discover a branch rename
		// after the prompt was accepted). Preserve that evidence instead of
		// suggesting the brief was never sent.
		return res, fail(exitcode.ExitUnavailable, fmt.Sprintf("slot '%s': %v", slot, sendErr))
	case errors.Is(sendErr, host.ErrNotSubmitted) && sendErr != host.ErrNotSubmitted:
		// Specific failures carry the corrective action needed before another attempt.
		return res, fail(exitcode.ExitRetry, fmt.Sprintf("slot '%s': %v", slot, sendErr))
	default:
		// A bare not-submitted sentinel has no host-specific guidance.
		// A Host double that returns a plain error keeps its cause.
		cause := ""
		if !errors.Is(sendErr, host.ErrNotSubmitted) {
			cause = fmt.Sprintf(" (%v)", sendErr)
		}
		return res, fail(exitcode.ExitRetry, fmt.Sprintf("slot '%s' never picked up the brief%s — inspect the session before resending", slot, cause))
	}
}

// DispatchTask sends a task brief into a fresh session of the slot, guarding
// and resetting the slot first. See Dispatch for the contract and exit codes.
func (e Env) DispatchTask(ctx context.Context, root string, o DispatchOpts) (DispatchResult, error) {
	e = e.WithDefaults()
	res := DispatchResult{Slot: o.Slot, Task: o.Task, Round: o.Round}
	t, err := e.prepareDispatch(root, o)
	if err != nil {
		return res, err
	}
	if err := t.checkWorktree(o.Slot); err != nil {
		return res, err
	}
	if handled, result, err := e.coreRetry(ctx, root, o, t, res, true); handled {
		return result, err
	}
	h, cfg := t.h, t.cfg
	configDir := t.slot.ConfigDir()
	kind := o.Kind
	if kind == "" {
		kind = t.slot.Kind()
	}
	lp, err := e.PlanLaunch(root, kind, o.Model)
	if err != nil {
		return res, err
	}
	hz, launch, hit := lp.H, lp.Line, lp.Hit
	kind = hz.Kind()
	accounts := harness.ResolveAccounts(kind)
	prompt := harness.ResolvePrompt(kind)
	res.Kind = kind
	key := hz.CommandKey()
	if hit.Token != "" {
		e := fail(exitcode.ExitRefused, fmt.Sprintf("%s contains %s'%s', which reopens the previous conversation; a task dispatch must start a fresh session. Remove it.", key, hit.Noun, hit.Token))
		e.Data = BlockData{BlockedBy: blockedby.ResumeFlag}
		return res, e
	}
	// Under herdr the launch binary decides `agent start --kind`, so it
	// must be the kind's own: refuse before anything is killed.
	if h.Capabilities().LaunchKindBound {
		if lk, _, _, lerr := host.LaunchArgs(launch); lerr != nil || lk != kind {
			return res, fail(exitcode.ExitUnavailable, fmt.Sprintf("round.dispatch=%s starts a %s worker, but %s does not run %s: %s", h.Kind(), kind, key, kind, launch))
		}
	}
	// A launch the harness cannot run safely is refused before anything is
	// touched.
	if err := hz.CheckLaunch(launch); err != nil {
		return res, asError(err)
	}
	// The slot's account, launch flags and login are checked before the old
	// session is killed or anything is marked.
	setup, err := e.Preflight(ctx, root, o.Slot, lp)
	if err != nil {
		return res, err
	}
	res.Warnings = setup.Warnings
	// A session started into an account at its limit stops on its first turn.
	if why := e.accountLimited(ctx, root, accounts, configDir); why != "" {
		le := fail(exitcode.ExitRefused, why)
		le.Data = BlockData{BlockedBy: blockedby.Limited}
		return res, le
	}
	if !accounts.WorkAccounts() {
		configDir = "" // a codex slot's account is its home, not a claude config dir
		account := setup.Account
		if _, err := UpdateSlot(root, o.Slot, func(sl *Slot) { sl.SetAccountFor(kind, account, "") }); err != nil {
			return res, err
		}
	}
	if configDir != "" {
		// A slot cached by an older rota may hold the path as written.
		home, _ := e.Home()
		configDir = usagelimit.ExpandConfigDirIn(configDir, home)
	}
	acct := harness.Account{ConfigDir: configDir, Home: setup.Home}
	// No account configured for the slot: it runs under the orchestrator's.
	amb := accounts.AmbientAccount(e.Getenv)
	if acct.ConfigDir == "" {
		acct.ConfigDir = amb.ConfigDir
	}
	if acct.Home == "" {
		acct.Home = amb.Home
	}
	accountEnv := accounts.AccountEnv(acct)
	launch, signKey, err := prompt.Prepare(launch, e.Executable, setup)
	if err != nil {
		return res, asError(err)
	}
	group, err := GroupSlots(t.hostCfg, h.Capabilities())
	if err != nil {
		return res, fail(exitcode.ExitResolution, err.Error())
	}
	// Refuse a slot that still holds work, before its session is killed.
	if _, err := e.ResetTo(root, o.Slot, o.Task, branchOr(o), true); err != nil {
		return res, resetRefusal(err, false)
	}
	// Fresh session every task dispatch. The kill must be provable: a
	// window that survives it would run beside the new one.
	sweepShells(ctx, h, t.dir)
	if err := h.Kill(ctx, o.Slot, t.handle); err != nil {
		return res, fail(exitcode.ExitUnavailable, err.Error())
	}
	e.closeSlotWorkspace(ctx, h, root, o.Slot)
	// The old handle names a pane that is gone. Drop it now, not at
	// recordDispatch after the boot: a watch ticking in between would
	// read the dead pane and report the slot dead (#707).
	clearHandle(root, o.Slot, stamp.Format(e.Now()), &res)
	// Re-check: the old session may have written between the check and its
	// exit. The old session is dead from here on, so a failure must not
	// leave its handle in the registry for a poll or relay to chase.
	if _, err := e.ResetTo(root, o.Slot, o.Task, branchOr(o), false); err != nil {
		clearHandle(root, o.Slot, stamp.Format(e.Now()), &res)
		// The old session was killed and its handle cleared on the way here.
		return res, resetRefusal(err, true)
	}
	ports := ParsePortConfig(cfg)
	portBase, width, err := EnsurePortBase(root, o.Slot, ports.Base, ports.Block)
	if err != nil {
		return res, fail(exitcode.ExitUnavailable, err.Error())
	}
	// A parked slot reused for a task: re-apply round.sharedDirs, the
	// branch switch may have changed the lockfile or the link may be gone.
	shared, err := e.slotDeps(ctx, root, o.Slot, t.dir, ParseDepsConfig(cfg), portBase, width)
	res.Shared = shared
	if err != nil {
		clearHandle(root, o.Slot, stamp.Format(e.Now()), &res)
		return res, err
	}
	tmpEnv, spawnedAttempt, err := e.slotTmpEnv(ctx, root, o.Slot)
	if err != nil {
		clearHandle(root, o.Slot, stamp.Format(e.Now()), &res)
		return res, fail(exitcode.ExitUnavailable, err.Error())
	}
	var linked bool
	t.handle, err = h.Spawn(ctx, host.SpawnOpts{Slot: o.Slot, Session: t.session, Cwd: t.dir, Worktree: t.slot.Worktree(), LinkWorkspace: group, Linked: &linked,
		Env: append(append(accountEnv, SlotEnv(o.Slot, portBase, width)...), tmpEnv...), Launch: launch, HarnessKind: kind, BootTimeout: t.timeout})
	if err != nil {
		clearHandle(root, o.Slot, stamp.Format(e.Now()), &res)
		if t.handle != "" {
			// The spawn failed with its session still open (an unanswered
			// startup screen). Record the handle so the replay's kill
			// reaps it instead of spawning a second one beside it.
			handle := t.handle
			_, err := UpdateSlot(root, o.Slot, func(sl *Slot) { sl.SetHandle(handle) })
			res.warnWrite(o.Slot, fmt.Sprintf("recording session %s, which stays open and will not be reaped by the next dispatch", handle), err)
		}
		return res, fail(exitcode.ExitUnavailable, err.Error())
	}
	if group && linked {
		// The slot's tab id leads with the workspace it lives in. Record it
		// so the next kill closes this workspace and no other.
		ws, _, _ := strings.Cut(t.handle, ":")
		_, err := UpdateSlot(root, o.Slot, func(sl *Slot) { sl.SetWorkspaceID(ws) })
		res.warnWrite(o.Slot, "recording the workspace id, so the next kill cannot close workspace "+ws, err)
	}
	res.Handle = t.handle
	if err := e.baselineAndRecord(ctx, root, o, t, kind, spawnedAttempt); err != nil {
		return res, err
	}
	// The round was folded into the orchestrator's tab: the new worker
	// joins the grid instead of keeping its own tab.
	if w := arrangeNew(ctx, h, root, t.hostCfg); w != "" {
		res.Warnings = append(res.Warnings, w)
	}
	syncLabel(ctx, h, root, o.Slot)
	e.labelWorkspace(ctx, h, root)

	// A harness switch spawns a session whose input can come up after the host
	// reports it: hold the brief until it accepts input (#3165).
	if err := e.awaitInput(ctx, t, o.Slot); err != nil {
		return res, err
	}
	out := signBrief(prompt, signKey, e.SigningRound(ctx, root, intOr0(o.Round)), 0, "", string(t.brief))
	// A task dispatch starts a fresh session and has nothing pending.
	sendErr := e.sendTracked(ctx, root, o, t, out, false)
	// Remember a stall so the next relay checks the prompt line first. Written
	// only on a change: a clean send leaves the registry untouched.
	if unsent := errors.Is(sendErr, host.ErrNotSubmitted); unsent || t.slot.Unsent() {
		_, err := UpdateSlot(root, o.Slot, func(s *Slot) {
			s.SetUnsent(unsent)
			if unsent {
				s.MarkState("idle", "")
			}
		})
		res.warnWrite(o.Slot, "recording the unsent flag", err)
	}
	return sendFailure(h, o.Slot, res, true, sendErr)
}

// bootingStatus is a native host state a just-spawned session reports while
// its input is not yet live. "idle" and "blocked" (a dialog the send reports)
// are ready, and so is "" (a host with no native state: its Spawn already
// waited). "unknown" is the host's "cannot classify" state: it only counts as
// booting after a real booting state was seen (see awaitInput).
func bootingStatus(s string) bool {
	return s == host.StatusWorking || s == host.StatusStarting
}

// awaitInput holds a fresh session's brief until the host stops reporting it
// as booting, polling once a second for at most the boot timeout. A status the
// host cannot classify ("unknown") never blocks on its own: a session that
// never reported working or starting, or whose pane looks booted, gets its
// brief. It fails the dispatch (exit 6, retryable) when the session is still
// booting at the timeout, with nothing sent, so a replay delivers the brief.
func (e Env) awaitInput(ctx context.Context, t *dispatchTarget, slot string) error {
	sawBooting := false
	for i := 0; ; i++ {
		st := t.h.Status(ctx, slot, t.handle).State
		switch {
		case bootingStatus(st):
			sawBooting = true
		case st == host.StatusUnknown && sawBooting && !host.PaneBooted(readText(ctx, t.h, slot, t.handle, 40)):
			// A flicker between booting states: keep waiting.
		default:
			return nil
		}
		if i >= t.timeout {
			return fail(exitcode.ExitRetry, fmt.Sprintf("slot '%s' session did not accept input within %ds — inspect it, then replay with the same --request-id", slot, t.timeout))
		}
		e.Sleep(time.Second)
	}
}

// DispatchRelay sends a relay into the slot's RUNNING session and logs it
// against the PR's gate. See Dispatch for the contract and exit codes.
func (e Env) DispatchRelay(ctx context.Context, root string, o DispatchOpts) (DispatchResult, error) {
	e = e.WithDefaults()
	res := DispatchResult{Slot: o.Slot, Task: o.Task, Round: o.Round, Relay: true}
	t, err := e.prepareDispatch(root, o)
	if err != nil {
		return res, err
	}
	reg, s, h := t.reg, t.slot, t.h
	if o.PR != "" {
		// The PR is on the review list, or it is the target slot's own PR (a
		// slot that reported done holds it until it is parked or reassigned).
		// The slot's own PR keeps slot routing: the relay is logged on the slot.
		ref, queued := "", false
		if q := reg.QueuedPR(o.PR); q != nil {
			ref, queued = q.PR, true
		} else if on, ok := PRRefNumber(o.PR); ok && s.PR() != "" {
			if sn, ok := PRRefNumber(s.PR()); ok && sn == on {
				ref = s.PR()
			}
		}
		if ref == "" {
			return res, fail(exitcode.ExitRefused, relayPRRefusal(reg, o))
		}
		f, _, refusal := e.openForge(ctx, root, ref, ParseGateConfig(t.cfg), tracker.ForgeReader)
		if refusal != nil {
			return res, fail(exitcode.ExitRefused, "cannot verify relay PR: "+refusal.err.Error())
		}
		n, _ := PRRefNumber(ref)
		pr, err := f.PRView(ctx, n)
		if err != nil {
			return res, fail(exitcode.ExitRefused, "cannot verify relay PR: "+err.Error())
		}
		if !strings.EqualFold(pr.State, "OPEN") {
			return res, fail(exitcode.ExitRefused, "relay PR is not open")
		}
		if queued {
			t.relayPR = ref
		}
	}
	// A relay is logged where the gate of its PR reads it: on the slot while it
	// holds an issue or PR, else on the PR queued from it. With neither there is
	// nothing the gate could read, so refuse before anything is sent.
	relayQueued := o.PR == "" && s.HeldID() == "" && s.PR() == ""
	if relayQueued && t.handle != "" && reg.QueuedFrom(o.Slot) == nil {
		return res, fail(exitcode.ExitResolution, fmt.Sprintf("slot '%s' holds no issue or queued PR to log a relay against — assign it work, or gate the PR directly", o.Slot))
	}
	res.RelayPR = t.relayPR
	if relayQueued {
		if q := reg.QueuedFrom(o.Slot); q != nil {
			res.RelayPR = q.PR
		}
	}
	if err := t.checkWorktree(o.Slot); err != nil {
		return res, err
	}
	if t.handle == "" {
		return res, fail(exitcode.ExitResolution, fmt.Sprintf("slot '%s' has no session to relay into — dispatch a task first", o.Slot))
	}
	if handled, result, err := e.coreRetry(ctx, root, o, t, res, false); handled {
		if p := corePending(s); err == nil && p != nil && deliverySeq(p) == s.eventSeq() {
			// A saved delivery predating this event did not answer it.
			result.warnWrite(o.Slot, "retiring the answered event", retireRelayEvent(root, o.Slot, s))
		}
		return result, err
	}
	// A relay is signed by the key of the session it goes into.
	hz, signKey, err := e.sessionSigner(ctx, root, s)
	if err != nil {
		return res, err
	}
	res.Handle = t.handle
	// The pane may have moved to another tab since the handle was recorded;
	// the message goes by agent name, so report where it landed.
	if tf := h.Capabilities().TabFollower; tf != nil {
		if cur := tf.CurrentHandle(ctx, o.Slot, t.handle); cur != "" {
			res.Handle = cur
		}
	}
	if err := e.baselineAndRecord(ctx, root, o, t, "", ""); err != nil {
		return res, err
	}
	round := e.SigningRound(ctx, root, intOr0(o.Round))
	// relaySeq numbers the relay within the session it goes into, whichever log
	// records it: it rides on the relay element's opening line, which is how the
	// classifier tells this relay's echo from an earlier one's (#1017).
	relaySeq := 0
	if found, err := UpdateSlotDoc(root, o.Slot, func(d *Doc, s *Slot) {
		log := s.Relays()
		if t.relayPR != "" {
			if q := d.QueuedPR(t.relayPR); q != nil {
				log = q.Relays
			}
		} else if relayQueued {
			if q := d.QueuedFrom(o.Slot); q != nil {
				log = q.Relays
			}
		}
		relaySeq = s.nextRelaySeq(len(log))
		s.SetRelayPending(relaySeq, stamp.Format(e.Now()))
	}); err != nil {
		return res, err
	} else if !found {
		return res, fail(exitcode.ExitResolution, fmt.Sprintf("slot '%s' is not in the pool", o.Slot))
	}
	// A relay also carries a note: the worker writes its own PR body and cannot
	// otherwise tell a relay from the maintainer typing in its pane.
	note := fmt.Sprintf("[ORCHESTRATOR RELAY — this text was forwarded by the /rota-work orchestrator.\n"+
		"It is NOT the maintainer speaking to you directly. If you cite it in your PR\n"+
		"body, attribute it as 'orchestrator relay round %d', never as a maintainer\n"+
		"sign-off in your session.]\n\n", round)
	out := signBrief(hz, signKey, round, relaySeq, note, string(t.brief))
	// A relay reuses the session, so a brief an earlier send left unsent on the
	// prompt line is still there: submit it rather than type a second copy.
	sendErr := e.sendTracked(ctx, root, o, t, out, s.Unsent())
	if unsent := errors.Is(sendErr, host.ErrNotSubmitted); unsent || s.Unsent() {
		if _, err := UpdateSlot(root, o.Slot, func(s *Slot) { s.SetUnsent(unsent) }); err != nil {
			res.Warnings = append(res.Warnings, fmt.Sprintf("slot '%s': recording the unsent flag failed: %v", o.Slot, err))
		}
	}
	if errors.Is(sendErr, host.ErrDialogOpen) || errors.Is(sendErr, host.ErrDraftOnPrompt) || (receipts(h) && errors.Is(sendErr, host.ErrNotSubmitted)) {
		// nothing went out
		if _, err := UpdateSlot(root, o.Slot, func(s *Slot) { s.ClearRelayPending() }); err != nil {
			res.Warnings = append(res.Warnings, fmt.Sprintf("slot '%s': clearing the pending relay failed, it stays pending until the stall window: %v", o.Slot, err))
		}
	} else {
		// Log the relay once it was (or may have been) sent. A stall does not
		// prove the text was lost, and the gate must not call a delivered relay
		// unlogged; only a refused dialog or a human draft is certain nothing
		// went out.
		entry := newRelayEntry(round, e.Now(), string(t.brief))
		if t.relayPR != "" {
			logged := false
			if err := Update(root, func(d *Doc) {
				if q := d.queuedByRef(t.relayPR); q != nil {
					q.Set("relays", append(listOf(q, "relays"), entry))
					logged = true
				}
			}); err != nil {
				return res, err
			}
			if !logged {
				return res, fail(exitcode.ExitResolution, fmt.Sprintf("relay sent but PR %s left the review list before it was logged — the worker has the text; gate the PR directly", t.relayPR))
			}
		} else if relayQueued {
			logged := false
			if err := Update(root, func(d *Doc) { logged = d.AppendQueuedRelay(o.Slot, entry) }); err != nil {
				return res, err
			}
			if !logged {
				return res, fail(exitcode.ExitResolution, fmt.Sprintf("relay sent but no queued PR from slot %s to log it on — the worker has the text; gate the PR directly", o.Slot))
			}
		} else if _, err := UpdateSlot(root, o.Slot, func(s *Slot) { s.AppendRelay(entry) }); err != nil {
			return res, err
		}
	}
	if sendErr == nil || errors.Is(sendErr, host.ErrSubmitted) || errors.Is(sendErr, host.ErrQueued) {
		res.warnWrite(o.Slot, "retiring the answered event", retireRelayEvent(root, o.Slot, s))
	}
	return sendFailure(h, o.Slot, res, true, sendErr)
}

// retireRelayEvent acknowledges only the event the successful send answered.
// A concurrent worker event survives the successful send.
func retireRelayEvent(root, slot string, before *Slot) error {
	_, err := UpdateSlot(root, slot, func(s *Slot) {
		if s.PaneHandle() != before.PaneHandle() || s.Task() != before.Task() ||
			s.Attempt() != before.Attempt() || s.Branch() != before.Branch() {
			return
		}
		old, cur := before.Event(), s.Event()
		if (old == nil) != (cur == nil) || cur != nil && cur.Seq != old.Seq {
			return
		}
		s.ClearEvent()
		s.ClearSeen()
	})
	return err
}

// intOr0 is *n, 0 when unset.
func intOr0(n *int) int {
	if n == nil {
		return 0
	}
	return *n
}

// resetRefusal maps a reset-guard error onto dispatch's exits: a slot holding
// work is a refusal (4), anything else keeps its own exit.
func resetRefusal(err error, changed bool) error {
	var we *exitcode.Error
	if errors.As(err, &we) && we.Data != nil {
		return &exitcode.Error{Exit: exitcode.ExitRefused, Message: we.Message, Data: BlockData{BlockedBy: blockedby.ResetGuard, Changed: changed}}
	}
	return err
}

// BlockData is the failure data of a refusal (also assign’s exit-5 dispatch): what blocked it and
// whether the verb changed state on the way (contract: exit 4 data).
type BlockData struct {
	BlockedBy string
	Changed   bool
}

func branchOr(o DispatchOpts) string {
	if o.Branch != "" {
		return o.Branch
	}
	return BranchFor(o.Slot, o.Task)
}

// KillSlot closes the slot's session on the configured host and proves it
// gone. It is what a reclaim does to a stalled worker before its worktree is
// parked: the host failing to close it is exit 5.
func (e Env) KillSlot(ctx context.Context, root, slot string) error {
	e = e.WithDefaults()
	reg, err := LoadRegistry(root)
	if err != nil {
		return err
	}
	s := reg.Slot(slot)
	if s == nil {
		return fail(exitcode.ExitResolution, fmt.Sprintf("slot '%s' is not in the pool", slot))
	}
	if IsSolo(root) {
		return nil // a subagent has no pane to close
	}
	handle := s.PaneHandle()
	h := e.NewHost(e.hostKind(root))
	if err := h.Require(); err != nil {
		return fail(exitcode.ExitUnavailable, err.Error())
	}
	sweepShells(ctx, h, s.ProjectDir(root))
	if err := h.Kill(ctx, slot, handle); err != nil {
		return fail(exitcode.ExitUnavailable, err.Error())
	}
	e.closeSlotWorkspace(ctx, h, root, slot)
	return nil
}

// closeSlotWorkspace closes the linked workspace recorded on the slot, after its
// session is killed, and forgets it. Only a recorded id is closed: a handle from
// the default path names the orchestrator's own workspace. Best effort, since
// herdr closes the workspace with its last tab already.
func (e Env) closeSlotWorkspace(ctx context.Context, h host.Host, root, slot string) {
	s := LoadRegistryTolerant(root).Slot(slot)
	if s == nil || s.WorkspaceID() == "" {
		return
	}
	if wc := h.Capabilities().WorkspaceCloser; wc != nil {
		if err := wc.CloseWorkspace(ctx, s.WorkspaceID()); err != nil {
			fmt.Fprintf(e.Stderr, "rota: slot %s: %v\n", slot, err)
		}
	}
	if _, err := UpdateSlot(root, slot, func(sl *Slot) { sl.SetWorkspaceID("") }); err != nil {
		fmt.Fprintf(e.Stderr, "rota: slot %s: forgetting the closed workspace failed: %v\n", slot, err)
	}
}

// SweepSlot closes the leftover shell panes of a slot whose agent is already
// gone (a dead slot), wherever a layout split moved them. Best effort: a pane
// that stays is a stray window, not a reason to refuse a reclaim.
func (e Env) SweepSlot(ctx context.Context, root, slot string) {
	e = e.WithDefaults()
	s := LoadRegistryTolerant(root).Slot(slot) // best effort: a corrupt registry leaves the stray panes
	if s == nil || IsSolo(root) {
		return
	}
	h := e.NewHost(e.hostKind(root))
	if h.Require() == nil {
		sweepShells(ctx, h, s.ProjectDir(root))
	}
}

// sweepShells closes the bare-shell panes left in dir, where the slot's session
// ran, on a host that can list them. Best effort: Kill still proves the session gone.
func sweepShells(ctx context.Context, h host.Host, dir string) {
	if sw := h.Capabilities().PaneSweeper; sw != nil && dir != "" {
		sw.SweepShells(ctx, dir)
	}
}

// arrangeNew re-applies a recorded split to the round after a spawn, so a
// worker assigned later does not sit in a tab of its own. A host that cannot
// arrange panes, or a round in tabs, is a no-op. The worker is already up, so a
// failure is a warning, never a failed dispatch.
func arrangeNew(ctx context.Context, h host.Host, root string, cfg HostConfig) string {
	l := h.Capabilities().Layouter
	reg := LoadRegistryTolerant(root) // a warning-only rearrange after a spawn; cannot fail the dispatch
	if l == nil || reg.Layout() != layout.Split {
		return ""
	}
	a, err := arrangeRound(ctx, h.Capabilities(), cfg, root, layout.Split, reg.CLIPane(), reg, false)
	if err == nil {
		err = a.RecordErr
	}
	switch {
	case err != nil:
		return "layout split: " + err.Error() + "; run rota layout split to retry"
	case !a.Found:
		return "layout split: no orchestrator pane open in herdr; the worker kept its tab"
	}
	return ""
}

// LiveWorkers are the slots whose agent has a pane, in registry order. A
// parked slot has no handle and a dead one no agent, so both are left out.
func LiveWorkers(ctx context.Context, h host.PaneResolver, reg Registry) []layout.Worker {
	var out []layout.Worker
	for _, s := range reg.Slots() {
		handle := s.PaneHandle()
		if handle == "" {
			continue
		}
		if pane := h.PaneOf(ctx, s.Name(), handle); pane != "" {
			out = append(out, layout.Worker{Slot: s.Name(), Pane: pane, Handle: handle, Path: s.Worktree()})
		}
	}
	return out
}

// GroupSlots reads round.herdrGroupSlots: whether a slot lives in a linked
// workspace of its own. It is on only for a host that can group (herdr); on
// any other host the default being true must not record workspaces.
func GroupSlots(cfg HostConfig, caps host.Capabilities) (bool, error) {
	return cfg.GroupSlots && caps.CanGroup(), cfg.GroupErr
}

// Arranged is what ArrangeRound did. State is where the panes are after the
// moves; Before is the layout they started in. RecordErr is a failure to
// remember the slots' workspaces and LayoutErr one to remember the layout mode
// and CLI pane: the panes moved, so both are warnings.
type Arranged struct {
	State     layout.State
	Before    string // layout name before any move
	Result    layout.Result
	Found     bool
	Grouped   bool // slots live in linked workspaces (round.herdrGroupSlots on a host that can group)
	RecordErr error
	LayoutErr error
}

// ConfigError is a round setting ArrangeRound could not read; nothing moved.
type ConfigError struct{ Err error }

func (e ConfigError) Error() string { return e.Err.Error() }
func (e ConfigError) Unwrap() error { return e.Err }

// ShowRound is where root's panes are now, without moving any: the read-only
// twin of ArrangeRound, so both find the round's panes the same way. panes is a
// snapshot the caller already took.
func ShowRound(ctx context.Context, pr host.PaneResolver, panes []host.LayoutPane, root, cli string, reg Registry) (layout.State, bool) {
	return layout.Find(panes, root, layout.Label, cli, LiveWorkers(ctx, pr, reg))
}

// ArrangeRound puts root's live workers into mode, remembers where the linked
// slots ended up and records the layout mode (and, for a split, the CLI pane)
// on the round. It returns the post-move state. It is the one place that
// decides grouping: `rota layout` and the re-split after a spawn both come
// through it. A bad round.herdrGroupSlots fails before any pane moves. The
// workspaces are recorded even after a failed move, since slots that moved
// before the failure must not keep stale ids; the layout is recorded only
// after a clean one.
func ArrangeRound(ctx context.Context, caps host.Capabilities, cfg HostConfig, root, mode, cli string, reg Registry) (Arranged, error) {
	return arrangeRound(ctx, caps, cfg, root, mode, cli, reg, true)
}

// arrangeRound is ArrangeRound; recordLayout false leaves the round's layout
// mode and CLI pane alone, for the re-split after a spawn, which only
// re-applies what is already recorded.
func arrangeRound(ctx context.Context, caps host.Capabilities, cfg HostConfig, root, mode, cli string, reg Registry, recordLayout bool) (Arranged, error) {
	l, pr := caps.Layouter, caps.PaneHost
	if l == nil || pr == nil {
		return Arranged{}, fmt.Errorf("host cannot arrange panes")
	}
	group, err := GroupSlots(cfg, caps)
	if err != nil {
		return Arranged{}, ConfigError{err}
	}
	var linked host.LinkedLayouter
	if group {
		linked = caps.LinkedLayouter
	}
	a := Arranged{Grouped: group}
	var before layout.State
	before, a.Result, a.Found, err = layout.Arrange(ctx, l, pr, linked, root, mode, cli, LiveWorkers(ctx, pr, reg))
	a.State, a.Before = before, before.Layout()
	if !a.Found {
		return a, err
	}
	// A pane that changed workspace has a new id: look again for where each
	// slot is now, once, for the report and for the workspaces to record.
	if panes, perr := l.LayoutPanes(ctx); perr == nil {
		// Reload the registry: a slot assigned during the arrange has a pane now.
		if st, ok := ShowRound(ctx, pr, panes, root, cli, LoadRegistryTolerant(root)); ok {
			a.State = st
			if group {
				a.RecordErr = recordWorkspaces(root, st)
			}
		}
	} else if group {
		a.RecordErr = perr
	}
	if err == nil && recordLayout {
		a.LayoutErr = Update(root, func(d *Doc) {
			d.SetLayout(mode)
			if mode == layout.Split && a.State.CLI != nil {
				d.SetCLIPane(a.State.CLI.ID)
			}
		})
	}
	return a, err
}

// recordWorkspaces stores each live slot's linked workspace as st has it: ""
// for a slot whose pane is in the orchestrator's workspace, which is where a
// layout split leaves it once herdr closed the linked one. Called for a
// grouped round only.
func recordWorkspaces(root string, st layout.State) error {
	linked := layout.Linked(st)
	return UpdateSlots(root, func(s *Slot) {
		if ws, ok := linked[s.Name()]; ok {
			s.SetWorkspaceID(ws)
		}
	})
}

// readText is a slot's pane text for a check that treats an unreadable pane
// as an empty one.
func readText(ctx context.Context, h host.Host, slot, handle string, lines int) string {
	text, _ := h.ReadPane(ctx, slot, handle, lines)
	return text.Text
}

// relayPRRefusal explains a `--relay --pr` target that is neither on the review
// list nor the PR of the slot the relay goes to, and says how to aim it.
func relayPRRefusal(reg Registry, o DispatchOpts) string {
	msg := "relay PR is not on the round's review list"
	if n, ok := PRRefNumber(o.PR); ok {
		for _, other := range reg.Slots() {
			if sn, ok := PRRefNumber(other.PR()); ok && sn == n && other.Name() != o.Slot {
				return fmt.Sprintf("%s: slot '%s' holds it — relay to that slot: rota worker dispatch %s --relay --pr %s", msg, other.Name(), other.Name(), o.PR)
			}
		}
	}
	return msg + " and is not the PR of slot '" + o.Slot + "' — relay without --pr to reach the slot, or queue the PR first (park or reassign its slot)"
}
