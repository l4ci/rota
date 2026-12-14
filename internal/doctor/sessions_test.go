package doctor

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/l4ci/rota/internal/host"
	"github.com/l4ci/rota/internal/pidlive"
	"github.com/l4ci/rota/internal/proc"
)

type sessionProcs struct{ pidlive.Source }

func (sessionProcs) Cwd(int) string { return "/p/.worktrees/ben/subdir" }

func TestDoctorLeakedSessions(t *testing.T) {
	in := Input{
		Look:  func(string) (string, bool) { return "", false },
		Procs: sessionProcs{},
		Exec: func(_ context.Context, cmd proc.Cmd) (Result, error) {
			if cmd.Name != "ps" {
				t.Fatalf("unexpected command: %+v", cmd)
			}
			return Result{Stdout: "42 1-03:00:00 S claude\n"}, nil
		},
		AgentSessions: func(context.Context) (SessionState, error) {
			return SessionState{
				Host:   host.Tmux,
				Slots:  []SessionSlot{{Name: "ben", Worktree: "/p/.worktrees/ben"}},
				Agents: []host.Agent{{Tab: "rota:ben", Cwd: "/p/.worktrees/ben/subdir"}},
			}, nil
		},
	}
	r := Run(context.Background(), in)
	c := statusOf(r, "agent sessions")
	if c.Status != Warn || !strings.Contains(c.Detail, "ben") || !strings.Contains(c.Detail, "27h0m0s") || !strings.Contains(c.Hint, "rota:ben") || !strings.Contains(c.Hint, "exit") {
		t.Fatalf("leaked session = %+v; want warning naming slot, age and how to end the actual session", c)
	}
}

func TestDoctorSessionRoundOwnership(t *testing.T) {
	for _, tc := range []struct {
		name             string
		running, inRound bool
		recorded, live   string
		want             string
	}{
		{"active", true, true, "rota:ben", "rota:ben", ""},
		{"parked between issues", true, true, "rota:ben", "rota:ben", ""},
		{"round ended", false, true, "rota:ben", "rota:ben", Warn},
		{"outside roster", true, false, "rota:ben", "rota:ben", Warn},
		{"different live session", true, true, "rota:new", "rota:old", Warn},
		{"no recorded handle", true, true, "", "rota:ben", Warn},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := Input{
				Look: func(string) (string, bool) { return "", false }, Procs: sessionProcs{},
				Exec: func(context.Context, proc.Cmd) (Result, error) {
					return Result{Stdout: "42 01:10 S /usr/bin/codex\n"}, nil
				},
				AgentSessions: func(context.Context) (SessionState, error) {
					return SessionState{Running: tc.running, Host: host.Tmux,
						Slots:  []SessionSlot{{Name: "ben", Worktree: "/p/.worktrees/ben", InRound: tc.inRound, Handle: tc.recorded}},
						Agents: []host.Agent{{Tab: tc.live, Cwd: "/p/.worktrees/ben"}}}, nil
				},
			}
			c := statusOf(Run(context.Background(), in), "agent sessions")
			if c.Status != tc.want {
				t.Fatalf("got %+v, want status %q", c, tc.want)
			}
			if tc.want == Warn && !strings.Contains(c.Hint, tc.live) {
				t.Fatalf("hint names wrong session: %+v", c)
			}
		})
	}
}

func TestDoctorSessionUnknownEvidence(t *testing.T) {
	for _, tc := range []struct {
		name, output string
		hostErr      error
		agents       []host.Agent
	}{
		{name: "host unavailable", hostErr: errors.New("host down")},
		{name: "process table unavailable"},
		{name: "malformed table", output: "42 unreadable"},
		{name: "age unavailable", output: "42 unknown S claude"},
		{name: "host misses live process", output: "42 00:01 S claude"},
		{name: "host only sees a shell", output: "42 00:01 S bash", agents: []host.Agent{{Tab: "rota:ben", Cwd: "/p/.worktrees/ben"}}},
		{name: "zombie is not live", output: "42 00:01 Z claude", agents: []host.Agent{{Tab: "rota:ben", Cwd: "/p/.worktrees/ben"}}},
		{name: "ambiguous processes", output: "42 00:01 S claude\n43 00:02 S codex", agents: []host.Agent{{Tab: "rota:ben", Cwd: "/p/.worktrees/ben"}}},
		{name: "ambiguous sessions", output: "42 00:01 S claude", agents: []host.Agent{{Tab: "a", Cwd: "/p/.worktrees/ben"}, {Tab: "b", Cwd: "/p/.worktrees/ben"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := Input{
				Look: func(string) (string, bool) { return "", false }, Procs: sessionProcs{},
				Exec: func(context.Context, proc.Cmd) (Result, error) { return Result{Stdout: tc.output}, nil },
				AgentSessions: func(context.Context) (SessionState, error) {
					return SessionState{Slots: []SessionSlot{{Name: "ben", Worktree: "/p/.worktrees/ben"}}, Agents: tc.agents}, tc.hostErr
				},
			}
			c := statusOf(Run(context.Background(), in), "agent sessions")
			if c.Status != Skip {
				t.Fatalf("got %+v, want skip", c)
			}
		})
	}
}

func TestDoctorSessionCwdBoundary(t *testing.T) {
	in := Input{
		Look: func(string) (string, bool) { return "", false }, Procs: sessionProcs{},
		Exec: func(context.Context, proc.Cmd) (Result, error) { return Result{Stdout: "42 00:01 S claude"}, nil },
		AgentSessions: func(context.Context) (SessionState, error) {
			return SessionState{Slots: []SessionSlot{{Name: "be", Worktree: "/p/.worktrees/be"}}, Agents: []host.Agent{{Tab: "rota:ben", Cwd: "/p/.worktrees/ben"}}}, nil
		},
	}
	if c := statusOf(Run(context.Background(), in), "agent sessions"); c.Name != "" {
		t.Fatalf("sibling prefix became slot ownership: %+v", c)
	}
}
