package knowledge

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"
)

// twoScopes is an umbrella with the sub-repo "api"; both hold their own markdown.
func twoScopes(t *testing.T, umbrella, api string) Store {
	t.Helper()
	root := t.TempDir()
	s := Store{Root: root, Repos: map[string]string{"api": filepath.Join(root, "api")}}
	s.Now = func() time.Time { return time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC) }
	for scope, md := range map[string]string{Umbrella: umbrella, "api": api} {
		km, err := s.KnowledgePath(scope)
		if err != nil {
			t.Fatal(err)
		}
		if err := writeText(km, md, func(p string, b []byte) error { return os.WriteFile(p, b, 0o644) }); err != nil {
			t.Fatal(err)
		}
	}
	return s
}

// assertBlocked hits a fresh bullet up to the promotion threshold: it must stay
// provisional and report the block once it gets there.
func assertBlocked(t *testing.T, s Store, scope, topic, title string) {
	t.Helper()
	var hit HitResult
	for range s.PromoteThreshold() {
		var err error
		if hit, err = s.Hit(scope, topic, title); err != nil || hit.Promoted {
			t.Fatalf("%s %s :: %s not blocked: %+v, %v", scope, topic, title, hit, err)
		}
	}
	if !hit.PromotionBlocked || hit.Entry.Tier != Provisional {
		t.Fatalf("%s %s :: %s not blocked at the threshold: %+v", scope, topic, title, hit)
	}
}

func addConcerns(t *testing.T, s Store, pairs ...[2]string) {
	t.Helper()
	for _, p := range pairs {
		if _, err := s.AddContradiction(p[0], p[1], "wrong "+p[1]); err != nil {
			t.Fatal(err)
		}
	}
}

func assertQueue(t *testing.T, s Store, pairs ...[2]string) {
	t.Helper()
	got, err := s.Contradictions()
	if err != nil {
		t.Fatal(err)
	}
	have := [][2]string{}
	for _, c := range got {
		have = append(have, [2]string{c.Topic, c.Title})
		if c.LoggedAt != "2026-01-02T03:04:05Z" || c.Text == "" {
			t.Fatalf("entry lost its text or timestamp: %+v", c)
		}
	}
	if !reflect.DeepEqual(have, pairs) {
		t.Fatalf("queue = %v; want %v", have, pairs)
	}
}

func TestSubRepoIdentityEditKeepsUmbrellaContradiction(t *testing.T) {
	const umbrella = "# K\n\n## Build\n\n- **Cache** — umbrella fact\n"
	for _, tc := range []struct {
		name, api, topic, title string
		edit                    func(Store) error
	}{
		{"topic rename", "# K\n\n## Build\n\n- **Cache** — api fact\n", "Tooling", "Cache", func(s Store) error {
			_, err := s.RenameTopic("api", "Build", "Tooling", "")
			return err
		}},
		{"bullet move", "# K\n\n## Build\n\n- **Cache** — api fact\n\n## Tooling\n", "Tooling", "Cache", func(s Store) error {
			_, err := s.RenameTopic("api", "Build", "Tooling", "cache")
			return err
		}},
		{"retitle", "# K\n\n## Build\n\n- **Cache** — api fact\n", "Build", "Store", func(s Store) error {
			_, err := s.Replace("api", "Build", "**Cache**", "**Store**")
			return err
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := twoScopes(t, umbrella, tc.api)
			addConcerns(t, s, [2]string{"Build", "Cache"})
			if err := tc.edit(s); err != nil {
				t.Fatal(err)
			}
			assertQueue(t, s, [2]string{"Build", "Cache"}, [2]string{tc.topic, tc.title})
			assertBlocked(t, s, Umbrella, "Build", "Cache")
			assertBlocked(t, s, "api", tc.topic, tc.title)
		})
	}
}

// The other direction: an umbrella edit must not take a sub-repo's concern away.
func TestUmbrellaIdentityEditKeepsSubRepoContradiction(t *testing.T) {
	s := twoScopes(t, "# K\n\n## Build\n\n- **Cache** — umbrella fact\n", "# K\n\n## Build\n\n- **Cache** — api fact\n")
	addConcerns(t, s, [2]string{"Build", "Cache"})
	if _, err := s.RenameTopic(Umbrella, "Build", "Tooling", ""); err != nil {
		t.Fatal(err)
	}
	assertBlocked(t, s, "api", "Build", "Cache")
	assertBlocked(t, s, Umbrella, "Tooling", "Cache")
}

// A topic rename judges each concern by the bullet it names: only a bullet the
// edited scope holds follows the edit, and only one held elsewhere stays.
func TestTopicRenameJudgesEachContradictionByItsBullet(t *testing.T) {
	s := twoScopes(t, "# K\n\n## Build\n\n- **Cache** — umbrella fact\n- **Upper** — umbrella only\n",
		"# K\n\n## Build\n\n- **Cache** — api fact\n- **Lower** — api only\n")
	addConcerns(t, s, [2]string{"Build", "Upper"}, [2]string{"Build", "Lower"}, [2]string{"Build", "cache"})
	if _, err := s.RenameTopic("api", "Build", "Tooling", ""); err != nil {
		t.Fatal(err)
	}
	assertQueue(t, s, [2]string{"Build", "Upper"}, [2]string{"Tooling", "Lower"}, [2]string{"Build", "cache"}, [2]string{"Tooling", "cache"})
}

// A case-only retitle keeps the same queue identity, so no second entry is due.
func TestCaseOnlyRetitleAddsNoContradiction(t *testing.T) {
	s := twoScopes(t, "# K\n\n## Build\n\n- **Cache** — umbrella fact\n", "# K\n\n## Build\n\n- **Cache** — api fact\n")
	addConcerns(t, s, [2]string{"Build", "Cache"})
	if _, err := s.Replace("api", "Build", "**Cache**", "**CACHE**"); err != nil {
		t.Fatal(err)
	}
	assertQueue(t, s, [2]string{"Build", "Cache"})
}
