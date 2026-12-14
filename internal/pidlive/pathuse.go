package pidlive

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/l4ci/rota/internal/proc"
)

// ReadPathUses lists the paths used by uid's processes: /proc on Linux,
// lsof on hosts without /proc (macOS). An unreadable table is an error.
func ReadPathUses(ctx context.Context, run proc.Runner, uid int) ([]ProcUse, error) {
	return readPathUses(ctx, "/proc", run, uid)
}

func readPathUses(ctx context.Context, procRoot string, run proc.Runner, uid int) ([]ProcUse, error) {
	if _, err := os.Stat(procRoot); err == nil {
		return ReadProcUses(procRoot, uid)
	}
	uses, err := ReadLsofUses(ctx, run, uid)
	if err == nil {
		joinPS(ctx, run, uses)
	}
	return uses, err
}

// joinPS fills the parent, start time and command name of each lsof row from
// one `ps -A -o pid=,ppid=,lstart=,comm=` call. Best effort: a failed ps or a
// pid it does not list leaves the row's zero values, so the paths still hold
// what they hold and no process gets an identity it was not read with.
func joinPS(ctx context.Context, run proc.Runner, uses []ProcUse) {
	res, err := run(ctx, proc.Cmd{Name: "ps", Args: []string{"-A", "-o", "pid=,ppid=,lstart=,comm="}, Env: []string{"LC_ALL=C"}})
	if err != nil || res.ExitCode != 0 {
		return
	}
	rows := parsePSTable(res.Stdout)
	for i := range uses {
		if r, ok := rows[uses[i].PID]; ok {
			uses[i].PPID, uses[i].Start, uses[i].Comm, uses[i].Exe = r.PPID, r.Start, r.Comm, r.Exe
		}
	}
}

// parsePSTable reads `ps -A -o pid=,ppid=,lstart=,comm=` output: pid, ppid,
// the five lstart fields ("Mon Oct 20 12:00:00 2026", read as Real.Stat reads
// them) and the command, a path on macOS that may hold spaces, kept as its
// base name, and as Exe when it is a path. A line that does not parse is skipped.
func parsePSTable(out string) map[int]ProcUse {
	rows := map[int]ProcUse{}
	for _, line := range strings.Split(out, "\n") {
		f := strings.Fields(line)
		if len(f) < 8 {
			continue
		}
		pid, e1 := strconv.Atoi(f[0])
		pp, e2 := strconv.Atoi(f[1])
		t, e3 := time.ParseInLocation("Mon Jan _2 15:04:05 2006", strings.Join(f[2:7], " "), time.Local)
		if e1 != nil || e2 != nil || e3 != nil || t.Unix() <= 0 {
			continue
		}
		// The command is the rest of the line after lstart, spaces kept.
		rest := line
		for _, field := range f[:7] {
			rest = strings.TrimLeft(rest, " \t")
			rest = rest[len(field):]
		}
		cmd := strings.TrimSpace(rest)
		r := ProcUse{PID: pid, PPID: pp, Start: uint64(t.Unix()), Comm: filepath.Base(cmd)}
		if strings.HasPrefix(cmd, "/") {
			r.Exe = cmd // macOS ps names the executable's path
		}
		rows[pid] = r
	}
	return rows
}
