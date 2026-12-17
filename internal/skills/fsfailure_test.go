package skills

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
	"testing/fstest"
)

// denyDir is an fs.FS whose ReadDir of one directory fails with err.
type denyDir struct {
	fstest.MapFS
	dir string
	err error
}

func (d denyDir) ReadDir(name string) ([]fs.DirEntry, error) {
	if name == d.dir {
		return nil, &fs.PathError{Op: "open", Path: name, Err: d.err}
	}
	return d.MapFS.ReadDir(name)
}

func TestLoadAgentsDirReadFailure(t *testing.T) {
	base := fakeFS(map[string]string{"rota-a/agents/openai.yaml": "policy: 1\n"})
	_, err := Load(denyDir{base, "rota-a/agents", fs.ErrPermission})
	if !errors.Is(err, fs.ErrPermission) {
		t.Fatalf("want permission error, got %v", err)
	}
	var pe *fs.PathError
	if !errors.As(err, &pe) || pe.Path != "rota-a/agents" {
		t.Errorf("error lost the path: %v", err)
	}
}

func TestLoadAgentsDirAbsentOrPresent(t *testing.T) {
	s := loadFake(t, nil)
	if slicesContain(s.Paths(), "rota-a/agents/openai.yaml") {
		t.Fatal("policy appeared without a file")
	}
	s = loadFake(t, map[string]string{"rota-a/agents/openai.yaml": "policy: 1\n"})
	if !slicesContain(s.Paths(), "rota-a/agents/openai.yaml") {
		t.Errorf("policy missing from inventory: %v", s.Paths())
	}
}

func slicesContain(l []string, s string) bool {
	for _, x := range l {
		if x == s {
			return true
		}
	}
	return false
}

func TestInaccessibleInstallIsNotAbsent(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("permissions do not bind root")
	}
	s := loadFake(t, nil)
	r := oneRoot(t)[0]
	if _, err := s.Install([]Root{r}, Options{Mode: ModeFull}); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(r.Path, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(r.Path, 0o755) })
	if _, err := s.Update([]Root{r}, Options{}); !errors.Is(err, fs.ErrPermission) {
		t.Errorf("update: want permission error, got %v", err)
	}
	if _, err := Uninstall([]Root{r}, Options{}); !errors.Is(err, fs.ErrPermission) {
		t.Errorf("uninstall: want permission error, got %v", err)
	}
	if err := os.Chmod(r.Path, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, found, err := ReadManifest(r.Path); err != nil || !found {
		t.Errorf("installation lost: %v %v", found, err)
	}
	if _, err := os.Stat(filepath.Join(r.Path, "rota-a", "SKILL.md")); err != nil {
		t.Errorf("files lost: %v", err)
	}
}
