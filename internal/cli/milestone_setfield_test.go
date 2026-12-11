package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestMilestoneArchiveKeepsOtherMilestones(t *testing.T) {
	dir, _ := branchRepo(t)
	for _, title := range []string{"Second", "Third"} {
		if code, out, errOut := rotaIn(t, dir, "milestone", "add", "--title", title, "--summary", "S"); code != 0 {
			t.Fatalf("add milestone: %d %s %s", code, out, errOut)
		}
	}
	content := "# TODO\n\n## Bugs\n" +
		"- **[B01] [P2] Three milestones.** x Milestone: M01, M02, M03\n" +
		"- **[B02] [P2] Two milestones.** x Milestone: M01, M02\n" +
		"- **[B03] [P2] One milestone.** x Milestone: M01\n" +
		"- **[B04] [P2] Unrelated.** x Milestone: M02, M03\n\n## Completed\n"
	if err := os.WriteFile(filepath.Join(dir, ".rota/BACKLOG.md"), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	if code, out, errOut := rotaIn(t, dir, "milestone", "status", "M01", "--to", "archived"); code != 0 {
		t.Fatalf("archive: %d %s %s", code, out, errOut)
	}
	if got := milestoneStatusOf(t, dir, "M01"); got != "archived" {
		t.Fatalf("status=%q, want archived", got)
	}
	for _, tc := range []struct{ id, want string }{
		{"B01", "M02, M03"},
		{"B02", "M02"},
		{"B03", ""},
		{"B04", "M02, M03"},
	} {
		code, out, errOut := rotaIn(t, dir, "item", "field", "get", tc.id, "--name", "milestone")
		if code != 0 || strings.TrimSpace(out) != tc.want {
			t.Errorf("%s: exit=%d value=%q stderr=%s, want %q", tc.id, code, out, errOut, tc.want)
		}
	}
}
