package knowledge

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeCRLFDecisions(t *testing.T) (Store, string, string) {
	t.Helper()
	s := Store{Root: t.TempDir()}
	path := filepath.Join(s.Root, ".rota", "DECISIONS.md")
	before := "# Decisions\r\n\r\n## Architecture\r\n\r\n### Live\r\n\r\nKeep boundaries.\r\n\r\n*Why.* Prevent drift.\r\n\r\n**Forbids.** Hand edits.\r\n\r\n**Permits.** Verbs.\r\n"
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(before), 0o600); err != nil {
		t.Fatal(err)
	}
	return s, path, before
}

// A CRLF DECISIONS.md must not end up with mixed line endings after an add.
func TestAddDecisionCRLFFileEndsWithOneLineEnding(t *testing.T) {
	s, path, _ := writeCRLFDecisions(t)
	if _, err := s.AddDecision("Architecture", "Another", "Keep boundaries.\n\n*Why.* Prevent drift.\n\n**Forbids.** Hand edits.\n\n**Permits.** Verbs.", "2026-10-27"); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	got := string(b)
	crlf := strings.Count(got, "\r\n")
	lf := strings.Count(got, "\n")
	if crlf != 0 && crlf != lf {
		t.Fatalf("mixed line endings: %d CRLF of %d LF:\n%q", crlf, lf, got)
	}
	if !strings.Contains(got, "### Another") {
		t.Fatalf("entry missing:\n%s", got)
	}
}

// An unchanged result writes nothing, even when the file is CRLF.
func TestChangeDecisionsUnchangedWritesNothing(t *testing.T) {
	s, path, before := writeCRLFDecisions(t)
	changed, err := s.changeDecisions(func(c string) (string, error) { return c, nil })
	if err != nil {
		t.Fatal(err)
	}
	if changed {
		t.Fatal("identity change reported as changed")
	}
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(b) != before {
		t.Fatalf("file rewritten:\n%q", b)
	}
}
