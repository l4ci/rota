package worker

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/l4ci/rota/internal/host"
	"github.com/l4ci/rota/internal/proc"
)

// Exercise the adapter as well as Poll: visible-only capture used to miss this
// DONE even on its second, wider read. No user's tmux server is involved.
func TestPollTmuxFindsDoneInScrollback(t *testing.T) {
	for _, tc := range []struct {
		name     string
		width    int
		evidence string
	}{
		{"history", 80, "issues:#7"},
		{"wrapped history", 30, "https://github.com/o/r/pull/5153"},
	} {
		t.Run(tc.name, func(t *testing.T) { pollTmuxHistory(t, tc.width, tc.evidence) })
	}
}

func pollTmuxHistory(t *testing.T, width int, evidence string) {
	t.Helper()
	binary := os.Getenv("ROTA_TEST_TMUX_BINARY")
	if binary == "" {
		t.Skip("set ROTA_TEST_TMUX_BINARY to opt into a private real tmux server")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	socket := filepath.Join(t.TempDir(), "tmux.sock")
	run := func(ctx context.Context, c proc.Cmd) (proc.Result, error) {
		c.Name = binary
		c.Args = append([]string{"-S", socket, "-f", "/dev/null"}, c.Args...)
		return proc.Run(ctx, c)
	}
	call := func(args ...string) {
		t.Helper()
		r, err := run(ctx, proc.Cmd{Name: "tmux", Args: args})
		if err != nil || r.ExitCode != 0 {
			t.Fatalf("tmux %v: %v, %s", args, err, r.Stderr)
		}
	}
	t.Cleanup(func() { _, _ = run(context.Background(), proc.Cmd{Name: "tmux", Args: []string{"kill-server"}}) })
	quote := func(s string) string { return "'" + strings.ReplaceAll(s, "'", "'\"'\"'") + "'" }
	script := "printf '%s\\n' " + quote("ROTA-DONE w1 "+evidence) + "; i=0; while [ $i -lt 25 ]; do printf 'later output\\n'; i=$((i+1)); done; " + quote(binary) + " -S " + quote(socket) + " wait-for -S ready; " + quote(binary) + " -S " + quote(socket) + " wait-for hold"
	call("new-session", "-d", "-s", "rota", "-n", "w1", "-x", strconv.Itoa(width), "-y", "10", script)
	call("wait-for", "ready")
	size, err := run(ctx, proc.Cmd{Name: "tmux", Args: []string{"display-message", "-p", "-t", "=rota:=w1", "#{pane_height}"}})
	visibleRows, parseErr := strconv.Atoi(strings.TrimSpace(size.Stdout))
	if err != nil || size.ExitCode != 0 || parseErr != nil || visibleRows < 1 || visibleRows >= 25 {
		t.Fatalf("pane height=%q, %v, %v", size.Stdout, err, parseErr)
	}
	dir, _ := pollRegistry(t, host.Tmux)
	h := host.New(host.Tmux, host.Deps{Run: run, Getenv: func(string) string { return "" }})
	res, err := envWith(h).Poll(ctx, dir, PollOpts{Slot: "w1", Lines: 60})
	if err != nil || len(res.Slots) != 1 || res.Slots[0].State != StateDone || res.Slots[0].Evidence != evidence {
		t.Fatalf("%d visible rows, 25 later output rows: poll=%+v, err=%v", visibleRows, res, err)
	}
	t.Logf("visible_rows=%d later_output_rows=25 done_found=1", visibleRows)
}
