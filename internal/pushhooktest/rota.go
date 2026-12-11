// Package pushhooktest supplies the current binary to real-git hook fixtures.
package pushhooktest

import (
	"context"
	"fmt"
	"github.com/l4ci/rota/internal/proc"
	"github.com/l4ci/rota/internal/pushhook"
	"path/filepath"
)

// BuildRota supplies the current CLI to fixtures whose real git hooks invoke
// rota. Using an installed binary would test another revision's hook protocol.
func BuildRota(dir string) error {
	r, err := proc.Run(context.Background(), proc.Cmd{Name: "go", Args: []string{"build", "-tags", "rotatest", "-trimpath", "-o", filepath.Join(dir, "rota"), "github.com/l4ci/rota/cmd/rota"}})
	if err != nil || r.ExitCode != 0 {
		return fmt.Errorf("build fixture rota: %v (exit %d)\n%s%s", err, r.ExitCode, r.Stdout, r.Stderr)
	}
	// os.Executable is the test binary here, which cannot answer `hook pre-push`.
	bin := filepath.Join(dir, "rota")
	pushhook.Executable = func() (string, error) { return bin, nil }
	return nil
}
