package proc

import (
	"os"
	"os/exec"
	"syscall"
)

// StartDetached starts c in its own session and returns its pid without
// waiting for it: it survives this process and its terminal. Its output goes
// to logPath, readable by the user only and truncated, so nobody waits on an inherited pipe. The
// context, timeout, stdin and output limits of a Cmd do not apply.
func StartDetached(c Cmd, logPath string) (int, error) {
	log, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return 0, err
	}
	defer log.Close()
	cmd := exec.Command(c.Name, c.Args...)
	cmd.Dir = c.Dir
	if c.Environ != nil {
		cmd.Env = c.Environ
	} else if len(c.Env) > 0 {
		cmd.Env = append(os.Environ(), c.Env...)
	}
	cmd.Stdout, cmd.Stderr = log, log
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return 0, err
	}
	// Reap it while this process lives: a zombie still reads as running.
	go func() { _ = cmd.Wait() }()
	return cmd.Process.Pid, nil
}
