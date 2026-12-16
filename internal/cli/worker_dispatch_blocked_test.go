package cli

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/l4ci/rota/internal/worker"
)

func recoveryDispatchFixture(t *testing.T, cfg string) (*scopeFx, string) {
	t.Helper()
	f := newScopeFx(t, "warn", cfg)
	if found, err := worker.UpdateSlot(f.root, "dana", func(s *worker.Slot) {
		s.Bind(worker.Binding{Task: "2", ClaimID: "dana@1", Kind: "claude"})
	}); err != nil || !found {
		t.Fatalf("bind slot: found=%v err=%v", found, err)
	}
	notes := filepath.Join(t.TempDir(), "notes.md")
	write(t, notes, "recovery notes")
	return f, notes
}

func TestWorkerDispatchRecoveryBlockedEnvelope(t *testing.T) {
	f, notes := recoveryDispatchFixture(t, `,"commands":{"claude":"claude"}`)
	f.issues["2"] = strings.Replace(f.issues["2"], `"labels":[]`, `"labels":[{"name":"model:custom"}]`, 1)
	code, out, errOut := rotaInWith(t, f.deps, f.root, "--json", "worker", "dispatch", "dana", "--task", "2", "--body-file", notes)
	if code != ExitRefused || !strings.Contains(out, "model:custom cannot apply") {
		t.Fatalf("want recovery model refusal: %d %s %s", code, out, errOut)
	}
	d := data(t, out)
	if d["blockedBy"] != "model label" || d["changed"] != false {
		t.Fatalf("recovery refusal must carry blockedBy and changed: %s", out)
	}
}

func TestWorkerDispatchRecoveryConfigUsage(t *testing.T) {
	f, notes := recoveryDispatchFixture(t, `,"scope":"nonsense"`)
	code, out, errOut := rotaInWith(t, f.deps, f.root, "--json", "worker", "dispatch", "dana", "--task", "2", "--body-file", notes)
	if code != ExitUsage || !strings.Contains(out, "round.scope") {
		t.Fatalf("want recovery config usage error: %d %s %s", code, out, errOut)
	}
}
