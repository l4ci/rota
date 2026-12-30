package knowledge

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/l4ci/rota/internal/bulletfmt"
)

// Every term line the reader lists must survive a glossary write: the writer
// and the reader share one term-line rule.
func TestGlossaryWriteKeepsEveryReaderVisibleTerm(t *testing.T) {
	shapes := map[string]string{
		"canonical": "- **Canon** — the canonical shape\n  - **Aliases:** _none_\n  <!-- 2026-01-01 -->\n",
		"colon":     "- **Colon**: a colon definition\n",
		"hyphen":    "- **Hyphen** - a hyphen definition\n",
		"bare":      "- **Bare** a definition with no separator\n",
		"name only": "- **Solo**\n",
	}
	for name, line := range shapes {
		t.Run(name, func(t *testing.T) {
			s := lockedStore(t)
			km, _ := s.KnowledgePath(Umbrella)
			if err := os.WriteFile(km, []byte("# K\n\n## Glossary\n\n"+line), 0o644); err != nil {
				t.Fatal(err)
			}
			before := glossaryBlocks(mustRead(t, km))
			if len(before) != 1 {
				t.Fatalf("reader sees %d blocks, want 1", len(before))
			}
			if _, _, err := s.GlossaryWrite(Umbrella, Term{Name: "Other", Definition: "d"}, false, false); err != nil {
				return // refusing the write is the other allowed outcome
			}
			after := glossaryBlocks(mustRead(t, km))
			var names []string
			for _, b := range after {
				names = append(names, b.name)
			}
			if !strings.Contains(strings.Join(names, ","), before[0].name) {
				t.Fatalf("term %q lost by write; reader now sees %v\n%s", before[0].name, names, mustRead(t, km))
			}
			// The definition text survives too, not just the name.
			out, _, err := s.GlossaryRead(Umbrella, []string{before[0].name})
			if err != nil {
				t.Fatal(err)
			}
			for _, w := range strings.Fields(strings.TrimLeft(strings.SplitN(line, "**", 3)[2], ":—- ")) {
				if !strings.Contains(out, w) && !strings.HasPrefix(w, "<!--") && w != "-->" && !strings.Contains(w, "2026") {
					t.Errorf("definition word %q lost: %s", w, out)
				}
			}
		})
	}
}

func mustRead(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func glossaryNameStore(t *testing.T) (s Store, km, agents string) {
	t.Helper()
	s = lockedStore(t)
	km, _ = s.KnowledgePath(Umbrella)
	if err := os.WriteFile(km, []byte("# K\n\n## Glossary\n\n- **Existing** — kept\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	agents = filepath.Join(s.Root, "AGENTS.md")
	if err := os.WriteFile(agents, []byte("# Agents\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return
}

func TestGlossaryWriteRefusesInvalidNamesWithoutWriting(t *testing.T) {
	for _, name := range []string{"", " \t ", "a*b", "a\nb", "a\rb", "a --> b", "Slot\n"} {
		t.Run(name, func(t *testing.T) {
			s, km, agents := glossaryNameStore(t)
			before, block := mustRead(t, km), mustRead(t, agents)
			_, changed, err := s.GlossaryWrite(Umbrella, Term{Name: name, Definition: "definition"}, false, false)
			if !errors.Is(err, bulletfmt.ErrInvalid) || changed {
				t.Errorf("write %q: changed=%v err=%v, want invalid name and no change", name, changed, err)
			}
			if mustRead(t, km) != before || mustRead(t, agents) != block {
				t.Fatal("refused write changed knowledge or instructions")
			}
		})
	}
}

func TestGlossaryImportRefusesInvalidNamesWithoutWriting(t *testing.T) {
	for _, name := range []string{"", "   ", "a*b", "a\nb", "a\rb", "a --> b"} {
		t.Run(name, func(t *testing.T) {
			s, km, agents := glossaryNameStore(t)
			before, block := mustRead(t, km), mustRead(t, agents)
			manifest := "# comment\nGood\tvalid definition\n" + name + "\tdefinition\n"
			_, changed, err := s.GlossaryImport(Umbrella, manifest, false)
			if err == nil || changed {
				t.Errorf("import %q: changed=%v err=%v, want refusal and no change", name, changed, err)
			}
			if err != nil && !strings.Contains(err.Error(), "line 3") {
				t.Errorf("import error lacks manifest line: %v", err)
			}
			if mustRead(t, km) != before || mustRead(t, agents) != block {
				t.Fatal("refused batch changed knowledge or instructions")
			}
		})
	}
}

// The reader ends an entry at a paragraph break and at a bullet line, so text
// that carries one would lose the alias and date lines written after it.
func TestGlossaryRefusesTextTheReaderCannotParseBack(t *testing.T) {
	for name, term := range map[string]Term{
		"definition with a paragraph break": {Definition: "an agent\n\nIt holds one slot.", Aliases: []string{"agent"}},
		"definition with a bullet line":     {Definition: "an agent\n- **X** — y"},
		"definition with a stamp closer":    {Definition: "an agent --> b"},
		"alias with a line break":           {Definition: "d", Aliases: []string{"ok", "a\n\nb"}},
		"not with a line break":             {Definition: "d", Nots: []string{"a\n\nb"}},
	} {
		t.Run(name, func(t *testing.T) {
			s, km, agents := glossaryNameStore(t)
			before, block := mustRead(t, km), mustRead(t, agents)
			term.Name = "Worker"
			_, changed, err := s.GlossaryWrite(Umbrella, term, false, true)
			if !errors.Is(err, bulletfmt.ErrInvalid) || changed {
				t.Errorf("changed=%v err=%v, want ErrInvalid and no change", changed, err)
			}
			if mustRead(t, km) != before || mustRead(t, agents) != block {
				t.Errorf("refused write changed knowledge or instructions:\n%s", mustRead(t, km))
			}
		})
	}
	for _, row := range []string{"Bad\ta\rb\t\t", "Bad\td --> e\t\t", "Bad\td\tx --> y\t", "Bad\td\t\tx\ry"} {
		t.Run("import "+row, func(t *testing.T) {
			s, km, agents := glossaryNameStore(t)
			before, block := mustRead(t, km), mustRead(t, agents)
			_, changed, err := s.GlossaryImport(Umbrella, "Good\tvalid\n"+row+"\n", false)
			if !errors.Is(err, bulletfmt.ErrInvalid) || changed || !strings.Contains(err.Error(), "line 2") {
				t.Errorf("changed=%v err=%v, want ErrInvalid naming line 2 and no change", changed, err)
			}
			if mustRead(t, km) != before || mustRead(t, agents) != block {
				t.Error("refused batch changed knowledge or instructions")
			}
		})
	}
}

// A line break at the end of a definition loses nothing: it is trimmed, as
// knowledge add trims its body.
func TestGlossaryWriteTrimsTrailingLineBreak(t *testing.T) {
	s, km, _ := glossaryNameStore(t)
	if _, _, err := s.GlossaryWrite(Umbrella, Term{Name: "Worker", Definition: "an agent\n\n", Aliases: []string{"agent"}}, false, false); err != nil {
		t.Fatal(err)
	}
	if got := mustRead(t, km); !strings.Contains(got, "- **Worker** — an agent\n  - **Aliases:** agent\n") {
		t.Errorf("trailing break kept:\n%s", got)
	}
}

func TestAcceptedGlossaryNamesSurviveLaterWrites(t *testing.T) {
	for _, name := range []string{"Slot", "  Padded name  ", "Déploiement 日本語", "A:B - C — D", "<tag> [name] #1", "a\tb"} {
		for _, via := range []string{"write", "import"} {
			if via == "import" && strings.Contains(name, "\t") {
				continue // Tabs separate manifest columns.
			}
			t.Run(via+"/"+name, func(t *testing.T) {
				s, _, _ := glossaryNameStore(t)
				if via == "write" {
					got, _, err := s.GlossaryWrite(Umbrella, Term{Name: name, Definition: "original definition"}, false, false)
					if err != nil || got != strings.TrimSpace(name) {
						t.Fatalf("write name=%q err=%v", got, err)
					}
				} else if _, _, err := s.GlossaryImport(Umbrella, name+"\toriginal definition\n", false); err != nil {
					t.Fatal(err)
				}
				if _, _, err := s.GlossaryWrite(Umbrella, Term{Name: "Other", Definition: "later write"}, false, false); err != nil {
					t.Fatal(err)
				}
				if _, _, err := s.GlossaryImport(Umbrella, "Another\tlater import\n", false); err != nil {
					t.Fatal(err)
				}
				out, missing, err := s.GlossaryRead(Umbrella, []string{strings.TrimSpace(name), "Existing", "Other", "Another"})
				if err != nil || len(missing) != 0 || !strings.Contains(out, "original definition") {
					t.Fatalf("term lost after later writes: missing=%v err=%v\n%s", missing, err, out)
				}
			})
		}
	}
}

func hitFixture(t *testing.T) (Store, string) {
	t.Helper()
	s := lockedStore(t)
	km, _ := s.KnowledgePath(Umbrella)
	if err := os.WriteFile(km, []byte("# K\n\n## Arch\n\n- **bullet** — body <!-- 2026-01-01 -->\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return s, km
}

// Hit refuses a title that names no bullet and leaves no buffer row or sidecar
// entry; a known title still counts.
func TestHitRefusesUnknownBulletAndCountsKnownOne(t *testing.T) {
	s, _ := hitFixture(t)
	hp, _ := s.HitsPath(Umbrella)
	tp, _ := s.TierPath(Umbrella)
	for _, c := range []struct{ topic, title string }{{"Arch", "typo"}, {"Nope", "bullet"}} {
		_, err := s.Hit(Umbrella, c.topic, c.title)
		if !errors.Is(err, ErrNotFound) {
			t.Fatalf("hit %+v: err = %v, want ErrNotFound", c, err)
		}
		for _, p := range []string{hp, tp} {
			if _, serr := os.Stat(p); !os.IsNotExist(serr) {
				t.Fatalf("refused hit left %s (%v)", p, serr)
			}
		}
	}
	r, err := s.Hit(Umbrella, "Arch", "BULLET")
	if err != nil || r.Entry.Hits != 1 {
		t.Fatalf("known hit = %+v err=%v", r, err)
	}
}

// Both Add seams refuse the same invalid title and malformed date with the
// same error class (bulletfmt.ErrInvalid), and write nothing.
func TestAddRefusesInvalidTitleAndDate(t *testing.T) {
	s, km := hitFixture(t)
	want := mustRead(t, km)
	for _, c := range []struct{ name, title, date string }{
		{"star", "a*b", ""},
		{"newline", "a\nb", ""},
		{"stamp closer", "a --> b", ""},
		{"bad date", "ok", "2026-13-45"},
		{"short date", "ok", "26-1-1"},
	} {
		t.Run(c.name, func(t *testing.T) {
			_, err := s.Add(Umbrella, "Arch", c.title, "body", c.date, "")
			if !errors.Is(err, bulletfmt.ErrInvalid) {
				t.Fatalf("err = %v, want bulletfmt.ErrInvalid", err)
			}
			if got := mustRead(t, km); got != want {
				t.Fatalf("refused add wrote:\n%s", got)
			}
			if _, serr := os.Stat(filepath.Join(filepath.Dir(km), "knowledge-tier.json")); !os.IsNotExist(serr) {
				t.Fatalf("refused add touched the sidecar: %v", serr)
			}
		})
	}
}

// A write rebuilds the term entries but must keep every other line of the
// Glossary body: prose between terms and bullets that are not a term line.
func TestGlossaryWriteKeepsUnparsedLinesVerbatim(t *testing.T) {
	s := lockedStore(t)
	km, _ := s.KnowledgePath(Umbrella)
	body := "- **A** — a\n\nSee X.\n- **a*b** — d\n  indented under the odd bullet\n- **B** — b\n"
	if err := os.WriteFile(km, []byte("# K\n\n## Glossary\n\n"+body), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.GlossaryWrite(Umbrella, Term{Name: "C", Definition: "c"}, false, false); err != nil {
		t.Fatal(err)
	}
	got := mustRead(t, km)
	for _, want := range []string{"\nSee X.\n", "\n- **a*b** — d\n  indented under the odd bullet\n", "- **A** — a\n", "- **B** — b\n", "- **C** — c\n"} {
		if !strings.Contains(got, want) {
			t.Errorf("rewrite lost %q:\n%s", want, got)
		}
	}
	// Byte for byte: no blank line appears between the kept prose and the bullet.
	const kept = "\n\nSee X.\n- **a*b** — d\n  indented under the odd bullet\n\n- **B** — b\n"
	if !strings.Contains(got, kept) {
		t.Errorf("kept lines are not byte for byte, want %q in:\n%s", kept, got)
	}
	if strings.Contains(got, "a See X.") {
		t.Errorf("prose merged into A's definition:\n%s", got)
	}
	// A second write of the same content is a no-op: the layout is stable.
	if _, changed, err := s.GlossaryWrite(Umbrella, Term{Name: "C", Definition: "c"}, false, false); err != nil || changed {
		t.Fatalf("second write changed=%v err=%v", changed, err)
	}
}

// The dated-bullet grammar puts the stamp after the text, where the term parser
// reads it as definition: only the glossary verbs may write term content.
func TestBulletWritesRefuseTheGlossary(t *testing.T) {
	const md = "# K\n\n## Arch\n\n- **bullet** — body <!-- 2026-01-01 -->\n"
	const glossary = "\n## Glossary\n\n- **Worker** — a standing agent\n  - **Aliases:** _none_\n  <!-- 2026-01-01 -->\n"
	for _, tc := range []struct {
		name, md string
		write    func(Store) error
	}{
		{"add", md + glossary, func(s Store) error {
			_, err := s.Add(Umbrella, GlossaryTopic, "Slot", "a seat", "2026-01-02", "")
			return err
		}},
		{"amend", md + glossary, func(s Store) error {
			_, _, err := s.Amend(Umbrella, false, GlossaryTopic, "a standing agent", "in its own worktree")
			return err
		}},
		{"move a bullet", md + glossary, func(s Store) error {
			_, err := s.RenameTopic(Umbrella, "Arch", GlossaryTopic, "bullet")
			return err
		}},
		{"rename a topic", md, func(s Store) error {
			_, err := s.RenameTopic(Umbrella, "Arch", GlossaryTopic, "")
			return err
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := lockedStore(t)
			writeBullets(t, s, tc.md)
			if err := tc.write(s); !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "rota glossary write") {
				t.Errorf("err = %v, want ErrInvalid naming rota glossary write", err)
			}
			km, _ := s.KnowledgePath(Umbrella)
			if got := mustRead(t, km); got != tc.md {
				t.Errorf("file changed:\n%s", got)
			}
		})
	}
}

// A write that provides --not replaces the Not list; an empty value clears it
// and an omitted flag leaves it alone.
func TestGlossaryWriteNotsReplaceOrClear(t *testing.T) {
	s := lockedStore(t)
	km, _ := s.KnowledgePath(Umbrella)
	if err := os.WriteFile(km, []byte("# K\n\n## Glossary\n\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	write := func(nots []string, provided bool) string {
		t.Helper()
		if _, _, err := s.GlossaryWrite(Umbrella, Term{Name: "zterm", Definition: "d", Nots: nots}, false, provided); err != nil {
			t.Fatal(err)
		}
		return mustRead(t, km)
	}
	if got := write([]string{"X", "Y"}, true); !strings.Contains(got, "**Not:** X, Y") {
		t.Fatalf("initial Not missing:\n%s", got)
	}
	if got := write(nil, false); !strings.Contains(got, "**Not:** X, Y") {
		t.Fatalf("omitted --not must keep the list:\n%s", got)
	}
	if got := write([]string{"Z"}, true); !strings.Contains(got, "**Not:** Z") || strings.Contains(got, "X, Y") {
		t.Fatalf("--not Z must replace the list:\n%s", got)
	}
	if got := write(nil, true); strings.Contains(got, "**Not:**") {
		t.Fatalf("empty --not must clear the list:\n%s", got)
	}
}
