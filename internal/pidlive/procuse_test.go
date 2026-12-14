package pidlive

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

// fakeProc builds a /proc-shaped tree: pid -> link name -> target, plus an
// environ file per pid.
func fakeProc(t *testing.T, pids map[string]map[string]string, environ map[string]string) string {
	t.Helper()
	root := t.TempDir()
	for pid, links := range pids {
		dir := filepath.Join(root, pid)
		if err := os.MkdirAll(filepath.Join(dir, "fd"), 0o755); err != nil {
			t.Fatal(err)
		}
		for name, target := range links {
			if err := os.Symlink(target, filepath.Join(dir, name)); err != nil {
				t.Fatal(err)
			}
		}
		if env, ok := environ[pid]; ok {
			if err := os.WriteFile(filepath.Join(dir, "environ"), []byte(env), 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := os.MkdirAll(filepath.Join(root, "self"), 0o755); err != nil {
		t.Fatal(err)
	}
	return root
}

func TestReadProcUsesCollectsCwdExeFilesAndEnvDirs(t *testing.T) {
	root := fakeProc(t, map[string]map[string]string{
		"100": {"cwd": "/w/a", "exe": "/w/bin/rota", "fd/0": "/w/in.txt", "fd/1": "pipe:[12]", "fd/2": "/w/out (deleted)"},
		"200": {}, // a zombie: no links, no environ
	}, map[string]string{"100": "PATH=/usr/bin\x00HOME=/w/home\x00TMPDIR=/w/tmp\x00"})
	uses, err := ReadProcUses(root, os.Getuid())
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, u := range uses {
		if u.PID == 100 {
			got = u.Paths
		}
	}
	for _, want := range []string{"/w/a", "/w/bin/rota", "/w/in.txt", "/w/out (deleted)", "/w/home", "/w/tmp"} {
		if !slices.Contains(got, want) {
			t.Errorf("pid 100 paths %v lack %s", got, want)
		}
	}
	for _, bad := range []string{"pipe:[12]", "/usr/bin"} {
		if slices.Contains(got, bad) {
			t.Errorf("pid 100 paths %v hold %s, which is no path in use", got, bad)
		}
	}
}

// A process of the current user whose table entries fail to read for a reason
// other than permission leaves the scan incomplete: an error, never a process
// quietly treated as gone.
func TestReadProcUsesOtherReadErrorFails(t *testing.T) {
	root := fakeProc(t, map[string]map[string]string{"100": {"cwd": "/w/a"}}, nil)
	fd := filepath.Join(root, "100", "fd")
	if err := os.Remove(fd); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(fd, nil, 0o600); err != nil { // ReadDir on a file: ENOTDIR
		t.Fatal(err)
	}
	if uses, err := ReadProcUses(root, os.Getuid()); err == nil {
		t.Fatalf("fd table that is no directory read as %v, want an error", uses)
	}
}

// Processes of other users cannot enter the 0700 temp root, so they are not
// consulted (their entries are unreadable to us by design).
func TestReadProcUsesSkipsOtherUsers(t *testing.T) {
	root := fakeProc(t, map[string]map[string]string{"100": {"cwd": "/w/a"}}, nil)
	uses, err := ReadProcUses(root, os.Getuid()+1)
	if err != nil || len(uses) != 0 {
		t.Fatalf("ReadProcUses for another uid = %v, %v; want none", uses, err)
	}
}

func TestReadProcUsesNoTableFails(t *testing.T) {
	if _, err := ReadProcUses(filepath.Join(t.TempDir(), "absent"), os.Getuid()); err == nil {
		t.Fatal("a missing process table must be an error")
	}
}

// A file a process mapped and then closed shows only in its maps: it is still
// in use, so its path counts.
func TestReadProcUsesCountsFileMappings(t *testing.T) {
	root := fakeProc(t, map[string]map[string]string{"100": {"cwd": "/w/a"}}, nil)
	maps := "7f00-7f01 r--p 00000000 08:01 1234       /w/scratch/lib name.so\n" +
		"7f01-7f02 rw-p 00000000 00:00 0          [heap]\n" +
		"7f02-7f03 r--p 00000000 08:01 99         /w/gone.dat (deleted)\n" +
		"7f03-7f04 rw-p 00000000 00:00 0\n"
	if err := os.WriteFile(filepath.Join(root, "100", "maps"), []byte(maps), 0o600); err != nil {
		t.Fatal(err)
	}
	uses, err := ReadProcUses(root, os.Getuid())
	if err != nil || len(uses) != 1 {
		t.Fatalf("ReadProcUses = %v, %v", uses, err)
	}
	for _, want := range []string{"/w/scratch/lib name.so", "/w/gone.dat (deleted)"} {
		if !slices.Contains(uses[0].Paths, want) {
			t.Errorf("paths %v lack the mapping %s", uses[0].Paths, want)
		}
	}
	if slices.Contains(uses[0].Paths, "[heap]") {
		t.Errorf("paths %v hold an anonymous mapping", uses[0].Paths)
	}
}

// A maps entry that fails to read for a reason other than permission leaves
// the scan incomplete.
func TestReadProcUsesOtherMapsErrorFails(t *testing.T) {
	root := fakeProc(t, map[string]map[string]string{"100": {"cwd": "/w/a"}}, nil)
	if err := os.Mkdir(filepath.Join(root, "100", "maps"), 0o755); err != nil { // ReadFile on a dir: EISDIR
		t.Fatal(err)
	}
	if uses, err := ReadProcUses(root, os.Getuid()); err == nil {
		t.Fatalf("maps that is no file read as %v, want an error", uses)
	}
}

// A process of the user that holds capabilities (the systemd user manager)
// keeps its entries as the user's yet denies the read of cwd, fd, maps and
// environ. Per the maintainer decision on #3306 it is skipped like a
// non-dumpable one: it does not hold every entry, and a process that reads fine
// is still counted.
func TestReadProcUsesSkipsPermissionDeniedOwnProcess(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root reads every mode")
	}
	root := fakeProc(t, map[string]map[string]string{"100": {"cwd": "/w/a"}, "300": {"cwd": "/w/systemd"}}, nil)
	dir := filepath.Join(root, "300")
	if err := os.Chmod(dir, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(dir, 0o755) })
	uid := os.Getuid()
	owner := func(string) (int, error) { return uid, nil } // lstat of cwd still shows uid
	uses, err := readProcUses(root, uid, owner)
	if err != nil {
		t.Fatalf("a permission-denied own process failed the scan: %v", err)
	}
	if len(uses) != 1 || uses[0].PID != 100 || !slices.Contains(uses[0].Paths, "/w/a") {
		t.Fatalf("uses = %v, want only pid 100 holding /w/a", uses)
	}
}

// A process whose cwd reads but whose fd, maps or environ is denied is only
// partly seen: the paths already read still count, so an entry under its cwd
// stays held.
func TestReadProcUsesKeepsPathsWhenLaterEntryDenied(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root reads every mode")
	}
	for _, name := range []string{"fd", "maps", "environ"} {
		root := fakeProc(t, map[string]map[string]string{"100": {"cwd": "/w/a"}}, map[string]string{"100": "HOME=/w\x00"})
		if err := os.WriteFile(filepath.Join(root, "100", "maps"), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		p := filepath.Join(root, "100", name)
		if err := os.Chmod(p, 0); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { os.Chmod(p, 0o755) })
		uses, err := ReadProcUses(root, os.Getuid())
		if err != nil || len(uses) != 1 || !slices.Contains(uses[0].Paths, "/w/a") {
			t.Errorf("%s denied: ReadProcUses = %v, %v; want pid 100 still holding /w/a", name, uses, err)
		}
	}
}

// A non-dumpable process of the user (gpg-agent, an sshd session) keeps
// /proc/<pid> as the user's, but its cwd, fd and maps entries show as root's
// and cannot be read. Per the maintainer decision on #2499 it is skipped, not
// a reason to fail the scan; the fake owner stands in for those root-owned
// entries, which a test cannot create.
func TestReadProcUsesSkipsNonDumpableProcesses(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root reads every mode")
	}
	root := fakeProc(t, map[string]map[string]string{"100": {"cwd": "/w/a"}, "300": {"cwd": "/w/agent"}}, nil)
	fd := filepath.Join(root, "300", "fd")
	if err := os.Chmod(fd, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(fd, 0o755) })
	uid := os.Getuid()
	owner := func(path string) (int, error) {
		if path == filepath.Join(root, "300", "cwd") {
			return 0, nil
		}
		return uid, nil
	}
	uses, err := readProcUses(root, uid, owner)
	if err != nil {
		t.Fatalf("a non-dumpable process failed the scan: %v", err)
	}
	if len(uses) != 1 || uses[0].PID != 100 {
		t.Fatalf("uses = %v, want only pid 100", uses)
	}
}

// The process table carries each process's parent, start time and command
// name from the same /proc read as its paths (#5462): reap's process kind and
// the doctor session warning read one table, never a second scan. A comm may
// hold spaces and parentheses, so the fields after it are found from the last ")".
func TestReadProcUsesFillsParentStartAndComm(t *testing.T) {
	root := fakeProc(t, map[string]map[string]string{
		"100": {"cwd": "/w/a"},
		"200": {"cwd": "/w/b"},
	}, nil)
	stat := func(pid, comm, rest string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(root, pid, "stat"), []byte(pid+" ("+comm+") "+rest), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, pid, "comm"), []byte(comm+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	// state ppid pgrp session tty tpgid flags minflt cminflt majflt cmajflt utime stime cutime cstime priority nice threads itrealvalue starttime
	stat("100", "tmux: server", "S 1364 100 100 0 -1 0 0 0 0 0 0 0 0 0 20 0 1 0 4242 0 0")
	stat("200", "a) (b", "S 1 200 200 0 -1 0 0 0 0 0 0 0 0 0 20 0 1 0 777 0 0")
	uses, err := ReadProcUses(root, os.Getuid())
	if err != nil {
		t.Fatal(err)
	}
	got := map[int]ProcUse{}
	for _, u := range uses {
		got[u.PID] = u
	}
	if u := got[100]; u.PPID != 1364 || u.Start != 4242 || u.Comm != "tmux: server" {
		t.Errorf("pid 100 = %+v, want ppid 1364, start 4242, comm %q", u, "tmux: server")
	}
	if u := got[200]; u.PPID != 1 || u.Start != 777 || u.Comm != "a) (b" {
		t.Errorf("pid 200 = %+v, want ppid 1, start 777, comm %q", u, "a) (b")
	}
}

// A process whose stat cannot be read keeps its paths, with no start time:
// the tmp kinds still see what it uses, and the process kind skips it.
func TestReadProcUsesWithoutStatKeepsPaths(t *testing.T) {
	root := fakeProc(t, map[string]map[string]string{"100": {"cwd": "/w/a"}}, nil)
	uses, err := ReadProcUses(root, os.Getuid())
	if err != nil || len(uses) != 1 {
		t.Fatalf("uses=%+v err=%v", uses, err)
	}
	if u := uses[0]; u.Start != 0 || u.PPID != 0 || len(u.Paths) != 1 {
		t.Errorf("use = %+v, want paths and no start", u)
	}
}

// The table names each process's executable and argv[0] (#5462 bounce): a
// session that renamed itself after its version is still told by them.
func TestReadProcUsesFillsExeAndArgv0(t *testing.T) {
	const exe = "/home/vo/.local/share/claude/versions/2.1.346"
	root := fakeProc(t, map[string]map[string]string{
		"100": {"cwd": "/w/a", "exe": exe},
		"200": {"cwd": "/w/b"},
	}, nil)
	if err := os.WriteFile(filepath.Join(root, "100", "cmdline"), []byte(exe+"\x00--resume\x00"), 0o600); err != nil {
		t.Fatal(err)
	}
	uses, err := ReadProcUses(root, os.Getuid())
	if err != nil {
		t.Fatal(err)
	}
	got := map[int]ProcUse{}
	for _, u := range uses {
		got[u.PID] = u
	}
	if u := got[100]; u.Exe != exe || u.Argv0 != exe {
		t.Errorf("pid 100 = %+v, want exe and argv0 %q", u, exe)
	}
	if u := got[200]; u.Exe != "" || u.Argv0 != "" {
		t.Errorf("pid 200 = %+v, want no exe or argv0", u)
	}
}
