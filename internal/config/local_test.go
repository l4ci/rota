package config

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/l4ci/rota/internal/fsio"
	"github.com/l4ci/rota/internal/jsonx"
)

func localRoot(t *testing.T, local string) string {
	t.Helper()
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, ".rota"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, ".rota", "config.json"), []byte(`{"issues":{"source":"github"}}`+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if local != "" {
		if err := os.WriteFile(filepath.Join(root, ".rota", "config.local.json"), []byte(local), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

// #1774: the support path's answers merge into config.local.json; keys
// already there survive and config.json is never written.
func TestSaveLocalMerges(t *testing.T) {
	root := localRoot(t, `{"round":{"role":"main","workerKind":"claude"},"keep":1}`+"\n")
	before, _ := os.ReadFile(filepath.Join(root, ".rota", "config.json"))
	if err := SaveLocal(root, map[string]string{"round.role": "support", "round.dispatch": "tmux", "autonomy.level": "off"}); err != nil {
		t.Fatal(err)
	}
	local := fsio.LoadJSON(filepath.Join(root, ".rota", "config.local.json"), nil)
	for k, want := range map[string]any{"round.role": "support", "round.dispatch": "tmux", "round.workerKind": "claude", "autonomy.level": "off"} {
		if got, _ := Lookup(local, k); got != want {
			t.Errorf("%s = %v, want %v", k, got, want)
		}
	}
	if got, _ := local.(*jsonx.Object).Get("keep"); got == nil {
		t.Error("an unrelated local key was dropped")
	}
	if after, _ := os.ReadFile(filepath.Join(root, ".rota", "config.json")); string(after) != string(before) {
		t.Errorf("config.json changed:\n%s", after)
	}
}

func TestSaveLocalCreatesFile(t *testing.T) {
	root := localRoot(t, "")
	if err := SaveLocal(root, map[string]string{"round.role": "support"}); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(root, ".rota", "config.local.json"))
	if err != nil || !strings.Contains(string(raw), `"role": "support"`) {
		t.Errorf("config.local.json = %s (%v)", raw, err)
	}
}

func TestSaveLocalRefusesBeforeWriting(t *testing.T) {
	root := localRoot(t, "")
	err := SaveLocal(root, map[string]string{"round.role": "support", "autonomy.level": "sideways"})
	if !errors.Is(err, ErrBadValue) {
		t.Errorf("bad value: err = %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, ".rota", "config.local.json")); err == nil {
		t.Error("a rejected answer wrote config.local.json")
	}
	broken := localRoot(t, "{not json")
	if err := SaveLocal(broken, map[string]string{"round.role": "support"}); err == nil {
		t.Error("an unparseable config.local.json was overwritten")
	}
	if raw, _ := os.ReadFile(filepath.Join(broken, ".rota", "config.local.json")); string(raw) != "{not json" {
		t.Errorf("config.local.json = %s", raw)
	}
}

// #5213: a write queued behind the lock must judge the bytes it finds after
// taking it, not the blank document it saw before waiting.
func TestQueuedWriteRefusesBytesCorruptedWhileWaiting(t *testing.T) {
	for _, blank := range []string{"{}", " \n\t "} {
		for name, write := range map[string]func(root string) error{
			"SaveLocal": func(root string) error { return SaveLocal(root, map[string]string{"round.dispatch": "tmux"}) },
			"SetIn": func(root string) error {
				_, err := SetIn(root, "round.dispatch", "tmux", LayerLocal)
				return err
			},
		} {
			t.Run(name+fmt.Sprintf("/%q", blank), func(t *testing.T) {
				root := localRoot(t, blank)
				path := filepath.Join(root, ".rota", "config.local.json")
				held, release := make(chan struct{}), make(chan struct{})
				go fsio.Locked(path, 5*time.Second, func() error { close(held); <-release; return nil })
				<-held
				errc := make(chan error, 1)
				go func() { errc <- write(root) }()
				time.Sleep(300 * time.Millisecond)
				const corrupt = "{unfinished editor content"
				if err := os.WriteFile(path, []byte(corrupt), 0o644); err != nil {
					t.Fatal(err)
				}
				close(release)
				if err := <-errc; !errors.Is(err, fsio.ErrUnreadable) {
					t.Fatalf("err = %v, want fsio.ErrUnreadable", err)
				}
				if got, _ := os.ReadFile(path); string(got) != corrupt {
					t.Fatalf("corrupt bytes rewritten: %q", got)
				}
			})
		}
	}
}

// #5213: every supported command child that a setter wrote reads back through
// the one-key layer display; an absent supported child is empty/default and an
// unknown harness child stays unknown.
func TestLayerShowReadsSupportedCommandChildren(t *testing.T) {
	for _, kind := range AccountKinds {
		key := CommandsKey + "." + kind
		t.Run(kind, func(t *testing.T) {
			root := localRoot(t, "")
			dir := t.TempDir()
			es, err := ShowLocal(root, key, true)
			if err != nil || len(es) != 1 || es[0].Value != "" || es[0].Source != "default" {
				t.Fatalf("absent local = %+v, %v", es, err)
			}
			if _, err := SetIn(root, key, kind+" exec --foo", LayerLocal); err != nil {
				t.Fatal(err)
			}
			es, err = ShowLocal(root, key, true)
			if err != nil || len(es) != 1 || es[0].Value != kind+" exec --foo" || es[0].Source != "local" {
				t.Fatalf("local = %+v, %v", es, err)
			}
			es, err = ShowGlobal(dir, key, true)
			if err != nil || len(es) != 1 || es[0].Value != "" || es[0].Source != "default" {
				t.Fatalf("absent global = %+v, %v", es, err)
			}
			if _, err := SetGlobal(dir, key, kind+" exec --bar"); err != nil {
				t.Fatal(err)
			}
			es, err = ShowGlobal(dir, key, true)
			if err != nil || len(es) != 1 || es[0].Value != kind+" exec --bar" || es[0].Source != "global" {
				t.Fatalf("global = %+v, %v", es, err)
			}
		})
	}
	root := localRoot(t, "")
	if _, err := ShowLocal(root, CommandsKey+".nonesuch", true); !errors.Is(err, ErrUnknownKey) {
		t.Fatalf("local unknown child err = %v", err)
	}
	if _, err := ShowGlobal(t.TempDir(), CommandsKey+".nonesuch", true); !errors.Is(err, ErrUnknownKey) {
		t.Fatalf("global unknown child err = %v", err)
	}
}
