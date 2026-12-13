package knowledge

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestDecisionsStatsCountWithinTopic(t *testing.T) {
	const safety = "\n\n### Guard A\nKeep A.\n*Why.* A.\n**Forbids.** A.\n**Permits.** A.\n\n### Guard B\nKeep B.\n*Why.* B.\n**Forbids.** B.\n**Permits.** B.\n"
	s := Store{Root: t.TempDir()}
	path := filepath.Join(s.Root, ".rota", "DECISIONS.md")
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("## \n\n## Safety"+safety), 0644); err != nil {
		t.Fatal(err)
	}
	check, err := s.CheckDecisions()
	if err != nil || len(check.Errors) != 0 || len(check.Warnings) != 2 {
		t.Fatalf("accepted undated decisions: %+v, %v", check, err)
	}
	query, missing, err := s.DecisionsQuery([]string{"Safety"})
	if err != nil || len(missing) != 0 || strings.Count(query, "### Guard ") != 2 {
		t.Fatalf("query: %q, missing %v, %v", query, missing, err)
	}
	stats, err := s.DecisionsStats()
	t.Logf("Safety stats: %+v; query decisions: %d", stats, strings.Count(query, "### Guard "))
	if want := []Stat{{Name: "Safety", Count: 2, Bytes: 127}}; err != nil || !reflect.DeepEqual(stats, want) {
		t.Fatalf("stats: %+v, %v; want %+v", stats, err, want)
	}
}

func TestDecisionsStatsKeepTopicOrderAndSizes(t *testing.T) {
	const first = "\n### First\nrule\n\n~~~\n## Example topic\n### Example decision\n~~~\n"
	const second = "\n### Second\nrule\n\n### Third\nrule\n"
	for _, empty := range []string{"", "## \n\n"} {
		t.Run("empty heading="+empty, func(t *testing.T) {
			s := Store{Root: t.TempDir()}
			path := filepath.Join(s.Root, ".rota", "DECISIONS.md")
			if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
				t.Fatal(err)
			}
			content := empty + "## Zebra" + first + empty + "## Alpha" + second
			if err := os.WriteFile(path, []byte(content), 0644); err != nil {
				t.Fatal(err)
			}
			// The shared topic grammar keeps an exact empty heading in the
			// preceding body's bytes, without adding a displayed topic.
			want := []Stat{{Name: "Zebra", Count: 1, Bytes: 63 + len(empty)}, {Name: "Alpha", Count: 2, Bytes: 33}}
			got, err := s.DecisionsStats()
			if err != nil || !reflect.DeepEqual(got, want) {
				t.Fatalf("stats: %+v, %v; want %+v", got, err, want)
			}
			names, err := s.DecisionTopicNames()
			if err != nil || !reflect.DeepEqual(names, []string{"Zebra", "Alpha"}) {
				t.Fatalf("topic names: %v, %v", names, err)
			}
		})
	}
}

func TestDecisionsStatsMissingAndUnreadable(t *testing.T) {
	s := Store{Root: t.TempDir()}
	if got, err := s.DecisionsStats(); err != nil || len(got) != 0 {
		t.Fatalf("missing file: %+v, %v", got, err)
	}
	// A directory at the file path fails reads even when tests run as root.
	if err := os.MkdirAll(filepath.Join(s.Root, ".rota", "DECISIONS.md"), 0755); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DecisionsStats(); err == nil {
		t.Fatal("unreadable decisions file returned no error")
	}
}
