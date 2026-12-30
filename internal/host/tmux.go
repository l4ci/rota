package host

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/l4ci/rota/internal/harness"
	"github.com/l4ci/rota/internal/shlex"
)

// tmux is the tmux adapter. A slot's handle is its window target,
// `<session>:<slot>`, stable across dispatches: the window is killed and
// recreated under the same name.
//
// The paste path has three traps in it, which is why it lives here once:
//  1. A long prompt sent via send-keys arrives as a bracketed paste that
//     swallows its own trailing Enter; load-buffer/paste-buffer sidesteps it.
//  2. Enter must be a SEPARATE keypress, and even then a pasted prompt can
//     land as a collapsed paste chip that the first Enter does not submit.
//  3. Pickup must be CONFIRMED by re-reading the pane.
//
// Captures use -J so wrapped lines are joined; without it a pane comparison
// is against hard-wrapped text and long lines read as changed when they are not.
type tmux struct{ d Deps }

func (t *tmux) Kind() Kind { return Tmux }

func (t *tmux) Capabilities() Capabilities {
	c := kindPolicy(Tmux, CapabilitiesOf(t))
	c.ParallelPoll = t.d.defaultRunner
	return c
}

func (t *tmux) Require() error {
	if _, err := t.d.LookPath("tmux"); err != nil {
		return fmt.Errorf("tmux is not installed")
	}
	return nil
}

// InSession keys on $TMUX: `tmux has-session` answers whether a session
// EXISTS, which is a different question from whether WE are in it.
func (t *tmux) InSession() bool { return t.d.Getenv("TMUX") != "" }

func (t *tmux) Where() string {
	r, err := t.d.call(context.Background(), "tmux", []string{"display-message", "-p", "#{session_name}"})
	if err != nil || r.ExitCode != 0 || strings.TrimRight(r.Stdout, "\n") == "" {
		return "?"
	}
	return strings.TrimRight(r.Stdout, "\n")
}

func (t *tmux) tmux(ctx context.Context, args ...string) Result {
	return t.d.callResult(ctx, "tmux", args)
}

// tmuxTarget makes named sessions and windows exact without changing stored
// handles. A session-only target needs the colon too: new-window otherwise
// treats =rota as a window name and can fall back to a prefix-matched session.
// Native pane/window/session IDs already identify a single object.
func tmuxTarget(target string) string {
	if target == "" || strings.HasPrefix(target, "%") || strings.HasPrefix(target, "@") || strings.HasPrefix(target, "$") {
		return target
	}
	session, window, named := strings.Cut(target, ":")
	if named {
		window = "=" + window
	}
	return "=" + session + ":" + window
}

// agentPaneOption is the window option that holds the id of the agent's pane.
// It lives in tmux, so it ends with the window and never goes stale.
const agentPaneOption = "@rota_pane"

// agentPane is the target of the agent's own pane for a slot's handle. A window
// target means the window's active pane, which is a human's once they split it.
// A window with no recorded pane (the operator's, or one an older rota opened)
// and a target that is already an id stay as they are. With -q an unset option
// is an empty success, so a failed query is an error and never the active pane.
func (t *tmux) agentPane(ctx context.Context, handle string) (string, error) {
	if !strings.Contains(handle, ":") {
		return handle, nil
	}
	r := t.tmux(ctx, "show-options", "-wqv", "-t", tmuxTarget(handle), agentPaneOption)
	if r.ExitCode != 0 {
		return "", tmuxPaneErr("show-options", r)
	}
	if id := strings.TrimSpace(r.Stdout); strings.HasPrefix(id, "%") {
		return id, nil
	}
	return handle, nil
}

func (t *tmux) pane(ctx context.Context, target string) string {
	return t.tmux(ctx, "capture-pane", "-pJ", "-t", tmuxTarget(target)).Stdout
}

// tmuxKeys maps DialogKeys names to tmux send-keys names.
var tmuxKeys = map[string]string{"enter": "Enter", "up": "Up", "down": "Down"}

// waitReady blocks until the pane looks like a booted Claude Code UI.
// Pasting into a shell that has not yet handed off to Claude Code loses the
// text silently, which is the failure this exists to prevent. A startup
// dialog is answered under the bootDialogs policy; a new one past
// maxBootDialogs, or one still shown at the timeout, is a *DialogError.
// A cancelled ctx ends the wait with ctx.Err().
func (t *tmux) waitReady(ctx context.Context, window string, timeout int) (bool, error) {
	var dialogs bootDialogs
	for waited := 0; waited < timeout; waited += 2 {
		if err := ctx.Err(); err != nil {
			return false, err
		}
		p := t.pane(ctx, window)
		if looksBooted(p) {
			return true, nil
		}
		switch keys, step := dialogs.next(p); step {
		case dialogExhausted:
			return false, &DialogError{First: dialogTitle(p)}
		case dialogAnswer:
			args := []string{"send-keys", "-t", tmuxTarget(window)}
			for _, k := range keys {
				args = append(args, tmuxKeys[k])
			}
			t.tmux(ctx, args...)
		}
		t.d.settle(2 * time.Second)
	}
	if p := t.pane(ctx, window); dialogOpen(p) {
		return false, &DialogError{First: dialogTitle(p)}
	}
	return false, nil
}

func dialogOpen(p string) bool { _, ok := ReadDialog(p); return ok }

// dialogTitle is the dialog's own title line, the same on every path, and the
// first non-blank line of the pane when ReadDialog does not recognise it.
func dialogTitle(p string) string {
	if d, ok := ReadDialog(p); ok {
		return d.First
	}
	for _, l := range strings.Split(p, "\n") {
		if l = strings.TrimSpace(l); l != "" {
			return l
		}
	}
	return ""
}

// bootPatterns is the one place that says what a booted agent pane looks
// like; any match counts. Each entry is tied to the UI it was seen on. A
// dialog (folder trust) must match none of them, so no bare prompt glyph.
var bootPatterns = []*regexp.Regexp{
	regexp.MustCompile(`(?s)\?.*for shortcuts`),             // Claude Code, older hint line
	regexp.MustCompile(`Welcome to Claude Code`),            // Claude Code, older banner
	regexp.MustCompile(`╭─`),                                // older box-drawn frame (Claude Code, Codex)
	regexp.MustCompile(`Claude Code v\d+\.\d+`),             // Claude Code 2.1.289 banner
	regexp.MustCompile(`tab\s+agents\s+ctrl\+p\s+commands`), // OpenCode 1.17 footer
	regexp.MustCompile(`OpenCode \d+\.\d+`),                 // OpenCode version line
}

func looksBooted(p string) bool { return bootReady(p, false) }

// PaneBooted reports whether pane text is a booted agent session at its
// prompt, for callers that must tell a session a host cannot classify from one
// still starting.
func PaneBooted(p string) bool { return looksBooted(p) }

func (t *tmux) Spawn(ctx context.Context, o SpawnOpts) (string, error) {
	handle := o.Session + ":" + o.Slot
	launch := o.Launch
	if len(o.Env) > 0 {
		var pre []string
		for _, e := range o.Env {
			k, v, _ := strings.Cut(e, "=")
			pre = append(pre, k+"="+shlex.QuoteAlways(v))
		}
		launch = strings.Join(pre, " ") + " " + launch
	}
	slotCmd := func(cmd string, r Result) error {
		if r.ExitCode == 0 {
			return nil
		}
		msg := fmt.Sprintf("tmux %s failed for slot '%s'", cmd, o.Slot)
		if e := strings.TrimSpace(r.Stderr); e != "" {
			msg += ": " + e
		}
		return errors.New(msg)
	}
	if t.tmux(ctx, "has-session", "-t", tmuxTarget(o.Session)).ExitCode != 0 {
		if err := slotCmd("new-session", t.tmux(ctx, "new-session", "-d", "-s", o.Session, "-c", o.Cwd)); err != nil {
			return "", err
		}
	}
	if err := slotCmd("new-window", t.tmux(ctx, "new-window", "-d", "-t", tmuxTarget(o.Session), "-n", o.Slot, "-c", o.Cwd)); err != nil {
		return "", err
	}
	// The window exists: from here a failure hands it back so the caller records
	// and reaps it. Its one pane is the agent's; record it before anyone splits.
	if err := slotCmd("set-option", t.tmux(ctx, "set-option", "-wF", "-t", tmuxTarget(handle), agentPaneOption, "#{pane_id}")); err != nil {
		return handle, err
	}
	pane, err := t.agentPane(ctx, handle)
	if err != nil {
		return handle, err
	}
	if err := slotCmd("send-keys", t.tmux(ctx, "send-keys", "-t", tmuxTarget(pane), launch, "C-m")); err != nil {
		return handle, err
	}
	ready, derr := t.waitReady(ctx, pane, o.BootTimeout)
	if derr != nil {
		if ctx.Err() != nil {
			return handle, derr
		}
		return handle, fmt.Errorf("slot '%s' is stuck on a startup dialog: %w", o.Slot, derr)
	}
	if !ready {
		return handle, fmt.Errorf("slot '%s' session did not come up within %ds", o.Slot, o.BootTimeout)
	}
	return handle, nil
}

// Send pastes the file's contents, submits, and confirms the pane changed.
// It gives up after 4 attempts. A human draft on the prompt line is waited out
// and then refused (ErrDraftOnPrompt) with nothing pasted.
func (t *tmux) Send(ctx context.Context, slot, handle, file string) error {
	return classifySend(t.sendFile(ctx, handle, file, "rota-"+slot))
}

// SubmitPending submits a brief a previous Send left on the prompt without
// pasting it again. tmux has no native status, so pane text decides.
func (t *tmux) SubmitPending(ctx context.Context, slot, handle, file string) (bool, error) {
	text, err := t.d.readFile(file)
	if err != nil {
		return false, nil
	}
	pane, err := t.agentPane(ctx, handle)
	if err != nil {
		// Whether the brief is pending is unknown, so the caller must not paste it.
		return true, fmt.Errorf("%w: %w", ErrNotSubmitted, err)
	}
	if !briefOnPrompt(t.pane(ctx, pane), text) {
		return false, nil
	}
	return true, t.submitTyped(ctx, pane)
}

func (t *tmux) sendFile(ctx context.Context, handle, file, buf string) error {
	pane, err := t.agentPane(ctx, handle)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrNotSubmitted, err)
	}
	read := func() string { return t.draftPane(ctx, pane) }
	press := func(k string) {
		t.tmux(ctx, "send-keys", "-t", tmuxTarget(pane), map[string]string{"esc": "Escape"}[k])
	}
	if err := clearDialog(&t.d, read, press); err != nil {
		return err
	}
	// A human typing in the pane would get the brief pasted into their draft.
	text, err := t.d.readBrief(file)
	if err != nil {
		return err
	}
	text = strings.TrimRight(text, "\n")
	if waitNoDraft(&t.d, read, text) != "" {
		return ErrDraftOnPrompt
	}
	if t.tmux(ctx, "load-buffer", "-b", buf, file).ExitCode != 0 {
		return ErrNotSubmitted
	}
	paste := []string{"paste-buffer", "-b", buf, "-t", tmuxTarget(pane)}
	if t.rawPaste(ctx, handle, pane) {
		paste = []string{"paste-buffer", "-r", "-b", buf, "-t", tmuxTarget(pane)}
	}
	if t.tmux(ctx, paste...).ExitCode != 0 {
		return ErrNotSubmitted
	}
	t.tmux(ctx, "delete-buffer", "-b", buf)
	return t.submitTyped(ctx, pane)
}

// submitTyped presses Enter and confirms pickup against the pane just before
// each nudge, using the same policy for an initial paste and a pending resend.
func (t *tmux) submitTyped(ctx context.Context, pane string) error {
	// The paste, or a chip it renders during the settle before Enter, changes
	// the pane. The baseline is read inside the nudge, just before each Enter,
	// so only a change after the submit proves the brief was picked up.
	var before string
	return confirmPickup(&t.d, Tmux, func(time.Duration) (bool, error) {
		return t.pane(ctx, pane) != before, nil
	}, func() {
		before = t.pane(ctx, pane)
		t.tmux(ctx, "send-keys", "-t", tmuxTarget(pane), "C-m")
	})
}

// rawPaste reports whether the pane's foreground process is a TUI that needs
// its line feeds pasted as they are (harness.RawPaste). The process, not the
// pane text, decides: a running session shows no stable marker. tmux can
// report success for an absent exact target, so verify the reported names too.
func (t *tmux) rawPaste(ctx context.Context, handle, pane string) bool {
	r := t.tmux(ctx, "display-message", "-p", "-t", tmuxTarget(pane), "#{session_name}:#{window_name}\t#{pane_current_command}")
	if r.ExitCode != 0 {
		return false
	}
	reported, command, ok := strings.Cut(strings.TrimRight(r.Stdout, "\n"), "\t")
	if !ok || reported != handle {
		return false
	}
	h, ok := harness.ForBinary(strings.TrimSpace(command))
	return ok && h.RawPaste()
}

// ReadPane: an empty target would capture the CALLER's pane, so a slot with
// no handle yields nothing. A positive window includes scrollback; tmux joins
// soft wraps before we select the last requested rows.
func (t *tmux) ReadPane(ctx context.Context, slot, handle string, lines int) (PaneRead, error) {
	if handle == "" {
		return PaneRead{}, nil
	}
	pane, err := t.agentPane(ctx, handle)
	if err != nil {
		return PaneRead{}, err
	}
	args := []string{"capture-pane", "-pJ", "-t", tmuxTarget(pane)}
	if lines > 0 {
		args = append(args, "-S", "-")
	}
	r := t.tmux(ctx, args...)
	if r.ExitCode != 0 {
		return PaneRead{}, tmuxPaneErr("capture-pane", r)
	}
	return paneRead(r.Stdout, lines, true, true), nil
}

// tmuxPaneErr is a failed pane query, ErrPaneGone when tmux says it is gone.
func tmuxPaneErr(cmd string, r Result) error {
	msg := strings.TrimSpace(r.Stderr)
	if tmuxGone(msg) {
		return fmt.Errorf("%w: tmux %s: %s", ErrPaneGone, cmd, msg)
	}
	return fmt.Errorf("tmux %s failed (exit %d): %s", cmd, r.ExitCode, msg)
}

// tmuxGone reads tmux's stderr for a target or server that no longer exists.
// Socket connection errors prove nothing: a different TMUX_TMPDIR or socket
// permissions can hide a live server from both capture-pane and list-windows.
func tmuxGone(msg string) bool {
	for _, m := range []string{"can't find window", "can't find pane", "can't find session", "no server running"} {
		if strings.Contains(msg, m) {
			return true
		}
	}
	return false
}

// draftPane captures with styling (-e); composerClass drops the dim runs, so a ghost
// suggestion is not mistaken for typed text; plain text when that capture fails.
func (t *tmux) draftPane(ctx context.Context, window string) string {
	r := t.tmux(ctx, "capture-pane", "-pJe", "-t", tmuxTarget(window))
	if r.ExitCode == 0 && strings.TrimSpace(r.Stdout) != "" {
		return r.Stdout
	}
	return t.pane(ctx, window)
}

// Status: tmux has no native agent state, so the classifier decides from
// pane text and movement alone.
func (t *tmux) Status(ctx context.Context, slot, handle string) AgentStatus { return AgentStatus{} }

// agentPIDFormat is the pid of the agent's pane (see agentPane), empty when that
// pane has closed or was moved to another window, where the agent can still run:
// the P: loop sees this window's panes only. pane_pid alone is the active pane's, which can be a human's.
const agentPIDFormat = "#{?" + agentPaneOption + ",#{P:#{?#{==:#{pane_id},#{" + agentPaneOption + "}},#{pane_pid},}},#{pane_pid}}"

// windowPID is the agent's PID in the window with that exact name, 0 when its
// pane is no longer there and only others are left. Exact match:
// a bare -t target would also take a prefix, so `w1` could be answered by
// `w10`. Only a successful listing without the window, or tmux saying the
// target or server does not exist, is presentGone; any other failure is
// presentUnknown. The third result retains a failed query's diagnostic.
func (t *tmux) windowPID(ctx context.Context, handle string) (int, presence, string) {
	session, name, _ := strings.Cut(handle, ":")
	r := t.tmux(ctx, "list-windows", "-t", tmuxTarget(session), "-F", "#{window_name} "+agentPIDFormat)
	if r.ExitCode != 0 {
		if tmuxGone(r.Stderr) {
			return 0, presentGone, ""
		}
		return 0, presentUnknown, strings.TrimSpace(r.Stderr)
	}
	for _, line := range strings.Split(r.Stdout, "\n") {
		if window, pid, _ := strings.Cut(line, " "); window == name {
			n, _ := strconv.Atoi(strings.TrimSpace(pid))
			return n, presentYes, ""
		}
	}
	return 0, presentGone, ""
}

// Kill destroys the slot's window and proves it is gone: it records the agent
// pane's PID and its descendants first (claude plus its MCP children) and fails
// unless the window no longer exists and every recorded PID has exited. A
// swallowed failure here would leave the old session running beside the next
// one in the same worktree. A query that cannot answer, before or after the
// close, proves nothing.
func (t *tmux) Kill(ctx context.Context, slot, handle string) error {
	if handle == "" {
		return nil
	}
	var pids []int
	var missingSocket string
	probe := func() (int, presence) {
		pid, p, msg := t.windowPID(ctx, handle)
		if strings.Contains(msg, "error connecting to ") && strings.Contains(msg, "(No such file or directory)") {
			// A different TMUX_TMPDIR can hide a live server. Keep this
			// unknown; retain tmux's socket path only for the refusal hint.
			missingSocket = msg
		}
		return pid, p
	}
	pid, before := probe()
	if pid != 0 {
		var err error
		pids, err = t.d.processTree(pid)
		if err != nil {
			return fmt.Errorf("slot '%s' previous session could not be verified (window %s): %w; not spawning a second one", slot, handle, err)
		}
	}
	out, err := runKill(killSteps{
		deps: &t.d, procs: observeProcesses(t.d, pids), unverifiedBefore: before == presentUnknown,
		close: func() error { t.tmux(ctx, "kill-window", "-t", tmuxTarget(handle)); return nil },
		gone: func() presence {
			_, p := probe()
			return p
		},
	})
	if err != nil {
		return err
	}
	err = out.err(slot, "tmux", "window "+handle)
	if err != nil && missingSocket != "" {
		return fmt.Errorf("%w; check TMUX_TMPDIR and the socket path tried: %s", err, missingSocket)
	}
	return err
}

func pidSuffix(alive []int) string {
	if len(alive) == 0 {
		return ""
	}
	return ", pids" + pidList(alive)
}

// OperatorOpts describes the operator window `worker session ensure` opens
// when the orchestrator is not inside tmux.
type OperatorOpts struct {
	Session     string
	Root        string // the project root, the window's cwd
	Command     string // what the operator window runs
	Instruction string // file pasted into it once it boots; "" for none
	BootTimeout int
}

// Operator hosts can open an operator window (tmux only: herdr has nothing to
// hand off to, since worker tabs open in the caller's own workspace).
type Operator interface {
	EnsureOperator(ctx context.Context, o OperatorOpts) error
}

// Operator failures, distinguished so the verb can word its hint.
var (
	ErrOperatorSession = fmt.Errorf("could not create the tmux session")
	ErrOperatorWindow  = fmt.Errorf("could not create the operator window")
	ErrOperatorBoot    = fmt.Errorf("the operator session did not come up")
	ErrOperatorSend    = fmt.Errorf("the operator never picked up its instruction")
)

// EnsureOperator spawns an operator window, starts the operator command in it
// and, with an instruction file, pastes it once the UI is up. An existing
// operator window is replaced, not stacked: a second ensure after an
// interrupted run must not leave two operators.
func (t *tmux) EnsureOperator(ctx context.Context, o OperatorOpts) error {
	if t.tmux(ctx, "has-session", "-t", tmuxTarget(o.Session)).ExitCode != 0 {
		if t.tmux(ctx, "new-session", "-d", "-s", o.Session, "-c", o.Root, "-n", "scratch").ExitCode != 0 {
			return ErrOperatorSession
		}
	}
	for _, name := range strings.Split(t.tmux(ctx, "list-windows", "-t", tmuxTarget(o.Session), "-F", "#{window_name}").Stdout, "\n") {
		if name == "operator" {
			t.tmux(ctx, "kill-window", "-t", tmuxTarget(o.Session+":operator"))
			break
		}
	}
	if t.tmux(ctx, "new-window", "-d", "-t", tmuxTarget(o.Session), "-n", "operator", "-c", o.Root).ExitCode != 0 {
		return ErrOperatorWindow
	}
	target := o.Session + ":operator"
	if r := t.tmux(ctx, "send-keys", "-t", tmuxTarget(target), o.Command, "C-m"); r.ExitCode != 0 {
		return fmt.Errorf("tmux send-keys failed for the operator window: %s", strings.TrimSpace(r.Stderr))
	}
	if o.Instruction == "" {
		return nil
	}
	if ready, derr := t.waitReady(ctx, target, o.BootTimeout); derr != nil {
		return fmt.Errorf("%w: %w", ErrOperatorBoot, derr)
	} else if !ready {
		return ErrOperatorBoot
	}
	if t.sendFile(ctx, target, o.Instruction, "rota-operator") != nil {
		return ErrOperatorSend
	}
	return nil
}
