package pidlive

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/l4ci/rota/internal/proc"
)

// With no /proc the reader asks lsof (injected through the process runner).
func TestProcessUsesReaderFallsBackToLsof(t *testing.T) {
	run := func(ctx context.Context, c proc.Cmd) (proc.Result, error) {
		return proc.Result{Stdout: "p42\nn/tmp/x\n"}, nil
	}
	uses, err := readPathUses(context.Background(), filepath.Join(t.TempDir(), "no-proc"), run, 501)
	if err != nil || len(uses) != 1 || uses[0].PID != 42 || uses[0].Paths[0] != "/tmp/x" {
		t.Fatalf("uses=%+v err=%v", uses, err)
	}
}

// Where /proc exists the lsof runner is never called.
func TestProcessUsesReaderKeepsProcWhenPresent(t *testing.T) {
	procRoot := t.TempDir()
	pid := filepath.Join(procRoot, "7")
	if err := os.MkdirAll(pid, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(t.TempDir(), filepath.Join(pid, "cwd")); err != nil {
		t.Fatal(err)
	}
	run := func(context.Context, proc.Cmd) (proc.Result, error) {
		t.Fatal("lsof ran although /proc exists")
		return proc.Result{}, nil
	}
	uses, err := readPathUses(context.Background(), procRoot, run, os.Getuid())
	if err != nil || len(uses) != 1 || uses[0].PID != 7 {
		t.Fatalf("uses=%+v err=%v", uses, err)
	}
}

// Without /proc the parent, start time and command name come from one ps
// call joined to the lsof listing by pid (#5462). The start is lstart's unix
// seconds, the same value Real.Stat reads through ps.
func TestProcessUsesReaderJoinsPsWithoutProc(t *testing.T) {
	var ran []string
	run := func(ctx context.Context, c proc.Cmd) (proc.Result, error) {
		ran = append(ran, c.Name+" "+strings.Join(c.Args, " "))
		switch c.Name {
		case "lsof":
			return proc.Result{Stdout: "p42\nn/tmp/x\np43\nn/tmp/y\n"}, nil
		case "ps":
			return proc.Result{Stdout: "   42     1 Mon Oct 20 12:00:00 2026     /Applications/My App.app/Contents/MacOS/my app\n   99    42 Mon Oct 20 12:00:01 2026     /bin/sh\n"}, nil
		}
		return proc.Result{ExitCode: 1}, nil
	}
	uses, err := readPathUses(context.Background(), filepath.Join(t.TempDir(), "no-proc"), run, 501)
	if err != nil || len(uses) != 2 {
		t.Fatalf("uses=%+v err=%v", uses, err)
	}
	want, _ := time.ParseInLocation("Mon Jan _2 15:04:05 2006", "Mon Oct 20 12:00:00 2026", time.Local)
	if u := uses[0]; u.PID != 42 || u.PPID != 1 || u.Start != uint64(want.Unix()) || u.Comm != "my app" {
		t.Errorf("pid 42 = %+v, want ppid 1, start %d, comm %q", u, want.Unix(), "my app")
	}
	if u := uses[1]; u.PID != 43 || u.Start != 0 || u.Comm != "" {
		t.Errorf("pid 43, missing from ps, = %+v; want no start and no comm", u)
	}
	if len(ran) != 2 || ran[1] != "ps -A -o pid=,ppid=,lstart=,comm=" {
		t.Errorf("ran %q", ran)
	}
}

// A failed ps leaves the lsof listing as it was: the paths still hold tmp
// entries, and without a start time no process is a reap candidate.
func TestProcessUsesReaderKeepsLsofWhenPsFails(t *testing.T) {
	run := func(ctx context.Context, c proc.Cmd) (proc.Result, error) {
		if c.Name == "lsof" {
			return proc.Result{Stdout: "p42\nn/tmp/x\n"}, nil
		}
		return proc.Result{}, errors.New("no ps")
	}
	uses, err := readPathUses(context.Background(), filepath.Join(t.TempDir(), "no-proc"), run, 501)
	if err != nil || len(uses) != 1 || uses[0].Start != 0 || uses[0].Paths[0] != "/tmp/x" {
		t.Fatalf("uses=%+v err=%v", uses, err)
	}
}
