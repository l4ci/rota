package backlog

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/l4ci/rota/internal/backlog/trackertest"
	ms "github.com/l4ci/rota/internal/milestone"
	"github.com/l4ci/rota/internal/tracker"
)

// File mode and issue mode accept and refuse the same milestone id lines.
func TestMilestonePutReadsTheIDAlikeInBothModes(t *testing.T) {
	for _, c := range []struct {
		name, text string
		ok         bool
	}{
		{"plain", "---\nid: M03\n---\n\nbody\n", true},
		{"trailing comment", "---\nid: M03  # renamed\n---\n\nbody\n", true},
		{"CRLF", "---\r\nid: M03\r\n---\r\n\r\nbody\r\n", true},
		{"first id wins", "---\nid: M03\nid: M04\n---\n\nbody\n", true},
		{"later id ignored", "---\nid: M04\nid: M03\n---\n\nbody\n", false},
		{"other id", "---\nid: M04\n---\n\nbody\n", false},
		{"quoted", "---\nid: \"M03\"\n---\n\nbody\n", false},
		{"no id", "---\ntitle: x\n---\n\nbody\n", false},
		{"no frontmatter", "id: M03\n", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			root := t.TempDir()
			dir := filepath.Join(root, ".rota", "milestones")
			if err := os.MkdirAll(dir, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, "M03.md"), []byte("---\nid: M03\n---\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			_, fileErr := ms.Put(root, "M03", c.text)
			b := msIssues(&trackertest.MS{Fake: &trackertest.Fake{Issues: []tracker.Issue{
				{Key: tracker.NumKey(3), Title: "M03 — x", Labels: []string{"milestone-tracker"}, State: "open"},
			}}})
			_, issueErr := b.MilestonePut("M03", c.text)
			if (fileErr == nil) != c.ok {
				t.Errorf("file mode: %v, want accepted = %v", fileErr, c.ok)
			}
			if (issueErr == nil) != c.ok {
				t.Errorf("issue mode: %v, want accepted = %v", issueErr, c.ok)
			}
		})
	}
}
