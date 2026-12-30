package worker

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/l4ci/rota/internal/harness"
	"github.com/l4ci/rota/internal/host"
	"github.com/l4ci/rota/internal/tracker"
)

// breakRegistry makes every later registry write fail: a write stages a temp
// file, which a read-only .rota refuses.
func breakRegistry(t *testing.T, dir string) {
	t.Helper()
	d := filepath.Join(dir, ".rota")
	if err := os.Chmod(d, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(d, 0o755) })
	if f, err := os.CreateTemp(d, "probe"); err == nil {
		f.Close()
		os.Remove(f.Name())
		t.Skip("directory permissions do not stop writes here")
	}
}

// breakingHost fails the registry right after the named host call returns, so
// the dispatch's next registry write is the one under test.
type breakingHost struct {
	*groupHost
	t     *testing.T
	dir   string
	after string // "kill", "spawn" or "send"
}

func (b *breakingHost) Capabilities() host.Capabilities { return host.CapabilitiesOf(b) }
func (b *breakingHost) trip(call string) {
	if b.after == call {
		breakRegistry(b.t, b.dir)
	}
}
func (b *breakingHost) Kill(ctx context.Context, slot, handle string) error {
	err := b.groupHost.Kill(ctx, slot, handle)
	b.trip("kill")
	return err
}
func (b *breakingHost) Spawn(ctx context.Context, o host.SpawnOpts) (string, error) {
	h, err := b.groupHost.Spawn(ctx, o)
	b.trip("spawn")
	return h, err
}
func (b *breakingHost) Send(ctx context.Context, slot, handle, file string) error {
	err := b.groupHost.Send(ctx, slot, handle, file)
	b.trip("send")
	return err
}

func dispatchBroken(t *testing.T, after string, fake *fakeHost, handles map[string]string) (DispatchResult, string) {
	t.Helper()
	dir := groupProject(t, "", handles)
	h := &breakingHost{groupHost: &groupHost{fakeHost: fake}, t: t, dir: dir, after: after}
	res, _ := envWith(h).Dispatch(bg, dir, DispatchOpts{Slot: "w1", BodyFile: writeBrief(t, "task\n"), Task: "T1"})
	return res, dir
}

func hasWarning(ws []string, parts ...string) bool {
	for _, w := range ws {
		ok := true
		for _, p := range parts {
			ok = ok && strings.Contains(w, p)
		}
		if ok {
			return true
		}
	}
	return false
}

// AC-1: the handle of a session left open by a failed spawn is not stored.
func TestDispatchWarnsWhenTheOpenSessionHandleCannotBeRecorded(t *testing.T) {
	fake := tmuxFake()
	fake.spawnErr, fake.spawnTab = os.ErrDeadlineExceeded, "w9:t7"
	res, _ := dispatchBroken(t, "spawn", fake, nil)
	if !hasWarning(res.Warnings, "w9:t7", "recording") {
		t.Errorf("warnings = %q, want one naming the leaked session w9:t7", res.Warnings)
	}
}

// AC-2: the unsent flag after a stalled send.
func TestDispatchWarnsWhenTheUnsentFlagCannotBeRecorded(t *testing.T) {
	fake := tmuxFake()
	fake.sendErr = host.ErrNotSubmitted
	res, _ := dispatchBroken(t, "send", fake, nil)
	if !hasWarning(res.Warnings, "unsent flag") {
		t.Errorf("warnings = %q, want one about the unsent flag", res.Warnings)
	}
}

// The workspace id of a linked spawn.
func TestDispatchWarnsWhenTheWorkspaceIDCannotBeRecorded(t *testing.T) {
	res, _ := dispatchBroken(t, "spawn", tmuxFake(), nil)
	if !hasWarning(res.Warnings, "workspace") {
		t.Errorf("warnings = %q, want one about the workspace id", res.Warnings)
	}
}

// The handle drop after the old session is killed.
func TestDispatchWarnsWhenTheOldHandleCannotBeCleared(t *testing.T) {
	res, _ := dispatchBroken(t, "kill", tmuxFake(), map[string]string{"w1": "w4:t2"})
	if !hasWarning(res.Warnings, "handle") {
		t.Errorf("warnings = %q, want one about clearing the handle", res.Warnings)
	}
}

// The workspace id forgotten after its workspace closed.
func TestDispatchReportsWhenTheClosedWorkspaceCannotBeForgotten(t *testing.T) {
	dir := groupProject(t, "", map[string]string{"w1": "w9N:t2"})
	UpdateSlot(dir, "w1", func(s *Slot) { s.SetWorkspaceID("w9N") })
	h := &breakingHost{groupHost: &groupHost{fakeHost: tmuxFake()}, t: t, dir: dir, after: "kill"}
	var errs strings.Builder
	e := envWith(h)
	e.Stderr = &errs
	e.Dispatch(bg, dir, DispatchOpts{Slot: "w1", BodyFile: writeBrief(t, "task\n"), Task: "T1"})
	if !strings.Contains(errs.String(), "forgetting the closed workspace failed") {
		t.Errorf("stderr = %q, want the failed write named", errs.String())
	}
}

// duringPRView runs a hook while a relay waits for the forge.
type duringPRView struct {
	Forge
	hook func()
}

func (f duringPRView) PRView(ctx context.Context, n int) (tracker.PRInfo, error) {
	f.hook()
	return f.Forge.PRView(ctx, n)
}

// The usage-limit watch sends its resume prompt beside the orchestrator. Its
// number and a relay's must differ, or the pane reads one's echo as the other's.
func TestDispatchRelayNumberDiffersFromAConcurrentResume(t *testing.T) {
	w := newWorld(t, "")
	h := tmuxFake()
	e := w.env(false)
	e.NewHost = envWith(h).NewHost
	if err := Update(w.dir, func(d *Doc) {
		s := d.Slot("w1")
		s.SetTask("6")
		s.SetBranch("next/6-task")
		s.SetHandle("rota:w1")
		s.Raw().Set("worktree", w.worker)
		d.QueuePR(QueuedPR{Issue: "5", PR: ghURL, From: "w1", Branch: "w1", Base: "main"})
	}); err != nil {
		t.Fatal(err)
	}
	number := func() string {
		first, _, _ := strings.Cut(h.sent, "\n")
		return harness.RelaySequence(first)
	}
	resume := ""
	forge := e.Forge
	e.Forge = func(provider, dir string, set tracker.Settings) (Forge, error) {
		f, err := forge(provider, dir, set)
		return duringPRView{f, func() {
			if err := e.SendResume(bg, w.dir, h, "w1", "rota:w1", "continue"); err != nil {
				t.Error(err)
			}
			resume = number()
		}}, err
	}
	if _, err := e.Dispatch(bg, w.dir, DispatchOpts{Slot: "w1", BodyFile: writeBrief(t, "use the cache\n"), Relay: true, PR: "7"}); err != nil {
		t.Fatal(err)
	}
	if relay := number(); resume != "1" || relay != "2" {
		t.Errorf("resume number %q, relay number %q, want 1 and 2", resume, relay)
	}
	if s := LoadRegistryTolerant(w.dir).Slot("w1"); s.RelayPending() != 2 || s.RelaySeq() != 2 {
		t.Errorf("pending relay = %d, last number = %d, want 2 and 2", s.RelayPending(), s.RelaySeq())
	}
}
