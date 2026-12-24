package proc

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestStartDetachedRunsInItsOwnSession(t *testing.T) {
	log := filepath.Join(t.TempDir(), "out.log")
	pid, err := StartDetached(Cmd{Name: "sh", Args: []string{"-c", "echo out; echo err >&2; exec sleep 30"}, Dir: t.TempDir()}, log)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = syscall.Kill(pid, syscall.SIGKILL) })
	if fi, err := os.Stat(log); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("log mode %v, %v, want 0600", fi.Mode(), err)
	}
	if pgid, err := syscall.Getpgid(pid); err != nil || pgid != pid {
		t.Fatalf("process group %d (%v), want its own, %d", pgid, err, pid)
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		b, _ := os.ReadFile(log)
		if strings.Contains(string(b), "out\n") && strings.Contains(string(b), "err\n") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("log %q", b)
		}
		time.Sleep(10 * time.Millisecond)
	}
	// An ended child is reaped, so its pid does not read as a running owner.
	_ = syscall.Kill(pid, syscall.SIGKILL)
	for syscall.Kill(pid, 0) == nil {
		if time.Now().After(deadline) {
			t.Fatal("the ended process was not reaped")
		}
		time.Sleep(10 * time.Millisecond)
	}
}
