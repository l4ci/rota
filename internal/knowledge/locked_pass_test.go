package knowledge

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/l4ci/rota/internal/fsio"
)

// editDuringPausedHit puts an edit after title validation but before append.
// The existing markdown lock is the synchronization seam: if Hit owns it,
// release Hit before waiting for the edit; otherwise complete the edit first
// to reproduce the late append deterministically. No scheduler delay is needed.
func editDuringPausedHit(t *testing.T, s Store, edit func() error) HitResult {
	t.Helper()
	entered, release := make(chan struct{}), make(chan struct{})
	hitStore := s
	hitStore.Today = func() time.Time {
		close(entered)
		<-release
		return time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC)
	}
	type result struct {
		hit HitResult
		err error
	}
	done := make(chan result, 1)
	go func() {
		hit, err := hitStore.Hit(Umbrella, "Arch", "bullet")
		done <- result{hit, err}
	}()
	<-entered
	var once sync.Once
	unpause := func() { once.Do(func() { close(release) }) }
	joined := false
	defer func() {
		unpause()
		if !joined {
			<-done
		}
	}()
	km, err := s.KnowledgePath(Umbrella)
	if err != nil {
		t.Fatal(err)
	}
	unlock, available, err := fsio.TryLock(fsio.LockPath(km))
	if err != nil {
		t.Fatal(err)
	}
	if available {
		unlock()
		if err := edit(); err != nil {
			t.Fatal(err)
		}
		unpause()
	} else {
		edited := make(chan error, 1)
		go func() { edited <- edit() }()
		unpause()
		if err := <-edited; err != nil {
			t.Fatal(err)
		}
	}
	r := <-done
	joined = true
	if r.err != nil {
		t.Fatal(r.err)
	}
	return r.hit
}

func TestHitRacingRemovalDoesNotOutliveOwner(t *testing.T) {
	s := lockedStore(t)
	hit := editDuringPausedHit(t, s, func() error {
		_, err := s.Remove(Umbrella, "Arch", "bullet")
		return err
	})
	if hit.Entry.Hits != 1 || !hit.Changed {
		t.Fatalf("accepted hit = %+v, want one hit", hit)
	}
	if _, err := s.FoldHits(Umbrella); err != nil {
		t.Fatal(err)
	}
	rows, err := s.TierList(Umbrella, "")
	if err != nil || len(rows) != 0 {
		t.Fatalf("removed owner has effective tier records: %+v, err=%v", rows, err)
	}
	sc, err := LoadSidecar(mustTier(t, s))
	if err != nil {
		t.Fatal(err)
	}
	if rows, err := sc.List(""); err != nil || len(rows) != 0 {
		t.Fatalf("removed owner has persisted tier records: %+v, err=%v", rows, err)
	}
	if _, err := s.Hit(Umbrella, "Arch", "bullet"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("hit after removal = %v, want ErrNotFound", err)
	}
	if _, err := s.Add(Umbrella, "Arch", "bullet", "replacement", "2026-01-03", ""); err != nil {
		t.Fatal(err)
	}
	e, found, err := s.TierGet(Umbrella, "Arch", "bullet")
	if err != nil || !found || e.Hits != 0 || e.Tier != Provisional {
		t.Fatalf("reused identity inherited predecessor: %+v, found=%v err=%v", e, found, err)
	}
}

// Contract note (hit, tier set, contradiction add): the port reads the value it
// reports in the same locked pass as the write, so concurrent writers never see
// each other's result. If a value were read after the lock was released, two
// callers could report the same count, or two could claim the one change.

func lockedStore(t *testing.T) Store {
	t.Helper()
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, ".rota"), 0o755); err != nil {
		t.Fatal(err)
	}
	// Hit refuses a title no bullet owns, so every store starts with one.
	km := "# K\n\n## Arch\n\n- **bullet** — body <!-- 2026-01-01 -->\n"
	if err := os.WriteFile(filepath.Join(root, ".rota", "KNOWLEDGE.md"), []byte(km), 0o644); err != nil {
		t.Fatal(err)
	}
	return Store{Root: root}
}

func parallel(n int, f func(i int)) {
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) { defer wg.Done(); f(i) }(i)
	}
	wg.Wait()
}

func TestHitReportsItsOwnCountUnderConcurrency(t *testing.T) {
	s := lockedStore(t)
	const n = 12
	hits := make([]int, n)
	parallel(n, func(i int) {
		r, err := s.Hit(Umbrella, "Arch", "bullet")
		if err != nil {
			t.Error(err)
			return
		}
		hits[i] = r.Entry.Hits
	})
	sort.Ints(hits)
	for i, h := range hits {
		if h != i+1 {
			t.Fatalf("reported hits %v, want 1..%d each exactly once", hits, n)
		}
	}
}

func TestTierSetReportsExactlyOneChangeUnderConcurrency(t *testing.T) {
	s := lockedStore(t)
	const n = 12
	changed := 0
	var mu sync.Mutex
	parallel(n, func(int) {
		res, err := s.TierSet(Umbrella, "Arch", "bullet", Confirmed)
		if err != nil {
			t.Error(err)
			return
		}
		if res.Changed {
			mu.Lock()
			changed++
			mu.Unlock()
		}
	})
	if changed != 1 {
		t.Fatalf("%d callers reported changed=true, want exactly 1", changed)
	}
}

func TestContradictionAddReportsItsOwnQueueLengthUnderConcurrency(t *testing.T) {
	s := lockedStore(t)
	const n = 12
	lens := make([]int, n)
	parallel(n, func(i int) {
		l, err := s.AddContradiction("Arch", "bullet", "text")
		if err != nil {
			t.Error(err)
			return
		}
		lens[i] = l
	})
	sort.Ints(lens)
	for i, l := range lens {
		if l != i+1 {
			t.Fatalf("reported queue lengths %v, want 1..%d each exactly once", lens, n)
		}
	}
}

func TestRenameTopicMovesEveryBulletUnderConcurrency(t *testing.T) {
	s := lockedStore(t)
	const n = 16
	km, _ := s.KnowledgePath(Umbrella)
	var sb strings.Builder
	sb.WriteString("# Knowledge\n\n## Old\n\n")
	for i := 0; i < n; i++ {
		fmt.Fprintf(&sb, "- **b%02d** — body %d\n", i, i)
	}
	sb.WriteString("\n## Old: New\n")
	if err := os.WriteFile(km, []byte(sb.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < n; i++ {
		if _, err := s.TierSet(Umbrella, "Old", fmt.Sprintf("b%02d", i), Confirmed); err != nil {
			t.Fatal(err)
		}
	}
	parallel(n, func(i int) {
		r, err := s.RenameTopic(Umbrella, "Old", "Old: New", fmt.Sprintf("b%02d", i))
		if err != nil || !r.Changed {
			t.Errorf("b%02d: changed=%v err=%v", i, r.Changed, err)
		}
	})
	got, _ := os.ReadFile(km)
	oldStart := strings.Index(string(got), "## Old\n")
	newStart := strings.Index(string(got), "## Old: New")
	if oldStart < 0 || newStart < 0 || oldStart > newStart {
		t.Fatalf("headings missing or reordered:\n%s", got)
	}
	if left := string(got)[oldStart:newStart]; strings.Contains(left, "- **") {
		t.Errorf("bullets left under Old:\n%s", left)
	}
	sc, err := LoadSidecar(mustTier(t, s))
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < n; i++ {
		title := fmt.Sprintf("b%02d", i)
		if !strings.Contains(string(got)[newStart:], "**"+title+"**") {
			t.Errorf("%s not moved in markdown", title)
		}
		if _, ok, _ := sc.Get("Old: New", title); !ok {
			t.Errorf("%s not re-keyed under Old: New", title)
		}
		if _, ok, _ := sc.Get("Old", title); ok {
			t.Errorf("%s still keyed under Old", title)
		}
	}
	if m, _ := filepath.Glob(km + ".*.tmp"); len(m) != 0 {
		t.Errorf("stray temp files: %v", m)
	}
}

func mustTier(t *testing.T, s Store) string {
	t.Helper()
	p, err := s.TierPath(Umbrella)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestGlossaryWriteKeepsEveryTermUnderConcurrency(t *testing.T) {
	s := lockedStore(t)
	const n = 12
	km, _ := s.KnowledgePath(Umbrella)
	if err := os.WriteFile(km, []byte("# Knowledge\n\n## Glossary\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	parallel(n, func(i int) {
		if _, _, err := s.GlossaryWrite(Umbrella, Term{Name: fmt.Sprintf("term%02d", i), Definition: "d"}, false, false); err != nil {
			t.Error(err)
		}
	})
	got, _ := os.ReadFile(km)
	for i := 0; i < n; i++ {
		if !strings.Contains(string(got), fmt.Sprintf("term%02d", i)) {
			t.Errorf("term%02d lost:\n%s", i, got)
		}
	}
}

func TestHitRacingIdentityEditFollowsSurvivingOwner(t *testing.T) {
	for _, tc := range []struct {
		name, topic, title, tier string
		priorHits                int
		edit                     func(Store) error
	}{
		{"rename topic", "New", "bullet", Provisional, 0, func(s Store) error {
			_, err := s.RenameTopic(Umbrella, "Arch", "New", "")
			return err
		}},
		{"move bullet", "Destination", "bullet", Confirmed, 2, func(s Store) error {
			_, err := s.RenameTopic(Umbrella, "Arch", "Destination", "bullet")
			return err
		}},
		{"retitle", "Arch", "new", Confirmed, 2, func(s Store) error {
			_, err := s.Replace(Umbrella, "Arch", "**bullet**", "**new**")
			return err
		}},
		{"manual override", "Arch", "bullet", Provisional, 2, func(s Store) error {
			r, err := s.TierSet(Umbrella, "Arch", "bullet", Provisional)
			if err == nil && (r.Previous != Confirmed || !r.Changed) {
				return fmt.Errorf("override = %+v, want previous confirmed and changed", r)
			}
			return err
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := lockedStore(t)
			km, _ := s.KnowledgePath(Umbrella)
			if err := os.WriteFile(km, []byte("# K\n\n## Arch\n\n- **bullet** — body\n\n## Destination\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			for range tc.priorHits {
				if _, err := s.Hit(Umbrella, "Arch", "bullet"); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := s.FoldHits(Umbrella); err != nil {
				t.Fatal(err)
			}
			hit := editDuringPausedHit(t, s, func() error { return tc.edit(s) })
			if hit.Entry.Hits != tc.priorHits+1 || hit.Promoted != (tc.priorHits == 2) {
				t.Fatalf("accepted hit = %+v, want hits=%d and promotion=%v", hit, tc.priorHits+1, tc.priorHits == 2)
			}
			if _, err := s.FoldHits(Umbrella); err != nil {
				t.Fatal(err)
			}
			check := func(rows []Entry, err error) {
				t.Helper()
				if err != nil || len(rows) != 1 {
					t.Fatalf("surviving records = %+v, err=%v, want one owner", rows, err)
				}
				e := rows[0]
				if e.Topic != tc.topic || e.Title != tc.title || e.Hits != tc.priorHits+1 || e.Tier != tc.tier {
					t.Fatalf("surviving owner = %+v, want %s/%s hits=%d tier=%s", e, tc.topic, tc.title, tc.priorHits+1, tc.tier)
				}
			}
			check(s.TierList(Umbrella, ""))
			sc, err := LoadSidecar(mustTier(t, s))
			if err != nil {
				t.Fatal(err)
			}
			check(sc.List(""))
			if tc.topic != "Arch" || tc.title != "bullet" {
				if _, err := s.Hit(Umbrella, "Arch", "bullet"); !errors.Is(err, ErrNotFound) {
					t.Fatalf("hit on old identity = %v, want ErrNotFound", err)
				}
			}
		})
	}
}
