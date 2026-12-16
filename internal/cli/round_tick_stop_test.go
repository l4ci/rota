package cli

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/l4ci/rota/internal/fsio"
	"github.com/l4ci/rota/internal/rotastate"
	"github.com/l4ci/rota/internal/round"
	"github.com/l4ci/rota/internal/roundtick"
)

// fakeStop is an in-memory round.AutopilotStop whose value can change after
// the world is built, as a wind-down does after tick entry.
type fakeStop struct {
	stopped bool
	reason  string
}

func (f *fakeStop) Load(string, int) (bool, string, error) { return f.stopped, f.reason, nil }
func (f *fakeStop) Set(_ string, _ int, s bool, r string) error {
	f.stopped, f.reason = s, r
	return nil
}
func (f *fakeStop) Clear(string) error { return nil }

// tickWorld.Stop reads the stop value through the env's stop port, afresh on
// every call: a stop set after tick entry is still seen.
func TestTickWorldStopReadsThroughPortAfterEntry(t *testing.T) {
	port := &fakeStop{}
	w := &tickWorld{renv: round.Env{Stop: port}, commonDir: "cd", round: 7}
	if s, _, err := w.Stop(); s || err != nil {
		t.Fatal("Stop() = true before any stop was set")
	}
	_ = port.Set("cd", 7, true, round.StopVerifyFailed)
	s, reason, err := w.Stop()
	if err != nil || !s || reason != round.StopVerifyFailed {
		t.Fatalf("Stop() = %v, %q after a stop set post-entry; want true, %q", s, reason, round.StopVerifyFailed)
	}
}

func TestTickWorldStopRefusesUnreadableState(t *testing.T) {
	cd := t.TempDir()
	path := rotastate.File(cd, roundtick.StateFile)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(`{"round":7,"stopped":true,`), 0o644); err != nil {
		t.Fatal(err)
	}
	w := &tickWorld{renv: round.Env{Stop: roundtick.StopPort{}}, commonDir: cd, round: 7}
	e := roundtick.NewEnv(w, roundtick.Config{})
	if _, err := roundtick.Run(context.Background(), e); !errors.Is(err, fsio.ErrUnreadable) {
		t.Fatalf("want unreadable state refusal, got %v", err)
	}
}
