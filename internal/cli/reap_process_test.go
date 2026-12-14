package cli

import (
	"context"
	"fmt"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"syscall"
	"testing"

	"github.com/l4ci/rota/internal/pidlive"
	"github.com/l4ci/rota/internal/reap"
)

// reapProcs is a recorded process table: pid -> ppid, start, comm.
type reapProcs map[int]struct {
	ppid  int
	start uint64
	comm  string
}

func (p reapProcs) State(pid int) (string, bool) { _, ok := p[pid]; return "S", ok }
func (p reapProcs) Stat(pid int) (int, uint64, bool) {
	e, ok := p[pid]
	return e.ppid, e.start, ok
}
func (p reapProcs) Comm(pid int) string { return p[pid].comm }
func (reapProcs) Cwd(int) string        { return "" }
func (p reapProcs) Parents() (map[int]int, bool) {
	m := map[int]int{}
	for pid, e := range p {
		m[pid] = e.ppid
	}
	return m, true
}
func (reapProcs) Listeners(context.Context) ([]pidlive.Listener, bool) { return nil, false }

// `rota reap --kind process` lists an orphan left in a slot worktree with its
// pid and start time, and --apply ends it through Deps.EndProcess (#5462).
func TestReapProcessKindListsAndEndsAnOrphan(t *testing.T) {
	root, deps := reapProject(t, nil, true)
	real, err := filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatal(err)
	}
	procs := reapProcs{
		1:   {0, 1, "systemd"},
		10:  {1, 2, "zsh"},
		900: {10, 3, "rota"},
		501: {1, 5010, "node"},
	}
	deps.Procs = procs
	deps.PID = func() int { return 900 }
	deps.ProcessUses = func() ([]reap.ProcUse, error) {
		return []reap.ProcUse{
			{PID: 900, PPID: 10, Start: 3, Comm: "rota", Paths: []string{real}},
			{PID: 501, PPID: 1, Start: 5010, Comm: "node", Paths: []string{filepath.Join(real, ".worktrees", "old", "web")}},
		}, nil
	}
	var sent []string
	deps.EndProcess = func(pid int, start uint64, sig syscall.Signal) error {
		if _, ok := procs[pid]; !ok || procs[pid].start != start {
			return syscall.ESRCH
		}
		if sig != 0 {
			sent = append(sent, fmt.Sprintf("%d %d %s", pid, start, sig))
			delete(procs, pid)
		}
		return nil
	}
	code, out, errOut := rotaInWith(t, deps, root, "--json", "reap", "--kind", "process")
	d := data(t, out)
	if code != 0 || !reflect.DeepEqual(candIDs(d), []string{"process:501"}) {
		t.Fatalf("preview = %d %v %s", code, d, errOut)
	}
	row := d["candidates"].([]any)[0].(map[string]any)
	if row["pid"] != float64(501) || row["start"] != float64(5010) || row["name"] != "node" || row["kind"] != "process" {
		t.Errorf("row = %v", row)
	}
	if len(sent) != 0 {
		t.Fatalf("preview signalled %v", sent)
	}
	// AC-9: default discovery still lists processes during --apply, but
	// ending them requires naming process explicitly in --kind.
	for _, json := range []bool{true, false} {
		args := []string{"reap", "--apply"}
		if json {
			args = append([]string{"--json"}, args...)
		}
		code, out, errOut = rotaInWith(t, deps, root, args...)
		if code != 0 || !strings.Contains(out+errOut, "process:501") {
			t.Fatalf("bare apply = %d %s %s", code, out, errOut)
		}
		if len(sent) != 0 || procs[501].start != 5010 {
			t.Fatalf("bare apply ended the process: sent %v; procs %v", sent, procs)
		}
		if !strings.Contains(out+errOut, "rota reap --apply --kind process") {
			t.Errorf("bare apply omitted the explicit-process hint: %s %s", out, errOut)
		}
		if json {
			d := data(t, out)
			// Other kinds still apply: the fixture's merged branch goes,
			// while its process candidate stays running.
			reaped := d["reaped"].([]any)
			if slices.Contains(reaped, any("process:501")) || !slices.Contains(reaped, any("branch:kit/9-gone")) || len(d["failed"].([]any)) != 0 || d["changed"] != true {
				t.Errorf("bare apply = %v", d)
			}
		}
	}
	code, out, errOut = rotaInWith(t, deps, root, "--json", "reap", "--kind", "process", "--apply")
	if d := data(t, out); code != 0 || !reflect.DeepEqual(d["reaped"], []any{"process:501"}) {
		t.Fatalf("apply = %d %v %s", code, d, errOut)
	}
	if want := []string{"501 5010 terminated"}; !reflect.DeepEqual(sent, want) {
		t.Errorf("sent %v, want %v", sent, want)
	}
}

// AC-4: with the host unreadable no agent can be matched by cwd, so the kind
// lists nothing and says so; nothing is signalled.
func TestReapProcessKindSkipsWhenHostDown(t *testing.T) {
	root, deps := reapProject(t, nil, false)
	real, err := filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatal(err)
	}
	deps.Procs = reapProcs{1: {0, 1, "systemd"}, 501: {1, 5010, "node"}}
	deps.PID = func() int { return 1 }
	deps.ProcessUses = func() ([]reap.ProcUse, error) {
		return []reap.ProcUse{{PID: 501, PPID: 1, Start: 5010, Comm: "node", Paths: []string{filepath.Join(real, ".worktrees", "old")}}}, nil
	}
	deps.EndProcess = func(pid int, start uint64, sig syscall.Signal) error {
		if sig != 0 {
			t.Errorf("signalled %d with %s", pid, sig)
		}
		return nil
	}
	code, out, errOut := rotaInWith(t, deps, root, "--json", "reap", "--kind", "process", "--apply")
	if d := data(t, out); code != 0 || len(d["candidates"].([]any)) != 0 {
		t.Fatalf("host down = %d %v", code, d)
	}
	if !strings.Contains(out+errOut, "process candidates skipped") {
		t.Errorf("no skip warning: %s %s", out, errOut)
	}
}
