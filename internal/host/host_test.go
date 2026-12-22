package host

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/l4ci/rota/internal/harness"
	"github.com/l4ci/rota/internal/proc"
)

var bg = context.Background()

func TestNewSelectsByKind(t *testing.T) {
	for kind, want := range map[Kind]Kind{Herdr: Herdr, Tmux: Tmux, Orca: Orca, HerdrCore: HerdrCore} {
		if got := New(kind, Deps{}).Kind(); got != want {
			t.Errorf("New(%q) = %s, want %s", kind, got, want)
		}
	}
}

func TestKindOf(t *testing.T) {
	for in, want := range map[string]Kind{"herdr": Herdr, "tmux": Tmux, "solo": Solo, "subagent": "", "": "", "zellij": ""} {
		if got := KindOf(in); got != want {
			t.Errorf("KindOf(%q) = %q, want %q", in, got, want)
		}
	}
}

// Capabilities is the one place a host's optional sides are discovered. The
// full set is asserted for each kind, so a side dropped from CapabilitiesOf or
// added to a host fails here instead of silently turning a feature off.
func TestCapabilities(t *testing.T) {
	type sides struct {
		Resubmitter, Explainer, Labeler, TurnReader, Watcher, PaneSweeper, Layouter,
		TabOpener, SessionStarter, TabLister, PaneHost, OutputWatcher, Operator, Snapshotter, AgentRecognizer bool
	}
	of := func(c Capabilities) sides {
		return sides{c.Resubmitter != nil, c.Explainer != nil, c.Labeler != nil, c.TurnReader != nil,
			c.Watcher != nil, c.PaneSweeper != nil, c.Layouter != nil, c.TabOpener != nil,
			c.SessionStarter != nil, c.TabLister != nil, c.PaneHost != nil, c.OutputWatcher != nil,
			c.Operator != nil, c.Snapshotter != nil, c.AgentRecognizer != nil}
	}
	want := map[Kind]sides{
		Herdr: {Resubmitter: true, Explainer: true, Labeler: true, TurnReader: true, Watcher: true,
			PaneSweeper: true, Layouter: true, TabOpener: true, SessionStarter: true, TabLister: true,
			PaneHost: true, OutputWatcher: true, Snapshotter: true, AgentRecognizer: true},
		Tmux: {Resubmitter: true, TabOpener: true, PaneHost: true, Operator: true, Snapshotter: true},
	}
	for kind, w := range want {
		if got := of(New(kind, Deps{}).Capabilities()); got != w {
			t.Errorf("%s capabilities = %+v, want %+v", kind, got, w)
		}
	}
}

func TestParallelPoll(t *testing.T) {
	for _, k := range PaneKinds {
		if got, want := New(k, Deps{}).Capabilities().ParallelPoll, k == Tmux || k == Herdr; got != want {
			t.Errorf("%s ParallelPoll = %v, want %v", k, got, want)
		}
		if New(k, deps(&fake{}, nil, &clock{})).Capabilities().ParallelPoll {
			t.Errorf("%s: injected runner must stay serial", k)
		}
	}
}

func TestTmuxInSession(t *testing.T) {
	f := &fake{}
	c := &clock{}
	cases := []struct {
		dispatch Kind
		env      map[string]string
		want     bool
	}{
		{"tmux", map[string]string{}, false},
		{"tmux", map[string]string{"TMUX": "/tmp/tmux-1/default,1,0"}, true},
	}
	for _, tc := range cases {
		if got := New(tc.dispatch, deps(f, tc.env, c)).InSession(); got != tc.want {
			t.Errorf("%s %v: InSession = %v, want %v", tc.dispatch, tc.env, got, tc.want)
		}
	}
	if len(f.calls) != 0 {
		t.Errorf("InSession must not run commands, ran %v", f.calls)
	}
}

func TestRequire(t *testing.T) {
	d := deps(&fake{}, nil, &clock{})
	d.LookPath = func(string) (string, error) { return "", fmt.Errorf("nope") }
	if err := New("herdr", d).Require(); err == nil || err.Error() != "herdr is not installed" {
		t.Errorf("herdr Require = %v", err)
	}
	if err := New("tmux", d).Require(); err == nil || err.Error() != "tmux is not installed" {
		t.Errorf("tmux Require = %v", err)
	}
}

func TestWhere(t *testing.T) {
	f := &fake{handler: func(string, []string) Result { return Result{Stdout: "main\n"} }}
	if got := New("tmux", deps(f, nil, &clock{})).Where(); got != "main" {
		t.Errorf("tmux Where = %q", got)
	}
	f.handler = func(string, []string) Result { return Result{ExitCode: 1} }
	if got := New("tmux", deps(f, nil, &clock{})).Where(); got != "?" {
		t.Errorf("tmux Where on failure = %q", got)
	}
	if got := New("herdr", deps(f, map[string]string{"HERDR_WORKSPACE_ID": "w9"}, &clock{})).Where(); got != "herdr workspace w9" {
		t.Errorf("herdr Where = %q", got)
	}
}

func TestAgentName(t *testing.T) {
	if got := AgentName("w1", "w9:t7"); got != "rota-w1-w9-t7" {
		t.Errorf("AgentName = %q", got)
	}
}

func TestLaunchArgs(t *testing.T) {
	kind, env, args, err := LaunchArgs(`FOO=bar BAZ=1 /usr/bin/claude --model sonnet --dangerously-skip-permissions`)
	if err != nil || kind != harness.Claude || !reflect.DeepEqual(env, []string{"FOO=bar", "BAZ=1"}) ||
		!reflect.DeepEqual(args, []string{"--model", "sonnet", "--dangerously-skip-permissions"}) {
		t.Errorf("LaunchArgs = %q %q %q %v", kind, env, args, err)
	}
	for _, bad := range []string{"gemini --yolo", "", `claude "oops`, "FOO=1", "FOO=1 /bin/sh -c claude"} {
		if _, _, _, err := LaunchArgs(bad); err == nil {
			t.Errorf("LaunchArgs(%q) should fail", bad)
		}
	}
}

func TestLaunchArgsKindFromBasename(t *testing.T) {
	kind, env, args, err := LaunchArgs(`A=1 /opt/bin/codex --model gpt-x --no-daemon`)
	if err != nil || kind != harness.Codex || !reflect.DeepEqual(env, []string{"A=1"}) ||
		!reflect.DeepEqual(args, []string{"--model", "gpt-x", "--no-daemon"}) {
		t.Errorf("LaunchArgs = %q %q %q %v", kind, env, args, err)
	}
}

func TestJget(t *testing.T) {
	doc := `{"result":{"tab":{"tab_id":"w9:t7"},"n":3,"nil":null,"ok":true}}`
	for path, want := range map[string]string{
		"result.tab.tab_id": "w9:t7", "result.n": "3", "result.nil": "", "result.ok": "true", "result.x.y": "", "a": "",
	} {
		if got := jget(doc, path); got != want {
			t.Errorf("jget(%s) = %q, want %q", path, got, want)
		}
	}
	if jget("not json", "a") != "" {
		t.Error("bad JSON must read as empty")
	}
}

// ── tmux ────────────────────────────────────────────────────────────────────

func TestTmuxSpawn(t *testing.T) {
	booted := false
	f := &fake{handler: func(name string, a []string) Result {
		checkTmuxTarget(t, a, "=rota:", "=rota:=w1")
		switch a[0] {
		case "has-session":
			return Result{ExitCode: 1}
		case "capture-pane":
			if booted {
				return Result{Stdout: "? for shortcuts"}
			}
			booted = true
			return Result{Stdout: "$ "}
		}
		return Result{}
	}}
	c := &clock{}
	h := New("tmux", deps(f, nil, c))
	got, err := h.Spawn(bg, SpawnOpts{Slot: "w1", Session: "rota", Cwd: "/wt", Env: []string{"CLAUDE_CONFIG_DIR=/acct"}, Launch: "claude --model sonnet", BootTimeout: 10})
	if err != nil || got != "rota:w1" {
		t.Fatalf("Spawn = %q, %v", got, err)
	}
	for _, want := range []string{
		"tmux new-session -d -s rota -c /wt",
		"tmux new-window -d -t =rota: -n w1 -c /wt",
		"tmux send-keys -t =rota:=w1 CLAUDE_CONFIG_DIR='/acct' claude --model sonnet C-m",
	} {
		if !strings.Contains(f.log(), want) {
			t.Errorf("missing call %q in\n%s", want, f.log())
		}
	}
}

func TestTmuxSpawnTimesOut(t *testing.T) {
	f := &fake{handler: func(_ string, a []string) Result {
		if a[0] == "capture-pane" {
			return Result{Stdout: "$ "}
		}
		return Result{}
	}}
	_, err := New("tmux", deps(f, nil, &clock{})).Spawn(bg, SpawnOpts{Slot: "w1", Session: "rota", Cwd: "/wt", Launch: "claude", BootTimeout: 4})
	if err == nil || err.Error() != "slot 'w1' session did not come up within 4s" {
		t.Errorf("err = %v", err)
	}
}

func TestTmuxSpawnStopsOnCancelledContext(t *testing.T) {
	f := &fake{handler: func(_ string, a []string) Result {
		if a[0] == "capture-pane" {
			return Result{Stdout: "$ "}
		}
		return Result{}
	}}
	ctx, cancel := context.WithCancel(bg)
	cancel()
	c := &clock{}
	_, err := New("tmux", deps(f, nil, c)).Spawn(ctx, SpawnOpts{Slot: "w1", Session: "rota", Cwd: "/wt", Launch: "claude", BootTimeout: 60})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	if strings.Contains(err.Error(), "startup dialog") {
		t.Errorf("err = %v, a cancel is not a startup dialog", err)
	}
	if n := strings.Count(f.log(), "capture-pane"); n > 1 {
		t.Errorf("capture-pane ran %d times after cancel, want at most 1", n)
	}
}

func TestTmuxSpawnWindowFailure(t *testing.T) {
	f := &fake{handler: func(_ string, a []string) Result {
		if a[0] == "new-window" {
			return Result{ExitCode: 1, Stderr: "no space\n"}
		}
		return Result{}
	}}
	_, err := New("tmux", deps(f, nil, &clock{})).Spawn(bg, SpawnOpts{Slot: "w1", Session: "rota", Cwd: "/wt", Launch: "claude", BootTimeout: 4})
	if err == nil || err.Error() != "tmux new-window failed for slot 'w1': no space" {
		t.Errorf("err = %v", err)
	}
}

// A state-changing tmux command that fails reports itself, with its stderr,
// and never falls through to a boot timeout.
func TestTmuxSpawnCommandFailures(t *testing.T) {
	for _, cmd := range []string{"new-session", "new-window", "send-keys"} {
		f := &fake{handler: func(_ string, a []string) Result {
			switch a[0] {
			case "has-session":
				return Result{ExitCode: 1}
			case cmd:
				return Result{ExitCode: 1, Stderr: "boom\n"}
			case "capture-pane":
				return Result{Stdout: "$ "}
			}
			return Result{}
		}}
		_, err := New("tmux", deps(f, nil, &clock{})).Spawn(bg, SpawnOpts{Slot: "w1", Session: "rota", Cwd: "/wt", Launch: "claude", BootTimeout: 4})
		want := "tmux " + cmd + " failed for slot 'w1': boom"
		if err == nil || err.Error() != want {
			t.Errorf("%s: err = %v, want %q", cmd, err, want)
		}
		if err != nil && strings.Contains(err.Error(), "did not come up") {
			t.Errorf("%s: reported as boot timeout: %v", cmd, err)
		}
	}
}

// send-keys fails after new-window succeeded: the window exists, so the handle
// comes back with the error and the caller can record and reap it.
func TestTmuxSpawnSendKeysFailureReturnsHandle(t *testing.T) {
	f := &fake{handler: func(_ string, a []string) Result {
		if a[0] == "send-keys" {
			return Result{ExitCode: 1}
		}
		return Result{}
	}}
	h, err := New("tmux", deps(f, nil, &clock{})).Spawn(bg, SpawnOpts{Slot: "w1", Session: "rota", Cwd: "/wt", Launch: "claude", BootTimeout: 4})
	if err == nil || err.Error() != "tmux send-keys failed for slot 'w1'" {
		t.Errorf("err = %v", err)
	}
	if h != "rota:w1" {
		t.Errorf("handle = %q, want rota:w1", h)
	}
}

func TestTmuxEnsureOperatorSendKeysFailure(t *testing.T) {
	f := &fake{handler: func(_ string, a []string) Result {
		if a[0] == "send-keys" {
			return Result{ExitCode: 1, Stderr: "no pane\n"}
		}
		return Result{}
	}}
	err := New("tmux", deps(f, nil, &clock{})).(Operator).EnsureOperator(bg, OperatorOpts{Session: "s", Root: "/p", Instruction: "/x", BootTimeout: 4})
	if err == nil || err.Error() != "tmux send-keys failed for the operator window: no pane" || errors.Is(err, ErrOperatorBoot) {
		t.Errorf("err = %v", err)
	}
}

func TestTmuxSend(t *testing.T) {
	file := filepath.Join(t.TempDir(), "p.md")
	os.WriteFile(file, []byte("hi"), 0o644)
	changed := false
	f := &fake{handler: func(_ string, a []string) Result {
		checkTmuxTarget(t, a, "=rota:", "=rota:=w1")
		switch a[0] {
		case "send-keys":
			changed = true
		case "capture-pane":
			if changed {
				return Result{Stdout: "after"}
			}
			return Result{Stdout: "before"}
		}
		return Result{}
	}}
	if err := New("tmux", deps(f, nil, &clock{})).Send(bg, "w1", "rota:w1", file); err != nil {
		t.Fatalf("Send = %v", err)
	}
	for _, want := range []string{"tmux load-buffer -b rota-w1 " + file, "tmux paste-buffer -b rota-w1 -t =rota:=w1", "tmux delete-buffer -b rota-w1", "tmux send-keys -t =rota:=w1 C-m"} {
		if !strings.Contains(f.log(), want) {
			t.Errorf("missing %q in\n%s", want, f.log())
		}
	}
}

// The paste itself changes the pane (a collapsed paste chip). Pickup must be
// judged against the pane after the paste, so an Enter that submits nothing
// is pressed again and finally refused.
func TestTmuxSendEnterSwallowedAfterPaste(t *testing.T) {
	file := filepath.Join(t.TempDir(), "p.md")
	os.WriteFile(file, []byte("hi"), 0o644)
	pasted := false
	f := &fake{handler: func(_ string, a []string) Result {
		switch a[0] {
		case "paste-buffer":
			pasted = true
		case "capture-pane":
			if pasted {
				return Result{Stdout: "[Pasted text #1]"}
			}
			return Result{Stdout: "before"}
		}
		return Result{}
	}}
	err := New("tmux", deps(f, nil, &clock{})).Send(bg, "w1", "rota:w1", file)
	if err != ErrNotSubmitted {
		t.Fatalf("Send = %v, want ErrNotSubmitted", err)
	}
	if n := f.count("tmux send-keys"); n != 4 {
		t.Errorf("Enter pressed %d times, want 4", n)
	}
}

// The paste chip can render during the settle before Enter, after the paste
// returned. A baseline read before that settle would count it as pickup.
func TestTmuxSendChipRendersDuringSettle(t *testing.T) {
	file := filepath.Join(t.TempDir(), "p.md")
	os.WriteFile(file, []byte("hi"), 0o644)
	pasted, chip := false, false
	f := &fake{handler: func(_ string, a []string) Result {
		switch a[0] {
		case "paste-buffer":
			pasted = true
		case "capture-pane":
			if chip {
				return Result{Stdout: "[Pasted text #1]"}
			}
			return Result{Stdout: "before"}
		}
		return Result{}
	}}
	d := deps(f, nil, &clock{})
	d.Sleep = func(time.Duration) {
		if pasted {
			chip = true
		}
	}
	if err := New("tmux", d).Send(bg, "w1", "rota:w1", file); err != ErrNotSubmitted {
		t.Fatalf("Send = %v, want ErrNotSubmitted", err)
	}
	if n := f.count("tmux send-keys"); n != 4 {
		t.Errorf("Enter pressed %d times, want 4", n)
	}
}

// A pane that changes only once Enter lands is picked up on the first attempt.
func TestTmuxSendPickupAfterFirstEnter(t *testing.T) {
	file := filepath.Join(t.TempDir(), "p.md")
	os.WriteFile(file, []byte("hi"), 0o644)
	pasted, entered := false, false
	f := &fake{handler: func(_ string, a []string) Result {
		switch a[0] {
		case "paste-buffer":
			pasted = true
		case "send-keys":
			entered = true
		case "capture-pane":
			switch {
			case entered:
				return Result{Stdout: "working"}
			case pasted:
				return Result{Stdout: "[Pasted text #1]"}
			}
			return Result{Stdout: "before"}
		}
		return Result{}
	}}
	if err := New("tmux", deps(f, nil, &clock{})).Send(bg, "w1", "rota:w1", file); err != nil {
		t.Fatalf("Send = %v", err)
	}
	if n := f.count("tmux send-keys"); n != 1 {
		t.Errorf("Enter pressed %d times, want 1", n)
	}
}

// OpenCode's TUI drops the CRs tmux pastes in place of line breaks, which
// flattens a brief to one line; paste-buffer -r keeps them. The pane's own
// foreground process says which TUI is there.
func TestTmuxSendPastesRawIntoOpenCode(t *testing.T) {
	file := filepath.Join(t.TempDir(), "p.md")
	os.WriteFile(file, []byte("a\nb"), 0o644)
	for _, c := range []struct {
		name, reported, paste string
		exit                  int
	}{
		{"opencode", "rota:w1\topencode", "tmux paste-buffer -r -b rota-w1 -t =rota:=w1", 0},
		{"claude", "rota:w1\tclaude", "tmux paste-buffer -b rota-w1 -t =rota:=w1", 0},
		{"codex", "rota:w1\tcodex", "tmux paste-buffer -b rota-w1 -t =rota:=w1", 0},
		{"empty", "rota:w1\t", "tmux paste-buffer -b rota-w1 -t =rota:=w1", 0},

		// tmux 3.4 display-message can succeed for an absent exact target.
		{"missing window", "rota:w10\topencode", "tmux paste-buffer -b rota-w1 -t =rota:=w1", 0},
		{"missing session", "rota2:w1\topencode", "tmux paste-buffer -b rota-w1 -t =rota:=w1", 0},
		{"failed query", "rota:w1\topencode", "tmux paste-buffer -b rota-w1 -t =rota:=w1", 1},
	} {
		changed := false
		f := &fake{handler: func(_ string, a []string) Result {
			checkTmuxTarget(t, a, "=rota:", "=rota:=w1")
			switch a[0] {
			case "display-message":
				if got := a[len(a)-1]; got != "#{session_name}:#{window_name}\t#{pane_current_command}" {
					t.Errorf("foreground query format = %q", got)
				}
				return Result{Stdout: c.reported + "\n", ExitCode: c.exit}
			case "send-keys":
				changed = true
			case "capture-pane":
				if changed {
					return Result{Stdout: "after"}
				}
				return Result{Stdout: "before"}
			}
			return Result{}
		}}
		if err := New("tmux", deps(f, nil, &clock{})).Send(bg, "w1", "rota:w1", file); err != nil {
			t.Fatalf("%q: Send = %v", c.name, err)
		}
		if !strings.Contains(f.log(), c.paste+"\n") && !strings.HasSuffix(f.log(), c.paste) {
			t.Errorf("%q: want %q in\n%s", c.name, c.paste, f.log())
		}
		if c.name != "opencode" && strings.Contains(f.log(), "paste-buffer -r") {
			t.Errorf("%q: pasted raw:\n%s", c.name, f.log())
		}
	}
}

func TestTmuxSendPasteFails(t *testing.T) {
	f := &fake{handler: func(_ string, a []string) Result {
		if a[0] == "paste-buffer" {
			return Result{ExitCode: 1}
		}
		return Result{}
	}}
	file := filepath.Join(t.TempDir(), "brief.md")
	os.WriteFile(file, []byte("go"), 0o644)
	if err := New("tmux", deps(f, nil, &clock{})).Send(bg, "w1", "rota:w1", file); err != ErrNotSubmitted {
		t.Errorf("Send = %v", err)
	}
	if f.count("tmux send-keys") != 0 {
		t.Error("must not press Enter after a failed paste")
	}
}

func TestTmuxCaptureAndStatus(t *testing.T) {
	f := &fake{handler: func(_ string, a []string) Result {
		checkTmuxTarget(t, a, "=rota:", "=rota:=w1")
		return Result{Stdout: "CALLER PANE"}
	}}
	h := New("tmux", deps(f, nil, &clock{}))
	if got, err := h.ReadPane(bg, "w1", "rota:w1", 40); got.Text != "CALLER PANE" || err != nil || !strings.Contains(f.log(), "capture-pane -pJ -t =rota:=w1") {
		t.Errorf("capture call wrong: %s", f.log())
	}
	if h.Status(bg, "w1", "rota:w1") != (AgentStatus{}) {
		t.Error("tmux has no native status")
	}
}

func windows(list string) func(string, []string) Result {
	return func(_ string, a []string) Result {
		if a[0] == "list-windows" {
			return Result{Stdout: list}
		}
		return Result{}
	}
}

func TestTmuxKillExactWindowMatch(t *testing.T) {
	// w10 exists but w1 does not: neither the proof query nor the close
	// may resolve a prefix to another worker.
	f := &fake{handler: func(_ string, a []string) Result {
		checkTmuxTarget(t, a, "=rota:", "=rota:=w1")
		if a[0] == "list-windows" {
			return Result{Stdout: "w10 4242\nother 1\n"}
		}
		return Result{ExitCode: 1, Stderr: "can't find window: w1"}
	}}
	d := deps(f, nil, &clock{})
	d.Tree = func(pid int) []int {
		t.Errorf("must not collect another window's pid %d", pid)
		return nil
	}
	if err := New("tmux", d).Kill(bg, "w1", "rota:w1"); err != nil {
		t.Fatalf("Kill = %v", err)
	}
}

func TestTmuxKillProvesWindowGone(t *testing.T) {
	var killed bool
	f := &fake{}
	f.handler = func(_ string, a []string) Result {
		switch a[0] {
		case "kill-window":
			killed = true
			return Result{}
		case "list-windows":
			if killed {
				return Result{}
			}
			return Result{Stdout: "w1 4242\n"}
		}
		return Result{}
	}
	d := deps(f, nil, &clock{})
	var treeOf int
	d.Tree = func(p int) []int { treeOf = p; return []int{p, p + 1} }
	if err := New("tmux", d).Kill(bg, "w1", "rota:w1"); err != nil {
		t.Fatalf("Kill = %v", err)
	}
	if treeOf != 4242 {
		t.Errorf("pid tree taken from %d, want the pane pid 4242, before the close", treeOf)
	}
	if !strings.Contains(f.log(), "tmux kill-window -t =rota:=w1") {
		t.Errorf("no kill-window: %s", f.log())
	}
}

func TestTmuxKillSurvivingWindowIsAnError(t *testing.T) {
	f := &fake{handler: windows("w1 4242\n")} // kill-window changes nothing
	c := &clock{}
	d := deps(f, nil, c)
	d.Alive = func(p int) bool { return p == 4242 }
	err := New("tmux", d).Kill(bg, "w1", "rota:w1")
	want := "slot 'w1' previous session is still running (window rota:w1, pids 4242); not spawning a second one"
	if err == nil || err.Error() != want {
		t.Fatalf("Kill = %v, want %q", err, want)
	}
	if c.slept.Seconds() != 2 { // KillWait 3 -> two sleeps between three checks
		t.Errorf("slept %v, want 2s", c.slept)
	}
}

func TestTmuxKillSurvivingPidIsAnError(t *testing.T) {
	var killed bool
	f := &fake{}
	f.handler = func(_ string, a []string) Result {
		if a[0] == "kill-window" {
			killed = true
		}
		if a[0] == "list-windows" && !killed {
			return Result{Stdout: "w1 77\n"}
		}
		return Result{}
	}
	d := deps(f, nil, &clock{})
	d.Alive = func(p int) bool { return p == 77 }
	if err := New("tmux", d).Kill(bg, "w1", "rota:w1"); err == nil || !strings.Contains(err.Error(), "pids 77") {
		t.Fatalf("a window that is gone with a live pid must still fail: %v", err)
	}
}

func TestTmuxKillTransportFailureIsUnproven(t *testing.T) {
	down := Result{ExitCode: 1, Stderr: "host transport unreachable"}
	t.Run("before and after", func(t *testing.T) {
		f := &fake{handler: func(string, []string) Result { return down }}
		err := New("tmux", deps(f, nil, &clock{})).Kill(bg, "w1", "rota:w1")
		if err == nil || !strings.Contains(err.Error(), "could not be verified") {
			t.Fatalf("Kill = %v, want unverified error", err)
		}
	})
	t.Run("before only", func(t *testing.T) {
		// The first listing fails (no pid evidence); later ones show it gone.
		n := 0
		f := &fake{handler: func(_ string, a []string) Result {
			if a[0] == "list-windows" {
				if n++; n == 1 {
					return down
				}
			}
			return Result{}
		}}
		err := New("tmux", deps(f, nil, &clock{})).Kill(bg, "w1", "rota:w1")
		if err == nil || !strings.Contains(err.Error(), "no process evidence") {
			t.Fatalf("Kill = %v, want no-evidence error", err)
		}
	})
	t.Run("after only", func(t *testing.T) {
		killed := false
		f := &fake{handler: func(_ string, a []string) Result {
			switch a[0] {
			case "kill-window":
				killed = true
			case "list-windows":
				if killed {
					return down
				}
				return Result{Stdout: "w1 4242\n"}
			}
			return Result{}
		}}
		err := New("tmux", deps(f, nil, &clock{})).Kill(bg, "w1", "rota:w1")
		if err == nil || !strings.Contains(err.Error(), "failed after the close") {
			t.Fatalf("Kill = %v, want failed-after error", err)
		}
	})
}

func TestKillEmptyHandleIsNoop(t *testing.T) {
	f := &fake{handler: func(string, []string) Result { t.Error("ran a command"); return Result{} }}
	for _, d := range []Kind{Tmux, Herdr} {
		if err := New(d, deps(f, nil, &clock{})).Kill(bg, "w1", ""); err != nil {
			t.Errorf("%s Kill with no handle = %v", d, err)
		}
	}
}

// ── herdr ───────────────────────────────────────────────────────────────────

var herdrEnv = map[string]string{"HERDR_ENV": "1", "HERDR_WORKSPACE_ID": "w9"}

const tabCreated = `{"id":"cli","result":{"type":"tab_created","tab":{"tab_id":"w9:t7"},"root_pane":{"pane_id":"w9:p17"}}}`

func herdrErr(code string) string {
	return fmt.Sprintf(`{"error":{"code":%q,"message":"fake"},"id":"cli"}`, code)
}

func agentJSON(status string) string {
	return fmt.Sprintf(`{"id":"cli","result":{"agent":{"agent_status":%q,"pane_id":"w9:p17"}}}`, status)
}

func TestHerdrSpawn(t *testing.T) {
	f := &fake{handler: func(_ string, a []string) Result {
		if a[0] == "tab" {
			return Result{Stdout: tabCreated}
		}
		return Result{Stdout: agentJSON("idle")}
	}}
	h := New("herdr", deps(f, herdrEnv, &clock{}))
	got, err := h.Spawn(bg, SpawnOpts{Slot: "w1", Cwd: "/wt", Env: []string{"CLAUDE_CONFIG_DIR=/acct/one"}, Launch: "FOO=1 claude --model sonnet --dangerously-skip-permissions", BootTimeout: 60})
	if err != nil || got != "w9:t7" {
		t.Fatalf("Spawn = %q, %v", got, err)
	}
	want := []string{
		"herdr tab create --workspace w9 --cwd /wt --label w1 --no-focus --env FOO=1 --env CLAUDE_CONFIG_DIR=/acct/one",
		"herdr agent start rota-w1-w9-t7 --kind claude --pane w9:p17 --timeout 60000 -- --model sonnet --dangerously-skip-permissions",
	}
	if !reflect.DeepEqual(f.calls, want) {
		t.Errorf("calls =\n%s\nwant\n%s", strings.Join(f.calls, "\n"), strings.Join(want, "\n"))
	}
}

func TestHerdrSpawnRejectsUnknownLaunch(t *testing.T) {
	f := &fake{handler: func(string, []string) Result { t.Error("ran a command"); return Result{} }}
	_, err := New("herdr", deps(f, herdrEnv, &clock{})).Spawn(bg, SpawnOpts{Slot: "w1", Launch: "gemini --yolo", BootTimeout: 5})
	if err == nil || !strings.Contains(err.Error(), "must run one of them, got: gemini --yolo") {
		t.Errorf("err = %v", err)
	}
}

// A codex launch: the tab gets CODEX_HOME and no CLAUDE_CONFIG_DIR, and agent
// start runs with --kind codex.
func TestHerdrSpawnCodex(t *testing.T) {
	f := &fake{handler: func(_ string, a []string) Result {
		if a[0] == "tab" {
			return Result{Stdout: tabCreated}
		}
		return Result{Stdout: agentJSON("idle")}
	}}
	h := New("herdr", deps(f, herdrEnv, &clock{}))
	got, err := h.Spawn(bg, SpawnOpts{Slot: "w1", Cwd: "/wt", Env: []string{"CODEX_HOME=/cd/rota/codex/w1"},
		Launch: "codex --model gpt-x --dangerously-bypass-approvals-and-sandbox --no-daemon", BootTimeout: 60})
	if err != nil || got != "w9:t7" {
		t.Fatalf("Spawn = %q, %v", got, err)
	}
	want := []string{
		"herdr tab create --workspace w9 --cwd /wt --label w1 --no-focus --env CODEX_HOME=/cd/rota/codex/w1",
		"herdr agent start rota-w1-w9-t7 --kind codex --pane w9:p17 --timeout 60000 -- --model gpt-x --dangerously-bypass-approvals-and-sandbox --no-daemon",
	}
	if !reflect.DeepEqual(f.calls, want) {
		t.Errorf("calls =\n%s\nwant\n%s", strings.Join(f.calls, "\n"), strings.Join(want, "\n"))
	}
}

// The slot's account variable is whatever the dispatch put in Env: a tmux
// spawn prefixes the launch line with it, whichever kind's it is.
func TestTmuxSpawnCarriesAccountEnv(t *testing.T) {
	for _, env := range []string{"OPENCODE_CONFIG_DIR", "CODEX_HOME", "CLAUDE_CONFIG_DIR"} {
		f := &fake{handler: func(_ string, a []string) Result {
			if a[0] == "capture-pane" {
				return Result{Stdout: "$ "}
			}
			return Result{}
		}}
		h := New("tmux", deps(f, nil, &clock{}))
		_, _ = h.Spawn(bg, SpawnOpts{Slot: "w1", Session: "rota", Cwd: "/wt", Env: []string{env + "=/acct", "ROTA_SLOT=w1"}, Launch: "opencode", BootTimeout: 1})
		want := "tmux send-keys -t =rota:=w1 " + env + "='/acct' ROTA_SLOT='w1' opencode C-m"
		if !strings.Contains(f.log(), want) {
			t.Errorf("%s: missing %q in\n%s", env, want, f.log())
		}
		for _, other := range []string{"OPENCODE_CONFIG_DIR", "CODEX_HOME", "CLAUDE_CONFIG_DIR"} {
			if other != env && strings.Contains(f.log(), other) {
				t.Errorf("%s spawn carries %s:\n%s", env, other, f.log())
			}
		}
	}
}

func TestHerdrSpawnTabCreateFailures(t *testing.T) {
	for name, res := range map[string]Result{
		"fails":    {ExitCode: 1, Stderr: "boom\n"},
		"no ids":   {Stdout: `{"result":{}}`},
		"bad json": {Stdout: "garbage"},
		"only tab": {Stdout: `{"result":{"tab":{"tab_id":"w9:t7"}}}`},
	} {
		f := &fake{handler: func(string, []string) Result { return res }}
		_, err := New("herdr", deps(f, herdrEnv, &clock{})).Spawn(bg, SpawnOpts{Slot: "w1", Launch: "claude", BootTimeout: 5})
		if err == nil {
			t.Errorf("%s: want error", name)
		}
		if f.count("herdr agent start") != 0 {
			t.Errorf("%s: must not start an agent without a tab", name)
		}
	}
}

func TestHerdrSpawnAnswersStartupDialogs(t *testing.T) {
	dialogs := []string{
		claudeTrustScreen(t),
		"Bypass\n   1. No, exit\n ❯ 2. Yes, I accept\n",
	}
	read, waits := 0, 0
	f := &fake{handler: func(_ string, a []string) Result {
		switch a[0] + " " + a[1] {
		case "tab create":
			return Result{Stdout: tabCreated}
		case "agent start":
			return Result{ExitCode: 1, Stderr: herdrErr("agent_not_ready")}
		case "agent read":
			txt := dialogs[read]
			read++
			return Result{Stdout: txt} // herdr 0.9.x prints pane text, not JSON
		case "agent wait":
			waits++
			if waits == 1 {
				return Result{Stdout: agentJSON("blocked")}
			}
			return Result{Stdout: agentJSON("idle")}
		}
		return Result{}
	}}
	got, err := New("herdr", deps(f, herdrEnv, &clock{})).Spawn(bg, SpawnOpts{Slot: "w1", Cwd: "/wt", Launch: "claude", BootTimeout: 30})
	if err != nil || got != "w9:t7" {
		t.Fatalf("Spawn = %q, %v", got, err)
	}
	if f.count("herdr agent send-keys rota-w1-w9-t7 down enter") != 1 || f.count("herdr agent send-keys rota-w1-w9-t7 enter") != 1 {
		t.Errorf("want two answered dialogs:\n%s", f.log())
	}
	if !strings.Contains(f.log(), "agent wait rota-w1-w9-t7 --until idle --until blocked --timeout 30000") {
		t.Errorf("wait call wrong:\n%s", f.log())
	}
}

func TestHerdrSpawnDialogFailures(t *testing.T) {
	mk := func(pane string, status string) *fake {
		return &fake{handler: func(_ string, a []string) Result {
			switch a[0] + " " + a[1] {
			case "tab create":
				return Result{Stdout: tabCreated}
			case "agent start":
				return Result{ExitCode: 1, Stderr: herdrErr("agent_not_ready")}
			case "agent read":
				return Result{Stdout: pane}
			case "agent wait":
				return Result{Stdout: agentJSON(status)}
			}
			return Result{}
		}}
	}
	opts := SpawnOpts{Slot: "w1", Cwd: "/wt", Launch: "claude", BootTimeout: 5}
	_, err := New("herdr", deps(mk("What is this?\n1. Foo\n", "idle"), herdrEnv, &clock{})).Spawn(bg, opts)
	if err == nil || !strings.Contains(err.Error(), "unrecognised startup dialog in tab w9:t7") {
		t.Errorf("unknown dialog: %v", err)
	}
}

// A just-created tab's shell may not be ready: agent start answers
// agent_pane_busy until it is. Spawn polls instead of failing, creating one tab.
func TestHerdrSpawnWaitsForPaneShell(t *testing.T) {
	busy := 3
	f := &fake{handler: func(_ string, a []string) Result {
		if a[0] == "tab" {
			return Result{Stdout: tabCreated}
		}
		if busy > 0 {
			busy--
			return Result{ExitCode: 1, Stderr: herdrErr("agent_pane_busy")}
		}
		return Result{Stdout: agentJSON("idle")}
	}}
	got, err := New("herdr", deps(f, herdrEnv, &clock{})).Spawn(bg, SpawnOpts{Slot: "w1", Cwd: "/wt", Launch: "claude", BootTimeout: 60})
	if err != nil || got != "w9:t7" {
		t.Fatalf("Spawn = %q, %v", got, err)
	}
	if f.count("herdr tab create") != 1 || f.count("herdr agent start") != 4 {
		t.Errorf("want 1 tab create and 4 agent starts:\n%s", f.log())
	}
	if f.count("herdr tab close") != 0 {
		t.Error("a pane that turned ready must not close its tab")
	}
}

// A pane that never becomes a shell fails within the boot budget and closes its tab.
func TestHerdrSpawnPaneBusyTimesOut(t *testing.T) {
	f := &fake{handler: func(_ string, a []string) Result {
		if a[0] == "tab" {
			return Result{Stdout: tabCreated}
		}
		return Result{ExitCode: 1, Stderr: herdrErr("agent_pane_busy")}
	}}
	_, err := New("herdr", deps(f, herdrEnv, &clock{})).Spawn(bg, SpawnOpts{Slot: "w1", Launch: "claude", BootTimeout: 2})
	if err == nil || !strings.Contains(err.Error(), "agent_pane_busy") {
		t.Errorf("err = %v", err)
	}
	if f.count("herdr tab close w9:t7") != 1 {
		t.Errorf("a failed start must close its tab:\n%s", f.log())
	}
	if n := f.count("herdr agent start"); n < 2 || n > 6 {
		t.Errorf("agent start polled %d times, want a bounded few", n)
	}
}

func TestHerdrSpawnOtherStartFailure(t *testing.T) {
	f := &fake{handler: func(_ string, a []string) Result {
		if a[0] == "tab" {
			return Result{Stdout: tabCreated}
		}
		return Result{ExitCode: 1, Stderr: herdrErr("server_down")}
	}}
	_, err := New("herdr", deps(f, herdrEnv, &clock{})).Spawn(bg, SpawnOpts{Slot: "w1", Launch: "claude", BootTimeout: 5})
	if err == nil || !strings.Contains(err.Error(), "herdr agent start failed for slot 'w1' (w9:t7; tab closed)") {
		t.Errorf("err = %v", err)
	}
	if f.count("herdr tab close w9:t7") != 1 {
		t.Errorf("a failed start must close the tab it created:\n%s", f.log())
	}
	if f.count("herdr agent read") != 0 {
		t.Error("only agent_not_ready may enter the dialog loop")
	}
	if f.count("herdr pane read w9:p17 --source visible --format text") != 1 {
		t.Errorf("failed start must read its visible pane once:\n%s", f.log())
	}
}

func TestHerdrSpawnMissingBinary(t *testing.T) {
	closed := false
	f := &fake{handler: func(_ string, a []string) Result {
		switch a[0] + " " + a[1] {
		case "tab create":
			return Result{Stdout: tabCreated}
		case "agent start":
			return Result{ExitCode: 1, Stderr: "timed out waiting for agent startup"}
		case "pane read":
			if closed {
				t.Error("pane was closed before its error could be read")
			}
			return Result{Stdout: "worker launch\n\nzsh: command not found: codex\n\n$ \n"}
		case "tab close":
			closed = true
			return Result{}
		default:
			t.Fatalf("unexpected command: %v", a)
			return Result{}
		}
	}}
	got, err := New("herdr", deps(f, herdrEnv, &clock{})).Spawn(bg, SpawnOpts{Slot: "w1", Launch: "codex", BootTimeout: 5})
	if err == nil || got != "" {
		t.Fatalf("Spawn = %q, %v, want no handle and a start error", got, err)
	}
	for _, want := range []string{"timed out waiting for agent startup", "zsh: command not found: codex", "missing binary codex", "pane's shell PATH"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not include %q", err, want)
		}
	}
	if !closed {
		t.Error("failed start left its tab open")
	}
}

func TestHerdrSpawnFailurePane(t *testing.T) {
	for _, tc := range []struct {
		name, kind string
		pane       Result
		want       string
		missing    bool
	}{
		{"sh missing claude", "claude", Result{Stdout: "sh: 1: claude: not found\n"}, "sh: 1: claude: not found", true},
		{"empty", "codex", Result{}, "", false},
		{"blank", "codex", Result{Stdout: "\n \t\n"}, "", false},
		{"unreadable", "codex", Result{ExitCode: 1, Stdout: "partial read", Stderr: "read failed"}, "", false},
		{"other startup error", "codex", Result{Stdout: "fatal: login required\n"}, "fatal: login required", false},
		{"different binary", "codex", Result{Stdout: "zsh: command not found: node\n"}, "zsh: command not found: node", false},
		{"binary suffix", "codex", Result{Stdout: "zsh: command not found: codex-helper\n"}, "zsh: command not found: codex-helper", false},
		{"binary prefix", "codex", Result{Stdout: "sh: my-codex: not found\n"}, "sh: my-codex: not found", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			closed := false
			f := &fake{handler: func(_ string, a []string) Result {
				switch a[0] + " " + a[1] {
				case "tab create":
					return Result{Stdout: tabCreated}
				case "agent start":
					return Result{ExitCode: 1, Stderr: "original startup failure"}
				case "pane read":
					if closed {
						t.Error("pane was closed before the diagnostic read")
					}
					return tc.pane
				case "tab close":
					closed = true
					return Result{}
				default:
					t.Fatalf("unexpected command: %v", a)
					return Result{}
				}
			}}
			got, err := New("herdr", deps(f, herdrEnv, &clock{})).Spawn(bg, SpawnOpts{Slot: "w1", Launch: tc.kind, BootTimeout: 5})
			if got != "" || err == nil || !strings.Contains(err.Error(), "original startup failure") {
				t.Fatalf("Spawn = %q, %v, want original error and no handle", got, err)
			}
			if tc.want != "" {
				if !strings.Contains(err.Error(), tc.want) {
					t.Errorf("error %q does not include %q", err, tc.want)
				}
			} else if want := "herdr agent start failed for slot 'w1' (w9:t7; tab closed): original startup failure"; err.Error() != want {
				t.Errorf("error = %q, want %q", err, want)
			}
			if strings.Contains(err.Error(), "missing binary "+tc.kind) != tc.missing {
				t.Errorf("error = %q, want missing binary hint: %v", err, tc.missing)
			}
			if !closed || f.count("herdr tab close w9:t7") != 1 {
				t.Errorf("failed start must close its tab once:\n%s", f.log())
			}
		})
	}
}

func TestStartupPaneDetailTail(t *testing.T) {
	text := "old output\n\n1\n\n2\n3\n4\n5\n6\n7\n8\n9\n10\n \t\n"
	if got, want := startupPaneDetail(text, "codex"), "\npane output:\n1\n2\n3\n4\n5\n6\n7\n8\n9\n10"; got != want {
		t.Errorf("detail = %q, want %q", got, want)
	}
	// Long lines stay bounded without splitting UTF-8 characters.
	if got, want := startupPaneDetail(strings.Repeat("界", 600), "codex"), "\npane output:\n"+strings.Repeat("界", 500); got != want {
		t.Errorf("long line detail has %d bytes, want %d", len(got), len(want))
	}
	text = "zsh: command not found: codex\n" + strings.Repeat("$\n", 10)
	if got := startupPaneDetail(text, "codex"); !strings.Contains(got, "missing binary codex") {
		t.Errorf("missing binary outside the displayed tail lost its hint: %q", got)
	}
}

func TestHerdrSend(t *testing.T) {
	file := filepath.Join(t.TempDir(), "p.md")
	os.WriteFile(file, []byte("do the task\n\n"), 0o644)
	cases := []struct {
		name string
		res  Result
		want error
	}{
		{"picked up", Result{Stdout: agentJSON("working")}, nil},
		{"dialog", Result{ExitCode: 1, Stderr: herdrErr("agent_blocked")}, ErrDialogOpen},
		{"other error", Result{ExitCode: 1, Stderr: herdrErr("timeout")}, ErrNotSubmitted},
		{"garbage error", Result{ExitCode: 1, Stderr: "x"}, ErrNotSubmitted},
	}
	for _, c := range cases {
		f := &fake{handler: func(_ string, a []string) Result {
			if a[0] == "agent" && a[1] == "get" {
				return Result{Stdout: agentJSON("idle")}
			}
			if a[0] == "agent" && a[1] == "read" {
				return Result{} // nothing on the prompt line
			}
			return c.res
		}}
		err := New("herdr", deps(f, herdrEnv, &clock{})).Send(bg, "w1", "w9:t7", file)
		if err != c.want {
			t.Errorf("%s: Send = %v, want %v", c.name, err, c.want)
		}
		want := "herdr agent prompt rota-w1-w9-t7 do the task --wait --until working --until blocked --timeout 60000"
		if f.count(want) != 1 || f.count("herdr agent send-keys") != 0 || f.count("herdr agent get") != 0 {
			t.Errorf("%s: calls =\n%s", c.name, f.log())
		}
	}
}

// promptHost is a fake herdr session whose Enter can be lost: `agent prompt`
// types the text and submits it, `send-keys enter` submits whatever is on the
// prompt line. The first dropEnters Enters (prompt's own included) do nothing.
type promptHost struct {
	dropEnters int
	typed      string // text on the prompt line
	working    bool
	typedTimes int
}

func (p *promptHost) handle(_ string, a []string) Result {
	switch a[1] {
	case "get":
		if p.working {
			return Result{Stdout: agentJSON("working")}
		}
		return Result{Stdout: agentJSON("idle")}
	case "read":
		return Result{Stdout: "\u276f " + p.typed + "\n"}
	case "prompt":
		p.typed += a[3]
		p.typedTimes++
		return p.enter(Result{ExitCode: 1, Stderr: herdrErr("agent_prompt_stalled")})
	case "send-keys":
		p.enter(Result{})
		return Result{}
	case "wait":
		if p.working {
			return Result{Stdout: agentJSON("working")}
		}
		return Result{Stdout: agentJSON("idle")}
	}
	return Result{}
}

func (p *promptHost) enter(lost Result) Result {
	if p.dropEnters > 0 {
		p.dropEnters--
		return lost
	}
	p.working, p.typed = true, ""
	return Result{Stdout: agentJSON("working")}
}

func TestHerdrSubmitPendingNeverTypesAgain(t *testing.T) {
	file := filepath.Join(t.TempDir(), "p.md")
	os.WriteFile(file, []byte("sig\nthe last line of the brief\n"), 0o644)
	p := &promptHost{dropEnters: 5} // every Enter of the first call is lost
	f := &fake{handler: p.handle}
	h := New("herdr", deps(f, herdrEnv, &clock{}))
	if err := h.Send(bg, "w1", "w9:t7", file); err != ErrNotSubmitted {
		t.Fatalf("first Send = %v, want ErrNotSubmitted", err)
	}
	if n := f.count("herdr agent send-keys"); n != 3 {
		t.Errorf("enter presses = %d, want bounded at %d", n, 3)
	}
	// The resend finds the brief on the prompt line and only submits it.
	p.dropEnters = 1
	handled, err := h.(Resubmitter).SubmitPending(bg, "w1", "w9:t7", file)
	if !handled || err != nil {
		t.Fatalf("SubmitPending = %v, %v", handled, err)
	}
	if p.typedTimes != 1 || !p.working {
		t.Errorf("typed %d times, working=%v\n%s", p.typedTimes, p.working, f.log())
	}
}

func TestHerdrSubmitPendingNothingPending(t *testing.T) {
	file := filepath.Join(t.TempDir(), "p.md")
	os.WriteFile(file, []byte("sig\nthe last line of the brief\n"), 0o644)
	p := &promptHost{} // empty prompt line
	f := &fake{handler: p.handle}
	handled, err := New("herdr", deps(f, herdrEnv, &clock{})).(Resubmitter).SubmitPending(bg, "w1", "w9:t7", file)
	if handled || err != nil || f.count("herdr agent send-keys") != 0 {
		t.Errorf("handled=%v err=%v\n%s", handled, err, f.log())
	}
}

func TestHerdrCapture(t *testing.T) {
	f := &fake{handler: func(_ string, a []string) Result {
		switch a[1] {
		case "read":
			return Result{Stdout: "line1\nline2\n"} // herdr 0.9.3: plain text, no envelope
		case "get":
			return Result{Stdout: agentJSON("working")}
		}
		return Result{}
	}}
	h := New("herdr", deps(f, herdrEnv, &clock{}))
	if got, err := h.ReadPane(bg, "w1", "w9:t7", 60); got.Text != "line1\nline2\n" || err != nil {
		t.Errorf("ReadPane = %q, %v", got.Text, err)
	}
	if !strings.Contains(f.log(), "herdr agent read rota-w1-w9-t7 --source recent-unwrapped --lines 60 --format text") {
		t.Errorf("read call wrong: %s", f.log())
	}

}

func TestHerdrKillObservedTree(t *testing.T) {
	for _, tc := range []struct {
		name                                            string
		childAlive, reused, unknownBefore, unknownAfter bool
		wantSurvivor                                    bool
	}{
		{name: "unlisted child survives", childAlive: true, wantSurvivor: true},
		{name: "complete tree exits"},
		{name: "child pid reused", childAlive: true, reused: true},
		{name: "unreadable observed start", childAlive: true, reused: true, unknownBefore: true, wantSurvivor: true},
		{name: "unreadable current start", childAlive: true, unknownAfter: true, wantSurvivor: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			closed, exitRequested := false, false
			f := &fake{handler: func(_ string, a []string) Result {
				switch a[0] + " " + a[1] {
				case "agent get":
					return Result{Stdout: agentJSON("idle")}
				case "pane process-info":
					return Result{Stdout: `{"result":{"process_info":{"foreground_processes":[{"pid":10}],"shell_pid":9}}}`}
				case "agent prompt":
					exitRequested = true
				case "tab close":
					closed = true
				case "tab get":
					if closed {
						return Result{ExitCode: 1, Stderr: herdrErr("tab_not_found")}
					}
					return Result{Stdout: `{"result":{"tab":{"pane_count":1}}}`}
				}
				return Result{}
			}}
			d := deps(f, herdrEnv, &clock{})
			d.KillWait = 1
			d.Tree = func(p int) []int {
				if exitRequested || closed {
					t.Fatal("process tree must be observed before /exit or close")
				}
				if p == 9 {
					return []int{9, 10, 11, 12}
				}
				return []int{10, 11}
			}
			observed := map[int]int{}
			d.Start = func(p int) (uint64, bool) {
				if !exitRequested {
					observed[p]++
				}
				if p == 11 {
					if (!closed && tc.unknownBefore) || (closed && tc.unknownAfter) {
						return 0, false
					}
					if closed && tc.reused {
						return 200, true
					}
				}
				return 100, true
			}
			d.Alive = func(p int) bool { return !closed || (p == 11 && tc.childAlive) }
			err := New("herdr", d).Kill(bg, "w1", "w9:t7")
			if tc.wantSurvivor {
				want := "slot 'w1' previous session is still running (tab w9:t7, pids 11); not spawning a second one"
				if err == nil || err.Error() != want {
					t.Fatalf("Kill = %v, want %q", err, want)
				}
			} else if err != nil {
				t.Fatalf("Kill = %v, want success", err)
			}
			if !reflect.DeepEqual(observed, map[int]int{9: 1, 10: 1, 11: 1, 12: 1}) {
				t.Errorf("pre-exit identity observations = %v, want each root/descendant once", observed)
			}
			log := f.log()
			iExit, iClose := strings.Index(log, "agent prompt rota-w1-w9-t7 /exit"), strings.Index(log, "tab close w9:t7")
			if iExit < 0 || iClose < iExit {
				t.Errorf("want /exit before tab close:\n%s", log)
			}
		})
	}
}

func TestHerdrKillSurvivors(t *testing.T) {
	f := &fake{handler: func(_ string, a []string) Result {
		if a[0]+" "+a[1] == "tab get" {
			return Result{Stdout: "{}"} // tab never goes away
		}
		return Result{Stdout: agentJSON("idle")}
	}}
	err := New("herdr", deps(f, herdrEnv, &clock{})).Kill(bg, "w1", "w9:t7")
	want := "slot 'w1' previous session is still running (tab w9:t7); not spawning a second one"
	if err == nil || err.Error() != want {
		t.Errorf("Kill = %v, want %q", err, want)
	}
}

func TestHerdrKillTransportFailureIsUnproven(t *testing.T) {
	down := Result{ExitCode: 1, Stderr: "host transport unreachable"}
	t.Run("everything fails", func(t *testing.T) {
		f := &fake{handler: func(string, []string) Result { return down }}
		err := New("herdr", deps(f, herdrEnv, &clock{})).Kill(bg, "w1", "w9:t7")
		if err == nil || !strings.Contains(err.Error(), "could not be verified") {
			t.Fatalf("Kill = %v, want unverified error", err)
		}
	})
	t.Run("agent query fails before close, verification says not found", func(t *testing.T) {
		f := &fake{handler: func(_ string, a []string) Result {
			switch a[0] + " " + a[1] {
			case "agent get":
				return down
			case "tab get":
				return Result{ExitCode: 1, Stderr: herdrErr("tab_not_found")}
			}
			return Result{}
		}}
		err := New("herdr", deps(f, herdrEnv, &clock{})).Kill(bg, "w1", "w9:t7")
		if err == nil || !strings.Contains(err.Error(), "no process evidence") {
			t.Fatalf("Kill = %v, want no-evidence error", err)
		}
	})
	t.Run("verification fails after close", func(t *testing.T) {
		f := &fake{handler: func(_ string, a []string) Result {
			switch a[0] + " " + a[1] {
			case "agent get":
				return Result{Stdout: agentJSON("idle")}
			case "tab get", "pane get": // the unreadable pane count also makes it a pane-only close
				return down
			}
			return Result{}
		}}
		err := New("herdr", deps(f, herdrEnv, &clock{})).Kill(bg, "w1", "w9:t7")
		if err == nil || !strings.Contains(err.Error(), "failed after the close") {
			t.Fatalf("Kill = %v, want failed-after error", err)
		}
	})
	t.Run("agent not found and tab not found is positive absence", func(t *testing.T) {
		f := &fake{handler: func(_ string, a []string) Result {
			switch a[0] + " " + a[1] {
			case "agent get":
				return Result{ExitCode: 1, Stderr: herdrErr("agent_not_found")}
			case "tab get":
				return Result{ExitCode: 1, Stderr: herdrErr("tab_not_found")}
			}
			return Result{}
		}}
		if err := New("herdr", deps(f, herdrEnv, &clock{})).Kill(bg, "w1", "w9:t7"); err != nil {
			t.Fatalf("Kill = %v, want nil", err)
		}
	})
}

func TestHerdrNotify(t *testing.T) {
	f := &fake{handler: func(string, []string) Result { return Result{} }}
	New("herdr", deps(f, herdrEnv, &clock{})).Capabilities().Notifier.Notify(bg, "T", "B")
	if f.log() != "herdr notification show T --body B --sound request" {
		t.Errorf("call = %s", f.log())
	}
	// Hosts without the side advertise none; callers ask, they never call a no-op.
	for _, k := range []Kind{Tmux, Orca, HerdrCore} {
		if n := New(k, deps(&fake{handler: func(string, []string) Result { return Result{} }}, nil, &clock{})).Capabilities().Notifier; n != nil {
			t.Errorf("%s advertises a Notifier, want none", k)
		}
	}
}

func TestTmuxEnsureOperator(t *testing.T) {
	file := filepath.Join(t.TempDir(), "i.md")
	os.WriteFile(file, []byte("go"), 0o644)
	keys := 0
	f := &fake{handler: func(_ string, a []string) Result {
		checkTmuxTarget(t, a, "=ops:", "=ops:=operator")
		switch a[0] {
		case "has-session":
			return Result{ExitCode: 1}
		case "list-windows":
			return Result{Stdout: "scratch\noperator\n"} // a stale operator from an interrupted run
		case "send-keys":
			keys++
		case "capture-pane":
			if keys > 1 { // the launch keypress is the first; the paste's Enter is the second
				return Result{Stdout: "? for shortcuts, after"}
			}
			return Result{Stdout: "? for shortcuts"}
		}
		return Result{}
	}}
	op := New("tmux", deps(f, nil, &clock{})).(Operator)
	err := op.EnsureOperator(bg, OperatorOpts{Session: "ops", Root: "/proj", Command: "claude --continue", Instruction: file, BootTimeout: 10})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"tmux has-session -t =ops:",
		"tmux new-session -d -s ops -c /proj -n scratch",
		"tmux list-windows -t =ops: -F #{window_name}",
		"tmux kill-window -t =ops:=operator",
		"tmux new-window -d -t =ops: -n operator -c /proj",
		"tmux send-keys -t =ops:=operator claude --continue C-m",
	}
	if !reflect.DeepEqual(f.calls[:len(want)], want) {
		t.Errorf("calls =\n%s", f.log())
	}
	if !strings.Contains(f.log(), "tmux load-buffer -b rota-operator "+file) {
		t.Errorf("instruction not pasted:\n%s", f.log())
	}
}

func TestTmuxEnsureOperatorFailures(t *testing.T) {
	cases := map[string]struct {
		fail string
		want error
	}{
		"session": {"new-session", ErrOperatorSession},
		"window":  {"new-window", ErrOperatorWindow},
	}
	for name, c := range cases {
		f := &fake{handler: func(_ string, a []string) Result {
			if a[0] == "has-session" || a[0] == c.fail {
				return Result{ExitCode: 1}
			}
			return Result{}
		}}
		err := New("tmux", deps(f, nil, &clock{})).(Operator).EnsureOperator(bg, OperatorOpts{Session: "s", Root: "/p"})
		if err != c.want {
			t.Errorf("%s: err = %v", name, err)
		}
	}
	f := &fake{handler: func(_ string, a []string) Result {
		if a[0] == "capture-pane" {
			return Result{Stdout: "$ "}
		}
		return Result{}
	}}
	err := New("tmux", deps(f, nil, &clock{})).(Operator).EnsureOperator(bg, OperatorOpts{Session: "s", Root: "/p", Instruction: "/x", BootTimeout: 4})
	if err != ErrOperatorBoot {
		t.Errorf("boot: %v", err)
	}
	f = &fake{handler: func(_ string, a []string) Result {
		if a[0] == "capture-pane" {
			return Result{Stdout: "? for shortcuts"}
		}
		return Result{}
	}}
	err = New("tmux", deps(f, nil, &clock{})).(Operator).EnsureOperator(bg, OperatorOpts{Session: "s", Root: "/p", Instruction: "/x", BootTimeout: 4})
	if err != ErrOperatorSend {
		t.Errorf("send: %v", err)
	}
	if _, ok := New("herdr", deps(f, nil, &clock{})).(Operator); ok {
		t.Error("herdr has no operator window to open")
	}
}

// TestHerdrPaneTextIsPlain pins herdr 0.9.3's `agent read`: the pane text on
// stdout as is (even text that looks like JSON), and on failure a JSON error
// on stderr with exit 1, which reads as no text.
func TestHerdrPaneTextIsPlain(t *testing.T) {
	for _, tc := range []struct {
		r    Result
		want string
	}{
		{Result{Stdout: "ROTA-DONE PR https://github.com/o/r/pull/7\n"}, "ROTA-DONE PR https://github.com/o/r/pull/7\n"},
		{Result{Stdout: `{"result":{"read":{"text":"x"}}}`}, `{"result":{"read":{"text":"x"}}}`},
		{Result{ExitCode: 1, Stderr: herdrErr("agent_not_found")}, ""},
	} {
		if got := paneText(tc.r); got != tc.want {
			t.Errorf("paneText(%+v) = %q, want %q", tc.r, got, tc.want)
		}
	}
}

// TestAgentNameIsWhatHerdrAccepts pins herdr 0.9.3's rule, [a-z][a-z0-9_-]{0,31}:
// a name that already passes keeps its old form, anything else is hashed (#204).
func TestAgentNameIsWhatHerdrAccepts(t *testing.T) {
	if got := AgentName("ben", "w1:t4"); got != "rota-ben-w1-t4" {
		t.Errorf("a valid name keeps its old form, got %q", got)
	}
	seen := map[string]string{}
	for _, tc := range []struct{ slot, handle string }{
		{"lr1", "w1W:t4"},
		{"lr1", "w1w:t4x"},
		{"Ben", "w1:t4"},
		{"a-very-long-slot-name-indeed", "w12:t345"},
		{"dots.and spaces", "wA:tB"},
		{"lr1", "w1X:t4"},
	} {
		got := AgentName(tc.slot, tc.handle)
		if !agentNameRe.MatchString(got) {
			t.Errorf("AgentName(%q, %q) = %q, which herdr rejects", tc.slot, tc.handle, got)
		}
		if prev, dup := seen[got]; dup {
			t.Errorf("AgentName(%q, %q) = %q collides with %s", tc.slot, tc.handle, got, prev)
		}
		seen[got] = tc.slot + " " + tc.handle
	}
	if AgentName("lr1", "w1W:t4") == AgentName("lr1", "w1w:t4") {
		t.Error("workspace ids that differ only in case must not share an agent name")
	}
}

// An Enter into a dialog would answer it: a blocked agent gets no keypress.
func TestHerdrSubmitPendingNeverEntersADialog(t *testing.T) {
	file := filepath.Join(t.TempDir(), "p.md")
	os.WriteFile(file, []byte("sig\nthe last line of the brief\n"), 0o644)
	f := &fake{handler: func(_ string, a []string) Result {
		if a[1] == "get" {
			return Result{Stdout: agentJSON("blocked")}
		}
		return Result{Stdout: "the last line of the brief"}
	}}
	handled, _ := New("herdr", deps(f, herdrEnv, &clock{})).(Resubmitter).SubmitPending(bg, "w1", "w9:t7", file)
	if handled || f.count("herdr agent send-keys") != 0 {
		t.Errorf("handled=%v\n%s", handled, f.log())
	}
}

// A brief already sent stays in scrollback above an empty prompt: no Enter,
// which could submit Claude Code's ghost suggestion.
func TestHerdrSubmitPendingIgnoresSentBriefInScrollback(t *testing.T) {
	file := filepath.Join(t.TempDir(), "p.md")
	os.WriteFile(file, []byte("sig\nthe last line of the brief\n"), 0o644)
	f := &fake{handler: func(_ string, a []string) Result {
		if a[1] == "get" {
			return Result{Stdout: agentJSON("idle")}
		}
		return Result{Stdout: "❯ sig\nthe last line of the brief\n⏺ working on it\n❯ \n"}
	}}
	handled, err := New("herdr", deps(f, herdrEnv, &clock{})).(Resubmitter).SubmitPending(bg, "w1", "w9:t7", file)
	if handled || err != nil || f.count("herdr agent send-keys") != 0 {
		t.Errorf("handled=%v err=%v\n%s", handled, err, f.log())
	}
}

// Claude Code collapses a long paste to a placeholder, so the text never shows.
func TestHerdrSubmitPendingSeesPastePlaceholder(t *testing.T) {
	file := filepath.Join(t.TempDir(), "p.md")
	os.WriteFile(file, []byte("sig\nthe last line of the brief\n"), 0o644)
	working := false
	f := &fake{handler: func(_ string, a []string) Result {
		switch a[1] {
		case "get", "wait":
			if working {
				return Result{Stdout: agentJSON("working")}
			}
			return Result{Stdout: agentJSON("idle")}
		case "send-keys":
			working = true
			return Result{}
		}
		return Result{Stdout: "❯ [Pasted text #1 +16 lines]\n"}
	}}
	handled, err := New("herdr", deps(f, herdrEnv, &clock{})).(Resubmitter).SubmitPending(bg, "w1", "w9:t7", file)
	if !handled || err != nil || f.count("herdr agent send-keys rota-w1-w9-t7 enter") != 1 {
		t.Errorf("handled=%v err=%v\n%s", handled, err, f.log())
	}
}

func TestSettleScale(t *testing.T) {
	for _, tc := range []struct {
		pct  string
		want time.Duration
	}{{"", 3 * time.Second}, {"100", 3 * time.Second}, {"10", 300 * time.Millisecond}, {"0", 0}, {"-5", 3 * time.Second}, {"x", 3 * time.Second}, {"250", 3 * time.Second}} {
		c := &clock{}
		d := deps(&fake{}, map[string]string{"ROTA_HOST_SETTLE_PCT": tc.pct}, c)
		d.settle(3 * time.Second)
		if c.slept != tc.want {
			t.Errorf("ROTA_HOST_SETTLE_PCT=%q slept %v, want %v", tc.pct, c.slept, tc.want)
		}
	}
}

// TestLooksBooted pins the tmux boot check against pane text captured from
// the real UIs (#102): Claude Code 2.1.289 dropped the "? for shortcuts" line
// and the box frame, so only its banner marks a boot. Dialogs must not match.
func TestLooksBooted(t *testing.T) {
	read := func(name string) string {
		b, err := os.ReadFile("testdata/" + name)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	cases := []struct {
		name string
		pane string
		want bool
	}{
		{"claude 2.1.289", read("claude-booted-2.1.289.txt"), true},
		{"codex 0.159.2", read("codex-booted-0.159.2.txt"), true},
		{"opencode 1.17.9", read("opencode-booted-1.17.9.txt"), true},
		{"opencode banner", "OpenCode 1.17.9", true},
		{"opencode in a shell", "$ opencode --version\n1.17.9\n", false},
		{"claude older hint", "? for shortcuts", true},
		{"claude older banner", "Welcome to Claude Code", true},
		{"older box frame", "╭──────╮", true},
		{"claude trust dialog", read("trust-dialog-2.1.288.txt"), false},
		{"shell", "$ claude --version\n2.1.289 (Claude Code)\n", false},
		{"empty", "", false},
	}
	for _, c := range cases {
		if got := looksBooted(c.pane); got != c.want {
			t.Errorf("%s: looksBooted = %v, want %v", c.name, got, c.want)
		}
	}
}

// A layout split moves the pane out of its tab: Kill must close the pane, not
// only the tab, or the session outlives the close (#207).
func TestHerdrKillClosesAMovedPane(t *testing.T) {
	closed := false
	f := &fake{}
	f.handler = func(_ string, a []string) Result {
		switch a[0] + " " + a[1] {
		case "agent get":
			return Result{Stdout: agentJSON("idle")}
		case "pane process-info":
			return Result{Stdout: `{"result":{"process_info":{"foreground_processes":[{"pid":10}],"shell_pid":9}}}`}
		case "tab close":
			return Result{ExitCode: 1, Stderr: herdrErr("tab_not_found")} // the tab is gone
		case "pane close":
			closed = true
		case "tab get":
			return Result{ExitCode: 1, Stderr: herdrErr("tab_not_found")}
		}
		return Result{}
	}
	d := deps(f, herdrEnv, &clock{})
	d.Alive = func(int) bool { return !closed }
	if err := New("herdr", d).Kill(bg, "w1", "w9:t7"); err != nil {
		t.Fatalf("Kill = %v\n%s", err, f.log())
	}
	if !strings.Contains(f.log(), "pane close ") {
		t.Errorf("want a pane close:\n%s", f.log())
	}
}

// A worker that exited leaves a bare shell, possibly in another tab. Only the
// agentless, shell-only pane in the worktree is closed.
func TestHerdrSweepShells(t *testing.T) {
	const list = `{"result":{"panes":[
{"pane_id":"w1:p3","tab_id":"w1:t2","cwd":"/wt/ben","agent_status":"unknown"},
{"pane_id":"w1:p4","tab_id":"w1:t2","cwd":"/wt/ben","agent":"claude","agent_status":"idle"},
{"pane_id":"w1:p5","tab_id":"w1:t2","cwd":"/wt/dana","agent_status":"unknown"},
{"pane_id":"w1:p6","tab_id":"w1:t2","cwd":"/wt/ben","agent_status":"unknown"}]}}`
	f := &fake{}
	f.handler = func(_ string, a []string) Result {
		switch a[0] + " " + a[1] {
		case "pane list":
			return Result{Stdout: list}
		case "pane process-info":
			if a[len(a)-1] == "w1:p6" { // a pane running something other than a shell
				return Result{Stdout: `{"result":{"process_info":{"foreground_processes":[{"name":"vim"}]}}}`}
			}
			return Result{Stdout: `{"result":{"process_info":{"foreground_processes":[{"name":"zsh"}]}}}`}
		}
		return Result{}
	}
	n, err := New("herdr", deps(f, herdrEnv, &clock{})).(PaneSweeper).SweepShells(bg, "/wt/ben")
	if err != nil || n != 1 {
		t.Fatalf("SweepShells = %d, %v", n, err)
	}
	log := f.log()
	if !strings.Contains(log, "pane close w1:p3") || strings.Contains(log, "pane close w1:p4") ||
		strings.Contains(log, "pane close w1:p5") || strings.Contains(log, "pane close w1:p6") {
		t.Errorf("wrong panes closed:\n%s", log)
	}
}

// tmuxDraftSend runs Send against a pane that shows the given prompt line, and
// reports the error and whether any key reached the pane.
func tmuxDraftSend(t *testing.T, pane, brief string) (error, *fake, *clock) {
	t.Helper()
	file := filepath.Join(t.TempDir(), "p.md")
	os.WriteFile(file, []byte(brief), 0o644)
	changed := false
	f := &fake{handler: func(_ string, a []string) Result {
		checkTmuxTarget(t, a, "=rota:", "=rota:=w1")
		switch a[0] {
		case "send-keys":
			changed = true
		case "capture-pane":
			if changed {
				return Result{Stdout: pane + "after"}
			}
			return Result{Stdout: pane}
		}
		return Result{}
	}}
	c := &clock{}
	return New("tmux", deps(f, nil, c)).Send(bg, "w1", "rota:w1", file), f, c
}

func TestTmuxSendRefusesAHumanDraft(t *testing.T) {
	err, f, c := tmuxDraftSend(t, "⏺ done\n❯ half a senten\n", "sig\nthe last line of the brief\n")
	if err != ErrDraftOnPrompt {
		t.Fatalf("Send = %v, want ErrDraftOnPrompt", err)
	}
	for _, k := range []string{"tmux load-buffer", "tmux paste-buffer", "tmux send-keys"} {
		if f.count(k) != 0 {
			t.Errorf("%s ran against a human draft:\n%s", k, f.log())
		}
	}
	if c.slept == 0 {
		t.Error("Send must wait for the draft to clear before refusing")
	}
}

func TestTmuxSendEmptyPromptAndPlaceholders(t *testing.T) {
	for name, pane := range map[string]string{
		"empty":        "⏺ done\n❯ \n",
		"no prompt":    "booting\n",
		"claude hint":  "❯ Try \"fix lint errors\"\n",
		"codex hint":   "› Ask Codex to do anything\n",
		"boxed empty":  "│ ❯              │\n",
		"sent in past": "❯ sig\nthe last line of the brief\n⏺ ok\n❯ \n",
	} {
		if err, _, _ := tmuxDraftSend(t, pane, "sig\nthe last line of the brief\n"); err != nil {
			t.Errorf("%s: Send = %v", name, err)
		}
	}
}

// A dialog's option row is neither a draft nor safe to type over: refused as a dialog.
func TestTmuxSendRefusesDialogOptionAsDialog(t *testing.T) {
	err, f, _ := tmuxDraftSend(t, claudeTrustScreen(t), "sig\nthe last line of the brief\n")
	if !errors.Is(err, ErrDialogOpen) || f.count("tmux paste-buffer") != 0 {
		t.Errorf("Send = %v:\n%s", err, f.log())
	}
}

func TestTmuxSendDraftClearsWithinTheWait(t *testing.T) {
	file := filepath.Join(t.TempDir(), "p.md")
	os.WriteFile(file, []byte("hi"), 0o644)
	reads, changed := 0, false
	f := &fake{handler: func(_ string, a []string) Result {
		switch a[0] {
		case "send-keys":
			changed = true
		case "capture-pane":
			reads++
			if changed {
				return Result{Stdout: "after"}
			}
			if reads < 2 {
				return Result{Stdout: "❯ typing\n"}
			}
		}
		return Result{}
	}}
	if err := New("tmux", deps(f, nil, &clock{})).Send(bg, "w1", "rota:w1", file); err != nil {
		t.Fatalf("Send = %v, want success once the human sent their draft", err)
	}
}

func TestHerdrSendRefusesAHumanDraft(t *testing.T) {
	file := filepath.Join(t.TempDir(), "p.md")
	os.WriteFile(file, []byte("sig\nthe last line of the brief\n"), 0o644)
	f := &fake{handler: func(_ string, a []string) Result {
		if a[1] == "read" {
			return Result{Stdout: "⏺ done\n❯ half a senten\n"}
		}
		return Result{Stdout: agentJSON("idle")}
	}}
	c := &clock{}
	err := New("herdr", deps(f, herdrEnv, c)).Send(bg, "w1", "w9:t7", file)
	if err != ErrDraftOnPrompt {
		t.Fatalf("Send = %v, want ErrDraftOnPrompt", err)
	}
	if f.count("herdr agent prompt") != 0 || f.count("herdr agent send-keys") != 0 {
		t.Errorf("keys reached the pane:\n%s", f.log())
	}
	if c.slept == 0 {
		t.Error("Send must wait for the draft to clear before refusing")
	}
}

func TestHerdrSendPassesEmptyPromptAndRotaBrief(t *testing.T) {
	brief := "sig\nthe last line of the brief\n"
	for name, pane := range map[string]string{
		"empty":       "⏺ done\n❯ \n",
		"rota brief":  "❯ sig the last line of the brief\n",
		"placeholder": "❯ [Pasted text #1 +16 lines]\n",
	} {
		file := filepath.Join(t.TempDir(), "p.md")
		os.WriteFile(file, []byte(brief), 0o644)
		f := &fake{handler: func(_ string, a []string) Result {
			if a[1] == "read" {
				return Result{Stdout: pane}
			}
			return Result{Stdout: agentJSON("working")}
		}}
		if err := New("herdr", deps(f, herdrEnv, &clock{})).Send(bg, "w1", "w9:t7", file); err != nil {
			t.Errorf("%s: Send = %v", name, err)
		}
		if f.count("herdr agent prompt") != 1 {
			t.Errorf("%s: brief not typed:\n%s", name, f.log())
		}
	}
}

const (
	ghost = "\x1b[2mTry \"fix lint errors\"\x1b[0m"
	grayG = "\x1b[38;5;244mrun the tests again\x1b[39m"
)

func TestStripDim(t *testing.T) {
	for in, want := range map[string]string{
		"\x1b[2m\x1b[38;2;255;255;255mghost\x1b[22mtyped":     "typed",
		"\x1b[2;38;5;255mghost\x1b[39mstill faint\x1b[mtyped": "typed",
		"\x1b[90mgray\x1b[37mtyped":                           "typed",

		"❯ " + ghost + "\n":                        "❯ \n",
		"\x1b[2m❯\x1b[0m \x1b[2mghost\x1b[0m":      "❯ ",
		"❯ " + grayG:                               "❯ ",
		"❯ \x1b[90mghost\x1b[0m":                   "❯ ",
		"❯ \x1b[38;2;120;120;120mghost\x1b[0m":     "❯ ",
		"❯ \x1b[1;32mreal\x1b[0m":                  "❯ real",
		"❯ \x1b[2mghost\x1b[22mreal":               "❯ real",
		"❯ \x1b[38;2;255;255;255mtyped\x1b[0m":     "❯ typed",
		"❯ \x1b[38;2;240;240;240mtyped\x1b[0m":     "❯ typed",
		"❯ \x1b[38;2;10;10;10mtyped\x1b[0m":        "❯ typed",
		"❯ \x1b[38;2;128;128;128mghost\x1b[0m":     "❯ ",
		"❯ \x1b[38;2;128;140;128mtyped\x1b[0m":     "❯ typed",
		"❯ \x1b[38;5;255mtyped\x1b[0m":             "❯ typed",
		"❯ \x1b[38;5;252mtyped\x1b[0m":             "❯ typed",
		"❯ \x1b[38;5;232mtyped\x1b[0m":             "❯ typed",
		"❯ \x1b[38;5;250mghost\x1b[0m":             "❯ ",
		"\x1b[31mred\x1b[0m":                       "red",
		"a\x1b[2Kmore":                             "amore",
		"a\x1b[31":                                 "a",
		"\x1b[2mghost\x1b[2Kmore\x1b[0mtyped":      "typed",
		"❯ \x1b[48;2;65;69;76mtyped\x1b[0m":        "❯ typed",
		"❯ \x1b[48;5;2mtyped\x1b[0m":               "❯ typed",
		"❯ \x1b[48;5;22mtyped\x1b[0m":              "❯ typed",
		"❯ \x1b[58;2;1;2;3mtyped\x1b[0m":           "❯ typed",
		"❯ \x1b[58;5;2mtyped\x1b[0m":               "❯ typed",
		"❯ \x1b[2m\x1b[48;2;65;69;76mghost\x1b[0m": "❯ ",
		"❯ \x1b[48;2;65;69;76;2mghost\x1b[0m":      "❯ ",
	} {
		if got := stripDim(in); got != want {
			t.Errorf("stripDim(%q) = %q, want %q", in, got, want)
		}
	}
}

// ghostPaneFake answers the styled read with the given text and any plain read
// with the same text stripped of escapes, as a real host would.
func ghostPaneFake(styled string, send func(a []string)) *fake {
	return &fake{handler: func(_ string, a []string) Result {
		if send != nil {
			send(a)
		}
		if a[0] == "agent" && (a[1] == "get" || a[1] == "prompt") {
			return Result{Stdout: agentJSON("working")}
		}
		if a[0] == "capture-pane" || (a[0] == "agent" && a[1] == "read") {
			for _, x := range a {
				if x == "-pJe" || x == "ansi" {
					return Result{Stdout: styled}
				}
			}
			return Result{Stdout: regexp.MustCompile("\x1b\\[[0-9;]*m").ReplaceAllString(styled, "")}
		}
		return Result{}
	}}
}

func TestSendIgnoresGhostAndRefusesTypedAfterIt(t *testing.T) {
	file := filepath.Join(t.TempDir(), "p.md")
	os.WriteFile(file, []byte("sig\nthe last line of the brief\n"), 0o644)
	for _, hostName := range []Kind{Tmux, Herdr} {
		handle := map[Kind]string{Tmux: "rota:w1", Herdr: "w9:t7"}[hostName]
		ok := ghostPaneFake("❯ "+ghost+"\n", nil)
		if err := New(hostName, deps(ok, herdrEnv, &clock{})).Send(bg, "w1", handle, file); hostName == "herdr" && err != nil {
			t.Errorf("%s: Send over a ghost = %v", hostName, err)
		} else if hostName == "tmux" && err == ErrDraftOnPrompt {
			t.Errorf("%s: refused a ghost suggestion", hostName)
		}
		bad := ghostPaneFake("❯ "+ghost+"my words\n", nil)
		if err := New(hostName, deps(bad, herdrEnv, &clock{})).Send(bg, "w1", handle, file); err != ErrDraftOnPrompt {
			t.Errorf("%s: Send over typed text = %v, want ErrDraftOnPrompt", hostName, err)
		}
		if bad.count(string(hostName)+" agent prompt")+bad.count("tmux paste-buffer")+bad.count("tmux send-keys") != 0 {
			t.Errorf("%s: keys reached the pane:\n%s", hostName, bad.log())
		}
	}
}

func TestHumanDraftMultiLineBriefAndUnnumberedDialog(t *testing.T) {
	brief := "first line\nthe last line of the brief"
	if got := humanDraft("❯ first line\nthe last line of the brief\n", brief); got != "" {
		t.Errorf("a brief wrapped over several prompt lines is not a draft, got %q", got)
	}
	if got := humanDraft("❯ first line\nsomething else\n", brief); got == "" {
		t.Error("a different multi-line draft must still count")
	}
	dialog := " ❯ No, exit\n   Yes, I trust this folder\n\n Enter to confirm · Esc to cancel\n"
	if got := humanDraft(dialog, brief); got != "" {
		t.Errorf("an unnumbered dialog option is not a draft, got %q", got)
	}
}

func TestHumanDraftBootedPaneIsNotADraft(t *testing.T) {
	b, err := os.ReadFile("testdata/claude-booted-2.1.289.txt")
	if err != nil {
		t.Fatal(err)
	}
	if got := humanDraft(string(b), "brief"); got != "" {
		t.Errorf("the placeholder after a no-break space is not a draft, got %q", got)
	}
}

func notifyReply(reason string) Result {
	return Result{Stdout: `{"id":"cli","result":{"type":"notification_show","shown":false,"reason":"` + reason + `"}}`}
}

// A notification herdr did not show is reported once on stderr; shown and
// disabled (the user's choice) are silent. No retry.
func TestHerdrNotifyReportsDroppedAlerts(t *testing.T) {
	for reason, report := range map[string]bool{
		"shown": false, "disabled": false,
		"rate_limited": true, "no_foreground_client": true, "busy": true,
	} {
		f := &fake{handler: func(string, []string) Result { return notifyReply(reason) }}
		var errb strings.Builder
		d := deps(f, herdrEnv, &clock{})
		d.Stderr = &errb
		New("herdr", d).Capabilities().Notifier.Notify(bg, "rota worker w1: BLOCKED", "B")
		if f.count("herdr notification show") != 1 {
			t.Errorf("%s: notify called %d times, want 1", reason, f.count("herdr notification show"))
		}
		got := errb.String()
		if report != (got != "") || (report && !(strings.Contains(got, "rota worker w1: BLOCKED") && strings.Contains(got, reason))) {
			t.Errorf("%s: stderr = %q", reason, got)
		}
	}
}

func TestHerdrExplain(t *testing.T) {
	f := &fake{handler: func(_ string, a []string) Result {
		return Result{Stdout: "agent: claude\nstate: idle\nmanifest: remote:/x/claude.toml 2026.09.11.1\nrule: live_prompt_box (region=prompt_box_body priority=950)\nevidence: \"❯\\n\"\n"}
	}}
	h := New("herdr", deps(f, herdrEnv, &clock{})).(Explainer)
	if got := h.Explain(bg, "w1", "w9:t7"); got != `state: idle / rule: live_prompt_box (region=prompt_box_body priority=950) / evidence: "❯\n"` {
		t.Errorf("Explain = %q", got)
	}
	if !strings.Contains(f.log(), "herdr agent explain rota-w1-w9-t7") {
		t.Errorf("call = %s", f.log())
	}
	f.handler = func(string, []string) Result { return Result{Stdout: "\na\n b\n\nc\nd\n"} }
	if got := h.Explain(bg, "w1", "w9:t7"); got != "a / b / c" {
		t.Errorf("fallback Explain = %q", got)
	}
	if h.Explain(bg, "w1", "") != "" {
		t.Error("a never-dispatched slot has nothing to explain")
	}
	f.handler = func(string, []string) Result { return Result{ExitCode: 1, Stderr: herdrErr("agent_not_found")} }
	if got := h.Explain(bg, "w1", "w9:t7"); got != "" {
		t.Errorf("a failing explain must read empty, got %q", got)
	}
}

func TestHerdrTurn(t *testing.T) {
	// The shape herdr 0.9.3 printed for a finished worker in round 10.
	f := &fake{handler: func(_ string, a []string) Result {
		return Result{Stdout: `{"id":"cli:agent:get","result":{"agent":{"agent":"claude","agent_status":"done","completion_seq":4231,"name":"rota-w1-w9-t7","state_change_seq":4231}}}`}
	}}
	h := New("herdr", deps(f, herdrEnv, &clock{})).(TurnReader)
	got, ok := h.Turn(bg, "w1", "w9:t7")
	if want := (Turn{Status: "done", StateSeq: 4231, CompletionSeq: 4231}); !ok || got != want {
		t.Errorf("Turn = %+v %v, want %+v", got, ok, want)
	}
	if !strings.Contains(f.log(), "herdr agent get rota-w1-w9-t7") {
		t.Errorf("call = %s", f.log())
	}
	// Working (and an older herdr): no completion_seq.
	f.handler = func(string, []string) Result {
		return Result{Stdout: `{"result":{"agent":{"agent_status":"working","state_change_seq":4230}}}`}
	}
	if got, ok := h.Turn(bg, "w1", "w9:t7"); !ok || got != (Turn{Status: "working", StateSeq: 4230}) {
		t.Errorf("working Turn = %+v %v", got, ok)
	}
	if _, ok := h.Turn(bg, "w1", ""); ok {
		t.Error("a never-dispatched slot has no turn")
	}
	f.handler = func(string, []string) Result { return Result{ExitCode: 1, Stderr: herdrErr("agent_not_found")} }
	if _, ok := h.Turn(bg, "w1", "w9:t7"); ok {
		t.Error("a failing read must not be ok")
	}
}

func TestTurnFinished(t *testing.T) {
	for _, c := range []struct {
		t    Turn
		base int
		want bool
	}{
		{Turn{Status: "done", CompletionSeq: 5}, 4, true},
		{Turn{Status: "idle", CompletionSeq: 5}, 4, true},
		{Turn{Status: "idle", CompletionSeq: 4}, 4, false},
		{Turn{Status: "idle"}, 4, false},
		{Turn{Status: "done", CompletionSeq: 5}, 0, false},
		{Turn{Status: "working", CompletionSeq: 5}, 4, false},
		{Turn{Status: "blocked", CompletionSeq: 5}, 4, false},
		{Turn{Status: "unknown", CompletionSeq: 5}, 4, false},
	} {
		if got := c.t.Finished(c.base); got != c.want {
			t.Errorf("%+v.Finished(%d) = %v", c.t, c.base, got)
		}
	}
}

func TestHerdrSpawnPassesSlotEnv(t *testing.T) {
	f := &fake{handler: func(_ string, a []string) Result {
		if a[0] == "tab" {
			return Result{Stdout: tabCreated}
		}
		return Result{Stdout: agentJSON("idle")}
	}}
	h := New("herdr", deps(f, herdrEnv, &clock{}))
	if _, err := h.Spawn(bg, SpawnOpts{Slot: "w1", Cwd: "/wt", Launch: "claude", Env: []string{"ROTA_SLOT=w1", "ROTA_PORT_BASE=20000"}, BootTimeout: 60}); err != nil {
		t.Fatal(err)
	}
	want := "herdr tab create --workspace w9 --cwd /wt --label w1 --no-focus --env ROTA_SLOT=w1 --env ROTA_PORT_BASE=20000"
	if f.calls[0] != want {
		t.Errorf("tab create = %q, want %q", f.calls[0], want)
	}
}

func TestTmuxSpawnPrefixesSlotEnv(t *testing.T) {
	booted := false
	f := &fake{handler: func(name string, a []string) Result {
		switch a[0] {
		case "has-session":
			return Result{ExitCode: 1}
		case "capture-pane":
			if booted {
				return Result{Stdout: "? for shortcuts"}
			}
			booted = true
			return Result{Stdout: "$ "}
		}
		return Result{}
	}}
	h := New("tmux", deps(f, nil, &clock{}))
	if _, err := h.Spawn(bg, SpawnOpts{Slot: "w1", Session: "rota", Cwd: "/wt", Launch: "claude", Env: []string{"ROTA_SLOT=w1", "ROTA_PORT_BASE=20000"}, BootTimeout: 10}); err != nil {
		t.Fatal(err)
	}
	if want := "tmux send-keys -t =rota:=w1 ROTA_SLOT='w1' ROTA_PORT_BASE='20000' claude C-m"; !strings.Contains(f.log(), want) {
		t.Errorf("missing %q in\n%s", want, f.log())
	}
}

func autocompactPicker(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile("testdata/autocompact-picker-2.1.290.txt")
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestHerdrSendDismissesAutocompactPickerOnce(t *testing.T) {
	file := filepath.Join(t.TempDir(), "p.md")
	os.WriteFile(file, []byte("sig\nthe last line of the brief\n"), 0o644)
	dismissed := false
	f := &fake{handler: func(_ string, a []string) Result {
		switch a[1] {
		case "read":
			if dismissed {
				return Result{Stdout: "⏺ done\n❯ \n"}
			}
			return Result{Stdout: autocompactPicker(t)}
		case "send-keys":
			dismissed = true
		}
		return Result{Stdout: agentJSON("working")}
	}}
	if err := New("herdr", deps(f, herdrEnv, &clock{})).Send(bg, "w1", "w9:t7", file); err != nil {
		t.Fatalf("Send = %v", err)
	}
	if f.count("herdr agent send-keys rota-w1-w9-t7 esc") != 1 || f.count("herdr agent prompt") != 1 {
		t.Errorf("want one esc then the brief:\n%s", f.log())
	}
}

func TestHerdrSendRefusesUnknownDialogWithItsFirstLine(t *testing.T) {
	file := filepath.Join(t.TempDir(), "p.md")
	os.WriteFile(file, []byte("sig\nthe last line of the brief\n"), 0o644)
	f := &fake{handler: func(_ string, a []string) Result {
		if a[1] == "read" {
			return Result{Stdout: "──────────────\n Update available\n\n ❯ Install now\n   Later\n\n Enter to select · Esc to cancel\n"}
		}
		return Result{Stdout: agentJSON("idle")}
	}}
	err := New("herdr", deps(f, herdrEnv, &clock{})).Send(bg, "w1", "w9:t7", file)
	var de *DialogError
	if !errors.Is(err, ErrDialogOpen) || !errors.As(err, &de) || de.First != "Update available" {
		t.Fatalf("Send = %v, want DialogError(Update available)", err)
	}
	if f.count("herdr agent send-keys") != 0 || f.count("herdr agent prompt") != 0 {
		t.Errorf("keys reached the pane:\n%s", f.log())
	}
}

func TestHerdrSendGivesUpWhenPickerSurvivesEsc(t *testing.T) {
	file := filepath.Join(t.TempDir(), "p.md")
	os.WriteFile(file, []byte("sig\nthe last line of the brief\n"), 0o644)
	f := &fake{handler: func(_ string, a []string) Result {
		if a[1] == "read" {
			return Result{Stdout: autocompactPicker(t)}
		}
		return Result{Stdout: agentJSON("idle")}
	}}
	err := New("herdr", deps(f, herdrEnv, &clock{})).Send(bg, "w1", "w9:t7", file)
	if !errors.Is(err, ErrDialogOpen) || f.count("herdr agent send-keys") != 1 {
		t.Errorf("Send = %v, esc count %d", err, f.count("herdr agent send-keys"))
	}
}

func TestTmuxSendDismissesAutocompactPicker(t *testing.T) {
	file := filepath.Join(t.TempDir(), "p.md")
	os.WriteFile(file, []byte("sig\nthe last line of the brief\n"), 0o644)
	dismissed := false
	f := &fake{handler: func(_ string, a []string) Result {
		checkTmuxTarget(t, a, "=rota:", "=rota:=w1")
		switch a[0] {
		case "send-keys":
			dismissed = true
		case "capture-pane":
			if !dismissed {
				return Result{Stdout: autocompactPicker(t)}
			}
			return Result{Stdout: "⏺ done\n❯ \nafter"}
		}
		return Result{}
	}}
	if err := New("tmux", deps(f, nil, &clock{})).Send(bg, "w1", "rota:w1", file); errors.Is(err, ErrDialogOpen) || errors.Is(err, ErrDraftOnPrompt) {
		t.Fatalf("Send = %v", err)
	}
	if f.count("tmux send-keys -t =rota:=w1 Escape") != 1 {
		t.Errorf("want one Escape:\n%s", f.log())
	}
}

// A successful RPC is not acknowledgement: Codex may still be at its empty
// startup prompt when herdr reports the prompt call completed.
func TestHerdrCodexSendRequiresAcknowledgement(t *testing.T) {
	file := filepath.Join(t.TempDir(), "brief.md")
	os.WriteFile(file, []byte("--- ORCHESTRATOR (round 35) ---\nbuild issue 1800\n--- ROTA-SIG abc ---\n"), 0o600)
	for _, status := range []string{"idle", "done", "working"} {
		t.Run(status, func(t *testing.T) {
			f := &fake{handler: func(_ string, a []string) Result {
				switch a[1] {
				case "read":
					return Result{Stdout: "OpenAI Codex\n› Ask Codex to do anything\n"}
				case "prompt":
					return Result{Stdout: strings.Replace(agentJSON(status), `"agent_status":`, `"agent":"codex","agent_status":`, 1)}
				}
				return Result{}
			}}
			if err := New("herdr", deps(f, herdrEnv, &clock{})).Send(bg, "sam", "w9:t7", file); err != ErrNotSubmitted {
				t.Fatalf("empty Codex prompt: Send = %v, want ErrNotSubmitted", err)
			}
		})
	}
}

// relayBrief is a relay as dispatch builds it (dispatch.go): signature line, the
// four-line header, the [relay K] line, the body, then the ROTA-SIG trailer.
const relayBrief = "--- ORCHESTRATOR (round 35) ---\n" +
	"[ORCHESTRATOR RELAY — this text was forwarded by the /rota-work orchestrator.\n" +
	"It is NOT the maintainer speaking to you directly. If you cite it in your PR\n" +
	"body, attribute it as 'orchestrator relay round 35', never as a maintainer\n" +
	"sign-off in your session.]\n[relay 2]\n\nREVIEW pr\n--- ROTA-SIG abc ---\n"

// A busy Codex queues the relay: the pane lists it above the composer, which
// still shows the empty prompt, and the preview may cut the brief short of its
// signature line. The relay marker above the prompt line is the pickup (#1862).
// The same text on the composer is a brief whose Enter was lost: not pickup.
func TestHerdrCodexSendAcknowledgesQueuedRelay(t *testing.T) {
	file := filepath.Join(t.TempDir(), "brief.md")
	os.WriteFile(file, []byte(relayBrief), 0o600)
	head := "  ↳ " + strings.Join(strings.Split(relayBrief, "\n")[:6], "\n    ") + "\n"
	earlier := strings.Replace(head, "[relay 2]", "[relay 1]", 1)
	cases := map[string]struct {
		queued, composer string
		want             error
	}{
		"queued":      {"• Queued follow-up messages\n" + head, "Ask Codex to do anything", ErrQueued},
		"absent":      {"", "Ask Codex to do anything", ErrNotSubmitted},
		"earlier":     {earlier, "Ask Codex to do anything", ErrNotSubmitted},
		"quoted":      {"The previous response mentioned [relay 2] in prose.\n", "Ask Codex to do anything", ErrNotSubmitted},
		"on composer": {"", strings.ReplaceAll(strings.TrimRight(relayBrief, "\n"), "\n", "\n  "), ErrNotSubmitted},
	}
	for _, status := range []string{"working", "blocked"} {
		for name, c := range cases {
			t.Run(status+"/"+name, func(t *testing.T) {
				f := &fake{handler: func(_ string, a []string) Result {
					switch a[1] {
					case "read":
						return Result{Stdout: "OpenAI Codex\n• Working (3s)\n" + c.queued + "› " + c.composer + "\n"}
					case "prompt":
						return Result{Stdout: strings.Replace(agentJSON(status), `"agent_status":`, `"agent":"codex","agent_status":`, 1)}
					}
					return Result{}
				}}
				if err := New("herdr", deps(f, herdrEnv, &clock{})).Send(bg, "sam", "w9:t7", file); err != c.want {
					t.Fatalf("Send = %v, want %v", err, c.want)
				}
			})
		}
	}
}

func TestRelayQueuedTail(t *testing.T) {
	for _, c := range []struct {
		name, output, brief string
		want                bool
	}{
		{"relay tail without marker", "finished\n--- ROTA-SIG abc ---\n", relayBrief, true},
		{"wrapped tail", "--- ROTA-SIG\n  abc ---\n", relayBrief, true},
		{"plain brief tail", "last line\n", "task\nlast line\n", true},
		{"wrong tail", "--- ROTA-SIG def ---\n", relayBrief, false},
		{"empty brief", "working\n", "", false},
		{"empty pane", "", relayBrief, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := relayQueued(c.output, c.brief); got != c.want {
				t.Fatalf("relayQueued = %v, want %v", got, c.want)
			}
		})
	}
}

// elementBrief is relayBrief in the rota-relay element (#2658): the sequence
// rides on the opening line, and the closing line precedes the trailer.
const elementBrief = "<rota-relay n=\"2\" round=\"35\" from=\"orchestrator\">\n" +
	"[ORCHESTRATOR RELAY — this text was forwarded by the /rota-work orchestrator.\n" +
	"It is NOT the maintainer speaking to you directly. If you cite it in your PR\n" +
	"body, attribute it as 'orchestrator relay round 35', never as a maintainer\n" +
	"sign-off in your session.]\n\nREVIEW pr\n</rota-relay>\n--- ROTA-SIG abc ---\n"

// The queue preview of a busy Codex shows only a brief's first lines. The
// opening tag is the first, so the relay is still recognised when the preview
// stops after it, and the earlier relay's tag is not this one's.
func TestHerdrCodexSendAcknowledgesQueuedRelayElement(t *testing.T) {
	file := filepath.Join(t.TempDir(), "brief.md")
	os.WriteFile(file, []byte(elementBrief), 0o600)
	lines := strings.Split(elementBrief, "\n")
	preview := func(n int) string { return "  ↳ " + strings.Join(lines[:n], "\n    ") + "\n" }
	earlier := strings.Replace(preview(2), `n="2"`, `n="1"`, 1)
	const idle = "Ask Codex to do anything"
	cases := map[string]struct {
		queued, composer string
		want             error
	}{
		"queued":                {"• Queued follow-up messages\n" + preview(6), idle, ErrQueued},
		"truncated to 2 lines":  {"• Queued follow-up messages\n" + preview(2), idle, ErrQueued},
		"truncated to the tag":  {"• Queued follow-up messages\n" + preview(1), idle, ErrQueued},
		"behind a core wrapper": {"• Queued follow-up messages\n  ↳ <hc from=\"t1\">" + lines[0] + "\n", idle, ErrQueued},
		"absent":                {"", idle, ErrNotSubmitted},
		"earlier":               {earlier, idle, ErrNotSubmitted},
		"quoted":                {"The previous response mentioned " + lines[0] + " in prose.\n", idle, ErrNotSubmitted},
		"on composer":           {"", strings.ReplaceAll(strings.TrimRight(elementBrief, "\n"), "\n", "\n  "), ErrNotSubmitted},
	}
	for _, status := range []string{"working", "blocked"} {
		for name, c := range cases {
			t.Run(status+"/"+name, func(t *testing.T) {
				f := &fake{handler: func(_ string, a []string) Result {
					switch a[1] {
					case "read":
						return Result{Stdout: "OpenAI Codex\n• Working (3s)\n" + c.queued + "› " + c.composer + "\n"}
					case "prompt":
						return Result{Stdout: strings.Replace(agentJSON(status), `"agent_status":`, `"agent":"codex","agent_status":`, 1)}
					}
					return Result{}
				}}
				if err := New("herdr", deps(f, herdrEnv, &clock{})).Send(bg, "sam", "w9:t7", file); err != c.want {
					t.Fatalf("Send = %v, want %v", err, c.want)
				}
			})
		}
	}
}

// Every brief now ends in the same closing line. An earlier brief's echo holds
// it, so the tail that proves pickup (or a brief left on the prompt line) is
// the last body line together with it.
func TestBriefTailOfAnElement(t *testing.T) {
	first := "<rota-relay round=\"1\" from=\"orchestrator\">\nbuild A\n</rota-relay>\n"
	second := "<rota-relay round=\"1\" from=\"orchestrator\">\nbuild B\n</rota-relay>\n"
	if got, want := briefTail(second), "buildB</rota-relay>"; got != want {
		t.Fatalf("briefTail = %q, want %q", got, want)
	}
	if briefInPrompt("❯ "+first, second) {
		t.Error("an earlier brief's echo acknowledged this one")
	}
	if !briefInPrompt("❯ "+strings.ReplaceAll(strings.TrimRight(second, "\n"), "\n", "\n  "), second) {
		t.Error("a brief typed whole on the prompt line was not recognised")
	}
	// Typed up to the last body line, before its closing line: not whole yet.
	if briefInPrompt("❯ <rota-relay round=\"1\" from=\"orchestrator\">\n  build B", second) {
		t.Error("a half-typed brief counted as typed")
	}
	if relayQueued("• Queued\n  ↳ <rota-relay n=\"1\" round=\"1\" from=\"orchestrator\">\n", "<rota-relay n=\"2\" round=\"1\" from=\"orchestrator\">\nx\n</rota-relay>\n") {
		t.Error("relay 1's preview acknowledged relay 2")
	}
}

func TestHerdrCodexSendAcknowledgesFastCompletion(t *testing.T) {
	text := "--- ORCHESTRATOR (round 35) ---\nbuild issue 1800\n--- ROTA-SIG abc ---\n"
	file := filepath.Join(t.TempDir(), "brief.md")
	os.WriteFile(file, []byte(text), 0o600)
	for _, status := range []string{"working", "done", "idle"} {
		t.Run(status, func(t *testing.T) {
			sent := false
			f := &fake{handler: func(_ string, a []string) Result {
				switch a[1] {
				case "read":
					pane := "› Ask Codex to do anything\n"
					if sent {
						pane = "› " + text + "finished\n" + pane
					}
					return Result{Stdout: pane}
				case "prompt":
					sent = true
					return Result{Stdout: strings.Replace(agentJSON(status), `"agent_status":`, `"agent":"codex","agent_status":`, 1)}
				}
				return Result{}
			}}
			if err := New("herdr", deps(f, herdrEnv, &clock{})).Send(bg, "sam", "w9:t7", file); err != nil {
				t.Fatalf("acknowledged prompt: %v", err)
			}
		})
	}
}

func TestCallBoundsEveryHostCommandByCallTimeout(t *testing.T) {
	var got proc.Cmd
	d := Deps{Run: func(_ context.Context, c proc.Cmd) (Result, error) {
		got = c
		return Result{}, nil
	}}
	if _, err := d.call(context.Background(), "herdr", []string{"ping"}); err != nil {
		t.Fatal(err)
	}
	if got.Name != "herdr" || len(got.Args) != 1 || got.Args[0] != "ping" || got.Timeout != CallTimeout {
		t.Fatalf("cmd = %+v, want herdr ping with Timeout %s", got, CallTimeout)
	}
}

// A folder-trust dialog at launch is answered with the accepting keys, then
// the boot wait continues to the booted pane.
func TestTmuxSpawnAnswersStartupDialog(t *testing.T) {
	trust := readFixture(t, "trust-dialog-2.1.288.txt")
	answered := false
	f := &fake{handler: func(_ string, a []string) Result {
		checkTmuxTarget(t, a, "=rota:", "=rota:=w1")
		switch a[0] {
		case "capture-pane":
			if answered {
				return Result{Stdout: "? for shortcuts"}
			}
			return Result{Stdout: trust}
		case "send-keys":
			if a[len(a)-1] == "Enter" {
				answered = true
			}
		}
		return Result{}
	}}
	if _, err := New("tmux", deps(f, nil, &clock{})).Spawn(bg, SpawnOpts{Slot: "w1", Session: "rota", Cwd: "/wt", Launch: "claude", BootTimeout: 10}); err != nil {
		t.Fatalf("Spawn = %v", err)
	}
	if !answered {
		t.Errorf("dialog never answered:\n%s", f.log())
	}
}

// answers counts the Enter-ending send-keys calls made after the launch.
func (f *fake) answers() int {
	n := 0
	for _, c := range strings.Split(f.log(), "\n") {
		if strings.Contains(c, "send-keys") && strings.HasSuffix(c, "Enter") && !strings.Contains(c, "C-m") {
			n++
		}
	}
	return n
}

// A dialog with no accepting option gets no keys and is named at the timeout.
func TestTmuxSpawnUnanswerableDialogGetsNoKeys(t *testing.T) {
	pane := "Accessing workspace:\n\n ❯ 1. Maybe\n   2. Later\n\n Enter to confirm · Esc to cancel\n"
	f := &fake{handler: func(_ string, a []string) Result {
		if a[0] == "capture-pane" {
			return Result{Stdout: pane}
		}
		return Result{}
	}}
	_, err := New("tmux", deps(f, nil, &clock{})).Spawn(bg, SpawnOpts{Slot: "w1", Session: "rota", Cwd: "/wt", Launch: "claude", BootTimeout: 6})
	if !errors.Is(err, ErrDialogOpen) {
		t.Errorf("err = %v", err)
	}
	if n := f.answers(); n != 0 {
		t.Errorf("answers = %d, want 0", n)
	}
	for _, c := range strings.Split(f.log(), "\n") {
		if strings.Contains(c, "send-keys") && !strings.Contains(c, "C-m") {
			t.Errorf("unexpected keys: %s", c)
		}
	}
}
