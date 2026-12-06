package config

import (
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/l4ci/rota/internal/cfgdir"
	"github.com/l4ci/rota/internal/fsio"
)

// Unset and Reset read every project layer by one strict rule (#4683).
func TestUnsetAndResetRefuseACorruptLayer(t *testing.T) {
	for _, layer := range []Layer{LayerProject, LayerLocal} {
		for _, tc := range []struct {
			body string
			want error
		}{
			{`{"work":{"isolation":"worktree"},}`, fsio.ErrUnreadable},
			{"{\"a\":\"\xff\"}", fsio.ErrUnreadable},
			{`[1]`, layer.notObject()},
			{`null`, layer.notObject()},
		} {
			verbs := map[string]func(root string) error{
				"unset": func(root string) error { _, err := Unset(root, "work.isolation", layer); return err },
				"reset": func(root string) error { return Reset(root, cfgdir.OSEnv(), "work.isolation") },
			}
			for name, verb := range verbs {
				root := project(t, "", "")
				path := layer.path(root)
				if err := os.WriteFile(path, []byte(tc.body), 0o644); err != nil {
					t.Fatal(err)
				}
				err := verb(root)
				if !errors.Is(err, tc.want) || !strings.Contains(err.Error(), layer.path("")) {
					t.Errorf("%s on %s %s: err = %v, want %v naming the file", name, path, tc.body, err, tc.want)
				}
				if b, _ := os.ReadFile(path); string(b) != tc.body {
					t.Errorf("%s rewrote %s: %s", name, path, b)
				}
			}
		}
	}
}

func TestUnsetLeavesAMissingOrBlankLayer(t *testing.T) {
	for _, layer := range []Layer{LayerProject, LayerLocal} {
		root := project(t, "", "")
		path := layer.path(root)
		_ = os.Remove(path)
		if ok, err := Unset(root, "work.isolation", layer); ok || err != nil {
			t.Errorf("missing %s: %v, %v", path, ok, err)
		}
		if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s was created", path)
		}
		if err := os.WriteFile(path, []byte(" \n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if ok, err := Unset(root, "work.isolation", layer); ok || err != nil {
			t.Errorf("blank %s: %v, %v", path, ok, err)
		}
		if b, _ := os.ReadFile(path); string(b) != " \n" {
			t.Errorf("blank %s rewritten: %q", path, b)
		}
	}
}

// A file the strict guard passes is one Check accepts: invalid UTF-8 is refused
// as ErrUnreadable by CheckLayer and reads as Corrupt (#4908).
func TestCheckLayerAndCheckAgreeOnInvalidUTF8(t *testing.T) {
	root := project(t, "", "")
	if err := os.WriteFile(LayerProject.path(root), []byte("{\"a\":\"\xff\"}"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := CheckLayer(root, LayerProject); !errors.Is(err, fsio.ErrUnreadable) {
		t.Errorf("CheckLayer err = %v, want ErrUnreadable", err)
	}
	if status, _ := Check(cfgdir.OSEnv(), root); status != Corrupt {
		t.Errorf("Check status = %q, want %q", status, Corrupt)
	}
}
