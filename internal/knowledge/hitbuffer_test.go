package knowledge

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/l4ci/rota/internal/jsonx"
	"testing"
	"time"
)

func TestHitBuffersAndLeavesTrackedSidecarAlone(t *testing.T) {
	s := lockedStore(t)
	for i := 1; i <= 3; i++ {
		r, err := s.Hit(Umbrella, "Arch", "bullet")
		if err != nil {
			t.Fatal(err)
		}
		if r.Entry.Hits != i {
			t.Fatalf("hit %d reported %d", i, r.Entry.Hits)
		}
		if i == 3 && (!r.Promoted || r.Entry.Tier != Confirmed) {
			t.Fatalf("third hit should promote: %+v", r)
		}
	}
	sidecar, _ := s.TierPath(Umbrella)
	if _, err := os.Stat(sidecar); !os.IsNotExist(err) {
		t.Fatalf("hit wrote the tracked sidecar: %v", err)
	}
	// Reads see the buffered hits without writing.
	e, ok, err := s.TierGet(Umbrella, "Arch", "bullet")
	if err != nil || !ok || e.Hits != 3 || e.Tier != Confirmed {
		t.Fatalf("tier get = %+v ok=%v err=%v", e, ok, err)
	}
	if _, err := os.Stat(sidecar); !os.IsNotExist(err) {
		t.Fatalf("tier get wrote the tracked sidecar: %v", err)
	}
}

func TestFoldHitsAppliesBufferOnceAndEmptiesIt(t *testing.T) {
	s := lockedStore(t)
	for i := 0; i < 2; i++ {
		if _, err := s.Hit(Umbrella, "Arch", "bullet"); err != nil {
			t.Fatal(err)
		}
	}
	res, err := s.FoldHits(Umbrella)
	if err != nil || res.Hits != 2 || !res.Changed {
		t.Fatalf("fold = %+v err=%v", res, err)
	}
	sidecar, _ := s.TierPath(Umbrella)
	sc, err := LoadSidecar(sidecar)
	if err != nil {
		t.Fatal(err)
	}
	if e, _, _ := sc.Get("Arch", "bullet"); e.Hits != 2 || e.Tier != Provisional {
		t.Fatalf("folded entry = %+v", e)
	}
	hp, _ := s.HitsPath(Umbrella)
	if _, err := os.Stat(hp); !os.IsNotExist(err) {
		t.Fatalf("buffer not emptied: %v", err)
	}
	if res, err := s.FoldHits(Umbrella); err != nil || res.Changed {
		t.Fatalf("second fold = %+v err=%v", res, err)
	}
}

func TestHitBufferHonoursContradictionQueue(t *testing.T) {
	s := lockedStore(t)
	if _, err := s.AddContradiction("Arch", "bullet", "wrong"); err != nil {
		t.Fatal(err)
	}
	var r HitResult
	var err error
	for i := 0; i < 3; i++ {
		if r, err = s.Hit(Umbrella, "Arch", "bullet"); err != nil {
			t.Fatal(err)
		}
	}
	if r.Promoted || !r.PromotionBlocked || r.Entry.Tier != Provisional {
		t.Fatalf("contradicted bullet promoted: %+v", r)
	}
	if _, err := s.FoldHits(Umbrella); err != nil {
		t.Fatal(err)
	}
	p, _ := s.TierPath(Umbrella)
	sc, _ := LoadSidecar(p)
	if e, _, _ := sc.Get("Arch", "bullet"); e.Tier != Provisional || e.Hits != 3 {
		t.Fatalf("folded = %+v", e)
	}
}

func TestTierReadsNeverWriteTrackedSidecar(t *testing.T) {
	root := t.TempDir()
	os.MkdirAll(filepath.Join(root, ".rota"), 0o777)
	os.WriteFile(filepath.Join(root, ".rota", "KNOWLEDGE.md"), []byte("# K\n\n## Arch\n\n- **Old** — legacy <!-- 2026-01-01 -->\n"), 0o666)
	s := Store{Root: root}
	if _, _, err := s.TierGet(Umbrella, "Arch", "Old"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.TierList(Umbrella, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, ".rota", "knowledge-tier.json")); !os.IsNotExist(err) {
		t.Fatalf("a tier read wrote the sidecar: %v", err)
	}
}

func TestTierSetFoldsBufferedHitsFirst(t *testing.T) {
	s := lockedStore(t)
	for i := 0; i < 3; i++ {
		if _, err := s.Hit(Umbrella, "Arch", "bullet"); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.TierSet(Umbrella, "Arch", "bullet", Provisional); err != nil {
		t.Fatal(err)
	}
	e, _, err := s.TierGet(Umbrella, "Arch", "bullet")
	if err != nil || e.Tier != Provisional || e.Hits != 3 {
		t.Fatalf("demoted bullet read back as %+v err=%v", e, err)
	}
}

// crashedFold leaves what a fold that wrote the sidecar and died before
// os.Remove leaves behind: the claimed buffer, with the sidecar marking it.
func crashedFold(t *testing.T, s Store, n int) {
	t.Helper()
	for i := 0; i < n; i++ {
		if _, err := s.Hit(Umbrella, "Arch", "bullet"); err != nil {
			t.Fatal(err)
		}
	}
	hp, _ := s.HitsPath(Umbrella)
	claimed, err := claim(hp)
	if err != nil || claimed == "" {
		t.Fatalf("claim = %q err=%v", claimed, err)
	}
	p, _ := s.TierPath(Umbrella)
	if err := Update(p, func(sc *Sidecar) (bool, error) {
		hits, _, _ := readPending(claimed)
		for _, h := range hits {
			sc.Bump(h.Topic, h.Title, h.Date)
		}
		sc.obj.Set(foldedKey, filepath.Base(claimed))
		return true, nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestFoldHitsAfterCrashDoesNotDoubleCount(t *testing.T) {
	s := lockedStore(t)
	crashedFold(t, s, 2)
	if _, err := s.Hit(Umbrella, "Arch", "bullet"); err != nil { // arrives after the crash
		t.Fatal(err)
	}
	if e, ok, err := s.TierGet(Umbrella, "Arch", "bullet"); err != nil || !ok || e.Hits != 3 {
		t.Fatalf("read after crash = %+v ok=%v err=%v", e, ok, err)
	}
	res, err := s.FoldHits(Umbrella)
	if err != nil || res.Hits != 1 {
		t.Fatalf("fold = %+v err=%v", res, err)
	}
	p, _ := s.TierPath(Umbrella)
	sc, err := LoadSidecar(p)
	if err != nil {
		t.Fatal(err)
	}
	if e, _, _ := sc.Get("Arch", "bullet"); e.Hits != 3 {
		t.Fatalf("hits = %d, want 3", e.Hits)
	}
	if foldedMark(sc) != "" {
		t.Fatalf("mark left in tracked sidecar: %q", foldedMark(sc))
	}
	hp, _ := s.HitsPath(Umbrella)
	if left, _ := claimedBuffers(hp); len(left) != 0 {
		t.Fatalf("claimed buffer left: %v", left)
	}
}

func TestFoldHitsRecoveryOnlyReportsChanged(t *testing.T) {
	s := lockedStore(t)
	crashedFold(t, s, 2) // sidecar holds the hits and the mark; the claimed file is left
	res, err := s.FoldHits(Umbrella)
	if err != nil {
		t.Fatal(err)
	}
	if !res.Changed || res.Hits != 0 {
		t.Fatalf("fold = %+v, want Changed=true Hits=0 (the mark was cleared from the tracked sidecar)", res)
	}
}

func TestFoldHitsReplaysClaimedBufferTheSidecarNeverGot(t *testing.T) {
	s := lockedStore(t)
	for i := 0; i < 2; i++ {
		if _, err := s.Hit(Umbrella, "Arch", "bullet"); err != nil {
			t.Fatal(err)
		}
	}
	hp, _ := s.HitsPath(Umbrella)
	if _, err := claim(hp); err != nil { // died right after the claim
		t.Fatal(err)
	}
	if res, err := s.FoldHits(Umbrella); err != nil || res.Hits != 2 {
		t.Fatalf("fold = %+v err=%v", res, err)
	}
	if e, _, _ := s.TierGet(Umbrella, "Arch", "bullet"); e.Hits != 2 {
		t.Fatalf("hits = %d, want 2", e.Hits)
	}
}

func TestFoldHitsCountsMalformedBufferLines(t *testing.T) {
	s := lockedStore(t)
	if _, err := s.Hit(Umbrella, "Arch", "bullet"); err != nil {
		t.Fatal(err)
	}
	hp, _ := s.HitsPath(Umbrella)
	f, err := os.OpenFile(hp, os.O_APPEND|os.O_WRONLY, 0o666)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString("{\"topic\":\"Arch\",\"ti\n\n{\"topic\":\"\",\"title\":\"x\"}\n"); err != nil {
		t.Fatal(err)
	}
	f.Close()
	res, err := s.FoldHits(Umbrella)
	if err != nil || res.Hits != 1 || res.Skipped != 2 {
		t.Fatalf("fold = %+v err=%v, want 1 hit and 2 skipped (blank line is not malformed)", res, err)
	}
}

// A hit buffered under the old title must be folded before Replace re-keys the
// sidecar, or it lands under a title no bullet carries.
func TestReplaceRetitleFoldsBufferedHitsFirst(t *testing.T) {
	s := lockedStore(t)
	km, _ := s.KnowledgePath(Umbrella)
	if err := os.WriteFile(km, []byte("# Knowledge\n\n## Arch\n\n- **old** — body\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// No sidecar exists yet: both hits are still buffered under the old title.
	for range 2 {
		if _, err := s.Hit(Umbrella, "Arch", "old"); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.Replace(Umbrella, "Arch", "**old**", "**new**"); err != nil {
		t.Fatal(err)
	}
	sc, err := LoadSidecar(mustTier(t, s))
	if err != nil {
		t.Fatal(err)
	}
	if e, ok, _ := sc.Get("Arch", "new"); !ok || e.Hits != 2 {
		t.Errorf("hits not carried to the new title: %+v ok=%v", e, ok)
	}
	if _, ok, _ := sc.Get("Arch", "old"); ok {
		t.Error("hits still keyed under the old title")
	}
	hp, _ := s.HitsPath(Umbrella)
	if _, err := os.Stat(hp); !os.IsNotExist(err) {
		t.Errorf("buffer not emptied: %v", err)
	}
}

// Hits appended while folds run are each counted exactly once: none is lost
// to a removed buffer and none is replayed.
func TestFoldHitsRacingConcurrentHitsCountsEachOnce(t *testing.T) {
	s := lockedStore(t)
	const n = 20
	parallel(n, func(i int) {
		if _, err := s.Hit(Umbrella, "Arch", "bullet"); err != nil {
			t.Error(err)
		}
		if i%4 == 0 {
			if _, err := s.FoldHits(Umbrella); err != nil {
				t.Error(err)
			}
		}
	})
	if _, err := s.FoldHits(Umbrella); err != nil {
		t.Fatal(err)
	}
	e, _, err := s.TierGet(Umbrella, "Arch", "bullet")
	if err != nil || e.Hits != n {
		t.Fatalf("hits = %d err=%v, want %d", e.Hits, err, n)
	}
}

func TestClaimedBuffersFoundUnderMetacharacterRoot(t *testing.T) {
	root := filepath.Join(t.TempDir(), "repo[1]*?")
	if err := os.MkdirAll(filepath.Join(root, ".rota"), 0o755); err != nil {
		t.Fatal(err)
	}
	s := Store{Root: root}
	if err := os.WriteFile(filepath.Join(root, ".rota", "KNOWLEDGE.md"), []byte("## Arch\n\n- **bullet** — body <!-- 2026-01-01 -->\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	crashedFold(t, s, 2)
	hp, _ := s.HitsPath(Umbrella)
	claimed, err := claimedBuffers(hp)
	if err != nil || len(claimed) != 1 {
		t.Fatalf("claimedBuffers = %v err=%v, want the one claimed buffer", claimed, err)
	}
}

func TestAddContradictionStampsInjectedClock(t *testing.T) {
	s := lockedStore(t)
	s.Now = func() time.Time { return time.Date(2031, 4, 5, 9, 30, 0, 0, time.UTC) }
	if _, err := s.AddContradiction("Arch", "bullet", "wrong"); err != nil {
		t.Fatal(err)
	}
	list, err := s.Contradictions()
	if err != nil || len(list) != 1 || !strings.HasPrefix(list[0].LoggedAt, "2031-04-05T09:30:00") {
		t.Fatalf("loggedAt not from the injected clock: %+v %v", list, err)
	}
}

func TestPromoteThresholdReadsTheInjectedConfig(t *testing.T) {
	v, err := jsonx.Decode([]byte(`{"learn":{"promoteThreshold":4}}`))
	if err != nil {
		t.Fatal(err)
	}
	s := Store{Root: t.TempDir(), Config: func(string) any { return v }}
	if got := s.PromoteThreshold(); got != 4 {
		t.Fatalf("threshold %d, want 4", got)
	}
}

// A hit line over bufio.Scanner's 64KB cap must not fail the whole read.
func TestReadPendingSurvivesLongLine(t *testing.T) {
	p := filepath.Join(t.TempDir(), HitsFile)
	if err := appendPending(p, pendingHit{Topic: "Arch", Title: strings.Repeat("x", 100<<10), Date: "2026-01-01"}); err != nil {
		t.Fatal(err)
	}
	if err := appendPending(p, pendingHit{Topic: "Arch", Title: "after", Date: "2026-01-01"}); err != nil {
		t.Fatal(err)
	}
	hits, skipped, err := readPending(p)
	if err != nil || len(hits) != 2 || skipped != 0 {
		t.Fatalf("hits=%d skipped=%d err=%v", len(hits), skipped, err)
	}
}

func TestPartialFoldRecoveryKeepsDeferredHits(t *testing.T) {
	for _, rewritten := range []bool{false, true} {
		t.Run(fmt.Sprintf("buffer-rewritten-%v", rewritten), func(t *testing.T) {
			s := lockedStore(t)
			writeBullets(t, s, "## Safe\n\n- **Known** — safe\n")
			p := mustTier(t, s)
			// Safe hits are persisted, but cleanup may have stopped on either side of
			// the atomic claimed-file rewrite. Both states have the same receipt.
			raw := `{"version":2,"entries":{"U2FmZQ.S25vd24":{"tier":"confirmed","hits":4}},"legacyEntries":{"A::B::C":{"tier":"deprecated","hits":7}},"foldedBuffer":{"name":"knowledge-hits.jsonl.saved.folding","pending":[{"topic":"A::B","title":"C","date":"2026-01-01"}]}}`
			if err := os.WriteFile(p, []byte(raw), 0o644); err != nil {
				t.Fatal(err)
			}
			hp, _ := s.HitsPath(Umbrella)
			claimed := hp + ".saved.folding"
			if !rewritten {
				for range 2 {
					if err := appendPending(claimed, pendingHit{Topic: "Safe", Title: "Known", Date: "2026-01-01"}); err != nil {
						t.Fatal(err)
					}
				}
			}
			if err := appendPending(claimed, pendingHit{Topic: "A::B", Title: "C", Date: "2026-01-01"}); err != nil {
				t.Fatal(err)
			}
			check := func() {
				t.Helper()
				e, found, err := s.TierGet(Umbrella, "Safe", "Known")
				if err != nil || !found || e.Hits != 4 {
					t.Fatalf("applied hits replayed: %+v found=%v err=%v", e, found, err)
				}
			}
			check()
			res, err := s.FoldHits(Umbrella)
			if err != nil || res.Hits != 0 || !res.Changed {
				t.Fatalf("recover partial fold: %+v err=%v", res, err)
			}
			check()
			pending, skipped, err := readPending(claimed)
			if err != nil || skipped != 0 || len(pending) != 1 || pending[0] != (pendingHit{Topic: "A::B", Title: "C", Date: "2026-01-01"}) {
				t.Fatalf("remainder lost: %+v skipped=%d err=%v", pending, skipped, err)
			}
			b, err := os.ReadFile(p)
			if err != nil || strings.Contains(string(b), `"foldedBuffer"`) {
				t.Fatalf("receipt not cleared: %s err=%v", b, err)
			}
			res, err = s.FoldHits(Umbrella)
			if err != nil || res.Hits != 0 || res.Changed {
				t.Fatalf("second recovery: %+v err=%v", res, err)
			}
		})
	}
}

// A bullet removed or retitled through git leaves its buffered hits without an
// owner: counting them would track a title no verb can remove.
func TestFoldHitsDropsHitsWithoutABullet(t *testing.T) {
	s := lockedStore(t)
	writeBullets(t, s, "## Arch\n\n- **bullet** — a\n- **Gone** — b\n\n## Old\n\n- **Moved** — c\n")
	for _, h := range [][2]string{{"Arch", "bullet"}, {"Arch", "Gone"}, {"Old", "Moved"}, {"Arch", "bullet"}} {
		if _, err := s.Hit(Umbrella, h[0], h[1]); err != nil {
			t.Fatal(err)
		}
	}
	// The pull: one bullet gone, its topic-mate recased, one topic gone.
	writeBullets(t, s, "## Arch\n\n- **Bullet** — a\n")
	check := func(when string) {
		t.Helper()
		list, err := s.TierList(Umbrella, "")
		if err != nil || len(list) != 1 || list[0].Title != "Bullet" || list[0].Hits != 2 {
			t.Errorf("%s: records = %+v err=%v, want only Bullet with 2 hits", when, list, err)
		}
	}
	check("buffered")
	res, err := s.FoldHits(Umbrella)
	if err != nil || res.Hits != 2 || res.Dropped != 2 {
		t.Errorf("fold = %+v err=%v, want 2 hits and 2 dropped", res, err)
	}
	check("folded")
	if res, err := s.FoldHits(Umbrella); err != nil || res != (FoldResult{}) {
		t.Errorf("second fold = %+v err=%v, want nothing left", res, err)
	}
}

func TestClaimPreservesLiveBufferOnRenameFailure(t *testing.T) {
	// The live basename fits the filesystem limit; adding the unique claim
	// suffix exceeds it. This makes the real rename fail without a test seam.
	hp := filepath.Join(t.TempDir(), strings.Repeat("h", 240))
	if err := appendPending(hp, pendingHit{Topic: "Arch", Title: "before", Date: "2026-01-01"}); err != nil {
		t.Fatal(err)
	}
	claimed, err := claim(hp)
	var renameErr *os.LinkError
	if claimed != "" || !errors.As(err, &renameErr) || renameErr.Op != "rename" {
		t.Fatalf("claim must return the rename failure: claimed=%q err=%T %v", claimed, err, err)
	}
	if err := appendPending(hp, pendingHit{Topic: "Arch", Title: "after", Date: "2026-01-01"}); err != nil {
		t.Fatal(err)
	}
	hits, skipped, err := readPending(hp)
	if err != nil || skipped != 0 || len(hits) != 2 || hits[0].Title != "before" || hits[1].Title != "after" {
		t.Fatalf("live hits after failed claim: %+v skipped=%d err=%v", hits, skipped, err)
	}
}
