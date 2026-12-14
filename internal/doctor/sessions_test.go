package doctor

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/l4ci/rota/internal/host"
	"github.com/l4ci/rota/internal/pidlive"
)

type sessionProcs struct {
	pidlive.Source
	state                          string
	unreadableState, unreadableCwd bool
}

func (s sessionProcs) Cwd(int) string {
	if s.unreadableCwd {
		return ""
	}
	return "/p/.worktrees/ben/subdir"
}
func (s sessionProcs) State(int) (string, bool) {
	if s.unreadableState {
		return "", false
	}
	if s.state != "" {
		return s.state, true
	}
	return "S", true
}

func sessionInput(rows []pidlive.ProcUse) Input {
	return Input{
		Look:        func(string) (string, bool) { return "", false },
		Procs:       sessionProcs{},
		ProcessUses: func() ([]pidlive.ProcUse, error) { return rows, nil },
		// Fixture starts are Unix seconds, with a pinned observation clock.
		ProcessAge: func(start uint64) (time.Duration, bool) {
			if start == 0 || start > 100000 {
				return 0, false
			}
			return time.Duration(100000-start) * time.Second, true
		},
		AgentSessions: func(context.Context) (SessionState, error) {
			return SessionState{Host: host.Tmux,
				Slots:  []SessionSlot{{Name: "ben", Worktree: "/p/.worktrees/ben"}},
				Agents: []host.Agent{{Tab: "rota:ben", Cwd: "/p/.worktrees/ben/subdir"}}}, nil
		},
	}
}

func TestDoctorLeakedSessions(t *testing.T) {
	in := sessionInput([]pidlive.ProcUse{{PID: 42, Start: 2800, Comm: "/opt/Agent App/claude"}})
	c := statusOf(Run(context.Background(), in), "agent sessions")
	if c.Status != Warn || !strings.Contains(c.Detail, "ben") || !strings.Contains(c.Detail, "27h0m0s") || !strings.Contains(c.Hint, "rota:ben") || !strings.Contains(c.Hint, "exit") {
		t.Fatalf("leaked session = %+v; want warning naming slot, age and how to end the actual session", c)
	}
}

func TestDoctorSessionRoundOwnership(t *testing.T) {
	for _, tc := range []struct {
		name                 string
		running, inRound     bool
		recorded, live, want string
	}{
		{"active", true, true, "rota:ben", "rota:ben", ""},
		{"parked between issues", true, true, "rota:ben", "rota:ben", ""},
		{"round ended", false, true, "rota:ben", "rota:ben", Warn},
		{"outside roster", true, false, "rota:ben", "rota:ben", Warn},
		{"different live session", true, true, "rota:new", "rota:old", Warn},
		{"no recorded handle", true, true, "", "rota:ben", Warn},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := sessionInput([]pidlive.ProcUse{{PID: 42, Start: 99930, Comm: "/usr/bin/codex"}})
			in.AgentSessions = func(context.Context) (SessionState, error) {
				return SessionState{Running: tc.running, Host: host.Tmux,
					Slots:  []SessionSlot{{Name: "ben", Worktree: "/p/.worktrees/ben", InRound: tc.inRound, Handle: tc.recorded}},
					Agents: []host.Agent{{Tab: tc.live, Cwd: "/p/.worktrees/ben"}}}, nil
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
		name              string
		rows              []pidlive.ProcUse
		procs             sessionProcs
		hostErr, tableErr error
		agents            []host.Agent
	}{
		{name: "host unavailable", hostErr: errors.New("host down")},
		{name: "process table unavailable", tableErr: errors.New("unreadable table")},
		{name: "age unavailable", rows: []pidlive.ProcUse{{PID: 42, Comm: "claude"}}},
		{name: "future start", rows: []pidlive.ProcUse{{PID: 42, Start: 100001, Comm: "claude"}}},
		{name: "host misses live process", rows: []pidlive.ProcUse{{PID: 42, Start: 99999, Comm: "claude"}}},
		{name: "host only sees a shell", rows: []pidlive.ProcUse{{PID: 42, Start: 99999, Comm: "bash"}}, agents: []host.Agent{{Tab: "rota:ben", Cwd: "/p/.worktrees/ben"}}},
		{name: "zombie is not live", procs: sessionProcs{state: "Z"}, rows: []pidlive.ProcUse{{PID: 42, Start: 99999, Comm: "claude"}}, agents: []host.Agent{{Tab: "rota:ben", Cwd: "/p/.worktrees/ben"}}},
		{name: "unreadable state", procs: sessionProcs{unreadableState: true}, rows: []pidlive.ProcUse{{PID: 42, Start: 99999, Comm: "claude"}}, agents: []host.Agent{{Tab: "rota:ben", Cwd: "/p/.worktrees/ben"}}},
		{name: "unreadable cwd", procs: sessionProcs{unreadableCwd: true}, rows: []pidlive.ProcUse{{PID: 42, Start: 99999, Comm: "claude"}}, agents: []host.Agent{{Tab: "rota:ben", Cwd: "/p/.worktrees/ben"}}},
		{name: "ambiguous processes", rows: []pidlive.ProcUse{{PID: 42, Start: 99999, Comm: "claude"}, {PID: 43, Start: 99998, Comm: "codex"}}, agents: []host.Agent{{Tab: "rota:ben", Cwd: "/p/.worktrees/ben"}}},
		{name: "one of two ages unavailable", rows: []pidlive.ProcUse{{PID: 42, Start: 99999, Comm: "claude"}, {PID: 43, Comm: "codex"}}, agents: []host.Agent{{Tab: "rota:ben", Cwd: "/p/.worktrees/ben"}}},
		{name: "ambiguous sessions", rows: []pidlive.ProcUse{{PID: 42, Start: 99999, Comm: "claude"}}, agents: []host.Agent{{Tab: "a", Cwd: "/p/.worktrees/ben"}, {Tab: "b", Cwd: "/p/.worktrees/ben"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := sessionInput(tc.rows)
			in.Procs = tc.procs
			in.ProcessUses = func() ([]pidlive.ProcUse, error) { return tc.rows, tc.tableErr }
			in.AgentSessions = func(context.Context) (SessionState, error) {
				return SessionState{Slots: []SessionSlot{{Name: "ben", Worktree: "/p/.worktrees/ben"}}, Agents: tc.agents}, tc.hostErr
			}
			c := statusOf(Run(context.Background(), in), "agent sessions")
			if c.Status != Skip {
				t.Fatalf("got %+v, want skip", c)
			}
		})
	}
}

func TestDoctorSessionCwdBoundary(t *testing.T) {
	in := sessionInput([]pidlive.ProcUse{{PID: 42, Start: 99999, Comm: "claude"}})
	in.AgentSessions = func(context.Context) (SessionState, error) {
		return SessionState{Slots: []SessionSlot{{Name: "be", Worktree: "/p/.worktrees/be"}}, Agents: []host.Agent{{Tab: "rota:ben", Cwd: "/p/.worktrees/ben"}}}, nil
	}
	if c := statusOf(Run(context.Background(), in), "agent sessions"); c.Name != "" {
		t.Fatalf("sibling prefix became slot ownership: %+v", c)
	}
}
