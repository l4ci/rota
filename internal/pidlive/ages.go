package pidlive

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/l4ci/rota/internal/proc"
)

// ProcessAge is one process's elapsed lifetime and executable from ps.
type ProcessAge struct {
	PID         int
	Age         time.Duration
	State, Comm string
}

// ReadAges reads the current user's process table, including detached sessions.
// POSIX etime is available on Linux and macOS. A failed or incomplete table is
// an error, never proof that no processes are alive.
func ReadAges(ctx context.Context, run proc.Runner, timeout time.Duration) ([]ProcessAge, error) {
	r, err := run(ctx, proc.Cmd{Name: "ps", Args: []string{"-x", "-o", "pid=,etime=,stat=,comm="}, Timeout: timeout, Env: []string{"LC_ALL=C"}})
	if err != nil {
		return nil, fmt.Errorf("ps: %w", err)
	}
	if r.ExitCode != 0 || strings.TrimSpace(r.Stdout) == "" {
		return nil, fmt.Errorf("ps failed or returned no process table")
	}
	var out []ProcessAge
	for _, line := range strings.Split(strings.TrimSpace(r.Stdout), "\n") {
		f := strings.Fields(line)
		if len(f) < 4 {
			return nil, fmt.Errorf("unreadable ps row")
		}
		pid, err := strconv.Atoi(f[0])
		age, ok := processAge(f[1])
		if err != nil || pid <= 0 || !ok {
			return nil, fmt.Errorf("unreadable process identity or age")
		}
		out = append(out, ProcessAge{PID: pid, Age: age, State: f[2], Comm: strings.Join(f[3:], " ")})
	}
	return out, nil
}

// processAge parses ps [[dd-]hh:]mm:ss without depending on locale or a wall clock.
func processAge(raw string) (time.Duration, bool) {
	days := 0
	if day, rest, ok := strings.Cut(raw, "-"); ok {
		var err error
		days, err = strconv.Atoi(day)
		if err != nil || days < 0 {
			return 0, false
		}
		raw = rest
	}
	f := strings.Split(raw, ":")
	if len(f) < 2 || len(f) > 3 {
		return 0, false
	}
	n := days * 86400
	for i, v := range f {
		part, err := strconv.Atoi(v)
		if err != nil || part < 0 || (i > 0 && part >= 60) {
			return 0, false
		}
		if i == 0 {
			if len(f) == 3 {
				n += part * 3600
			} else {
				n += part * 60
			}
		} else if i == len(f)-1 {
			n += part
		} else {
			n += part * 60
		}
	}
	return time.Duration(n) * time.Second, true
}
