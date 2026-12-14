package host

import (
	"context"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/l4ci/rota/internal/pidlive"
)

// Only Parents is needed by Tree; other process facts use the host's fakes.
type unreadableProcessTable struct{ pidlive.Source }

func (unreadableProcessTable) Parents() (map[int]int, bool) { return nil, false }

func unreadableTree(pid int) []int { return pidlive.Tree(unreadableProcessTable{}, pid) }

func TestTmuxKillRejectsUnknownDescendants(t *testing.T) {
	closed := false
	f := &fake{handler: func(_ string, a []string) Result {
		switch a[0] {
		case "list-windows":
			if !closed {
				return Result{Stdout: "w1 4242\n"}
			}
		case "kill-window":
			closed = true
		}
		return Result{}
	}}
	d := deps(f, nil, &clock{})
	d.Tree = unreadableTree
	h := New(Tmux, d)
	err := h.Kill(bg, "w1", "rota:w1")
	if err == nil || !strings.Contains(err.Error(), "process table unreadable") || !strings.Contains(err.Error(), "descendants unknown") {
		t.Fatalf("kill must name the unknown-tree cause even when the root is gone: %v", err)
	}
	if closed {
		t.Fatal("closed the window before collecting complete process evidence")
	}
	h.(*tmux).d.Tree = func(pid int) []int { return []int{pid} }
	if err := h.Kill(bg, "w1", "rota:w1"); err != nil || !closed {
		t.Fatalf("cleanup did not recover after process-table access returned: closed=%v, error=%v", closed, err)
	}
}

func TestHerdrKillRejectsUnknownDescendants(t *testing.T) {
	f := &fake{handler: func(_ string, a []string) Result {
		switch a[0] + " " + a[1] {
		case "agent get":
			return Result{Stdout: agentJSON("idle")}
		case "pane process-info":
			return Result{Stdout: `{"result":{"process_info":{"shell_pid":9}}}`}
		case "tab get":
			return Result{ExitCode: 1, Stderr: herdrErr("tab_not_found")}
		}
		return Result{}
	}}
	d := deps(f, herdrEnv, &clock{})
	d.Tree = unreadableTree
	err := New(Herdr, d).Kill(bg, "w1", "w9:t7")
	assertUnknownTree(t, err)
	if f.count("herdr tab close")+f.count("herdr pane close")+f.count("herdr agent prompt") != 0 {
		t.Fatal("closed the session before collecting complete process evidence")
	}
}

func TestCoreKillRejectsUnknownDescendants(t *testing.T) {
	for _, state := range []string{"live", "finished", "absent"} {
		t.Run(state, func(t *testing.T) {
			h, f, c, tab := corePidFixture(t, 77)
			tab.set(42, true, 10)
			tab.set(77, true, 100)
			handle := coreSpawn(t, h)
			before := readProcs(t, c, handle)
			if state != "live" {
				tab.set(42, false, 10)
				f.state = "finished"
				f.missing = state == "absent"
			}
			c.d.Tree = unreadableTree
			assertUnknownTree(t, h.Kill(bg, "dana", handle))
			if f.kills != 0 {
				t.Fatal("closed the terminal before collecting complete process evidence")
			}
			if got := readProcs(t, c, handle); !reflect.DeepEqual(got, before) {
				t.Fatalf("failed refresh changed retained evidence: got %v, want %v", got, before)
			}
		})
	}
}

func TestCoreReadsTolerateUnknownDescendants(t *testing.T) {
	h, f, c, tab := corePidFixture(t, 77)
	tab.set(77, true, 100)
	handle := coreSpawn(t, h)
	before := readProcs(t, c, handle)
	c.d.Tree = unreadableTree
	ctx, cancel := context.WithTimeout(bg, time.Second)
	defer cancel()
	if got := h.Status(ctx, "dana", handle); got.State != StatusIdle {
		t.Fatalf("unreadable process table hid native status: %+v", got)
	}
	if got, err := h.ReadPane(ctx, "dana", handle, 0); err != nil || got.Text != "› \n" {
		t.Fatalf("unreadable process table blocked terminal read: %+v, %v", got, err)
	}
	w, err := h.Capabilities().Watcher.Watch(ctx, []WatchTarget{{Slot: "dana", Handle: handle}})
	if err != nil {
		t.Fatalf("unreadable process table blocked watch snapshot: %v", err)
	}
	defer w.Close()
	if slot, err := w.Next(ctx); err != nil || slot != "dana" {
		t.Fatalf("watch snapshot did not wake the slot: %q, %v", slot, err)
	}
	if got := readProcs(t, c, handle); !reflect.DeepEqual(got, before) {
		t.Fatalf("unknown observation changed retained evidence: %v, want %v", got, before)
	}
	assertUnknownTree(t, h.Kill(ctx, "dana", handle))
	if f.kills != 0 {
		t.Fatal("status or watch observations allowed an unproved kill")
	}
}

func TestOrcaKillRejectsUnknownDescendants(t *testing.T) {
	for _, rootExited := range []bool{false, true} {
		t.Run(map[bool]string{false: "live-root", true: "retained-child"}[rootExited], func(t *testing.T) {
			f := newOrcaFake(t)
			f.alive[456] = true
			d := f.deps()
			h := New(Orca, d)
			handle, err := h.Spawn(bg, SpawnOpts{Slot: "ben", Session: "r", Cwd: f.cwd, Launch: "codex", BootTimeout: 4})
			if err != nil {
				t.Fatal(err)
			}
			o := h.(*orca)
			meta, err := o.decodeOrca(handle)
			if err != nil {
				t.Fatal(err)
			}
			before, err := os.ReadFile(meta.PIDFile + ".tree")
			if err != nil {
				t.Fatal(err)
			}
			f.alive[123] = !rootExited
			o.d.Tree = unreadableTree
			assertUnknownTree(t, h.Kill(bg, "ben", handle))
			if f.closed {
				t.Fatal("closed the terminal before collecting complete process evidence")
			}
			after, err := os.ReadFile(meta.PIDFile + ".tree")
			if err != nil || string(after) != string(before) {
				t.Fatalf("failed refresh changed retained process evidence: %q, %v", after, err)
			}
		})
	}
}

func TestOrcaBootRejectsUnknownDescendants(t *testing.T) {
	f := newOrcaFake(t)
	d := f.deps()
	d.Tree = unreadableTree
	h := New(Orca, d)
	handle, err := h.Spawn(bg, SpawnOpts{Slot: "ben", Session: "r", Cwd: f.cwd, Launch: "codex", BootTimeout: 4})
	assertUnknownTree(t, err)
	if handle == "" {
		t.Fatal("lost the handle needed for cleanup after a failed boot observation")
	}
}

func assertUnknownTree(t *testing.T, err error) {
	t.Helper()
	if err == nil || !strings.Contains(err.Error(), "process table unreadable") || !strings.Contains(err.Error(), "descendants unknown") {
		t.Fatalf("must report unknown descendants and their cause: %v", err)
	}
}
