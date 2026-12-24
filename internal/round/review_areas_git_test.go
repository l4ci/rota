package round

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/l4ci/rota/internal/gittest"
	"github.com/l4ci/rota/internal/roundcfg"
)

// The area fallback needs subsystem names only, so it must not walk history
// for each map entry's staleness (#5967).
func TestReviewAreasReadsMapNamesWithoutGit(t *testing.T) {
	root := newRepo(t, nil)
	sha := strings.TrimSpace(gittest.Run(t, root, "rev-parse", "HEAD"))
	for _, name := range []string{"zeta", "alpha"} {
		gittest.Write(t, root, ".rota/map/"+name+".md", "---\nlast_mapped_commit: "+sha+"\n---\n# "+name+"\n")
	}
	real, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	log := filepath.Join(bin, "calls")
	shim := "#!/bin/sh\necho \"$*\" >> '" + log + "'\nexec '" + real + "' \"$@\"\n"
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte(shim), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))

	got, err := reviewAreas(root, roundcfg.Settings{})
	if err != nil || !slices.Equal(got, []string{"alpha", "zeta"}) {
		t.Fatalf("areas = %v, %v", got, err)
	}
	if calls, _ := os.ReadFile(log); len(calls) > 0 {
		t.Errorf("reading area names ran git:\n%s", calls)
	}
}
