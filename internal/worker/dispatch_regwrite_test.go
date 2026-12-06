package worker

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/l4ci/rota/internal/host"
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
