package knowledge

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/l4ci/rota/internal/fsio"
)

// An AGENTS.md link the kernel cannot open (a component after a file) reads
// as absent, so InstructionsInit must refuse it rather than resolve it to an
// existing file and overwrite it (#4438).
// rota:tree-scan
func TestInstructionsInitRefusesLinkThroughAFile(t *testing.T) {
	for _, dest := range []string{"file.txt/../inner.md", "inner.md/", "inner.md/."} {
		t.Run(dest, func(t *testing.T) {
			s := Store{Root: t.TempDir()}
			for name, body := range map[string]string{"file.txt": "f\n", "inner.md": "mine\n"} {
				if err := os.WriteFile(filepath.Join(s.Root, name), []byte(body), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.Symlink(dest, filepath.Join(s.Root, "AGENTS.md")); err != nil {
				t.Fatal(err)
			}
			if _, err := s.InstructionsInit(); !errors.Is(err, fsio.ErrLinkRefused) {
				t.Errorf("err = %v, want fsio.ErrLinkRefused", err)
			}
			if raw, _ := os.ReadFile(filepath.Join(s.Root, "inner.md")); string(raw) != "mine\n" {
				t.Errorf("inner.md overwritten: %q", raw)
			}
		})
	}
}
