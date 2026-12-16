package knowledge

import (
	"errors"
	"os"
	"testing"

	"github.com/l4ci/rota/internal/bulletedit"
)

// Replace and bullet-mode rename refuse a title the target topic already
// holds, in any case, and leave the knowledge file and tier sidecar as they were.
func TestRetitleAndMoveRefuseATakenTitle(t *testing.T) {
	const md = "## A\n\n- **One** — a\n- **Two** — b\n- plain c\n\n## B\n\n- **ONE** — d\n"
	cases := map[string]func(Store) error{
		"replace":            func(s Store) error { _, err := s.Replace("", "A", "**One**", "**Two**"); return err },
		"replace other case": func(s Store) error { _, err := s.Replace("", "A", "**One**", "**tWO**"); return err },
		"replace untitled":   func(s Store) error { _, err := s.Replace("", "A", "plain", "**Two**"); return err },
		"move":               func(s Store) error { _, err := s.RenameTopic("", "A", "B", "one"); return err },
		"rename topic":       func(s Store) error { _, err := s.RenameTopic("", "A", "B", ""); return err },
	}
	for name, run := range cases {
		t.Run(name, func(t *testing.T) {
			s := lockedStore(t)
			writeBullets(t, s, md)
			if _, err := s.AddContradiction("A", "One", "pending"); err != nil {
				t.Fatal(err)
			}
			queue := mustRead(t, s.queuePath())
			for _, b := range [][3]string{{"A", "One", Confirmed}, {"A", "Two", Deprecated}, {"B", "ONE", Deprecated}} {
				if _, err := s.TierSet("", b[0], b[1], b[2]); err != nil {
					t.Fatal(err)
				}
			}
			// A buffered hit: a refusal must not fold it into the sidecar.
			if _, err := s.Hit("", "A", "One"); err != nil {
				t.Fatal(err)
			}
			km, _ := s.KnowledgePath("")
			sc, _ := s.TierPath("")
			before, tiers := mustRead(t, km), mustRead(t, sc)
			if err := run(s); !errors.Is(err, ErrExists) {
				t.Fatalf("err = %v, want ErrExists", err)
			}
			if got := mustRead(t, km); got != before {
				t.Errorf("knowledge file changed:\n%s", got)
			}
			if got, err := os.ReadFile(sc); err != nil || string(got) != tiers {
				t.Errorf("tier sidecar changed (%v):\n%s", err, got)
			}
			if got := mustRead(t, s.queuePath()); got != queue {
				t.Errorf("contradiction queue changed on refused edit:\n%s", got)
			}
		})
	}
}

// A case change in place is not a second title, even beside twins already on disk.
func TestReplaceAllowsCaseChangeInPlace(t *testing.T) {
	for _, md := range []string{"## A\n\n- **One** — a\n", "## A\n\n- **One** — a\n- **ONE** — b\n"} {
		s := lockedStore(t)
		writeBullets(t, s, md)
		res, err := s.Replace("", "A", "**One**", "**one**")
		if err != nil || !res.Changed {
			t.Errorf("%q: replace = %+v, %v; want a change", md, res, err)
		}
	}
}

// Replace with old equal to new is a no-op in both stores: it selects nothing,
// so a fragment no bullet holds is no error.
func TestReplaceOldEqualsNewIsNoOp(t *testing.T) {
	s := lockedStore(t)
	writeBullets(t, s, "## A\n\n- **One** — a\n")
	res, err := s.Replace("", "A", "absent", "absent")
	if err != nil || res.Changed {
		t.Fatalf("replace = %+v, %v", res, err)
	}
}

// The shared hit table (bulletedit.HitCases) gives the local store the same
// answers as the fake adapter and the external store.
func TestHitSharedCases(t *testing.T) {
	md := "## Arch\n\n"
	for _, title := range bulletedit.HitBullets {
		md += "- **" + title + "** — body <!-- 2026-01-01 -->\n"
	}
	for _, tc := range bulletedit.HitCases {
		t.Run(tc.Name, func(t *testing.T) {
			s := lockedStore(t)
			writeBullets(t, s, md)
			res, err := s.Hit("", "Arch", tc.Typed)
			if !errors.Is(err, tc.Err) {
				t.Fatalf("err = %v, want %v", err, tc.Err)
			}
			if tc.Err == nil && res.Entry.Title != tc.Stored {
				t.Fatalf("title = %q, want %q", res.Entry.Title, tc.Stored)
			}
		})
	}
}

// The shared add table (bulletedit.AddCases) gives the local store the same
// Stored answers as the fake adapter and the external store.
func TestAddSharedCases(t *testing.T) {
	md := "## Arch\n\n"
	for _, title := range bulletedit.HitBullets {
		md += "- **" + title + "** — body <!-- 2026-01-01 -->\n"
	}
	for _, tc := range bulletedit.AddCases {
		t.Run(tc.Name, func(t *testing.T) {
			s := lockedStore(t)
			writeBullets(t, s, md)
			km, err := s.KnowledgePath(Umbrella)
			if err != nil {
				t.Fatal(err)
			}
			top, err := s.openTopic("", km, "Arch", false)
			if err != nil {
				t.Fatal(err)
			}
			res, err := bulletedit.Add(top, tc.Typed, "- **"+tc.Typed+"** — x", "")
			if err != nil || res.Changed || res.Stored != tc.Stored {
				t.Fatalf("Add = %+v, %v; want stored %q", res, err, tc.Stored)
			}
		})
	}
}
