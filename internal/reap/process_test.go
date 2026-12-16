package reap

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/l4ci/rota/internal/host"
	"github.com/l4ci/rota/internal/pidlive"
	"github.com/l4ci/rota/internal/round"
)

// fp is one process of a fake machine.
type fp struct {
	ppid  int
	start uint64
	comm  string
	exe   string // the executable path, "" when unread
	argv0 string
	paths []string
	// hidden: missing from the path table, as a process that denies its reads
	// (systemd --user) is; Parents, Stat and Comm still answer for it.
	hidden bool
	dead   bool
	// cgroup is the unit /proc/<pid>/cgroup names, "" when unreadable.
	cgroup string
	// ignoresTerm: SIGTERM leaves it running.
	ignoresTerm bool
	// startUnread: the signal sender cannot read its start time again, so
	// it answers pidlive.ErrUnproven, as pidlive.Signal does.
	startUnread bool
}

// procWorld is a fake process table and signal sender: no test here sends a
// real signal or reads the real /proc.
type procWorld struct {
	p          map[int]*fp
	parentsErr bool
	tableErr   error
	sent       []string
	// onSignal runs after a signal is delivered.
	onSignal func(w *procWorld, pid int, sig syscall.Signal)
}

// world is this machine as the design measured it: systemd --user (1364)
// parents a tmux server and herdr-core, whose pane shell runs rota (900).
// Orphan 501 (node) was left in .worktrees/kit with a child and a grandchild.
func world() *procWorld {
	return &procWorld{p: map[int]*fp{
		1:    {ppid: 0, start: 1, comm: "systemd", hidden: true},
		1364: {ppid: 1, start: 13, comm: "systemd", hidden: true},
		4973: {ppid: 1364, start: 49, comm: "tmux: server", cgroup: "tmux-spawn-1.scope", paths: []string{"/home/vo"}},
		2135: {ppid: 1364, start: 21, comm: "herdr-core", paths: []string{"/home/vo"}},
		2148: {ppid: 2135, start: 22, comm: "zsh", paths: []string{"/home/vo"}},
		900:  {ppid: 2148, start: 90, comm: "rota", paths: []string{"/r"}},
		501:  {ppid: 1364, start: 5010, comm: "node", cgroup: "vte-spawn-1.scope", paths: []string{"/r/.worktrees/kit/web", "/usr/bin/node"}},
		502:  {ppid: 501, start: 5020, comm: "chrome", paths: []string{"/r/.worktrees/kit"}},
		503:  {ppid: 502, start: 5030, comm: "chrome", paths: []string{"/usr/lib/chrome"}},
	}}
}

func (w *procWorld) State(pid int) (string, bool) {
	if p := w.p[pid]; p != nil && !p.dead {
		return "S", true
	}
	return "", false
}

func (w *procWorld) Stat(pid int) (int, uint64, bool) {
	if p := w.p[pid]; p != nil && !p.dead {
		return p.ppid, p.start, true
	}
	return 0, 0, false
}

func (w *procWorld) Comm(pid int) string {
	if p := w.p[pid]; p != nil && !p.dead {
		return p.comm
	}
	return ""
}

func (w *procWorld) Cwd(int) string { return "" }

func (w *procWorld) Cgroup(pid int) (string, bool) {
	if p := w.p[pid]; p != nil && !p.dead && p.cgroup != "" {
		return p.cgroup, true
	}
	return "", false
}

func (w *procWorld) Parents() (map[int]int, bool) {
	if w.parentsErr {
		return nil, false
	}
	m := map[int]int{}
	for pid, p := range w.p {
		if !p.dead {
			m[pid] = p.ppid
		}
	}
	return m, true
}

func (w *procWorld) Listeners(context.Context) ([]pidlive.Listener, bool) { return nil, false }

func (w *procWorld) uses() ([]ProcUse, error) {
	if w.tableErr != nil {
		return nil, w.tableErr
	}
	var pids []int
	for pid, p := range w.p {
		if !p.dead && !p.hidden {
			pids = append(pids, pid)
		}
	}
	sort.Ints(pids)
	var out []ProcUse
	for _, pid := range pids {
		p := w.p[pid]
		out = append(out, ProcUse{PID: pid, PPID: p.ppid, Start: p.start, Comm: p.comm, Exe: p.exe, Argv0: p.argv0, Paths: p.paths})
	}
	return out, nil
}

// signal is pidlive.Signal over the fake: it signals pid only while pid is
// still the process started at start. A dead process's children move to
// systemd --user, the subreaper on this host.
func (w *procWorld) signal(pid int, start uint64, sig syscall.Signal) error {
	p := w.p[pid]
	if p == nil || p.dead || p.start != start {
		return syscall.ESRCH
	}
	if p.startUnread {
		return fmt.Errorf("pid %d: %w", pid, pidlive.ErrUnproven)
	}
	if sig == 0 {
		return nil
	}
	w.sent = append(w.sent, fmt.Sprintf("%s %d", sigName(sig), pid))
	if sig == syscall.SIGKILL || (sig == syscall.SIGTERM && !p.ignoresTerm) {
		p.dead = true
		for _, c := range w.p {
			if c.ppid == pid {
				c.ppid = 1364
			}
		}
	}
	if w.onSignal != nil {
		w.onSignal(w, pid, sig)
	}
	return nil
}

func sigName(sig syscall.Signal) string {
	switch sig {
	case syscall.SIGTERM:
		return "TERM"
	case syscall.SIGKILL:
		return "KILL"
	}
	return sig.String()
}

func procInput(t *testing.T, w *procWorld) Input {
	t.Helper()
	oldGrace, oldPoll := processTermGrace, processPoll
	processTermGrace, processPoll = 50*time.Millisecond, time.Millisecond
	t.Cleanup(func() { processTermGrace, processPoll = oldGrace, oldPoll })
	in := input(repo(nil, nil), nil, nil, nil)
	in.Procs = w
	in.ProcessUses = w.uses
	in.Self = 900
	in.Signal = w.signal
	in.CheapProcessUses = true
	return in
}

func findProcs(t *testing.T, in Input) Result {
	t.Helper()
	return find(t, in, KindProcess)
}

func TestProcessOrphanInWorktreeIsCandidate(t *testing.T) {
	for name, ppid := range map[string]int{"user service manager": 1364, "init": 1} {
		t.Run(name, func(t *testing.T) {
			w := world()
			w.p[501].ppid = ppid
			res := findProcs(t, procInput(t, w))
			if got := ids(res.Candidates); !reflect.DeepEqual(got, []string{"process:501"}) {
				t.Fatalf("candidates = %v, warnings %v", got, res.Warnings)
			}
			c := res.Candidates[0]
			if c.Kind != KindProcess || c.PID != 501 || c.Start != 5010 || c.Name != "node" || c.Path != "/r/.worktrees/kit" {
				t.Errorf("candidate = %+v", c)
			}
			for _, want := range []string{"parent gone", fmt.Sprintf("ppid %d", ppid), ".worktrees/kit", "2 descendants"} {
				if !strings.Contains(c.Reason, want) {
					t.Errorf("reason %q lacks %q", c.Reason, want)
				}
			}
		})
	}
}

// A live parent, a terminal host server above all, means the process is not
// orphaned: a pane shell in a parked slot must never be listed (AC-1).
func TestProcessWithLiveParentIsNotListed(t *testing.T) {
	for name, parent := range map[string]int{"tmux server": 4973, "herdr-core": 2135, "pane shell": 2148} {
		t.Run(name, func(t *testing.T) {
			w := world()
			w.p[501].ppid = parent
			if res := findProcs(t, procInput(t, w)); len(res.Candidates) != 0 {
				t.Errorf("candidates = %v", ids(res.Candidates))
			}
		})
	}
	// A systemd that is not the user's manager (its parent is not pid 1) is a
	// live parent like any other.
	w := world()
	w.p[1400] = &fp{ppid: 1364, start: 14, comm: "systemd", hidden: true}
	w.p[501].ppid = 1400
	if res := findProcs(t, procInput(t, w)); len(res.Candidates) != 0 {
		t.Errorf("nested systemd: candidates = %v", ids(res.Candidates))
	}
}

// Only a path inside a rota-owned root makes an orphan rota's (AC-1): the
// daemons the user runs under systemd --user are left alone.
func TestProcessOutsideOwnedRootsIsNotListed(t *testing.T) {
	for name, paths := range map[string][]string{
		"home":               {"/home/vo/x"},
		"main checkout":      {"/r/internal"},
		"worktrees dir only": {"/r/.worktrees"},
		"plain system temp":  {"/tmp/playwright_chromiumdev_profile-x"},
	} {
		t.Run(name, func(t *testing.T) {
			w := world()
			w.p[501].paths = paths
			w.p[502].paths = nil
			in := procInput(t, w)
			in.SystemTemp = "/tmp"
			if res := findProcs(t, in); len(res.Candidates) != 0 {
				t.Errorf("candidates = %v", ids(res.Candidates))
			}
		})
	}
}

// AC-2: a live agent session in the process's line, above or below it, or the
// process itself, shields it whatever its path.
func TestProcessWithSessionInItsLineIsNotListed(t *testing.T) {
	cases := map[string]func(w *procWorld){
		"itself claude":       func(w *procWorld) { w.p[501].comm = "claude" },
		"descendant codex":    func(w *procWorld) { w.p[503].comm = "codex" },
		"descendant opencode": func(w *procWorld) { w.p[503].comm = "opencode" },
		"itself tmux server":  func(w *procWorld) { w.p[501].comm = "tmux: server" },
		"itself herdr-core":   func(w *procWorld) { w.p[501].comm = "herdr-core" },
		"descendant herdr":    func(w *procWorld) { w.p[502].comm = "herdr" },
		// a denied descendant, missing from the path table, still shields
		"hidden descendant claude": func(w *procWorld) { w.p[504] = &fp{ppid: 503, start: 5040, comm: "claude", hidden: true} },
	}
	for name, edit := range cases {
		t.Run(name, func(t *testing.T) {
			w := world()
			edit(w)
			if res := findProcs(t, procInput(t, w)); len(res.Candidates) != 0 {
				t.Errorf("candidates = %v", ids(res.Candidates))
			}
		})
	}
}

// AC-2: a Claude Code session names its process after its version (comm
// "2.1.346") once it re-executes itself. When its "claude" wrapper is gone it
// sits under systemd --user with its cwd in a worktree, and its MCP servers
// below it; its executable path or argv[0] still names the harness, so it and
// its children stay off the list (bounce of #5489, observed on this host).
func TestProcessOrphanedVersionNamedSessionIsNotListed(t *testing.T) {
	const exe = "/home/vo/.local/share/claude/versions/2.1.346"
	session := func(w *procWorld) {
		w.p[601] = &fp{ppid: 1364, start: 6010, comm: "2.1.346", exe: exe, argv0: exe, paths: []string{"/r/.worktrees/kit", exe}}
		w.p[602] = &fp{ppid: 601, start: 6020, comm: "npm exec @playwright/mcp", paths: []string{"/r/.worktrees/kit"}}
		w.p[603] = &fp{ppid: 602, start: 6030, comm: "sh", paths: []string{"/r/.worktrees/kit"}}
		w.p[604] = &fp{ppid: 603, start: 6040, comm: "node", paths: []string{"/r/.worktrees/kit"}}
	}
	cases := map[string]func(w *procWorld){
		"by exe":   func(w *procWorld) { session(w); w.p[601].argv0 = "" },
		"by argv0": func(w *procWorld) { session(w); w.p[601].exe = "" },
		"codex by exe path": func(w *procWorld) {
			session(w)
			w.p[601].comm, w.p[601].argv0, w.p[601].exe = "MainThread", "", "/home/vo/.npm/lib/node_modules/@openai/codex/vendor/x86_64/codex/codex"
		},
		"by exe and argv0": session,
	}
	for name, edit := range cases {
		t.Run(name, func(t *testing.T) {
			w := world()
			w.p = map[int]*fp{1: w.p[1], 1364: w.p[1364], 4973: w.p[4973], 2135: w.p[2135], 2148: w.p[2148], 900: w.p[900]}
			edit(w)
			if res := findProcs(t, procInput(t, w)); len(res.Candidates) != 0 {
				t.Errorf("candidates = %v", ids(res.Candidates))
			}
		})
	}
	// A harness name only in an ordinary path (a project dir called claude)
	// shields nothing: only the executable and argv[0] count.
	w := world()
	w.p[501].paths = append(w.p[501].paths, "/home/vo/claude/notes.md")
	if res := findProcs(t, procInput(t, w)); !reflect.DeepEqual(ids(res.Candidates), []string{"process:501"}) {
		t.Errorf("open file under a claude dir: candidates = %v", ids(res.Candidates))
	}
}

// A process whose name cannot be read is not known not to be a session: it
// shields its whole line, above or below, like a session does (fail closed).
func TestProcessWithUnreadableCommShieldsItsLine(t *testing.T) {
	cases := map[string]func(w *procWorld){
		"itself":     func(w *procWorld) { w.p[501].comm = "" },
		"descendant": func(w *procWorld) { w.p[503].comm = "" },
		"hidden descendant": func(w *procWorld) {
			w.p[504] = &fp{ppid: 503, start: 5040, hidden: true}
		},
	}
	for name, edit := range cases {
		t.Run(name, func(t *testing.T) {
			w := world()
			edit(w)
			if res := findProcs(t, procInput(t, w)); len(res.Candidates) != 0 {
				t.Errorf("candidates = %v", ids(res.Candidates))
			}
		})
	}
}

// AC-8: the running rota and its ancestors are never candidates, nor is an
// orphan whose tree holds rota.
func TestProcessRotaItselfIsNeverACandidate(t *testing.T) {
	w := world()
	w.p[900].ppid = 1364
	w.p[900].paths = []string{"/r/.worktrees/kit"}
	w.p[501].paths = []string{"/home/vo"}
	w.p[502].paths = nil
	if res := findProcs(t, procInput(t, w)); len(res.Candidates) != 0 {
		t.Errorf("rota itself: candidates = %v", ids(res.Candidates))
	}
	w = world()
	w.p[900].ppid = 503
	if res := findProcs(t, procInput(t, w)); len(res.Candidates) != 0 {
		t.Errorf("rota under the orphan: candidates = %v", ids(res.Candidates))
	}
}

func TestProcessHeld(t *testing.T) {
	t.Run("host agent works in its root", func(t *testing.T) {
		w := world()
		in := procInput(t, w)
		in.Report = &round.Report{Agents: []host.Agent{agentAt("/r/.worktrees/kit/sub")}}
		res := findProcs(t, in)
		if len(res.Candidates) != 1 || !strings.Contains(res.Candidates[0].Held, "host agent") {
			t.Fatalf("candidates = %v", ids(res.Candidates))
		}
	})
	t.Run("a live non-orphan uses its root", func(t *testing.T) {
		w := world()
		w.p[2200] = &fp{ppid: 2148, start: 220, comm: "bash", paths: []string{"/r/.worktrees/kit"}}
		res := findProcs(t, procInput(t, w))
		if len(res.Candidates) != 1 || !strings.Contains(res.Candidates[0].Held, "live process 2200") {
			t.Fatalf("candidates = %v", ids(res.Candidates))
		}
	})
	t.Run("a young temp root", func(t *testing.T) {
		dir := tmpRoot(t, map[string]time.Duration{"run-a": 10 * time.Minute})
		w := world()
		w.p[501].paths = []string{filepath.Join(dir, "run-a", "x")}
		w.p[502].paths = nil
		in := procInput(t, w)
		in.TempRoot = dir
		res := findProcs(t, in)
		if len(res.Candidates) != 1 || res.Candidates[0].Path != filepath.Join(dir, "run-a") || !strings.Contains(res.Candidates[0].Held, "younger than") {
			t.Fatalf("candidates = %v", ids(res.Candidates))
		}
	})
	t.Run("a leaked system temp run dir a live runner uses", func(t *testing.T) {
		sys := sysTemp(t, map[string]time.Duration{"rota-smoke.abc": 3 * time.Hour})
		run := filepath.Join(sys, "rota-smoke.abc")
		w := world()
		w.p[501].paths = []string{filepath.Join(run, "fixture")}
		w.p[502].paths = nil
		w.p[2200] = &fp{ppid: 2148, start: 220, comm: "bash", paths: []string{run}}
		in := procInput(t, w)
		in.SystemTemp = sys
		res := findProcs(t, in)
		if len(res.Candidates) != 1 || res.Candidates[0].Path != run || !strings.Contains(res.Candidates[0].Held, "live process 2200") {
			t.Fatalf("candidates = %v", ids(res.Candidates))
		}
		delete(w.p, 2200)
		res = findProcs(t, in)
		if got := ids(res.Candidates); !reflect.DeepEqual(got, []string{"process:501"}) {
			t.Fatalf("runner gone: candidates = %v", got)
		}
	})
}

// AC-4: what cannot be read lists no process and says why.
func TestProcessFailsClosed(t *testing.T) {
	cases := map[string]struct {
		edit func(w *procWorld, in *Input)
		warn string
	}{
		"path table unreadable": {func(w *procWorld, _ *Input) { w.tableErr = errors.New("lsof missing") }, "lsof missing"},
		"parents unreadable":    {func(w *procWorld, _ *Input) { w.parentsErr = true }, "process candidates skipped"},
		"host unavailable": {func(_ *procWorld, in *Input) {
			in.Report = &round.Report{Unavailable: []string{round.SourceHost}}
		}, "host unavailable"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			w := world()
			in := procInput(t, w)
			tc.edit(w, &in)
			res := findProcs(t, in)
			if len(res.Candidates) != 0 {
				t.Errorf("candidates = %v", ids(res.Candidates))
			}
			if !strings.Contains(strings.Join(res.Warnings, "\n"), tc.warn) {
				t.Errorf("warnings %q lack %q", res.Warnings, tc.warn)
			}
		})
	}
	t.Run("one process without a start time", func(t *testing.T) {
		w := world()
		w.p[501].start = 0
		if res := findProcs(t, procInput(t, w)); len(res.Candidates) != 0 {
			t.Errorf("candidates = %v", ids(res.Candidates))
		}
	})
	t.Run("an unreadable parent", func(t *testing.T) {
		w := world()
		w.p[501].ppid = 777 // in no table
		if res := findProcs(t, procInput(t, w)); len(res.Candidates) != 0 {
			t.Errorf("candidates = %v", ids(res.Candidates))
		}
	})
}

// AC-9: the apply path itself requires explicit permission to end processes.
func TestReapApplyListsProcessesWithoutEndingThem(t *testing.T) {
	w := world()
	in := procInput(t, w)
	found := findProcs(t, in)
	if !reflect.DeepEqual(ids(found.Candidates), []string{"process:501"}) {
		t.Fatalf("candidates = %v", found.Candidates)
	}
	applied := Apply(bg, in, found.Candidates)
	if len(w.sent) != 0 || w.p[501].dead || w.p[502].dead || w.p[503].dead {
		t.Fatalf("default apply ended the process tree: %v", w.sent)
	}
	if len(applied.Reaped) != 0 || len(applied.Failed) != 0 {
		t.Errorf("default apply = %+v", applied)
	}
	if !strings.Contains(strings.Join(applied.Warnings, "\n"), "rota reap --apply --kind process") {
		t.Errorf("default apply omitted the explicit-process hint: %+v", applied)
	}
}

// AC-5: SIGTERM to the candidate and each descendant by explicit pid, and no
// SIGKILL to what ended.
func TestProcessApplyTermsTheTreeByPid(t *testing.T) {
	w := world()
	in := procInput(t, w)
	in.ApplyProcesses = true
	res := findProcs(t, in)
	applied := Apply(bg, in, res.Candidates)
	if !reflect.DeepEqual(applied.Reaped, []string{"process:501"}) || len(applied.Failed) != 0 {
		t.Fatalf("apply = %+v", applied)
	}
	if want := []string{"TERM 501", "TERM 502", "TERM 503"}; !reflect.DeepEqual(w.sent, want) {
		t.Errorf("sent %v, want %v", w.sent, want)
	}
}

func TestApplyClearsOrphanHeldTempDir(t *testing.T) {
	w := world()
	in := procInput(t, w)
	in.SystemTemp = sysTemp(t, map[string]time.Duration{"rota-smoke.old": 3 * time.Hour})
	path := filepath.Join(in.SystemTemp, "rota-smoke.old")
	w.p[501].paths = []string{path}
	in.ApplyProcesses = true
	found := find(t, in, KindProcess, KindSysTmp, KindWorktree, KindBranch)
	if got := ids(found.Candidates); len(got) != 2 || !strings.Contains(got[1], "live process 501") {
		t.Fatalf("candidates = %v", got)
	}
	applied := Apply(bg, in, found.Candidates)
	t.Logf("apply runs=1; reaped=%v", applied.Reaped)
	if !reflect.DeepEqual(applied.Reaped, []string{"process:501", "systmp:rota-smoke.old"}) || len(applied.Failed) != 0 {
		t.Fatalf("apply = %+v", applied)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("orphan's temp dir remains: %v", err)
	}
}

func TestApplyRediscoveryKeepsLiveProcessDirsHeld(t *testing.T) {
	for _, kind := range []string{KindTmp, KindSysTmp} {
		t.Run(kind, func(t *testing.T) {
			w := world()
			in := procInput(t, w)
			var path, busy string
			if kind == KindTmp {
				in.TempRoot = tmpRoot(t, map[string]time.Duration{"old": 3 * time.Hour, "busy": 3 * time.Hour})
				path, busy = filepath.Join(in.TempRoot, "old"), filepath.Join(in.TempRoot, "busy")
			} else {
				in.SystemTemp = sysTemp(t, map[string]time.Duration{"rota-smoke.old": 3 * time.Hour, "rota-smoke.busy": 3 * time.Hour})
				path, busy = filepath.Join(in.SystemTemp, "rota-smoke.old"), filepath.Join(in.SystemTemp, "rota-smoke.busy")
			}
			w.p[501].paths = []string{path}
			// A pane's child is live, outside the orphan set.
			w.p[601] = &fp{ppid: 2148, start: 6010, comm: "cat", paths: []string{busy}}
			in.ApplyProcesses = true
			found := find(t, in, KindProcess, kind)
			// Another live reader opens the orphan's dir after it exits. Its
			// unchanged mtime must not let rediscovery reuse the old table.
			w.onSignal = func(w *procWorld, _ int, _ syscall.Signal) {
				w.p[602] = &fp{ppid: 2148, start: 6020, comm: "cat", paths: []string{path}}
			}
			applied := Apply(bg, in, found.Candidates)
			if !reflect.DeepEqual(applied.Reaped, []string{"process:501"}) || len(applied.Failed) != 0 {
				t.Fatalf("apply = %+v", applied)
			}
			for _, dir := range []string{path, busy} {
				if _, err := os.Stat(dir); err != nil {
					t.Fatalf("live reader's dir was removed: %v", err)
				}
			}
		})
	}
}

// AC-5: what outlives the grace period gets SIGKILL only while it is the same
// process and still a candidate or a candidate's descendant.
func TestProcessApplyKillsOnlyTheSameStillCandidate(t *testing.T) {
	t.Run("still a candidate", func(t *testing.T) {
		w := world()
		w.p[501].ignoresTerm = true
		in := procInput(t, w)
		in.ApplyProcesses = true
		applied := Apply(bg, in, findProcs(t, in).Candidates)
		if !reflect.DeepEqual(applied.Reaped, []string{"process:501"}) {
			t.Fatalf("apply = %+v", applied)
		}
		if want := []string{"TERM 501", "TERM 502", "TERM 503", "KILL 501"}; !reflect.DeepEqual(w.sent, want) {
			t.Errorf("sent %v, want %v", w.sent, want)
		}
	})
	t.Run("pid reused by another process", func(t *testing.T) {
		w := world()
		w.onSignal = func(w *procWorld, pid int, sig syscall.Signal) {
			if pid == 501 && sig == syscall.SIGTERM {
				w.p[501] = &fp{ppid: 1364, start: 9999, comm: "node", paths: []string{"/r/.worktrees/kit"}}
			}
		}
		in := procInput(t, w)
		in.ApplyProcesses = true
		applied := Apply(bg, in, findProcs(t, in).Candidates)
		if !reflect.DeepEqual(applied.Reaped, []string{"process:501"}) {
			t.Fatalf("apply = %+v", applied)
		}
		for _, s := range w.sent {
			if strings.HasPrefix(s, "KILL") {
				t.Errorf("sent %v: a reused pid got SIGKILL", w.sent)
			}
		}
	})
	// An unreadable start time is not proven the same process: it is not
	// counted as ended, gets no SIGKILL, and the candidate reports the failure.
	t.Run("start time unreadable", func(t *testing.T) {
		w := world()
		w.p[501].ignoresTerm = true
		w.onSignal = func(w *procWorld, pid int, sig syscall.Signal) {
			if pid == 501 && sig == syscall.SIGTERM {
				w.p[501].startUnread = true
			}
		}
		in := procInput(t, w)
		in.ApplyProcesses = true
		applied := Apply(bg, in, findProcs(t, in).Candidates)
		if len(applied.Failed) != 1 || !strings.Contains(applied.Failed[0].Error, "not proven") {
			t.Fatalf("apply = %+v", applied)
		}
		for _, s := range w.sent {
			if strings.HasPrefix(s, "KILL") {
				t.Errorf("sent %v: an unproven process got SIGKILL", w.sent)
			}
		}
	})
	t.Run("no longer a candidate", func(t *testing.T) {
		w := world()
		w.p[501].ignoresTerm = true
		w.onSignal = func(w *procWorld, pid int, sig syscall.Signal) {
			if sig == syscall.SIGTERM {
				// a worker shell went back into the worktree meanwhile
				w.p[2200] = &fp{ppid: 2148, start: 220, comm: "bash", paths: []string{"/r/.worktrees/kit"}}
			}
		}
		in := procInput(t, w)
		in.ApplyProcesses = true
		applied := Apply(bg, in, findProcs(t, in).Candidates)
		if len(applied.Failed) != 1 || !strings.Contains(applied.Failed[0].Error, "501") {
			t.Fatalf("apply = %+v", applied)
		}
		for _, s := range w.sent {
			if strings.HasPrefix(s, "KILL") {
				t.Errorf("sent %v: a held process got SIGKILL", w.sent)
			}
		}
	})
}

// Apply proves the candidate again before any signal.
func TestProcessApplyReproves(t *testing.T) {
	w := world()
	in := procInput(t, w)
	in.ApplyProcesses = true
	cands := findProcs(t, in).Candidates
	w.p[501].ppid = 2148 // adopted by a live shell since the listing
	applied := Apply(bg, in, cands)
	if len(applied.Failed) != 1 || len(applied.Reaped) != 0 {
		t.Fatalf("apply = %+v", applied)
	}
	if len(w.sent) != 0 {
		t.Errorf("sent %v", w.sent)
	}
}

// Without /proc the start time is too coarse for the identity check: the
// kind lists and never signals.
func TestProcessApplyNeedsProc(t *testing.T) {
	w := world()
	in := procInput(t, w)
	in.ApplyProcesses = true
	in.CheapProcessUses = false
	applied := Apply(bg, in, findProcs(t, in).Candidates)
	if len(applied.Failed) != 1 || !strings.Contains(applied.Failed[0].Error, "/proc") {
		t.Fatalf("apply = %+v", applied)
	}
	if len(w.sent) != 0 {
		t.Errorf("sent %v", w.sent)
	}
}

// AC-6: doctor counts the unheld orphans by the same rule.
func TestTakeCensusCountsOrphans(t *testing.T) {
	w := world()
	w.p[601] = &fp{ppid: 1, start: 6010, comm: "node", paths: []string{"/r/.worktrees/ben"}}
	w.p[2200] = &fp{ppid: 2148, start: 220, comm: "bash", paths: []string{"/r/.worktrees/ben"}}
	in := procInput(t, w)
	c := TakeCensus(bg, CensusInput{Root: root, Reap: &in, Git: in.Git})
	if c.Orphans.N != 1 {
		t.Errorf("orphans = %+v, want 1 (601 is held by a live shell); warnings %v", c.Orphans, c.Warnings)
	}
}

func TestTakeCensusProcessCapabilityMatchesApply(t *testing.T) {
	cases := []struct {
		name  string
		edit  func(*Input)
		count int
		can   bool
		err   string
	}{
		{"ready", func(*Input) {}, 1, true, ""},
		{"no proc", func(in *Input) { in.CheapProcessUses = false }, 1, false, "/proc"},
		{"no sender", func(in *Input) { in.Signal = nil }, 1, false, "no signal sender"},
		{"no source", func(in *Input) { in.Procs = nil }, 0, false, "no signal sender"},
		{"no report", func(in *Input) { in.Report = nil }, 0, false, "host unavailable"},
		{"host unavailable", func(in *Input) {
			in.Report = &round.Report{Unavailable: []string{round.SourceHost}}
		}, 0, false, "host unavailable"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			w := world()
			in := procInput(t, w)
			in.ApplyProcesses = true
			// Apply must refuse even candidates listed before a capability was lost.
			cands := findProcs(t, in).Candidates
			tc.edit(&in)
			c := TakeCensus(bg, CensusInput{Root: root, Reap: &in, Git: in.Git})
			if c.Orphans.N != tc.count || c.CanEndProcesses != tc.can {
				t.Fatalf("census = %+v, want %d orphans, can end %v", c, tc.count, tc.can)
			}
			applied := Apply(bg, in, cands)
			if tc.can {
				if !reflect.DeepEqual(applied.Reaped, []string{"process:501"}) || len(applied.Failed) != 0 {
					t.Fatalf("apply = %+v", applied)
				}
			} else {
				if len(applied.Failed) != 1 || !strings.Contains(applied.Failed[0].Error, tc.err) || len(applied.Reaped) != 0 {
					t.Fatalf("apply = %+v, want refusal containing %q", applied, tc.err)
				}
				if len(w.sent) != 0 {
					t.Fatalf("refused apply sent %v", w.sent)
				}
			}
		})
	}
}

// A process in a checkout the worktree kind would keep (locked, parked, on the
// base branch, or held by a registered slot) is held, listed and never ended.
func TestProcessInKeptCheckoutIsHeld(t *testing.T) {
	cases := map[string]wt{
		"locked":      {name: "kit", branch: "kit/5-a", extra: "locked"},
		"parked":      {name: "kit", branch: "park/kit"},
		"base branch": {name: "kit", branch: "main"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			w := world()
			in := procInput(t, w)
			in.Git = repo([]wt{c}, nil).run
			res := findProcs(t, in)
			if len(res.Candidates) != 1 || res.Candidates[0].Held == "" {
				t.Fatalf("candidates = %v", ids(res.Candidates))
			}
			if !strings.Contains(res.Candidates[0].Held, "checkout") {
				t.Errorf("held = %q", res.Candidates[0].Held)
			}
		})
	}
	// An ordinary checkout holds nothing.
	w := world()
	in := procInput(t, w)
	in.Git = repo([]wt{{name: "kit", branch: "kit/5-a"}}, nil).run
	if res := findProcs(t, in); len(res.Candidates) != 1 || res.Candidates[0].Held != "" {
		t.Errorf("plain checkout: candidates = %v", ids(res.Candidates))
	}
}

// Under the user's service manager the cgroup proves an orphan: a `.scope` or
// the terminal host's own unit is one, any other `.service` or an unreadable
// cgroup is held as a possible user service. ppid 1 needs no cgroup.
func TestProcessUnderManagerIsProvenByCgroup(t *testing.T) {
	cases := []struct {
		name, cgroup string
		edit         func(w *procWorld)
		held         string // substring of Held, "" for a candidate
	}{
		{name: "scope", cgroup: "app-x.scope"},
		{name: "user service", cgroup: "npm-dev.service", held: "unit npm-dev.service"},
		{name: "other unit kind", cgroup: "x.slice", held: "unit x.slice"},
		{name: "herdr-core unit", cgroup: "herdr-core.service"},
		{name: "tmux server unit", cgroup: "tmux-host.service", edit: func(w *procWorld) { w.p[4973].cgroup = "tmux-host.service" }},
		{name: "unreadable", cgroup: "", held: "cgroup cannot be read"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			w := world()
			w.p[501].cgroup = c.cgroup
			if c.edit != nil {
				c.edit(w)
			}
			res := findProcs(t, procInput(t, w))
			if len(res.Candidates) != 1 {
				t.Fatalf("candidates = %v", ids(res.Candidates))
			}
			if h := res.Candidates[0].Held; (c.held == "") != (h == "") || !strings.Contains(h, c.held) {
				t.Errorf("held = %q, want %q", h, c.held)
			}
		})
	}
	w := world()
	w.p[501].ppid, w.p[501].cgroup = 1, ""
	if res := findProcs(t, procInput(t, w)); len(res.Candidates) != 1 || res.Candidates[0].Held != "" {
		t.Errorf("ppid 1: candidates = %v", ids(res.Candidates))
	}
}

// A held user service in a root is a live process using it: a ppid-1 orphan in
// the same root is held too, not ended beside the running service.
func TestProcessHeldServiceHoldsOrphanInSameRoot(t *testing.T) {
	w := world()
	w.p[501].cgroup = "npm-dev.service"
	w.p[510] = &fp{ppid: 1, start: 5100, comm: "node", paths: []string{"/r/.worktrees/kit/web"}}
	res := findProcs(t, procInput(t, w))
	if len(res.Candidates) != 2 {
		t.Fatalf("candidates = %v", ids(res.Candidates))
	}
	for _, c := range res.Candidates {
		if c.Held == "" {
			t.Errorf("%s is not held: %v", c.ID, ids(res.Candidates))
		}
	}
}
