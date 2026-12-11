package knowledge

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestKnowledgeFencedExamplesStayLiteral(t *testing.T) {
	for _, fence := range []string{"```", "~~~"} {
		t.Run(fence, func(t *testing.T) {
			s := lockedStore(t)
			p, err := s.KnowledgePath(Umbrella)
			if err != nil {
				t.Fatal(err)
			}
			literal := fence + "md\n- **Example** — literal <!-- 2026-01-01 -->\n" + fence
			body := "## Arch\n\n" + literal + "\n\n- **Real** — entry <!-- 2026-01-01 -->\n  " + fence + "\n- nested\n\n  " + fence + "\n"
			if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
				t.Fatal(err)
			}
			stats, err := s.Stats()
			if err != nil || len(stats) != 1 || stats[0].Count != 1 {
				t.Fatalf("stats = %+v, %v; want one bullet", stats, err)
			}
			if _, err := s.TierSet(Umbrella, "Arch", "Real", Deprecated); err != nil {
				t.Fatal(err)
			}
			out, _, err := s.Query(Umbrella, []string{"Arch"}, QueryOpts{})
			if err != nil || !strings.Contains(out, literal) || strings.Contains(out, "nested") || strings.Contains(out, "provisional") {
				t.Fatalf("query must keep only the literal fence: %q, %v", out, err)
			}
			res, err := s.Add(Umbrella, "Arch", "Example", "added.", "2026-01-02", "")
			if err != nil || !res.Changed {
				t.Fatalf("add = %+v, %v; literal title must be free", res, err)
			}
		})
	}
}

// head is the heading as Query prints it above a body.
const head = "## Arch\n\n"

// A hand-wrapped bullet is hidden, selected and marked as one unit, wherever
// its stamp sits.
func TestQueryAppliesTierToWholeSpan(t *testing.T) {
	const keep = "- **Keep** — kept <!-- 2026-01-01 -->\n"
	const keepMarked = "- **Keep** — kept (provisional) <!-- 2026-01-01 -->\n"
	for _, tc := range []struct{ name, bullet, marked string }{
		{
			"stamp on first line",
			"- **Wrapped** — first <!-- 2026-01-01 -->\n  second\n\tthird\n",
			"- **Wrapped** — first (provisional) <!-- 2026-01-01 -->\n  second\n\tthird\n",
		},
		{
			"stamp on last line",
			"- **Wrapped** — first\n  second\n  third <!-- 2026-01-01 sha:abc1234 -->\n",
			"- **Wrapped** — first\n  second\n  third (provisional) <!-- 2026-01-01 sha:abc1234 -->\n",
		},
		{
			"stamp alone on last line",
			"- **Wrapped** —\n  body\n  <!-- 2026-01-01 -->\n",
			"- **Wrapped** —\n  body\n  (provisional) <!-- 2026-01-01 -->\n",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := lockedStore(t)
			p, err := s.KnowledgePath(Umbrella)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(p, []byte("## Arch\n"+tc.bullet+keep), 0o644); err != nil {
				t.Fatal(err)
			}
			query := func(o QueryOpts, want string) {
				t.Helper()
				out, _, err := s.Query(Umbrella, []string{"Arch"}, o)
				if err != nil || out != want {
					t.Errorf("Query(%+v) = %q, err=%v; want %q", o, out, err, want)
				}
			}
			query(QueryOpts{}, head+tc.marked+keepMarked)
			query(QueryOpts{Tier: Provisional}, head+tc.marked+keepMarked)
			if _, err := s.TierSet(Umbrella, "Arch", "Wrapped", Deprecated); err != nil {
				t.Fatal(err)
			}
			query(QueryOpts{}, head+keepMarked)
			query(QueryOpts{Tier: Deprecated}, head)
			query(QueryOpts{Tier: Deprecated, IncludeDeprecated: true}, head+tc.bullet)
		})
	}
}

// A bullet with no final stamp on its first or last line is not dated, so no
// tier filter touches it.
func TestQueryPrintsUndatedWrappedBulletUnchanged(t *testing.T) {
	s := lockedStore(t)
	p, err := s.KnowledgePath(Umbrella)
	if err != nil {
		t.Fatal(err)
	}
	const body = "- **Loose** — first\n  second\n\nprose\n"
	if err := os.WriteFile(p, []byte("## Arch\n"+body), 0o644); err != nil {
		t.Fatal(err)
	}
	out, _, err := s.Query(Umbrella, []string{"Arch"}, QueryOpts{Tier: Confirmed})
	if err != nil || out != head+body {
		t.Fatalf("Query = %q, err=%v; want %q", out, err, head+body)
	}
}

// A stamp broken across lines is no final stamp: the bullet stays undated.
func TestQueryLeavesSplitStampUndated(t *testing.T) {
	for _, body := range []string{
		"- **Split** — first <!--\n  2026-01-01 -->\n",
		"- **Split** — first\n  <!-- 2026-01-01\n  -->\n",
	} {
		s := lockedStore(t)
		p, err := s.KnowledgePath(Umbrella)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("## Arch\n"+body), 0o644); err != nil {
			t.Fatal(err)
		}
		out, _, err := s.Query(Umbrella, []string{"Arch"}, QueryOpts{})
		if err != nil || out != head+body {
			t.Errorf("Query = %q, err=%v; want %q", out, err, head+body)
		}
	}
}

// Path recall is the reference for which tiers a reader sees: a deprecated
// bullet is hidden, dated or not, so Query and PathEntries agree (#5242).
func TestQueryHidesUndatedDeprecatedBulletLikePathEntries(t *testing.T) {
	s := lockedStore(t)
	p, err := s.KnowledgePath(Umbrella)
	if err != nil {
		t.Fatal(err)
	}
	const bullet = `- **Old** — x <!-- paths: ["**"] -->` + "\n"
	if err := os.WriteFile(p, []byte("## Arch\n"+bullet), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := s.TierSet(Umbrella, "Arch", "Old", Deprecated); err != nil {
		t.Fatal(err)
	}
	out, _, err := s.Query(Umbrella, []string{"Arch"}, QueryOpts{})
	if err != nil || out != head {
		t.Fatalf("Query = %q, err=%v; want %q", out, err, head)
	}
	entries, err := s.PathEntries(filepath.Join(s.Root, "a.go"))
	if err != nil || len(entries) != 0 {
		t.Fatalf("PathEntries = %+v, err=%v; want none", entries, err)
	}
	out, _, err = s.Query(Umbrella, []string{"Arch"}, QueryOpts{IncludeDeprecated: true})
	if err != nil || out != head+bullet {
		t.Fatalf("Query --include-deprecated = %q, err=%v; want %q", out, err, head+bullet)
	}
}
