package backlog_test

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/l4ci/rota/internal/backlog"
)

// A file-mode capture writes Subsystem, Captured and Since after Repos; the
// scan must stop the repo list at each of them.
func TestScanImportedReposFollowedByCaptureFields(t *testing.T) {
	root := t.TempDir()
	p := filepath.Join(root, ".rota", "BACKLOG.md")
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	text := "# T\n\n## Bugs\n" +
		"- **[B01] [P1] Fix login.** GH: #12 Repos: api Since: 3f2a1b9\n" +
		"- **[B02] [P1] Multi.** GH: #13 Repos: web, api Subsystem: auth Captured: 2026-01-01 Since: 3f2a1b9\n" +
		"- **[B03] [P1] None.** GH: #14 Since: 3f2a1b9\n"
	if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
	want := []backlog.Imported{
		{Provider: "github", Repo: "api", Issue: 12, ItemID: "B01", Status: "open"},
		{Provider: "github", Repo: "web", Issue: 13, ItemID: "B02", Status: "open"},
		{Provider: "github", Repo: "api", Issue: 13, ItemID: "B02", Status: "open"},
		{Provider: "github", Repo: "", Issue: 14, ItemID: "B03", Status: "open"},
	}
	if got := backlog.ScanImported(root, ""); !reflect.DeepEqual(got, want) {
		t.Errorf("entries\n%+v\nwant\n%+v", got, want)
	}
	if got := backlog.ScanImported(root, "api"); len(got) != 2 || got[0].Issue != 12 || got[1].Issue != 13 {
		t.Errorf("for-repo api: %+v", got)
	}
}
