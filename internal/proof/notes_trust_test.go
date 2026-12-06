package proof

import (
	"testing"

	"github.com/l4ci/rota/internal/artifact"
	"github.com/l4ci/rota/internal/artifact/artifacttest"
)

// trustedFake is a notes store whose trusted read drops one author's rows.
type trustedFake struct {
	*artifacttest.Notes
}

func (f trustedFake) NoteGetTrusted(ref, kind string) (string, bool, []string, error) {
	return "## Proof\n- trusted row\n", true, []string{"mallory"}, nil
}

func TestNotesReadIsTrustedAndUpdateIsWhole(t *testing.T) {
	n := artifacttest.NewNotes()
	n.NotePut("1", "proof", "## Proof\n- trusted row\n- mallory row\n")
	s := NewNotes(t.TempDir(), func() (artifact.Notes, error) { return trustedFake{n}, nil }).(*notes)
	text, ok, err := s.Read("1")
	if err != nil || !ok || text != "## Proof\n- trusted row\n" {
		t.Fatalf("Read = %q %v %v", text, ok, err)
	}
	if got := s.IgnoredAuthors(); len(got) != 1 || got[0] != "mallory" {
		t.Fatalf("ignored = %v", got)
	}
	var seen string
	if err := s.Update("1", func(c string) (string, bool, error) { seen = c; return c, false, nil }); err != nil {
		t.Fatal(err)
	}
	if seen != "## Proof\n- trusted row\n- mallory row" && seen != "## Proof\n- trusted row\n- mallory row\n" {
		t.Fatalf("Update must see the whole note, got %q", seen)
	}
}
