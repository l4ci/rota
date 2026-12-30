package initproj

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/l4ci/rota/internal/rotatree"
)

// The one seam: both init paths merge wanted lines into a .gitignore on disk,
// so both must agree on CRLF input and on `.worktrees` spellings.

func TestGitignoreCRLFAgreesAcrossInitPaths(t *testing.T) {
	// project init: managed header and lines written with CRLF are recognised
	block := strings.ReplaceAll(strings.Join(append(append([]string{}, ignoreLines...), worktreeLines...), "\n")+"\n", "\n", "\r\n")
	got := MergeGitignore(block, true)
	if got != block {
		t.Errorf("project init rewrote a complete CRLF file:\n got %q", got)
	}

	// umbrella init: the appended block keeps the file's line ends
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	gi := filepath.Join(dir, ".gitignore")
	if err := os.WriteFile(gi, []byte("a\r\n.claude/\r\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Seed(dir, "web", "web"); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(gi)
	if s := string(b); strings.Contains(strings.ReplaceAll(s, "\r\n", ""), "\n") {
		t.Errorf("umbrella init mixed line ends: %q", s)
	}
}

func TestGitignoreWorktreesSpellingsAgree(t *testing.T) {
	for _, line := range worktreeLines {
		dir := strings.TrimSuffix(line, "/")
		for _, spelling := range []string{dir, dir + "/", "/" + dir, "/" + dir + "/"} {
			in := "x\n" + spelling + "\r\n"
			if got := mergeIgnore(in, true, "# h", []string{line}); got != in {
				t.Errorf("%q: spelling not recognised: %q", spelling, got)
			}
		}
	}
}

func TestManagedEntriesComeFromRotatree(t *testing.T) {
	if got := ignoreLines[1]; got != rotatree.Rel(rotatree.StatusFile) {
		t.Errorf("first entry = %q", got)
	}
	if want := []string{rotatree.WorktreeRoot + "/", rotatree.CycleWorktreeRoot + "/"}; !slices.Equal(worktreeLines, want) {
		t.Errorf("worktree lines = %q", worktreeLines)
	}
}

func TestIgnoredRuntimePath(t *testing.T) {
	for _, tc := range []struct {
		path string
		want bool
	}{
		{rotatree.Rel(rotatree.LedgerFile), true},
		{rotatree.Rel(rotatree.KnowledgeDir, rotatree.KnowledgeHits+".old"), true},
		{rotatree.Rel(rotatree.MapDir, "index.lock"), true},
		{rotatree.Rel(rotatree.PlansDir, "issue.proof"), true},
		{rotatree.Rel(rotatree.DebugDir, "session.json"), true},
		{rotatree.Rel(rotatree.ConfigFile), false},
		{rotatree.Rel("private.env"), false},
		{rotatree.Rel(rotatree.DebugDir), false},
		{"nested/" + rotatree.Rel(rotatree.LedgerFile), false},
		{".codex/private.env", false},
		{".env", false},
	} {
		t.Run(tc.path, func(t *testing.T) {
			if got := IgnoredRuntimePath(tc.path); got != tc.want {
				t.Errorf("IgnoredRuntimePath(%q) = %v, want %v", tc.path, got, tc.want)
			}
		})
	}
}

func TestGitignoreCRLFInsertUnderHeaderKeepsLineEnds(t *testing.T) {
	in := RotaHeader + "\r\n" + ignoreLines[1] + "\r\n.worktrees/\r\n"
	got := MergeGitignore(in, true)
	if strings.Contains(strings.ReplaceAll(got, "\r\n", ""), "\n") {
		t.Errorf("mixed line ends: %q", got)
	}
	if !strings.Contains(got, ignoreLines[2]+"\r\n") {
		t.Errorf("missing line not inserted: %q", got)
	}
}

// An unreadable .gitignore is not a missing one: both init paths refuse with
// ErrSeed and leave the file as it was.
func TestUnreadableGitignoreRefusesInBothInitPaths(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads a mode-000 file")
	}
	const user = "keep-me\n"
	setup := func(t *testing.T) (string, string) {
		dir := t.TempDir()
		if err := os.Mkdir(filepath.Join(dir, ".git"), 0o755); err != nil {
			t.Fatal(err)
		}
		gi := filepath.Join(dir, ".gitignore")
		if err := os.WriteFile(gi, []byte(user), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(gi, 0o000); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(gi, 0o644) })
		return dir, gi
	}
	check := func(t *testing.T, gi string, err error) {
		t.Helper()
		if !errors.Is(err, ErrSeed) {
			t.Fatalf("err = %v, want ErrSeed", err)
		}
		if err := os.Chmod(gi, 0o644); err != nil {
			t.Fatal(err)
		}
		if b, _ := os.ReadFile(gi); string(b) != user {
			t.Errorf(".gitignore was rewritten: %q", b)
		}
	}

	t.Run("umbrella", func(t *testing.T) {
		dir, gi := setup(t)
		_, err := Seed(dir, "web", "web")
		check(t, gi, err)
	})
	t.Run("project", func(t *testing.T) {
		_, gi := setup(t)
		_, err := updateGitignore(gi)
		check(t, gi, err)
	})
}
