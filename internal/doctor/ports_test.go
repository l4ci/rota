package doctor

import (
	"context"
	"testing"

	"github.com/l4ci/rota/internal/pidlive"
)

// scannedOwners reads real scanner formats and substitutes only process cwd facts.
type scannedOwners struct {
	pidlive.Real
	cwd map[int]string
}

func (p scannedOwners) Cwd(pid int) string { return p.cwd[pid] }

func TestPortsWarnsOnForeignSharedListener(t *testing.T) {
	for name, out := range map[string]string{
		"ss":   `LISTEN 0 128 127.0.0.1:20042 0.0.0.0:* users:(("server",pid=77,fd=3),("server",pid=78,fd=4))`,
		"lsof": "p77\nn127.0.0.1:20042\np78\nn127.0.0.1:20042\n",
	} {
		t.Run(name, func(t *testing.T) {
			in := portsInput(procTable{})
			in.Procs = scannedOwners{
				Real: pidlive.Real{Scan: func(_ context.Context, tool string, _ ...string) (string, bool) {
					return out, tool == name
				}},
				cwd: map[int]string{77: "/p/.worktrees/w1/web", 78: "/foreign"},
			}
			c := statusOf(Run(context.Background(), in), "ports")
			want := "port 20042 in slot w1's block 20000-20099 is held by pid 78 in /foreign"
			if c.Status != Warn || c.Detail != want {
				t.Errorf("ports = %+v; want warn with %q", c, want)
			}
		})
	}
}
