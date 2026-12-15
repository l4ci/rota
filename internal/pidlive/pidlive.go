// Package pidlive is the one owner of process introspection: whether a pid is
// still running (signal 0 succeeds and it is not a zombie), and its parent,
// start time, command name, working directory and descendants. Host, roundlease,
// doctor and worker read the process table through a Source, so a test
// replaces it with a recorded table instead of the real ps and /proc.
//
// ReadPathUses supplies the paths each process uses for cleanup, including
// working directories, open files and environment directories where readable.
//
// It also owns the pid-owned marker file (Marker): write as owner, read what
// is live, remove only if still the caller's.
package pidlive

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/l4ci/rota/internal/proc"
)

// Source reads facts about processes on one host. Real is the machine's;
// callers inject a fake table in tests.
type Source interface {
	// State is the ps state letters ("S", "Z+", ...); ok is false when it
	// could not be read.
	State(pid int) (stat string, ok bool)
	// Stat is the parent pid and start time of pid. The start time is only
	// comparable with another read from the same Source.
	Stat(pid int) (ppid int, start uint64, ok bool)
	// Comm is the command name, "" when unreadable.
	Comm(pid int) string
	// Cwd is the working directory, "" when unreadable (someone else's process).
	Cwd(pid int) string
	// Parents maps every pid to its parent pid; ok is false when the table
	// could not be listed.
	Parents() (ppids map[int]int, ok bool)
	// Listeners lists the machine's TCP listeners; ok is false when no scanner
	// (ss, lsof) is installed or the scan failed.
	Listeners(ctx context.Context) (ls []Listener, ok bool)
}

// PSFunc runs ps with args and returns its trimmed stdout.
type PSFunc func(args ...string) (string, error)

// Real is the Source over this machine: /proc where it exists, ps (and lsof for
// a working directory) where it does not (macOS). PS replaces the ps runner; a
// test of the ps parsing sets it, and points Proc at a missing directory.
type Real struct {
	PS   PSFunc
	Scan ScanFunc                         // replaces the ss and lsof runner of Listeners and Cwd
	Look func(name string) (string, bool) // resolves ss and lsof; nil is exec.LookPath
	Proc string                           // replaces the /proc that State, Stat, Comm, Cwd and Parents read
}

func (r Real) ps(args ...string) (string, error) {
	if r.PS != nil {
		return r.PS(args...)
	}
	res, err := proc.Run(context.Background(), proc.Cmd{Name: "ps", Args: args, Env: []string{"LC_ALL=C"}})
	if err == nil && res.ExitCode != 0 {
		err = fmt.Errorf("ps exited %d", res.ExitCode)
	}
	return strings.TrimSpace(res.Stdout), err
}

// Alive reports whether pid is a running, non-zombie process on this host.
func Alive(pid int) bool { return AliveIn(Real{}, pid) }

// AliveIn is Alive reading the process state from src.
//
// kill -0 succeeds for a zombie, so the state is read too. EPERM means the
// process exists under another user: alive. An unreadable state falls back to
// a fresh signal check, since the process may have been reaped during the read.
// A zombie is dead on purpose: it has exited and can never act, so a lease it
// holds would otherwise be stuck until its parent reaps it.
func AliveIn(src Source, pid int) bool {
	if pid <= 0 {
		return false
	}
	if err := syscall.Kill(pid, 0); err != nil && !errors.Is(err, syscall.EPERM) {
		return false
	}
	stat, ok := src.State(pid)
	if !ok {
		err := syscall.Kill(pid, 0)
		return err == nil || errors.Is(err, syscall.EPERM)
	}
	stat = strings.TrimSpace(stat)
	return stat != "" && !strings.HasPrefix(stat, "Z")
}

// Running reports whether pid is still the process that was recorded: alive,
// and when a start time (non-zero) was recorded, started at that time. A start
// time src cannot read is no mismatch.
func Running(src Source, pid int, start uint64) bool {
	if !AliveIn(src, pid) {
		return false
	}
	if start == 0 {
		return true
	}
	_, cur, ok := src.Stat(pid)
	return !ok || cur == start
}

// ErrUnproven is Signal's refusal of a pid whose recorded start time cannot be
// read again: it may be the same process or a reused pid, so it is neither
// signalled nor reported gone.
var ErrUnproven = errors.New("start time unreadable: not proven the same process")

// Signal sends sig to pid only while pid is still the process recorded with
// start: alive and, when a start time (non-zero) was recorded, read again and
// equal. A pid that exited or was reused by another process answers
// syscall.ESRCH without signalling, as a kill of a gone pid does. A recorded
// start that cannot be read again proves nothing either way: ErrUnproven, no
// signal. (Running, a liveness wait, reads that case as still running.)
func Signal(src Source, pid int, start uint64, sig syscall.Signal) error {
	if !AliveIn(src, pid) {
		return syscall.ESRCH
	}
	if start != 0 {
		_, cur, ok := src.Stat(pid)
		switch {
		case !ok:
			return fmt.Errorf("pid %d: %w", pid, ErrUnproven)
		case cur != start:
			return syscall.ESRCH
		}
	}
	return syscall.Kill(pid, sig)
}

// StartTicks is the machine's start time of pid.
func StartTicks(pid int) (uint64, bool) {
	_, st, ok := Real{}.Stat(pid)
	return st, ok
}

// Parent is src's parent pid and command name of pid; ok is false when either
// is unreadable, so a walk up the ancestry can tell "no answer" from a name.
func Parent(src Source, pid int) (ppid int, comm string, ok bool) {
	pp, _, ok := src.Stat(pid)
	comm = src.Comm(pid)
	return pp, comm, ok && comm != ""
}

// Tree lists root and its descendants, breadth first. Nil means the process
// table could not be read: descendants are unknown, not absent. A readable
// table always returns at least root.
func Tree(src Source, root int) []int {
	out := []int{root}
	ppids, ok := src.Parents()
	if !ok {
		return nil
	}
	kids := map[int][]int{}
	for p, pp := range ppids {
		kids[pp] = append(kids[pp], p)
	}
	for i := 0; i < len(out); i++ {
		next := kids[out[i]]
		sort.Ints(next)
		out = append(out, next...)
	}
	return out
}

// KillTree SIGKILLs the process group of pid (a group leader) and every
// descendant of pid, also one that moved to its own group or session, such as
// a test server started with setsid. It reads the tree before it kills
// anything, so a child the group kill orphans is still in the snapshot, and it
// kills a snapshot pid only while it is still the process that was read (same
// start time). The error is the group kill's.
func KillTree(src Source, pid int) error {
	tree := Tree(src, pid)
	if tree == nil {
		// Unknown descendants must not prevent the process-group kill.
		tree = []int{pid}
	}
	starts := make(map[int]uint64, len(tree))
	for _, p := range tree[1:] {
		if _, st, ok := src.Stat(p); ok {
			starts[p] = st
		}
	}
	err := syscall.Kill(-pid, syscall.SIGKILL)
	for _, p := range tree[1:] {
		if want, known := starts[p]; known {
			if _, st, ok := src.Stat(p); ok && st == want {
				_ = syscall.Kill(p, syscall.SIGKILL)
			}
		}
	}
	return err
}

// State reads the state letter of pid from /proc/<pid>/stat, or the ps state
// letters (the letter and its flags) where that cannot be read.
func (r Real) State(pid int) (string, bool) {
	if state, _, _, ok := r.procStat(pid); ok {
		return state, true
	}
	out, err := r.ps("-o", "stat=", "-p", strconv.Itoa(pid))
	if err != nil {
		return "", false
	}
	return out, true
}

// Stat reads ppid and start time from /proc/<pid>/stat (clock ticks since
// boot), or through ps where there is no /proc (unix seconds of lstart).
func (r Real) Stat(pid int) (ppid int, start uint64, ok bool) {
	if _, pp, st, ok := r.procStat(pid); ok {
		return pp, st, true
	}
	return r.psStat(pid)
}

// Comm reads the command name from /proc/<pid>/comm, or through ps (which
// reports a full path on macOS).
func (r Real) Comm(pid int) string {
	if c := r.procComm(pid); c != "" {
		return c
	}
	out, err := r.ps("-o", "comm=", "-p", strconv.Itoa(pid))
	if err != nil || out == "" {
		return ""
	}
	return filepath.Base(out)
}

// Cgroup is the systemd unit pid runs in, read from /proc/<pid>/cgroup: the
// first ".service" or ".scope" path component after the user manager's
// `user@<uid>.service` (the unit systemd counts it in, not a nested payload
// scope). ok is false where
// /proc is absent, the file is unreadable or the path names no unit.
func (r Real) Cgroup(pid int) (unit string, ok bool) {
	b, err := os.ReadFile(filepath.Join(r.procRoot(), strconv.Itoa(pid), "cgroup"))
	if err != nil {
		return "", false
	}
	return ParseCgroupUnit(string(b))
}

// ParseCgroupUnit finds the unit in the text of a /proc/<pid>/cgroup file: the
// unified ("0::") line, or the name=systemd line of a v1 host.
func ParseCgroupUnit(text string) (string, bool) {
	for _, line := range strings.Split(text, "\n") {
		f := strings.SplitN(line, ":", 3)
		if len(f) != 3 || (f[0] != "0" && f[1] != "name=systemd") {
			continue
		}
		parts := strings.Split(f[2], "/")
		for i, p := range parts {
			if strings.HasPrefix(p, "user@") && strings.HasSuffix(p, ".service") {
				parts = parts[i+1:]
				break
			}
		}
		for _, p := range parts {
			if strings.HasSuffix(p, ".service") || strings.HasSuffix(p, ".scope") {
				return p, true
			}
		}
	}
	return "", false
}

// Cwd reads the working directory: /proc on Linux, lsof where /proc is absent.
func (r Real) Cwd(pid int) string {
	if p, err := os.Readlink(filepath.Join(r.procRoot(), strconv.Itoa(pid), "cwd")); err == nil {
		return p
	}
	out, ok := r.scan(context.Background(), "lsof", "-a", "-p", strconv.Itoa(pid), "-d", "cwd", "-Fn")
	if !ok {
		return ""
	}
	return parseLsofCwd(out)
}

// Parents lists every pid with its parent: from /proc, or through ps where
// /proc lists no process.
func (r Real) Parents() (map[int]int, bool) {
	if ppids, ok := r.procParents(); ok {
		return ppids, true
	}
	out, err := r.ps("-A", "-o", "pid=", "-o", "ppid=")
	if err != nil {
		return nil, false
	}
	ppids := map[int]int{}
	for _, line := range strings.Split(out, "\n") {
		f := strings.Fields(line)
		if len(f) != 2 {
			continue
		}
		p, e1 := strconv.Atoi(f[0])
		pp, e2 := strconv.Atoi(f[1])
		if e1 == nil && e2 == nil {
			ppids[p] = pp
		}
	}
	return ppids, true
}

// procParents is the parent table under /proc; ok is false when it lists no
// readable process. A process that exits during the listing is left out.
func (r Real) procParents() (map[int]int, bool) {
	ents, err := os.ReadDir(r.procRoot())
	if err != nil {
		return nil, false
	}
	ppids := map[int]int{}
	for _, e := range ents {
		pid, err := strconv.Atoi(e.Name())
		if err != nil {
			continue
		}
		if _, pp, _, ok := r.procStat(pid); ok {
			ppids[pid] = pp
		}
	}
	return ppids, len(ppids) > 0
}

// psStat reads ppid and start time (unix seconds) of pid through ps, for hosts
// without /proc (macOS).
func (r Real) psStat(pid int) (ppid int, start uint64, ok bool) {
	out, err := r.ps("-o", "ppid=,lstart=", "-p", strconv.Itoa(pid))
	if err != nil {
		return 0, 0, false
	}
	f := strings.Fields(out)
	if len(f) != 6 { // ppid, then "Mon Oct 20 12:00:00 2026"
		return 0, 0, false
	}
	pp, err := strconv.Atoi(f[0])
	if err != nil {
		return 0, 0, false
	}
	start, ok = parseLstart(strings.Join(f[1:], " "))
	if !ok {
		return 0, 0, false
	}
	return pp, start, true
}

// parseLstart reads ps's local start time as positive unix seconds.
func parseLstart(s string) (uint64, bool) {
	t, err := time.ParseInLocation("Mon Jan _2 15:04:05 2006", s, time.Local)
	if err != nil || t.Unix() <= 0 {
		return 0, false
	}
	return uint64(t.Unix()), true
}

// parseLsofCwd reads `lsof -a -p PID -d cwd -Fn` output: the directory, or "".
func parseLsofCwd(out string) string {
	for _, line := range strings.Split(out, "\n") {
		if strings.HasPrefix(line, "n") {
			return line[1:]
		}
	}
	return ""
}

func (r Real) procRoot() string {
	if r.Proc != "" {
		return r.Proc
	}
	return "/proc"
}

// procStat reads the state letter, parent pid and start time (clock ticks since
// boot) of pid from /proc/<pid>/stat. ok is false where /proc is absent or
// unreadable. It is the one parser of that file: the comm field may hold spaces
// and parentheses, so the fields after it are found from the last ")".
func (r Real) procStat(pid int) (state string, ppid int, start uint64, ok bool) {
	b, err := os.ReadFile(filepath.Join(r.procRoot(), strconv.Itoa(pid), "stat"))
	if err != nil {
		return "", 0, 0, false
	}
	return parseProcStat(string(b))
}

// parseProcStat is procStat's parser over one /proc/<pid>/stat line.
func parseProcStat(s string) (state string, ppid int, start uint64, ok bool) {
	i := strings.LastIndex(s, ")")
	if i < 0 {
		return "", 0, 0, false
	}
	f := strings.Fields(s[i+1:])
	if len(f) < 20 {
		return "", 0, 0, false
	}
	pp, err1 := strconv.Atoi(f[1])
	st, err2 := strconv.ParseUint(f[19], 10, 64)
	if err1 != nil || err2 != nil {
		return "", 0, 0, false
	}
	return f[0], pp, st, true
}

// procComm reads the command name of pid from /proc/<pid>/comm. It is empty
// where /proc is absent or unreadable.
func (r Real) procComm(pid int) string {
	b, err := os.ReadFile(filepath.Join(r.procRoot(), strconv.Itoa(pid), "comm"))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}
