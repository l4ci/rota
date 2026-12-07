package host

import (
	"errors"
	"strings"
	"testing"
)

func TestTmuxKillMissingSocketHint(t *testing.T) {
	const socket = "/alternate tmux/tmux-1000/default"
	for _, tc := range []struct {
		name, reason  string
		before, after bool
		wantHint      bool
	}{
		{"missing before and after", "No such file or directory", true, true, true},
		{"missing before only", "No such file or directory", true, false, true},
		{"missing after only", "No such file or directory", false, true, true},
		{"permission denied", "Permission denied", true, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			closed := false
			f := &fake{handler: func(_ string, args []string) Result {
				switch args[0] {
				case "kill-window":
					closed = true
				case "list-windows":
					if (!closed && tc.before) || (closed && tc.after) {
						return Result{ExitCode: 1, Stderr: "error connecting to " + socket + " (" + tc.reason + ")\n"}
					}
					if !closed {
						return Result{Stdout: "w1 4242\n"}
					}
				}
				return Result{}
			}}
			h := New(Tmux, deps(f, map[string]string{"TMUX_TMPDIR": "/alternate tmux"}, &clock{}))
			err := h.Kill(bg, "w1", "rota:w1")
			if err == nil || !strings.Contains(err.Error(), "could not be verified") {
				t.Fatalf("Kill = %v, want unverified refusal", err)
			}
			if tc.wantHint {
				for _, want := range []string{"TMUX_TMPDIR", socket} {
					if !strings.Contains(err.Error(), want) {
						t.Errorf("Kill = %v, want recovery hint containing %q", err, want)
					}
				}
			} else if strings.Contains(err.Error(), "TMUX_TMPDIR") {
				t.Errorf("Kill = %v, permission failure should not get a missing-socket hint", err)
			}
		})
	}
}

// Exercise both public paths against the same external failure: losing contact
// with a socket cannot prove absence, even when its path no longer exists.
func TestTmuxReadPaneAndKillAgreeOnAbsence(t *testing.T) {
	for _, tc := range []struct {
		stderr string
		gone   bool
	}{
		{"can't find window: w1", true},
		{"can't find pane: %3", true},
		{"can't find session: rota", true},
		{"no server running on /tmp/tmux-1000/default", true},
		{"error connecting to /tmp/tmux-1000/default (No such file or directory)", false},
		{"error connecting to /tmp/tmux-1000/default (Permission denied)", false},
		{"capture-pane: out of memory", false},
	} {
		t.Run(tc.stderr, func(t *testing.T) {
			f := &fake{handler: func(string, []string) Result {
				return Result{ExitCode: 1, Stderr: tc.stderr}
			}}
			h := New(Tmux, deps(f, nil, &clock{}))
			_, err := h.ReadPane(bg, "w1", "rota:w1", 40)
			if err == nil || errors.Is(err, ErrPaneGone) != tc.gone {
				t.Errorf("ReadPane = %v, want gone=%v", err, tc.gone)
			}
			err = h.Kill(bg, "w1", "rota:w1")
			if tc.gone {
				if err != nil {
					t.Errorf("Kill = %v, want verified absence", err)
				}
			} else if err == nil || !strings.Contains(err.Error(), "could not be verified") {
				t.Errorf("Kill = %v, want unverified refusal", err)
			}
		})
	}
}
