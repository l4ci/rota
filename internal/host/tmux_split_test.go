package host

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/l4ci/rota/internal/proc"
)

// splitWindow fakes one worker window: %1 (pid 11) is the agent's pane, and a
// human's split adds %2 (pid 22), which becomes the active one. A window target
// resolves to the active pane, as in tmux.
type splitWindow struct {
	split, killed bool
	recorded      string // @rota_pane
	got           map[string][]string
}

func (w *splitWindow) active() string {
	if w.split {
		return "%2"
	}
	return "%1"
}

func (w *splitWindow) handle(_ string, a []string) Result {
	pane := w.active()
	if i := slices.Index(a, "-t"); i >= 0 && strings.HasPrefix(a[i+1], "%") {
		pane = a[i+1]
	}
	switch a[0] {
	case "set-option":
		w.recorded = w.active()
	case "show-options":
		return Result{Stdout: w.recorded + "\n"}
	case "paste-buffer", "send-keys":
		w.got[pane] = append(w.got[pane], a[0])
	case "capture-pane":
		return Result{Stdout: "? for shortcuts " + pane + strings.Repeat(".", len(w.got[pane])) + "\n"}
	case "kill-window":
		w.killed = true
	case "list-windows":
		if w.killed {
			return Result{}
		}
		if w.recorded != "" && strings.Contains(a[len(a)-1], "@rota_pane") {
			return Result{Stdout: "w1 11\n"}
		}
		return Result{Stdout: map[string]string{"%1": "w1 11\n", "%2": "w1 22\n"}[w.active()]}
	}
	return Result{}
}

// A human who splits a worker's window leaves their own shell active in it.
// Everything rota sends, reads and proves must still be about the agent's pane.
func TestTmuxSplitWindowStillAddressesTheAgentPane(t *testing.T) {
	brief := filepath.Join(t.TempDir(), "p.md")
	if err := os.WriteFile(brief, []byte("hi"), 0o600); err != nil {
		t.Fatal(err)
	}
	w := &splitWindow{got: map[string][]string{}}
	d := deps(&fake{handler: w.handle}, nil, &clock{})
	var treeOf int
	d.Tree = func(pid int) []int { treeOf = pid; return []int{pid} }
	h := New(Tmux, d)
	handle, err := h.Spawn(bg, SpawnOpts{Slot: "w1", Session: "rota", Cwd: "/wt", Launch: "claude", BootTimeout: 4})
	if err != nil {
		t.Fatal(err)
	}
	w.split, w.got = true, map[string][]string{}

	if err := h.Send(bg, "w1", handle, brief); err != nil {
		t.Fatalf("Send = %v", err)
	}
	if len(w.got["%2"]) != 0 || !slices.Equal(w.got["%1"], []string{"paste-buffer", "send-keys"}) {
		t.Errorf("sent to the human's pane: %v, to the agent's: %v", w.got["%2"], w.got["%1"])
	}
	if r, err := h.ReadPane(bg, "w1", handle, 40); err != nil || !strings.Contains(r.Text, "%1") {
		t.Errorf("ReadPane = %q, %v, want the agent's pane %%1", r.Text, err)
	}
	ph := h.(PaneHost)
	if text := ph.CapturePane(bg, ph.PaneOf(bg, "w1", handle), 60); !strings.Contains(text, "%1") {
		t.Errorf("CapturePane = %q, want the agent's pane %%1", text)
	}
	if err := h.Kill(bg, "w1", handle); err != nil {
		t.Fatalf("Kill = %v", err)
	}
	if treeOf != 11 {
		t.Errorf("Kill recorded the tree of pid %d, want the agent pane's 11", treeOf)
	}
}

// A query that fails does not say the window has no recorded pane. Falling back
// to the active pane then could type into the human's shell.
func TestTmuxFailedAgentPaneQuerySendsAndReadsNothing(t *testing.T) {
	brief := filepath.Join(t.TempDir(), "p.md")
	if err := os.WriteFile(brief, []byte("unique brief tail"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		stderr string
		gone   bool
	}{
		{"error connecting to /tmp/tmux-1000/default (Permission denied)", false},
		{"no server running on /tmp/tmux-1000/default", true},
	} {
		t.Run(tc.stderr, func(t *testing.T) {
			f := &fake{handler: func(_ string, a []string) Result {
				switch a[0] {
				case "show-options":
					return Result{ExitCode: 1, Stderr: tc.stderr + "\n"}
				case "capture-pane":
					return Result{Stdout: "❯ unique brief tail\n"}
				}
				return Result{}
			}}
			h := New(Tmux, deps(f, nil, &clock{}))
			if err := h.Send(bg, "w1", "rota:w1", brief); !errors.Is(err, ErrNotSubmitted) || !strings.Contains(err.Error(), tc.stderr) {
				t.Errorf("Send = %v, want not submitted, with tmux's own words", err)
			}
			// Handled, or dispatch would go on to paste a second copy.
			if handled, err := h.Capabilities().Resubmitter.SubmitPending(bg, "w1", "rota:w1", brief); !handled || !errors.Is(err, ErrNotSubmitted) {
				t.Errorf("SubmitPending = %v, %v, want handled and not submitted", handled, err)
			}
			if r, err := h.ReadPane(bg, "w1", "rota:w1", 40); err == nil || r.Text != "" || errors.Is(err, ErrPaneGone) != tc.gone {
				t.Errorf("ReadPane = %q, %v, want an error with gone=%v", r.Text, err, tc.gone)
			}
			if n := f.count("tmux paste-buffer") + f.count("tmux send-keys") + f.count("tmux capture-pane"); n != 0 {
				t.Errorf("the window's active pane was used:\n%s", f.log())
			}
		})
	}
}

// Once the agent's pane has left the window, the window lists no pid for it. A window
// that a human's pane keeps open is still there: that is no proof it is gone.
func TestTmuxKillWithoutTheAgentPaneStillProvesTheWindowGone(t *testing.T) {
	err := New(Tmux, deps(&fake{handler: windows("w1 \n")}, nil, &clock{})).Kill(bg, "w1", "rota:w1")
	if err == nil || !strings.Contains(err.Error(), "still running (window rota:w1)") {
		t.Errorf("Kill = %v, want the surviving window reported", err)
	}
}

// The same path against a real, private tmux server: the fake cannot prove what
// tmux does with a window target, a window option or a format.
func TestTmuxSplitWindowOnARealServer(t *testing.T) {
	binary := os.Getenv("ROTA_TEST_TMUX_BINARY")
	if binary == "" {
		t.Skip("set ROTA_TEST_TMUX_BINARY to opt into a private real tmux server")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	dir := t.TempDir()
	run := func(ctx context.Context, c proc.Cmd) (proc.Result, error) {
		c.Name, c.Args = binary, append([]string{"-S", filepath.Join(dir, "s"), "-f", "/dev/null"}, c.Args...)
		return proc.Run(ctx, c)
	}
	tm := func(args ...string) string {
		t.Helper()
		r, err := run(ctx, proc.Cmd{Args: args})
		if err != nil || r.ExitCode != 0 {
			t.Fatalf("tmux %v: %v, %s", args, err, r.Stderr)
		}
		return strings.TrimSpace(r.Stdout)
	}
	t.Cleanup(func() { _, _ = run(context.Background(), proc.Cmd{Args: []string{"kill-server"}}) })
	brief := filepath.Join(dir, "p.md")
	if err := os.WriteFile(brief, []byte("relay-text\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var trees []int
	h := New(Tmux, Deps{Run: run, Getenv: func(string) string { return "" },
		Tree: func(pid int) []int { trees = append(trees, pid); return []int{pid} }})
	handle, err := h.Spawn(ctx, SpawnOpts{Slot: "w1", Session: "rota", Cwd: dir, Launch: "echo '? for shortcuts'; cat", BootTimeout: 10})
	if err != nil {
		t.Fatal(err)
	}
	agent := tm("list-panes", "-t", "=rota:=w1", "-F", "#{pane_id}")
	agentPID := tm("display-message", "-p", "-t", agent, "#{pane_pid}")
	human := tm("split-window", "-P", "-F", "#{pane_id}", "-t", "=rota:=w1", "cat")
	if err := h.Send(ctx, "w1", handle, brief); err != nil {
		t.Errorf("Send = %v", err)
	}
	if got := tm("capture-pane", "-p", "-t", human); got != "" {
		t.Errorf("the human's pane got %q", got)
	}
	if r, err := h.ReadPane(ctx, "w1", handle, 40); err != nil || !strings.Contains(r.Text, "relay-text") || !strings.Contains(r.Text, "for shortcuts") {
		t.Errorf("ReadPane = %q, %v, want the agent's pane with the relay", r.Text, err)
	}
	if err := h.Kill(ctx, "w1", handle); err != nil {
		t.Errorf("Kill = %v", err)
	}
	if len(trees) == 0 || strconv.Itoa(trees[0]) != agentPID {
		t.Errorf("Kill recorded the trees of %v, want the agent pane's %s", trees, agentPID)
	}
}
