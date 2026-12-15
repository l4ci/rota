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
	cwds                           map[int]string
}

func (s sessionProcs) Cwd(pid int) string {
	if s.unreadableCwd {
		return ""
	}
	if s.cwds != nil {
		return s.cwds[pid]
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

func TestDoctorNativeClaudeSession(t *testing.T) {
	in := sessionInput([]pidlive.ProcUse{{
		PID: 42, Start: 2800, Comm: "2.1.346",
		Exe: "/home/u/.local/share/claude/versions/2.1.346",
	}})
	c := statusOf(Run(context.Background(), in), "agent sessions")
	if c.Status != Warn || !strings.Contains(c.Detail, "27h0m0s") || !strings.Contains(c.Hint, "rota:ben") {
		t.Fatalf("native Claude session = %+v; want warning with age and session", c)
	}
}

func TestDoctorWrapperAndChildAreOneSession(t *testing.T) {
	const exe = "/home/u/.local/share/claude/versions/2.1.346"
	// The native child is deliberately first; the wrapper's earlier start
	// determines the session age regardless of process-table ordering.
	in := sessionInput([]pidlive.ProcUse{
		{PID: 43, PPID: 42, Start: 96400, Comm: "2.1.346", Exe: exe},
		{PID: 42, PPID: 1, Start: 2800, Comm: "claude", Exe: exe},
	})
	report := Run(context.Background(), in)
	c := statusOf(report, "agent sessions")
	count := 0
	for _, check := range report.Checks {
		if check.Name == "agent sessions" {
			count++
		}
	}
	t.Logf("session checks=%d; status=%s; detail=%s", count, c.Status, c.Detail)
	if count != 1 || c.Status != Warn || !strings.Contains(c.Detail, "27h0m0s") || !strings.Contains(c.Hint, "rota:ben") {
		t.Fatalf("wrapper and native child = %+v; want one session warning with the wrapper's 27h age", c)
	}
}

func TestDoctorSessionProcessTrees(t *testing.T) {
	const exe = "/home/u/.local/share/claude/versions/2.1.346"
	for _, tc := range []struct {
		name, want, age string
		rows            []pidlive.ProcUse
		cwds            map[int]string
		noHostAgent     bool
	}{
		{name: "unrelated sessions remain ambiguous", want: Warn, rows: []pidlive.ProcUse{
			{PID: 42, PPID: 1, Start: 2800, Comm: "claude", Exe: exe},
			{PID: 43, PPID: 1, Start: 96400, Comm: "2.1.346", Exe: exe},
		}},
		{name: "ancestor through a shell", want: Warn, age: "27h0m0s", rows: []pidlive.ProcUse{
			{PID: 44, PPID: 43, Start: 96400, Comm: "2.1.346", Exe: exe},
			{PID: 43, PPID: 42, Start: 96300, Comm: "sh"},
			{PID: 42, PPID: 1, Start: 2800, Comm: "claude", Exe: exe},
		}},
		{name: "ancestor in another worktree", want: Warn, age: "1h0m0s", rows: []pidlive.ProcUse{
			{PID: 42, PPID: 1, Start: 2800, Comm: "claude", Exe: exe},
			{PID: 43, PPID: 42, Start: 96400, Comm: "2.1.346", Exe: exe},
		}, cwds: map[int]string{42: "/p/.worktrees/dana", 43: "/p/.worktrees/ben"}},
		{name: "cycle remains unknown without a host agent", want: Warn, noHostAgent: true, rows: []pidlive.ProcUse{
			{PID: 42, PPID: 43, Start: 2800, Comm: "claude", Exe: exe},
			{PID: 43, PPID: 42, Start: 96400, Comm: "2.1.346", Exe: exe},
		}},
		{name: "unnamed child remains unknown", want: Warn, rows: []pidlive.ProcUse{
			{PID: 42, PPID: 1, Start: 2800, Comm: "claude", Exe: exe},
			{PID: 43, PPID: 42},
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := sessionInput(tc.rows)
			if tc.cwds != nil {
				in.Procs = sessionProcs{cwds: tc.cwds}
			}
			if tc.noHostAgent {
				in.AgentSessions = func(context.Context) (SessionState, error) {
					return SessionState{Slots: []SessionSlot{{Name: "ben", Worktree: "/p/.worktrees/ben"}}}, nil
				}
			}
			c := statusOf(Run(context.Background(), in), "agent sessions")
			if c.Status != tc.want || tc.age != "" && !strings.Contains(c.Detail, tc.age) {
				t.Fatalf("session tree = %+v; want %s with age %q", c, tc.want, tc.age)
			}
		})
	}
}

func TestDoctorSessionExecutableIdentity(t *testing.T) {
	for _, tc := range []struct {
		name string
		row  pidlive.ProcUse
		want string
	}{
		{name: "native argv0", row: pidlive.ProcUse{Comm: "2.1.346", Argv0: "/home/u/.local/share/claude/versions/2.1.346"}, want: Warn},
		{name: "native codex", row: pidlive.ProcUse{Comm: "MainThread", Exe: "/home/u/.npm/lib/node_modules/@openai/codex/vendor/x86_64/codex/codex"}, want: Warn},
		{name: "comm basename only", row: pidlive.ProcUse{Comm: "/home/u/claude/editor"}, want: "unknown"},
		{name: "whole path elements only", row: pidlive.ProcUse{Comm: "editor", Exe: "/home/u/not-claude/editor"}, want: "unknown"},
		{name: "open file is not identity", row: pidlive.ProcUse{Comm: "editor", Paths: []string{"/home/u/claude/notes.md"}}, want: "unknown"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.row.PID, tc.row.Start = 42, 2800
			c := statusOf(Run(context.Background(), sessionInput([]pidlive.ProcUse{tc.row})), "agent sessions")
			// A recognized session warns with its age; anything else stays
			// unobserved: still a warn, but "cannot associate", never an age.
			recognized := strings.Contains(c.Detail, "27h0m0s")
			if c.Status != Warn || recognized != (tc.want == Warn) {
				t.Fatalf("session identity = %+v; want %s (with age for a session)", c, tc.want)
			}
		})
	}
}

func TestDoctorSessionWithoutCommIsUnknown(t *testing.T) {
	// A failed macOS ps join leaves the lsof row with paths but no identity.
	// No host agent was observed, so the row itself must keep this uncertain.
	in := sessionInput([]pidlive.ProcUse{{PID: 42, Paths: []string{"/p/.worktrees/ben/subdir"}}})
	in.AgentSessions = func(context.Context) (SessionState, error) {
		return SessionState{Slots: []SessionSlot{{Name: "ben", Worktree: "/p/.worktrees/ben"}}}, nil
	}
	c := statusOf(Run(context.Background(), in), "agent sessions")
	if c.Status != Warn || !strings.Contains(c.Detail, "ben") {
		t.Fatalf("unnamed process in slot = %+v; want warn naming the uncertain slot", c)
	}
}

func TestDoctorSessionUnknownCommScoping(t *testing.T) {
	for _, tc := range []struct {
		name, slot, want string
		knownSession     bool
	}{
		{name: "unknown beside a known session", slot: "ben", knownSession: true, want: Warn},
		{name: "unknown outside the slot", slot: "be"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rows := []pidlive.ProcUse{{PID: 43}}
			var agents []host.Agent
			if tc.knownSession {
				rows = append(rows, pidlive.ProcUse{PID: 42, Start: 2800, Comm: "claude"})
				agents = []host.Agent{{Tab: "rota:ben", Cwd: "/p/.worktrees/ben"}}
			}
			in := sessionInput(rows)
			in.AgentSessions = func(context.Context) (SessionState, error) {
				return SessionState{Slots: []SessionSlot{{Name: tc.slot, Worktree: "/p/.worktrees/" + tc.slot}}, Agents: agents}, nil
			}
			if c := statusOf(Run(context.Background(), in), "agent sessions"); c.Status != tc.want {
				t.Fatalf("unknown process evidence = %+v; want %q", c, tc.want)
			}
		})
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
			if c.Status != Warn || c.Hint == "" {
				t.Fatalf("got %+v, want warn with a hint", c)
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
