package knowledge

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPathEntriesScopeAndLifecycle(t *testing.T) {
	root := t.TempDir()
	write := func(rel, text string) {
		t.Helper()
		p := filepath.Join(root, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write(".rota/KNOWLEDGE.md", "# K\n## Architecture\n- **Umbrella** — Shared. <!-- paths: [\"web/**/*.go\"] --> <!-- 2026-01-01 -->\n- **Old** — Stale. <!-- paths: [\"**\"] --> <!-- 2026-01-01 -->\n")
	write(".rota/knowledge-tier.json", `{"version":1,"entries":{"Architecture::Old":{"tier":"deprecated"}}}`)
	write(".rota/knowledge/web/KNOWLEDGE.md", "# K\n## Architecture\n- **Local** — UI seam.\n  Keep the continuation. <!-- paths: [\"src/*.go\"] -->\n")
	write(".rota/knowledge/api/KNOWLEDGE.md", "# K\n## Architecture\n- **Wrong repo** — API. <!-- paths: [\"**\"] -->\n")
	s := Store{Root: root, Repos: map[string]string{"web": filepath.Join(root, "web"), "api": filepath.Join(root, "api")}}
	entries, err := s.PathEntries(filepath.Join(root, "web/src/a.go"))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 2 || !strings.Contains(entries[0].Text, "Umbrella") || !strings.Contains(entries[1].Text, "Keep the continuation") {
		t.Fatalf("entries: %+v", entries)
	}
	if entries, err := s.PathEntries(filepath.Join(root, "../outside.go")); err != nil || len(entries) != 0 {
		t.Fatalf("outside: %+v %v", entries, err)
	}
	for _, p := range []string{".rota/knowledge/web/knowledge-tier.json", ".rota/knowledge/api/knowledge-tier.json"} {
		if _, err := os.Stat(filepath.Join(root, p)); !os.IsNotExist(err) {
			t.Fatalf("read created %s", p)
		}
	}
}

func TestPathEntriesTrailingSlashScope(t *testing.T) {
	s := lockedStore(t)
	for _, scope := range []struct{ title, pattern string }{
		{"Directory marker", "internal/gate/"},
		{"Bare exact path", "internal/gate"},
	} {
		if _, err := s.Add(Umbrella, "Architecture", scope.title, "Scoped learning", "2026-01-01", "", scope.pattern); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		file string
		want int
	}{
		{"internal/gate/gate.go", 1},
		{"internal/gate/nested/gate.go", 1},
		{"internal/gate-other/gate.go", 0},
		{"internal/other/gate.go", 0},
	} {
		t.Run(tc.file, func(t *testing.T) {
			entries, err := s.PathEntries(filepath.Join(s.Root, tc.file))
			if err != nil {
				t.Fatal(err)
			}
			if len(entries) != tc.want || (tc.want > 0 && !strings.Contains(entries[0].Text, "Directory marker")) {
				t.Fatalf("PathEntries = %+v, want %d directory-marker entries", entries, tc.want)
			}
		})
	}
}

func TestScopedMatchGlobsAndInvalidFields(t *testing.T) {
	for _, tc := range []struct {
		field, file string
		want        bool
	}{
		{`<!-- paths: ["internal/**/*.go"] -->`, "internal/x.go", true},
		{`<!-- paths: ["internal/**/*.go"] -->`, "internal/a/b/x.go", true},
		{`<!-- paths: ["internal/*.go"] -->`, "internal/a/x.go", false},
		{`<!-- paths: ["cmd/?.[ch]", "web/*.go"] -->`, "web/x.go", true},
		{`<!-- paths: ["["] -->`, "x.go", false},
		{`<!-- paths: ["../**"] -->`, "../x.go", false},
		{`<!-- paths: broken -->`, "x.go", false},
		{"unscoped", "x.go", false},
	} {
		if got := scopedMatch(tc.field, tc.file); got != tc.want {
			t.Errorf("%s %s: %v", tc.field, tc.file, got)
		}
	}
}

func TestPathEntriesDelimiterIdentitiesRemainDistinct(t *testing.T) {
	s := lockedStore(t)
	km, _ := s.KnowledgePath(Umbrella)
	if err := os.WriteFile(km, []byte("## A::B\n\n## A\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, p := range [][2]string{{"A::B", "C"}, {"A", "B::C"}} {
		if _, err := s.Add(Umbrella, p[0], p[1], "distinct learning", "2026-01-01", "", "src/**"); err != nil {
			t.Fatal(err)
		}
	}
	entries, err := s.PathEntries(filepath.Join(s.Root, "src/example.go"))
	if err != nil || len(entries) != 2 {
		t.Fatalf("recall entries: %+v err=%v", entries, err)
	}
	if entries[0].ID == entries[1].ID {
		t.Fatalf("distinct learnings share recall identity: %+v", entries)
	}
}

// PathField must reject every glob pathglob.Valid rejects, so a stored scope
// cannot be accepted at write time and then never match.
func TestPathFieldRejectsWhatPathglobRejects(t *testing.T) {
	for _, bad := range []string{
		"docs/**x",   // ** inside a segment
		"a/**b/c",    // ** inside a segment
		"{a,b}/*.go", // braces
		"docs//x.go", // empty segment
	} {
		if _, err := PathField([]string{bad}); err == nil {
			t.Errorf("PathField(%q) accepted a glob pathglob.Valid rejects", bad)
		}
	}
	for _, bad := range []string{"a\\b", "x-->y", "/abs", "", "../x", "["} {
		if _, err := PathField([]string{bad}); err == nil {
			t.Errorf("PathField(%q) must stay rejected", bad)
		}
	}
	for _, ok := range []string{"docs/", "internal/**/*.go", "**", "cmd/?.[ch]"} {
		if _, err := PathField([]string{ok}); err != nil {
			t.Errorf("PathField(%q): %v", ok, err)
		}
	}
}
