package knowledge

import (
	"errors"
	"os"
	"strings"
	"testing"
)

func TestRenameTopicIgnoresFencedHeading(t *testing.T) {
	for _, fence := range []string{"```", "~~~~"} {
		t.Run(fence, func(t *testing.T) {
			s := lockedStore(t)
			km, _ := s.KnowledgePath(Umbrella)
			example := fence + "md\n## Arch\n" + fence + "\n"
			writeBullets(t, s, "# Knowledge\n\n"+example+"\n## Arch\n\n- **Real** — entry <!-- 2026-01-01 -->\n")
			if _, err := s.Add(Umbrella, "Arch", "Real", "entry", "2026-01-01", ""); err != nil {
				t.Fatal(err)
			}
			if _, err := s.TierSet(Umbrella, "Arch", "Real", Confirmed); err != nil {
				t.Fatal(err)
			}
			if _, err := s.Hit(Umbrella, "Arch", "Real"); err != nil {
				t.Fatal(err)
			}
			before, found, err := s.TierGet(Umbrella, "Arch", "Real")
			if err != nil || !found || before.Hits != 1 || before.Tier != Confirmed {
				t.Fatalf("before: %+v found=%v err=%v", before, found, err)
			}
			res, err := s.RenameTopic(Umbrella, "Arch", "New", "")
			if err != nil || res.Mode != "topic" || !res.Changed {
				t.Fatalf("rename: %+v err=%v", res, err)
			}
			md, err := os.ReadFile(km)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(string(md), example+"\n## New\n") {
				t.Errorf("rename changed example or missed real heading:\n%s", md)
			}
			text, missing, err := s.Query(Umbrella, []string{"New", "Arch"}, QueryOpts{})
			if err != nil || !strings.Contains(text, "## New\n") || !strings.Contains(text, "**Real**") || len(missing) != 1 || missing[0] != "Arch" {
				t.Errorf("query: text=%q missing=%v err=%v", text, missing, err)
			}
			after, found, err := s.TierGet(Umbrella, "New", "Real")
			if err != nil || !found || after.Topic != "New" || after.Title != before.Title || after.Tier != before.Tier || after.Hits != before.Hits || after.LastSeen != before.LastSeen {
				t.Errorf("metadata: before=%+v after=%+v found=%v err=%v", before, after, found, err)
			}
			entries, err := s.TierList(Umbrella, "")
			if err != nil || len(entries) != 1 || entries[0].Topic != "New" || entries[0].Title != "Real" {
				t.Errorf("persisted identities: %+v err=%v", entries, err)
			}
		})
	}
}

func TestRenameTopicRefusesFencedOnlySource(t *testing.T) {
	for _, fence := range []string{"````", "~~~"} {
		t.Run(fence, func(t *testing.T) {
			s := lockedStore(t)
			// Leave persisted metadata and a pending hit for the missing source.
			if _, err := s.Add(Umbrella, "Arch", "bullet", "body", "2026-01-01", ""); err != nil {
				t.Fatal(err)
			}
			if _, err := s.Hit(Umbrella, "Arch", "bullet"); err != nil {
				t.Fatal(err)
			}
			writeBullets(t, s, "# Knowledge\n\n"+fence+"md\n## Arch\n"+fence+"\n")
			km, _ := s.KnowledgePath(Umbrella)
			tp, _ := s.TierPath(Umbrella)
			hp, _ := s.HitsPath(Umbrella)
			before := map[string]string{}
			for _, path := range []string{km, tp, hp} {
				b, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				before[path] = string(b)
			}
			res, err := s.RenameTopic(Umbrella, "Arch", "New", "")
			if !errors.Is(err, ErrNotFound) || res.Changed {
				t.Fatalf("fenced-only source: %+v err=%v", res, err)
			}
			for path, want := range before {
				got, err := os.ReadFile(path)
				if err != nil || string(got) != want {
					t.Errorf("refused rename changed %s: %q err=%v", path, got, err)
				}
			}
		})
	}
}
