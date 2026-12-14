package pidlive

import (
	"context"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/l4ci/rota/internal/proc"
)

// StartClock converts ProcUse.Start to elapsed age without another process
// table read. Linux starts are clock ticks since boot; ps starts on hosts
// without /proc are Unix seconds. The zero clock cannot prove an age.
type StartClock struct {
	now    time.Time
	uptime time.Duration
	ticks  uint64
}

// ReadStartClock samples the time base of ReadPathUses. Linux needs uptime
// and CLK_TCK, not a second ps table; other hosts use the caller's clock.
func ReadStartClock(ctx context.Context, run proc.Runner, now time.Time) (StartClock, error) {
	return readStartClock(ctx, "/proc", run, now)
}

func readStartClock(ctx context.Context, procRoot string, run proc.Runner, now time.Time) (StartClock, error) {
	if _, err := os.Stat(procRoot); os.IsNotExist(err) {
		return StartClock{now: now}, nil
	} else if err != nil {
		return StartClock{}, err
	}
	b, err := os.ReadFile(filepath.Join(procRoot, "uptime"))
	if err != nil {
		return StartClock{}, err
	}
	fields := strings.Fields(string(b))
	if len(fields) == 0 {
		return StartClock{}, fmt.Errorf("process uptime unavailable")
	}
	seconds, err := strconv.ParseFloat(fields[0], 64)
	if err != nil || math.IsNaN(seconds) || math.IsInf(seconds, 0) || seconds < 0 || seconds >= float64(math.MaxInt64)/float64(time.Second) {
		return StartClock{}, fmt.Errorf("invalid process uptime")
	}
	r, err := run(ctx, proc.Cmd{Name: "getconf", Args: []string{"CLK_TCK"}, Timeout: 5 * time.Second, Env: []string{"LC_ALL=C"}})
	if err != nil {
		return StartClock{}, fmt.Errorf("getconf CLK_TCK: %w", err)
	}
	ticks, err := strconv.ParseUint(strings.TrimSpace(r.Stdout), 10, 64)
	if r.ExitCode != 0 || err != nil || ticks == 0 || ticks > uint64(time.Second) {
		return StartClock{}, fmt.Errorf("process clock tick rate unavailable")
	}
	return StartClock{uptime: time.Duration(seconds * float64(time.Second)), ticks: ticks}, nil
}

// Age returns whole seconds, as ps etime did. Missing starts, future starts
// and a missing time base are unknown rather than invented ages.
func (c StartClock) Age(start uint64) (time.Duration, bool) {
	if start == 0 {
		return 0, false
	}
	var age time.Duration
	if c.ticks != 0 {
		seconds := start / c.ticks
		if seconds > uint64(math.MaxInt64)/uint64(time.Second) {
			return 0, false
		}
		elapsed := time.Duration(seconds)*time.Second + time.Duration(start%c.ticks)*time.Second/time.Duration(c.ticks)
		if elapsed < 0 || elapsed > c.uptime {
			return 0, false
		}
		age = c.uptime - elapsed
	} else {
		if c.now.IsZero() || start > math.MaxInt64 {
			return 0, false
		}
		at := time.Unix(int64(start), 0)
		if at.After(c.now) {
			return 0, false
		}
		age = c.now.Sub(at)
	}
	return age.Truncate(time.Second), true
}
