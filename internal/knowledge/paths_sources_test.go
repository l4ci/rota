package knowledge

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Each source fails alone: one corrupt file must not hide what the others hold.
func TestPathEntriesCorruptSourceIsIsolated(t *testing.T) {
	const scope = ` <!-- paths: ["**"] --> <!-- 2026-01-01 -->`
	for _, tc := range []struct {
		name    string
		corrupt string // project-relative file to break
		garbage string // content to write; empty makes the path unreadable
		want    []string
	}{
		{
			name: "unparsable tier sidecar", corrupt: ".rota/knowledge-tier.json", garbage: "<<<<<<< HEAD\n",
			// The umbrella's tiered bullets may be deprecated, so they stay out.
			want: []string{"Term", "Local", "Boundary"},
		},
		{name: "unreadable umbrella knowledge", corrupt: ".rota/KNOWLEDGE.md", want: []string{"Local", "Boundary"}},
		{name: "unreadable repo knowledge", corrupt: ".rota/knowledge/web/KNOWLEDGE.md", want: []string{"Umbrella", "Term", "Boundary"}},
		{name: "unreadable decisions", corrupt: ".rota/DECISIONS.md", want: []string{"Umbrella", "Term", "Local"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			write := func(rel, text string) {
				t.Helper()
				p := filepath.Join(root, rel)
				if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(p, []byte(text), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			write(".rota/KNOWLEDGE.md", "# K\n## Architecture\n- **Umbrella** — a."+scope+"\n- **Old** — b."+scope+"\n## Glossary\n- **Term** — c."+scope+"\n")
			write(".rota/knowledge-tier.json", `{"version":1,"entries":{"Architecture::Old":{"tier":"deprecated"}}}`)
			write(".rota/knowledge/web/KNOWLEDGE.md", "# K\n## Architecture\n- **Local** — d."+scope+"\n")
			write(".rota/DECISIONS.md", "# D\n## Architecture\n### Boundary\n*Decision.* e.\n"+scope+"\n")
			if tc.garbage != "" {
				write(tc.corrupt, tc.garbage)
			} else {
				p := filepath.Join(root, tc.corrupt)
				if err := os.Remove(p); err != nil {
					t.Fatal(err)
				}
				if err := os.Mkdir(p, 0o700); err != nil {
					t.Fatal(err)
				}
			}
			s := Store{Root: root, Repos: map[string]string{"web": filepath.Join(root, "web")}}
			entries, err := s.PathEntries(filepath.Join(root, "web/a.go"))
			if err == nil {
				t.Error("the broken source was not reported")
			}
			var got []string
			for _, e := range entries {
				for _, name := range []string{"Umbrella", "Old", "Term", "Local", "Boundary"} {
					if strings.Contains(e.Text, "**"+name+"**") || strings.Contains(e.Text, "### "+name) {
						got = append(got, name)
					}
				}
			}
			if strings.Join(got, ",") != strings.Join(tc.want, ",") {
				t.Errorf("recalled %v, want %v (err %v)", got, tc.want, err)
			}
		})
	}
}

// Tiers only hide matched bullets, so a broken sidecar is not read without one.
func TestPathEntriesReadsTiersOnlyForMatches(t *testing.T) {
	s := lockedStore(t)
	p, err := s.TierPath(Umbrella)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte("not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if entries, err := s.PathEntries(filepath.Join(s.Root, "a.go")); err != nil || len(entries) != 0 {
		t.Fatalf("PathEntries = %+v, %v; want nothing and no error", entries, err)
	}
}
