package knowledge

import (
	"os"
	"testing"
)

// A removed bullet takes its pending concern with it, so a bullet re-added
// under the same title is not blocked by a concern about the old one.
func TestRemoveDropsPendingContradiction(t *testing.T) {
	for _, tc := range []struct {
		name   string
		remove func(Store) error
	}{
		{"rm", func(s Store) error { _, err := s.Remove(Umbrella, "Arch", "Foo"); return err }},
		{"replace deleting the title", func(s Store) error {
			_, err := s.Replace(Umbrella, "Arch", "**Foo** — body", "plain text")
			return err
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := lockedStore(t)
			km, _ := s.KnowledgePath(Umbrella)
			if err := os.WriteFile(km, []byte("# K\n\n## Arch\n\n- **Foo** — body\n- **Bar** — other\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			for _, title := range []string{"Foo", "Bar"} {
				if _, err := s.AddContradiction("Arch", title, "concern "+title); err != nil {
					t.Fatal(err)
				}
			}
			if err := tc.remove(s); err != nil {
				t.Fatal(err)
			}
			if has, err := s.HasContradiction("Arch", "Foo"); err != nil || has {
				t.Fatalf("removed bullet's concern pending = %v, %v", has, err)
			}
			if has, err := s.HasContradiction("Arch", "Bar"); err != nil || !has {
				t.Fatalf("sibling's concern pending = %v, %v; want kept", has, err)
			}
			if _, err := s.Add(Umbrella, "Arch", "Foo", "new body", "2026-01-01", ""); err != nil {
				t.Fatal(err)
			}
			for range s.PromoteThreshold() {
				hit, err := s.Hit(Umbrella, "Arch", "Foo")
				if err != nil {
					t.Fatal(err)
				}
				if hit.PromotionBlocked {
					t.Fatalf("re-added bullet blocked by old concern: %+v", hit)
				}
			}
		})
	}
}
