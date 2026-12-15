package pidlive

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// fakeTable is a recorded process table: the Source tests of every caller
// cross the seam with.
type Row struct {
	PPID  int
	Start uint64
	State string
	Comm  string
	Cwd   string
}

type fakeTable struct {
	rows map[int]Row
}

func (f fakeTable) State(pid int) (string, bool) {
	r, ok := f.rows[pid]
	return r.State, ok
}
func (f fakeTable) Stat(pid int) (int, uint64, bool) {
	r, ok := f.rows[pid]
	return r.PPID, r.Start, ok
}
func (f fakeTable) Comm(pid int) string { return f.rows[pid].Comm }
func (f fakeTable) Cwd(pid int) string  { return f.rows[pid].Cwd }
func (f fakeTable) Parents() (map[int]int, bool) {
	out := map[int]int{}
	for pid, r := range f.rows {
		out[pid] = r.PPID
	}
	return out, true
}

func TestTreeListsDescendantsBreadthFirst(t *testing.T) {
	src := fakeTable{rows: map[int]Row{
		1: {PPID: 0}, 10: {PPID: 1}, 11: {PPID: 10}, 12: {PPID: 10}, 13: {PPID: 11}, 99: {PPID: 1},
	}}
	if got := Tree(src, 10); !reflect.DeepEqual(got, []int{10, 11, 12, 13}) {
		t.Errorf("Tree = %v", got)
	}
}

func TestTreeDistinguishesUnreadableTable(t *testing.T) {
	if got := Tree(fixed("", false), 7); got != nil {
		t.Fatalf("unreadable table must report unknown descendants, got %v", got)
	}
	if got := Tree(fakeTable{}, 7); !reflect.DeepEqual(got, []int{7}) {
		t.Fatalf("readable table without descendants = %v, want [7]", got)
	}
}

func TestKillTreeUnreadableTableStillKillsGroup(t *testing.T) {
	cmd := exec.Command("sh", "-c", "sleep 30 & echo $!; wait")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	exited := make(chan struct{})
	go func() { _ = cmd.Wait(); close(exited) }()
	t.Cleanup(func() {
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		<-exited
	})
	line, err := bufio.NewReader(stdout).ReadString('\n')
	if err != nil {
		t.Fatal(err)
	}
	child, err := strconv.Atoi(strings.TrimSpace(line))
	if err != nil || child <= 0 {
		t.Fatalf("child pid %q: %v", line, err)
	}
	if err := KillTree(fixed("", false), cmd.Process.Pid); err != nil {
		t.Fatal(err)
	}
	select {
	case <-exited:
	case <-time.After(5 * time.Second):
		t.Fatal("group leader survived KillTree with an unreadable table")
	}
	deadline := time.Now().Add(5 * time.Second)
	for Alive(child) {
		if !time.Now().Before(deadline) {
			t.Fatal("child in the process group survived KillTree with an unreadable table")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestRunningMatchesRecordedStart(t *testing.T) {
	self := selfPID()
	src := fakeTable{rows: map[int]Row{self: {State: "S", Start: 50}}}
	for _, c := range []struct {
		name  string
		pid   int
		start uint64
		want  bool
	}{
		{"no recorded start", self, 0, true},
		{"same start", self, 50, true},
		{"reused pid", self, 51, false},
		{"unreadable start is not a mismatch", self, 7, false},
		{"gone", 1 << 22, 50, false},
	} {
		if c.name == "unreadable start is not a mismatch" {
			noStart := fakeNoStat{src}
			if !Running(noStart, c.pid, c.start) {
				t.Errorf("%s: want running", c.name)
			}
			continue
		}
		if got := Running(src, c.pid, c.start); got != c.want {
			t.Errorf("%s: got %v want %v", c.name, got, c.want)
		}
	}
}

// fakeNoStat answers State but cannot read a start time.
type fakeNoStat struct{ fakeTable }

func (fakeNoStat) Stat(int) (int, uint64, bool) { return 0, 0, false }

func TestParentSkipsWithoutComm(t *testing.T) {
	src := fakeTable{rows: map[int]Row{5: {PPID: 4, Comm: "zsh"}, 6: {PPID: 4}}}
	if pp, comm, ok := Parent(src, 5); !ok || pp != 4 || comm != "zsh" {
		t.Errorf("Parent(5) = %d %q %v", pp, comm, ok)
	}
	if _, _, ok := Parent(src, 6); ok {
		t.Error("a process with no comm must read as unverified")
	}
}

func TestParseLsofCwd(t *testing.T) {
	if got := parseLsofCwd("p91\nfcwd\nn/Users/me/p/.worktrees/w1\n"); got != "/Users/me/p/.worktrees/w1" {
		t.Errorf("parseLsofCwd = %q", got)
	}
	if got := parseLsofCwd("p91\n"); got != "" {
		t.Errorf("parseLsofCwd(no n line) = %q", got)
	}
}

func TestRealCwdReadsProcRoot(t *testing.T) {
	r := Real{Proc: t.TempDir(), Scan: func(context.Context, string, ...string) (string, bool) {
		t.Error("scanner ran despite a readable cwd link")
		return "", false
	}}
	dir := filepath.Join(r.Proc, strconv.Itoa(selfPID()))
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	want := t.TempDir()
	if err := os.Symlink(want, filepath.Join(dir, "cwd")); err != nil {
		t.Fatal(err)
	}
	if got := r.Cwd(selfPID()); got != want {
		t.Fatalf("Cwd = %q, want %q", got, want)
	}
}

func TestRealCwdFallsBackToScan(t *testing.T) {
	r := Real{Proc: noProc(t), Scan: func(_ context.Context, name string, args ...string) (string, bool) {
		if name != "lsof" || !reflect.DeepEqual(args, []string{"-a", "-p", "4242", "-d", "cwd", "-Fn"}) {
			t.Errorf("unexpected scan: %s %v", name, args)
		}
		return "p4242\nn/recorded/cwd\n", true
	}}
	if got := r.Cwd(4242); got != "/recorded/cwd" {
		t.Fatalf("Cwd = %q, want /recorded/cwd", got)
	}
}

func TestRealCwdScanFailureReturnsEmpty(t *testing.T) {
	r := Real{Proc: noProc(t), Scan: func(context.Context, string, ...string) (string, bool) {
		// Even partial stdout from a failed scan must not supply a cwd.
		return "p4242\nn/untrusted/cwd\n", false
	}}
	if got := r.Cwd(4242); got != "" {
		t.Fatalf("Cwd after scan failure = %q, want empty", got)
	}
}

// Keep each ps reader's field-count and bad-row policy while sharing lstart.
func TestPSReadersKeepValidation(t *testing.T) {
	const date = "Sun Oct  5 09:03:07 2025"
	want := uint64(time.Date(2025, 10, 5, 9, 3, 7, 0, time.Local).Unix())
	for _, tc := range []struct {
		name, stat, table string
		ok                bool
	}{
		{"valid", "1 " + date, "4242 1 " + date + " /Applications/My  App/my app", true},
		{"bad parent", "x " + date, "4242 x " + date + " /bin/x", false},
		{"short", "1 Sun Oct 5 2025", "4242 1 " + date, false},
		{"bad date", "1 Sun Oct 32 09:03:07 2025", "4242 1 Sun Oct 32 09:03:07 2025 /bin/x", false},
		{"nonpositive start", "1 Mon Jan 1 00:00:00 1900", "4242 1 Mon Jan 1 00:00:00 1900 /bin/x", false},
		{"zero start", "1 " + time.Unix(0, 0).In(time.Local).Format("Mon Jan _2 15:04:05 2006"), "4242 1 " + time.Unix(0, 0).In(time.Local).Format("Mon Jan _2 15:04:05 2006") + " /bin/x", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := Real{Proc: noProc(t), PS: func(...string) (string, error) { return tc.stat, nil }}
			pp, start, ok := r.Stat(4242)
			if ok != tc.ok || (ok && (pp != 1 || start != want)) {
				t.Errorf("Stat = %d %d %v, want valid=%v", pp, start, ok, tc.ok)
			}
			rows := parsePSTable("garbage\n" + tc.table + "\n9999 1 " + date + " /bin/sh\n")
			row, ok := rows[4242]
			if ok != tc.ok || (ok && (row.PPID != 1 || row.Start != want || row.Comm != "my app" || row.Exe != "/Applications/My  App/my app")) {
				t.Errorf("table row = %+v, %v, want valid=%v", row, ok, tc.ok)
			}
			wantRows := 1
			if tc.ok {
				wantRows++
			}
			if len(rows) != wantRows || rows[9999].Comm != "sh" {
				t.Errorf("bad rows must not discard the valid row: %+v", rows)
			}
		})
	}
	r := Real{Proc: noProc(t), PS: func(...string) (string, error) { return "1 " + date + " extra", nil }}
	if _, _, ok := r.Stat(4242); ok {
		t.Error("Stat accepted more than six fields")
	}
}

// psTable is a Real over a recorded ps table keyed by pid: "ppid lstart" and comm.
func psTable(rows map[string][2]string) Real {
	return Real{PS: func(args ...string) (string, error) {
		col, pid := args[1], args[3]
		r, ok := rows[pid]
		if !ok {
			return "", errors.New("no such pid")
		}
		if col == "comm=" {
			return r[1], nil
		}
		return r[0], nil
	}}
}

// Where /proc is missing (macOS) ppid, comm and start time come from ps (#1167).
func TestRealReadsAncestryThroughPS(t *testing.T) {
	t.Parallel()
	const agentPath = "/Applications/Claude Code/claude"
	r := psTable(map[string][2]string{
		"900000001": {"900000002 Mon Oct 20 12:00:00 2026", "/bin/zsh"},
		"900000002": {"900000003 Mon Oct 20 11:00:00 2026", agentPath},
	})
	pp, comm, ok := Parent(r, 900000001)
	if !ok || pp != 900000002 || comm != "zsh" {
		t.Fatalf("zsh: %d %q %v", pp, comm, ok)
	}
	if _, comm, _ = Parent(r, 900000002); comm != filepath.Base(agentPath) {
		t.Fatalf("comm must be the base name: %q", comm)
	}
	want := time.Date(2026, 10, 20, 11, 0, 0, 0, time.Local).Unix()
	if _, st, ok := r.Stat(900000002); !ok || int64(st) != want {
		t.Fatalf("start %d %v, want %d", st, ok, want)
	}
}

// ps pads days below 10 with two spaces ("Oct  5"); strings.Fields collapses
// them and layout _2 still parses.
func TestRealStatParsesSingleDigitDay(t *testing.T) {
	t.Parallel()
	r := psTable(map[string][2]string{"900000011": {"900000012 Sun Oct  5 09:03:07 2025", "/bin/zsh"}})
	pp, st, ok := r.Stat(900000011)
	want := time.Date(2025, 10, 5, 9, 3, 7, 0, time.Local).Unix()
	if !ok || pp != 900000012 || int64(st) != want {
		t.Fatalf("Stat = %d %d %v, want 900000012 %d true", pp, st, ok, want)
	}
}

func TestRealParentsParsesPSTable(t *testing.T) {
	r := Real{Proc: noProc(t), PS: func(...string) (string, error) {
		return "  1     0\n 10     1\n 11    10\n junk\n", nil
	}}
	got, ok := r.Parents()
	if !ok || !reflect.DeepEqual(got, map[int]int{1: 0, 10: 1, 11: 10}) {
		t.Errorf("Parents = %v %v", got, ok)
	}
	if got := Tree(Real{Proc: noProc(t), PS: func(...string) (string, error) { return "", errors.New("no ps") }}, 7); got != nil {
		t.Errorf("Tree on unreadable table = %v", got)
	}
}

// The machine's table must list this process under its parent, from /proc
// without ps and from the real ps.
func TestRealParentsListsSelf(t *testing.T) {
	noPS := func(...string) (string, error) { return "", errors.New("no ps") }
	for name, src := range map[string]Real{"proc": {PS: noPS}, "ps": {Proc: noProc(t)}} {
		t.Run(name, func(t *testing.T) {
			ppids, ok := src.Parents()
			if !ok {
				t.Skipf("no %s", name)
			}
			if pp, found := ppids[selfPID()]; !found || pp != parentPID() {
				t.Errorf("self is listed under %d (found %v), want %d", pp, found, parentPID())
			}
		})
	}
}

func (fakeTable) Listeners(context.Context) ([]Listener, bool) { return nil, false }

// A recorded start that no longer matches means the pid was reused: Signal
// must not touch it (#3898).
func TestSignalSkipsReusedPid(t *testing.T) {
	c := exec.Command("sleep", "30")
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}
	exited := make(chan error, 1)
	go func() { exited <- c.Wait() }()
	t.Cleanup(func() { c.Process.Kill() })
	pid := c.Process.Pid
	src := fakeTable{rows: map[int]Row{pid: {State: "S", Start: 50}}}

	if err := Signal(src, pid, 49, syscall.SIGTERM); !errors.Is(err, syscall.ESRCH) {
		t.Fatalf("reused pid: err = %v, want ESRCH", err)
	}
	select {
	case <-exited:
		t.Fatal("a process with a different start time was signalled")
	case <-time.After(200 * time.Millisecond):
	}
	if err := Signal(src, pid, 50, syscall.SIGTERM); err != nil {
		t.Fatalf("matching start: %v", err)
	}
	select {
	case <-exited:
	case <-time.After(5 * time.Second):
		t.Fatal("matching start was not signalled")
	}
}

// fakeProcRoot is a Real over a recorded /proc tree, with a ps that fails the test
// when it is run. rows maps a pid to its state letter and parent.
func fakeProcRoot(t *testing.T, rows map[int]Row) Real {
	t.Helper()
	root := t.TempDir()
	for pid, r := range rows {
		dir := filepath.Join(root, strconv.Itoa(pid))
		if err := os.Mkdir(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		line := fmt.Sprintf("%d (a) b) %s %d 1 1 0 -1 0 0 0 0 0 0 0 0 0 20 0 1 0 %d 0 0\n", pid, r.State, r.PPID, r.Start)
		if err := os.WriteFile(filepath.Join(dir, "stat"), []byte(line), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return Real{Proc: root, PS: func(args ...string) (string, error) {
		t.Errorf("ps ran: %v", args)
		return "", errors.New("no ps")
	}}
}

func TestRealReadsZombieFromProcWithoutPS(t *testing.T) {
	self := selfPID()
	for state, want := range map[string]bool{"Z": false, "S": true} {
		src := fakeProcRoot(t, map[int]Row{self: {State: state, PPID: 1, Start: 5}})
		if got := AliveIn(src, self); got != want {
			t.Errorf("state %s: alive = %v, want %v", state, got, want)
		}
	}
}

func TestRealReadsParentTableFromProcWithoutPS(t *testing.T) {
	src := fakeProcRoot(t, map[int]Row{
		1: {State: "S"}, 10: {State: "S", PPID: 1}, 11: {State: "S", PPID: 10}, 12: {State: "Z", PPID: 11}, 99: {State: "S", PPID: 1},
	})
	// Entries of /proc that are no process, and one that exited mid-listing.
	for _, name := range []string{"self", "sys", "13"} {
		if err := os.Mkdir(filepath.Join(src.Proc, name), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if got := Tree(src, 10); !reflect.DeepEqual(got, []int{10, 11, 12}) {
		t.Errorf("Tree = %v", got)
	}
}

// Without /proc (macOS) the state letters come from ps.
func TestRealReadsStateThroughPSWithoutProc(t *testing.T) {
	self := selfPID()
	for state, want := range map[string]bool{"Z+": false, "S+": true} {
		src := Real{Proc: noProc(t), PS: func(...string) (string, error) { return state, nil }}
		if got := AliveIn(src, self); got != want {
			t.Errorf("state %s: alive = %v, want %v", state, got, want)
		}
	}
}

// noProc is a /proc root that does not exist, so Real reads through ps.
func noProc(t *testing.T) string { return filepath.Join(t.TempDir(), "absent") }

// noStat is a table that sees pid alive but cannot read its start time, as
// when it exits between the state and the stat read.
type noStat struct{ fakeTable }

func (noStat) Stat(int) (int, uint64, bool) { return 0, 0, false }

// A recorded start that cannot be read again is not proven the same process:
// Signal refuses it with ErrUnproven, never ESRCH (the process may well live),
// and sends nothing (bounce of #5489: reap's SIGKILL must prove identity).
func TestSignalRefusesUnreadableStart(t *testing.T) {
	c := exec.Command("sleep", "30")
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}
	exited := make(chan error, 1)
	go func() { exited <- c.Wait() }()
	t.Cleanup(func() { c.Process.Kill() })
	pid := c.Process.Pid
	src := noStat{fakeTable{rows: map[int]Row{pid: {State: "S"}}}}

	err := Signal(src, pid, 50, syscall.SIGTERM)
	if !errors.Is(err, ErrUnproven) || errors.Is(err, syscall.ESRCH) {
		t.Fatalf("unreadable start: err = %v, want ErrUnproven", err)
	}
	select {
	case <-exited:
		t.Fatal("a process whose start time could not be read was signalled")
	case <-time.After(200 * time.Millisecond):
	}
}
