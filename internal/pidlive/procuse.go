package pidlive

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
)

// ProcUse is what one live process holds by path: its working directory, its
// executable, every open file, every file it maps into memory, and the HOME
// and TMPDIR it started with. PPID, Start and Comm come from the same read
// (/proc/<pid>/stat and comm, or one ps call joined to lsof where there is no
// /proc), so one table answers both "who uses this path" and "whose child is
// it". Start is only comparable with another read from the same source, and is
// 0 when it could not be read; Comm is then "" too. Exe (the executable's
// path) and Argv0 (the first word of its command line) are "" when unread:
// they tell a process that renamed itself (a Claude Code session names itself
// after its version) by what it runs.
type ProcUse struct {
	PID   int
	PPID  int
	Start uint64
	Comm  string
	Exe   string
	Argv0 string
	Paths []string
}

// procEnvKeys are the environment variables that name a directory a process
// keeps working in even when its cwd is elsewhere (a scratch HOME, a TMPDIR).
var procEnvKeys = []string{"HOME=", "TMPDIR="}

// ReadProcUses reads the process table under procRoot (/proc) for the processes
// of uid (consulted). Others are skipped: the project temp root is 0700 and the
// user's own, so no other user's process can work in it. A process that exited
// during the scan is skipped. A process of uid whose entries are
// denied by permission (capability holders, non-dumpable) is skipped too.
// Anything else it cannot read (no table, or a failure other than permission)
// is an error, since then no process can
// be ruled out.
func ReadProcUses(procRoot string, uid int) ([]ProcUse, error) {
	return readProcUses(procRoot, uid, lstatOwner)
}

// lstatOwner is the uid that owns path itself (a symlink is not followed).
func lstatOwner(path string) (int, error) {
	fi, err := os.Lstat(path)
	if err != nil {
		return 0, err
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, errors.New("no owner in the process table")
	}
	return int(st.Uid), nil
}

// readProcUses is ReadProcUses with the owner lookup as a seam: a test cannot
// make the root-owned entries a non-dumpable process shows.
func readProcUses(procRoot string, uid int, owner func(string) (int, error)) ([]ProcUse, error) {
	ents, err := os.ReadDir(procRoot)
	if err != nil {
		return nil, err
	}
	var out []ProcUse
	for _, e := range ents {
		pid, err := strconv.Atoi(e.Name())
		if err != nil {
			continue
		}
		u, ok, err := readProcUse(filepath.Join(procRoot, e.Name()), pid, uid, owner)
		if err != nil {
			return nil, fmt.Errorf("process %d: %w", pid, err)
		}
		if ok {
			out = append(out, u)
		}
	}
	return out, nil
}

// readProcUse reads one process; ok is false for another user's process or
// one that exited.
func readProcUse(dir string, pid, uid int, owner func(string) (int, error)) (u ProcUse, ok bool, err error) {
	// Owner of <pid>/cwd, not of <pid>: per the maintainer decision on #2499,
	// a non-dumpable process of uid (its entries show as root's) is skipped.
	who, err := owner(filepath.Join(dir, "cwd"))
	if errors.Is(err, fs.ErrNotExist) {
		return u, false, nil
	}
	if err != nil {
		return u, false, err
	}
	if !consulted(who, uid) {
		return u, false, nil
	}
	return readProcEntries(dir, pid)
}

// readProcEntries reads the cwd, exe, fd, maps and environ of one process of uid.
func readProcEntries(dir string, pid int) (u ProcUse, ok bool, err error) {
	u.PID = pid
	// gone reports whether a read failed because the process exited (or holds
	// no such link, as a zombie), as opposed to one we may not read.
	gone := func(err error) bool { return errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ESRCH) }
	// A capability holder (systemd --user) keeps its entries as uid's yet denies
	// the read. Per the maintainer decision on #3306 a permission error is not
	// a failure: keep the paths already read, so a readable cwd or exe still
	// holds an entry, and skip the process only when nothing of it was
	// readable. Any other failure still fails closed.
	denied := false
	unreadable := func(err error) bool {
		if errors.Is(err, fs.ErrPermission) {
			denied = true
			return true
		}
		return gone(err)
	}
	add := func(p string) {
		if strings.HasPrefix(p, "/") {
			u.Paths = append(u.Paths, p)
		}
	}
	for _, link := range []string{"cwd", "exe"} {
		p, err := os.Readlink(filepath.Join(dir, link))
		if err != nil && !unreadable(err) {
			return u, false, err
		}
		if link == "exe" && strings.HasPrefix(p, "/") {
			u.Exe = p
		}
		add(p)
	}
	// argv[0] is best effort, like the name below: a process that renamed
	// itself may still show what it runs here.
	if b, err := os.ReadFile(filepath.Join(dir, "cmdline")); err == nil {
		u.Argv0, _, _ = strings.Cut(string(b), "\x00")
	}
	fds, err := os.ReadDir(filepath.Join(dir, "fd"))
	if err != nil && !unreadable(err) {
		return u, false, err
	}
	for _, fd := range fds {
		p, err := os.Readlink(filepath.Join(dir, "fd", fd.Name()))
		if err != nil && !unreadable(err) {
			return u, false, err
		}
		add(p)
	}
	// A file mapped into memory stays in use after its fd is closed. Each maps
	// line ends in the mapped path, the one field that starts with "/";
	// anonymous mappings ([heap], [stack], none) have no path.
	maps, err := os.ReadFile(filepath.Join(dir, "maps"))
	if err != nil && !unreadable(err) {
		return u, false, err
	}
	for _, line := range strings.Split(string(maps), "\n") {
		if i := strings.IndexByte(line, '/'); i >= 0 {
			add(line[i:])
		}
	}
	env, err := os.ReadFile(filepath.Join(dir, "environ"))
	if err != nil && !unreadable(err) {
		return u, false, err
	}
	for _, kv := range bytes.Split(env, []byte{0}) {
		for _, key := range procEnvKeys {
			if v, found := strings.CutPrefix(string(kv), key); found {
				add(v)
			}
		}
	}
	// Parent, start time and name are best effort: a process whose stat is
	// unreadable keeps its paths, and only loses its start time (0), which
	// no identity check accepts.
	if b, err := os.ReadFile(filepath.Join(dir, "stat")); err == nil {
		if _, pp, st, ok := parseProcStat(string(b)); ok {
			u.PPID, u.Start = pp, st
			if c, err := os.ReadFile(filepath.Join(dir, "comm")); err == nil {
				u.Comm = strings.TrimSpace(string(c))
			}
		}
	}
	return u, !denied || len(u.Paths) > 0, nil
}

// consulted reports whether a process whose <pid>/cwd entry owner owns is one
// reap must account for: those of uid. The rest are skipped by the maintainer
// decision on #2499 (comment, 2026-11-13): other users' processes cannot enter
// the 0700 root, and a non-dumpable process of uid (gpg-agent, ssh-agent, an
// sshd session) shows its entries as root's and cannot be read. Measured on
// Linux 6.8, such a process keeps /proc/<pid> itself as uid's, so the owner
// is taken from cwd. A process of uid that holds capabilities (the systemd
// user manager) keeps its entries as uid's yet denies the read; readProcUse
// skips it on the permission error (#3306).
func consulted(owner, uid int) bool {
	return owner == uid
}
