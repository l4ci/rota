package knowledge

import (
	"errors"
	"os"
	"strings"
	"testing"
)

func glossaryAliasStore(t *testing.T) Store {
	t.Helper()
	s := lockedStore(t)
	km, _ := s.KnowledgePath(Umbrella)
	if err := os.WriteFile(km, []byte("# K\n\n## Glossary\n\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return s
}

func TestGlossaryReadResolvesAliasToOwningTerm(t *testing.T) {
	s := glossaryAliasStore(t)
	if _, _, err := s.GlossaryWrite(Umbrella, Term{Name: "Worker", Definition: "a standing agent", Aliases: []string{"agent"}}, false, false); err != nil {
		t.Fatal(err)
	}
	out, missing, err := s.GlossaryRead(Umbrella, []string{"Agent"})
	if err != nil {
		t.Fatal(err)
	}
	if len(missing) != 0 {
		t.Fatalf("alias reported missing: %v", missing)
	}
	if !strings.Contains(out, "**Worker**") {
		t.Fatalf("alias read did not return the owning term:\n%s", out)
	}
}

func TestGlossaryWriteRefusesAliasEqualToExistingTermName(t *testing.T) {
	s := glossaryAliasStore(t)
	if _, _, err := s.GlossaryWrite(Umbrella, Term{Name: "slot", Definition: "a worker seat"}, false, false); err != nil {
		t.Fatal(err)
	}
	_, _, err := s.GlossaryWrite(Umbrella, Term{Name: "seat", Definition: "d", Aliases: []string{"Slot"}}, false, false)
	if !errors.Is(err, ErrAliasCollision) {
		t.Fatalf("err = %v, want ErrAliasCollision", err)
	}
}

func TestCheckAliasCollisionsFlagsAliasEqualToBatchTermName(t *testing.T) {
	got := CheckAliasCollisions(nil, []Term{{Name: "seat", Aliases: []string{"slot"}}, {Name: "slot"}})
	if len(got) != 1 || !strings.Contains(got[0], "'slot'") {
		t.Fatalf("collisions = %v, want one naming 'slot'", got)
	}
}
