package roundtick

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/l4ci/rota/internal/fsio"
)

// An unwritable common dir surfaces from the StopPort instead of vanishing.
func TestStopPortReportsUnwritableCommonDir(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores directory modes")
	}
	cd := t.TempDir()
	if err := os.Chmod(cd, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(cd, 0o700) })
	if err := (StopPort{}).Set(cd, 1, true, StopVerifyFailed); err == nil {
		t.Fatal("want the write failure, got nil")
	}
}

func loadState(t *testing.T, commonDir string, round int) State {
	t.Helper()
	s, err := LoadState(commonDir, round)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// A failed read must reach every caller without allowing a state rewrite.
func TestStopPortRefusesUnreadableState(t *testing.T) {
	for _, kind := range []string{"truncated", "directory"} {
		t.Run(kind, func(t *testing.T) {
			cd := t.TempDir()
			path := statePath(cd)
			if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
				t.Fatal(err)
			}
			const truncated = `{"round":7,"stopped":true,`
			if kind == "directory" {
				if err := os.Mkdir(path, 0o755); err != nil {
					t.Fatal(err)
				}
			} else if err := os.WriteFile(path, []byte(truncated), 0o644); err != nil {
				t.Fatal(err)
			}
			port := StopPort{}
			_, _, err := port.Load(cd, 7)
			if err == nil {
				t.Fatal("unreadable stop state must return an error")
			}
			if kind == "truncated" && !errors.Is(err, fsio.ErrUnreadable) {
				t.Fatalf("lost unreadable error: %v", err)
			}
			if err := port.Set(cd, 7, false, ""); err == nil {
				t.Fatal("resume must refuse unreadable state")
			}
			if err := SaveState(cd, 7, Result{}); err == nil {
				t.Fatal("save must refuse unreadable state")
			}
			if kind == "truncated" {
				got, err := os.ReadFile(path)
				if err != nil || string(got) != truncated {
					t.Fatalf("state overwritten: %q, %v", got, err)
				}
			} else if info, err := os.Stat(path); err != nil || !info.IsDir() {
				t.Fatalf("state path replaced: %v, %v", info, err)
			}
		})
	}
}

func TestStateReadersStartCleanForMissingOrForeignRound(t *testing.T) {
	for _, foreign := range []bool{false, true} {
		t.Run(map[bool]string{false: "missing", true: "foreign"}[foreign], func(t *testing.T) {
			p, w, cd := passFixture(t, true)
			if foreign {
				if err := SetStop(cd, 6, true, StopVerifyFailed); err != nil {
					t.Fatal(err)
				}
				if err := SaveState(cd, 6, Result{Held: map[string]string{"ben": "held"}, Reported: map[string]bool{"old": true}, FailedHeads: map[string]FailedHead{"ben": {}}}); err != nil {
					t.Fatal(err)
				}
			}
			stopped, reason, err := (StopPort{}).Load(cd, 7)
			if err != nil || stopped || reason != "" {
				t.Fatalf("stop: %v, %q, %v", stopped, reason, err)
			}
			var got State
			p.World = func(st State, observe bool) World { got = st; return w }
			if _, err := RunPass(context.Background(), p); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got, State{Round: 7}) {
				t.Fatalf("world must start clean, got %+v", got)
			}
		})
	}
}
