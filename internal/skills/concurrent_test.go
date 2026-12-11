package skills

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"

	"testing"
	"time"

	"github.com/l4ci/rota/internal/fsio"
)

// Both children use the public install/uninstall operations against one root.
// Each operation must leave either a complete installation or no managed files.
func TestTwoProcessInstallUninstall(t *testing.T) {
	if root := os.Getenv("ROTA_SKILLS_RACE_ROOT"); root != "" {
		s := loadFake(t, nil)
		roots := []Root{{Path: root, Agent: Claude, Scope: User}}
		fmt.Println("ready")
		if _, err := io.ReadFull(os.Stdin, make([]byte, 1)); err != nil {
			t.Fatal(err)
		}
		for range 12 {
			var err error
			if os.Getenv("ROTA_SKILLS_RACE_OP") == "install" {
				_, err = s.Install(roots, Options{Mode: ModeFull})
			} else {
				_, err = Uninstall(roots, Options{Mode: ModeFull})
			}
			if err != nil {
				t.Fatal(err)
			}
		}
		if os.Getenv("ROTA_SKILLS_RACE_OP") == "install" {
			// Finish with an install after the parent has observed uninstall exit.
			if _, err := io.ReadFull(os.Stdin, make([]byte, 1)); err != nil {
				t.Fatal(err)
			}
			if _, err := s.Install(roots, Options{Mode: ModeFull}); err != nil {
				t.Fatal(err)
			}
		}
		return
	}
	s := loadFake(t, nil)
	roots := oneRoot(t)
	if _, err := s.Install(roots, Options{Mode: ModeFull}); err != nil {
		t.Fatal(err)
	}
	lockPath := filepath.Join(roots[0].Path, ManifestName+".lock")
	original, err := os.Open(lockPath)
	if err != nil {
		t.Fatal(err)
	}
	defer original.Close()
	before, err := original.Stat()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	type child struct {
		cmd     *exec.Cmd
		input   io.WriteCloser
		output  *bytes.Buffer
		stderr  *bytes.Buffer
		drained <-chan struct{}
	}
	var children []child
	for _, op := range []string{"install", "uninstall"} {
		cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestTwoProcessInstallUninstall$")
		cmd.Env = append(os.Environ(), "ROTA_SKILLS_RACE_ROOT="+roots[0].Path, "ROTA_SKILLS_RACE_OP="+op)
		input, err := cmd.StdinPipe()
		if err != nil {
			t.Fatal(err)
		}
		output, err := cmd.StdoutPipe()
		if err != nil {
			t.Fatal(err)
		}
		buf := new(bytes.Buffer)
		stderr := new(bytes.Buffer)
		cmd.Stderr = stderr
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { cmd.Process.Kill() })
		reader := bufio.NewReader(output)
		if line, err := reader.ReadString('\n'); err != nil || line != "ready\n" {
			t.Fatalf("%s child readiness: %q %v", op, line, err)
		}
		// Test diagnostics remain small; drain them before Wait closes the pipe.
		drained := make(chan struct{})
		go func() { io.Copy(buf, reader); close(drained) }()
		children = append(children, child{cmd, input, buf, stderr, drained})
		t.Cleanup(func() { <-drained })
	}
	for _, c := range children {
		if _, err := c.input.Write([]byte("x")); err != nil {
			t.Fatal(err)
		}
	}
	// The installer remains alive until the uninstaller finishes, then makes
	// the final manifest deterministic while still using only two processes.
	for _, i := range []int{1, 0} {
		c := children[i]
		if i == 0 {
			if _, err := c.input.Write([]byte("f")); err != nil {
				t.Fatal(err)
			}
		}
		c.input.Close()
		err := c.cmd.Wait()
		<-c.drained
		if err != nil {
			t.Fatalf("child: %v\n%s\n%s", err, c.output, c.stderr)
		}
	}
	after, err := os.Stat(lockPath)
	if err != nil || !os.SameFile(before, after) {
		t.Fatalf("install/uninstall replaced the serialization inode: %v", err)
	}
	m, installed, _ := ReadManifest(roots[0].Path)
	if !installed || len(m.Files) != len(s.Paths()) || m.Digest != s.Digest() {
		t.Fatalf("missing or incomplete manifest: %+v", m)
	}
	for _, p := range s.Paths() {
		b, err := os.ReadFile(filepath.Join(roots[0].Path, filepath.FromSlash(p)))
		want, _ := s.File(p)
		if err != nil || !bytes.Equal(b, want) || m.Files[p] != hashBytes(want) {
			t.Errorf("manifest/file mismatch %s: %v", p, err)
		}
	}
}

// Queue both operations behind the real root lock before releasing them. On
// Linux, an open sidecar fd confirms each child has reached lock acquisition,
// so the test needs no scheduling delay to cross the old pre-lock check.
// Stop the second child there until the first finishes, making it lose the race.
// rota:tree-scan
func TestTwoProcessUninstall(t *testing.T) {
	if root := os.Getenv("ROTA_SKILLS_REMOVE_RACE_ROOT"); root != "" {
		roots := []Root{{Path: root, Agent: Claude, Scope: User}}
		if os.Getenv("ROTA_SKILLS_REMOVE_RACE_OP") == "update" {
			res, err := loadFake(t, nil).Update(roots, Options{})
			if err != nil {
				t.Fatal(err)
			}
			if len(res) != 0 {
				fmt.Println("updated")
			} else {
				fmt.Println("skipped")
			}
			return
		}
		res, err := Uninstall(roots, Options{})
		if err != nil {
			t.Fatal(err)
		}
		if len(res) != 1 {
			t.Fatalf("uninstall results: %+v", res)
		}
		if res[0].Installed {
			fmt.Println("removed")
		} else {
			if res[0].Changed || len(res[0].Removed) != 0 || len(res[0].Kept) != 0 {
				t.Fatalf("absent root changed: %+v", res[0])
			}
			fmt.Println("skipped")
		}
		return
	}
	if _, err := os.Stat("/proc/self/fd"); err != nil {
		t.Skip("requires procfs to observe children queued at the root lock")
	}
	for _, op := range []string{"uninstall", "update"} {
		t.Run(op, func(t *testing.T) {
			s := loadFake(t, nil)
			roots := oneRoot(t)
			if _, err := s.Install(roots, Options{Mode: ModeFull}); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			type child struct {
				cmd    *exec.Cmd
				output *bytes.Buffer
			}
			var children []child
			err := fsio.Locked(filepath.Join(roots[0].Path, ManifestName), fsio.LockTimeout, func() error {
				for _, childOp := range []string{"uninstall", op} {
					cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestTwoProcessUninstall$")
					cmd.Env = append(os.Environ(), "ROTA_SKILLS_REMOVE_RACE_ROOT="+roots[0].Path, "ROTA_SKILLS_REMOVE_RACE_OP="+childOp)
					output := new(bytes.Buffer)
					cmd.Stdout, cmd.Stderr = output, output
					if err := cmd.Start(); err != nil {
						return err
					}
					t.Cleanup(func() {
						cmd.Process.Kill()
						cmd.Wait()
					})
					children = append(children, child{cmd, output})
				}
				for _, c := range children {
					if err := waitForSkillLock(ctx, c.cmd.Process.Pid, roots[0].Path); err != nil {
						return err
					}
				}
				loser := children[1].cmd.Process
				if err := loser.Signal(syscall.SIGSTOP); err != nil {
					return err
				}
				var status syscall.WaitStatus
				if _, err := syscall.Wait4(loser.Pid, &status, syscall.WUNTRACED, nil); err != nil {
					return err
				}
				if !status.Stopped() {
					return fmt.Errorf("second child exited before lock release: %v", status)
				}
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
			var output string
			for i, c := range children {
				if i == 1 {
					if err := c.cmd.Process.Signal(syscall.SIGCONT); err != nil {
						t.Fatal(err)
					}
				}
				if err := c.cmd.Wait(); err != nil {
					t.Errorf("child: %v\n%s", err, c.output)
				}
				output += c.output.String()
			}
			if strings.Count(output, "removed\n") != 1 || strings.Count(output, "skipped\n") != 1 {
				t.Errorf("unexpected operation results:\n%s", output)
			}
			if _, installed, err := ReadManifest(roots[0].Path); err != nil || installed {
				t.Fatalf("uninstalled manifest: installed=%v err=%v", installed, err)
			}
			for _, p := range s.Paths() {
				if _, err := os.Lstat(filepath.Join(roots[0].Path, filepath.FromSlash(p))); !os.IsNotExist(err) {
					t.Errorf("managed path %s survived: %v", p, err)
				}
			}
		})
	}
}

func waitForSkillLock(ctx context.Context, pid int, root string) error {
	fds := filepath.Join("/proc", strconv.Itoa(pid), "fd")
	for {
		entries, err := os.ReadDir(fds)
		if err != nil {
			return fmt.Errorf("read child fds: %w", err)
		}
		for _, entry := range entries {
			path, _ := os.Readlink(filepath.Join(fds, entry.Name()))
			if path == filepath.Join(root, ManifestName+".lock") {
				return nil
			}
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("child did not reach root lock: %w", ctx.Err())
		case <-time.After(time.Millisecond):
		}
	}
}
