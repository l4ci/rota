package round

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/l4ci/rota/internal/backlog"
	"github.com/l4ci/rota/internal/gittest"
	"github.com/l4ci/rota/internal/marker"
	"github.com/l4ci/rota/internal/roundcfg"
	"github.com/l4ci/rota/internal/tracker"
	"github.com/l4ci/rota/internal/worker"
	"os/exec"
	"slices"
)

func archFixture(t *testing.T, every int, closed []tracker.Issue) (string, Env, *fakeRemote, roundcfg.Settings) {
	t.Helper()
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, ".rota"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeRegistry(t, root, slot(root, "ben", "park/ben", nil))
	r := &fakeRemote{closedIssues: closed}
	e := env(nil, r.asForge())
	withNow(&e, func() time.Time { return time.Date(2026, 10, 4, 12, 0, 0, 0, time.UTC) })
	set := roundcfg.Settings{Roster: []string{"ben"}, ArchitectureEvery: every, ArchitectureAreas: []string{"cli", "worker"}}
	return root, e, r, set
}

// seedReview records a past review so closed issues after it count.
func seedReview(t *testing.T, root string) {
	t.Helper()
	err := worker.Update(root, func(d *worker.Doc) { StartReview(d, "2026-09-30T00:00:00Z", 1, "test", nil) })
	if err != nil {
		t.Fatal(err)
	}
}

func closedIssue(n int, title, at string, labels ...string) tracker.Issue {
	return tracker.Issue{Key: tracker.NumKey(n), Title: title, State: "closed", ClosedAt: at, Labels: labels, StateReason: "completed"}
}

func TestArchitectureCountSkipsRefactorWork(t *testing.T) {
	root, e, be, set := archFixture(t, 3, []tracker.Issue{
		closedIssue(1, "a feature", "2026-10-01T00:00:00Z"),
		closedIssue(2, "labelled", "2026-10-01T00:00:00Z", RefactorLabel),
		closedIssue(3, "arch(cli): split the verbs", "2026-10-01T00:00:00Z"),
		{Key: tracker.NumKey(4), Title: "dropped", State: "closed", StateReason: "not_planned", ClosedAt: "2026-10-01T00:00:00Z"},
		closedIssue(5, "another", "2026-10-02T00:00:00Z"),
	})
	seedReview(t, root)
	a, err := e.Architecture(context.Background(), root, be, set, []Candidate{{ID: "9"}})
	if err != nil {
		t.Fatal(err)
	}
	if a.Count != 2 || a.Until != 1 || a.Due {
		t.Fatalf("count %d until %d due %v, want 2 1 false", a.Count, a.Until, a.Due)
	}
	if got := a.Line(); got != "architecture review in 1 issues" {
		t.Fatalf("line %q", got)
	}
}

func TestArchitectureThresholdMintsPerAreaAndRestartsCount(t *testing.T) {
	closed := []tracker.Issue{closedIssue(1, "a", "2026-10-01T00:00:00Z"), closedIssue(2, "b", "2026-10-02T00:00:00Z")}
	root, e, be, set := archFixture(t, 2, closed)
	ctx := context.Background()
	seedReview(t, root)
	a, _ := e.Architecture(ctx, root, be, set, []Candidate{{ID: "9"}})
	if !a.Due || a.Trigger != TriggerThreshold {
		t.Fatalf("want a threshold review, got %+v", a)
	}
	ids, err := e.MintReview(ctx, root, be, a, 3)
	if err != nil || len(ids) != 2 {
		t.Fatalf("ids %v err %v", ids, err)
	}
	if be.made[0].Title != "arch(cli): architecture review" || be.made[1].Title != "arch(worker): architecture review" {
		t.Fatalf("titles %q %q", be.made[0].Title, be.made[1].Title)
	}
	if c := be.comments[ids[0]]; len(c) != 1 || !strings.Contains(c[0], "<!-- rota:review-minted round=3 -->") {
		t.Fatalf("a minted review should carry main's marker comment: %v", c)
	}
	if len(be.labels) != 2 || be.labels[101][0] != RefactorLabel {
		t.Fatalf("review items should carry the refactor label: %v", be.labels)
	}
	if got := ReviewSince(root); got != "2026-10-04T12:00:00Z" {
		t.Fatalf("since %q", got)
	}
	// The review is in flight: nothing more is due, however many have closed.
	a, _ = e.Architecture(ctx, root, be, set, nil)
	if a.Due || len(a.Pending) != 2 {
		t.Fatalf("a review in flight should not retrigger: %+v", a)
	}
	// Once the review items close, only items closed after it count.
	be.items, be.order = nil, nil
	withNow(&e, func() time.Time { return time.Date(2026, 10, 6, 0, 0, 0, 0, time.UTC) }) // past the cache
	be.closedIssues = append(closed, closedIssue(3, "c", "2026-10-05T00:00:00Z"))
	a, _ = e.Architecture(ctx, root, be, set, []Candidate{{ID: "9"}})
	if a.Count != 1 || a.Due {
		t.Fatalf("count should restart after the review: %+v", a)
	}
}

func TestArchitectureQueueEmptyNeedsIdleSlotNoReadyCandidateAndNewWork(t *testing.T) {
	root, e, be, set := archFixture(t, 20, []tracker.Issue{closedIssue(1, "a", "2026-10-01T00:00:00Z")})
	ctx := context.Background()
	seedReview(t, root)
	notReady := []Candidate{{ID: "7", Readiness: Readiness{Checks: []Check{{Name: "criteria", OK: false}}}}}
	a, _ := e.Architecture(ctx, root, be, set, notReady)
	if !a.Due || a.Trigger != TriggerQueueEmpty || a.Idle != 1 {
		t.Fatalf("an idle slot with nothing ready should trigger: %+v", a)
	}
	if a, _ = e.Architecture(ctx, root, be, set, []Candidate{{ID: "7"}}); a.Due {
		t.Fatal("a ready candidate keeps the queue non-empty")
	}
	// A slot that holds an issue is not idle.
	writeRegistry(t, root, slot(root, "ben", "ben/5-x", nil))
	if a, _ = e.Architecture(ctx, root, be, set, nil); a.Due {
		t.Fatal("no idle slot, no review")
	}
	// Nothing closed since the last review: an empty queue has nothing to review.
	writeRegistry(t, root, slot(root, "ben", "park/ben", nil))
	be.closedIssues = nil
	withNow(&e, func() time.Time { return time.Date(2026, 10, 4, 13, 0, 0, 0, time.UTC) }) // past the cache
	if a, _ = e.Architecture(ctx, root, be, set, nil); a.Due {
		t.Fatal("an empty queue with no new closed work must not loop reviews")
	}
}

func TestArchitectureOffAndAreaFallback(t *testing.T) {
	root, e, be, set := archFixture(t, 0, []tracker.Issue{closedIssue(1, "a", "2026-10-01T00:00:00Z")})
	if a, _ := e.Architecture(context.Background(), root, be, set, nil); a.Due || a.Line() != "" {
		t.Fatalf("every 0 is off: %+v", a)
	}
	set.ArchitectureAreas = nil
	if got, err := reviewAreas(root, set); err != nil || len(got) != 1 || got[0] != WholeRepo {
		t.Fatalf("no map, no config: %v", got)
	}
	if err := os.MkdirAll(filepath.Join(root, ".rota", "map"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, ".rota", "map", "claims.md"), []byte("---\nsubsystem: claims\n---\n# claims\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got, err := reviewAreas(root, set); err != nil || len(got) != 1 || got[0] != "claims" {
		t.Fatalf("subsystem map names: %v", got)
	}
}

func TestArchitectureReportsUnreadableMap(t *testing.T) {
	root, e, be, set := archFixture(t, 1, nil)
	set.ArchitectureAreas = nil
	path := filepath.Join(root, ".rota", "map", "broken.md")
	if err := os.MkdirAll(path, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Architecture(context.Background(), root, be, set, nil); err == nil || !strings.Contains(err.Error(), path) {
		t.Fatalf("expected unreadable map error naming %s, got %v", path, err)
	}
}

func TestReviewItemsAreInEveryScope(t *testing.T) {
	root := t.TempDir()
	items := []backlog.Item{{ID: "1", Title: "plain"}, {ID: "2", Title: ReviewTitle("cli")}}
	got, err := scopeSet(root, nil, items, map[string]bool{}, roundcfg.ScopeSlate, []string{"1"})
	if err != nil || len(got) != 1 {
		t.Fatalf("a title alone must not bypass the scope: %v %v", got, err)
	}
	writeRegistry(t, root)
	if err := worker.Update(root, func(d *worker.Doc) { RecordReviewItems(d, []string{"2"}) }); err != nil {
		t.Fatal(err)
	}
	got, err = scopeSet(root, nil, items, map[string]bool{}, roundcfg.ScopeSlate, []string{"1"})
	if err != nil || len(got) != 2 {
		t.Fatalf("a minted review item should be in every scope: %v %v", got, err)
	}
}

func TestArchitectureFirstSightSeedsInsteadOfTriggering(t *testing.T) {
	closed := []tracker.Issue{closedIssue(1, "a", "2026-10-01T00:00:00Z"), closedIssue(2, "b", "2026-10-02T00:00:00Z")}
	root, e, be, set := archFixture(t, 2, closed)
	a, err := e.Architecture(context.Background(), root, be, set, []Candidate{{ID: "9"}})
	if err != nil {
		t.Fatal(err)
	}
	if a.Count != 0 || a.Due || a.Until != 2 || a.Since != "2026-10-04T12:00:00Z" {
		t.Fatalf("the first run should seed, not trigger: %+v", a)
	}
	if got := ReviewSince(root); got != a.Since {
		t.Fatalf("seed not saved: %q", got)
	}
	if !ReviewOf(worker.LoadRegistryTolerant(root)).Seeded {
		t.Fatal("the seeded timestamp should be marked unratified")
	}
}

func TestArchitectureCachesClosedCount(t *testing.T) {
	root, e, be, set := archFixture(t, 5, []tracker.Issue{closedIssue(1, "a", "2026-10-01T00:00:00Z")})
	seedReview(t, root)
	ctx := context.Background()
	for i := 0; i < 3; i++ {
		if a, _ := e.Architecture(ctx, root, be, set, []Candidate{{ID: "9"}}); a.Count != 1 {
			t.Fatalf("count %d", a.Count)
		}
	}
	if be.closedLists != 1 {
		t.Fatalf("closed issues fetched %d times, want 1", be.closedLists)
	}
	withNow(&e, func() time.Time { return time.Date(2026, 10, 4, 12, 10, 0, 0, time.UTC) })
	e.Architecture(ctx, root, be, set, []Candidate{{ID: "9"}})
	if be.closedLists != 2 {
		t.Fatalf("an expired cache should refetch, fetched %d times", be.closedLists)
	}
}

func TestMintReviewRecordsCreatedItemsOnError(t *testing.T) {
	root, e, be, set := archFixture(t, 1, []tracker.Issue{closedIssue(1, "a", "2026-10-01T00:00:00Z")})
	seedReview(t, root)
	ctx := context.Background()
	a, _ := e.Architecture(ctx, root, be, set, []Candidate{{ID: "9"}})
	be.addErr = fmt.Errorf("label boom")
	if _, err := e.MintReview(ctx, root, be, a, 1); err == nil {
		t.Fatal("want the label error")
	}
	if got := MintedReviews(root); !got["101"] {
		t.Fatalf("the created item should be recognised after the error: %v", got)
	}
	if a, _ = e.Architecture(ctx, root, be, set, nil); len(a.Pending) != 1 || a.Due {
		t.Fatalf("the created item should show as a review in flight, not be re-minted: %+v", a)
	}
}

// A review minted without its comment is refused by a support machine for good,
// so the error names the manual recovery.
func TestMintReviewCommentFailureNamesRecovery(t *testing.T) {
	root, e, be, set := archFixture(t, 1, []tracker.Issue{closedIssue(1, "a", "2026-10-01T00:00:00Z")})
	seedReview(t, root)
	ctx := context.Background()
	a, _ := e.Architecture(ctx, root, be, set, []Candidate{{ID: "9"}})
	be.commentErr = fmt.Errorf("comment boom")
	_, err := e.MintReview(ctx, root, be, a, 7)
	if err == nil {
		t.Fatal("want the comment error")
	}
	for _, want := range []string{"comment boom", "101", "post a comment", marker.ReviewMintedLine(7)} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q lacks %q", err, want)
		}
	}
}

// A review item recorded as `#101` or `b7` is found by its backend spelling.
func TestMintedReviewsNormalisesRecordedSpelling(t *testing.T) {
	root, _, _, _ := archFixture(t, 1, nil)
	seedReview(t, root)
	if err := worker.Update(root, func(d *worker.Doc) { RecordReviewItems(d, []string{"#101", " b7 "}) }); err != nil {
		t.Fatal(err)
	}
	got := MintedReviews(root)
	if !got["101"] || !got["B7"] {
		t.Fatalf("minted reviews = %v, want 101 and B7", got)
	}
}

func TestArchitectureQueueEmptyRateLimit(t *testing.T) {
	ctx := context.Background()
	notReady := []Candidate{{ID: "7", Readiness: Readiness{Checks: []Check{{Name: "criteria", OK: false}}}}}
	closed := []tracker.Issue{
		closedIssue(1, "a", "2026-10-01T00:00:00Z"), closedIssue(2, "b", "2026-10-02T00:00:00Z"),
		closedIssue(3, "c", "2026-10-03T00:00:00Z"),
	}
	root, e, be, set := archFixture(t, 20, closed)
	set.ArchitectureIdleMinItems, set.ArchitectureIdleMinHours = 3, 24
	seedReview(t, root) // 2026-09-30, more than 24h before the fixture clock

	if a, _ := e.Architecture(ctx, root, be, set, notReady); !a.Due || a.Trigger != TriggerQueueEmpty {
		t.Fatalf("three closed items, old review: want queue-empty, got %+v", a)
	}

	set.ArchitectureIdleMinItems = 4
	if a, _ := e.Architecture(ctx, root, be, set, notReady); a.Due {
		t.Fatalf("below the item floor must not fire: %+v", a)
	}

	// Right after a review: due is false whatever has closed since.
	set.ArchitectureIdleMinItems = 1
	withNow(&e, func() time.Time { return time.Date(2026, 10, 1, 6, 0, 0, 0, time.UTC) }) // 6h before the first close
	if err := worker.Update(root, func(d *worker.Doc) { StartReview(d, "2026-10-01T00:00:00Z", 2, "test", nil) }); err != nil {
		t.Fatal(err)
	}
	be.closedIssues = closed
	if a, _ := e.Architecture(ctx, root, be, set, notReady); a.Due || !a.Cooling {
		t.Fatalf("a review younger than the minimum hours must not retrigger: %+v", a)
	}
	withNow(&e, func() time.Time { return time.Date(2026, 10, 3, 6, 0, 0, 0, time.UTC) }) // 30h on, past the cache
	if a, _ := e.Architecture(ctx, root, be, set, notReady); !a.Due || a.Trigger != TriggerQueueEmpty {
		t.Fatalf("after the minimum hours: %+v", a)
	}
}

func TestArchitectureQueueEmptySkipsSlateRound(t *testing.T) {
	ctx := context.Background()
	notReady := []Candidate{{ID: "7", Readiness: Readiness{Checks: []Check{{Name: "criteria", OK: false}}}}}
	root, e, be, set := archFixture(t, 20, []tracker.Issue{closedIssue(1, "a", "2026-10-01T00:00:00Z")})
	seedReview(t, root)
	set.Scope = roundcfg.ScopeSlate
	if a, _ := e.Architecture(ctx, root, be, set, notReady); a.Due {
		t.Fatalf("a slate round must not fire queue-empty: %+v", a)
	}
	set.Scope = roundcfg.ScopeOpen
	if a, _ := e.Architecture(ctx, root, be, set, notReady); !a.Due {
		t.Fatalf("an open-scope round still fires: %+v", a)
	}
	// The threshold still applies to a slate round.
	set.Scope, set.ArchitectureEvery = roundcfg.ScopeSlate, 1
	if a, _ := e.Architecture(ctx, root, be, set, notReady); !a.Due || a.Trigger != TriggerThreshold {
		t.Fatalf("threshold should fire in a slate round: %+v", a)
	}
}

func TestArchitectureZeroHoursNeverCools(t *testing.T) {
	ctx := context.Background()
	notReady := []Candidate{{ID: "7", Readiness: Readiness{Checks: []Check{{Name: "criteria", OK: false}}}}}
	root, e, be, set := archFixture(t, 20, []tracker.Issue{closedIssue(1, "a", "2026-10-04T11:30:00Z")})
	set.ArchitectureIdleMinItems, set.ArchitectureIdleMinHours = 1, 0
	// A review one hour before the fixture clock: only the hours floor could hold it back.
	if err := worker.Update(root, func(d *worker.Doc) { StartReview(d, "2026-10-04T11:00:00Z", 1, "test", nil) }); err != nil {
		t.Fatal(err)
	}
	if a, _ := e.Architecture(ctx, root, be, set, notReady); a.Cooling || !a.Due || a.Trigger != TriggerQueueEmpty {
		t.Fatalf("0 hours drops the condition, a fresh review must not cool: %+v", a)
	}
	set.ArchitectureIdleMinHours = 24
	withNow(&e, func() time.Time { return time.Date(2026, 10, 4, 12, 30, 0, 0, time.UTC) }) // past the closed-count cache
	if a, _ := e.Architecture(ctx, root, be, set, notReady); !a.Cooling || a.Due {
		t.Fatalf("control: 24 hours must cool the same review: %+v", a)
	}
}

func TestArchitectureUnparsableSinceNeverCools(t *testing.T) {
	ctx := context.Background()
	notReady := []Candidate{{ID: "7", Readiness: Readiness{Checks: []Check{{Name: "criteria", OK: false}}}}}
	root, e, be, set := archFixture(t, 20, []tracker.Issue{closedIssue(1, "a", "2026-10-03T00:00:00Z")})
	set.ArchitectureIdleMinItems, set.ArchitectureIdleMinHours = 0, 24
	// No review time to measure from: the hours floor does not apply, as in file mode where Since is empty.
	if err := worker.Update(root, func(d *worker.Doc) { StartReview(d, "not-a-time", 1, "test", nil) }); err != nil {
		t.Fatal(err)
	}
	a, _ := e.Architecture(ctx, root, be, set, notReady)
	if a.Cooling {
		t.Fatalf("an unparsable Since must not cool: %+v", a)
	}
}

func TestArchitectureSeededFirstLookCools(t *testing.T) {
	ctx := context.Background()
	notReady := []Candidate{{ID: "7", Readiness: Readiness{Checks: []Check{{Name: "criteria", OK: false}}}}}
	root, e, be, set := archFixture(t, 20, []tracker.Issue{closedIssue(1, "a", "2026-10-03T00:00:00Z")})
	set.ArchitectureIdleMinItems, set.ArchitectureIdleMinHours = 0, 24
	a, _ := e.Architecture(ctx, root, be, set, notReady)
	if !ReviewOf(worker.LoadRegistryTolerant(root)).Seeded {
		t.Fatal("first look should seed")
	}
	if !a.Cooling || a.Due {
		t.Fatalf("a seeded first look is a review time of now: it cools: %+v", a)
	}
}

// Two callers (a `round architecture` run and an autopilot tick) read the
// facts while the review is due, then both mint. The loser decided on facts
// the winner has since invalidated, so it must mint nothing (#2747).
func TestMintReviewStaleFactsMintsNothing(t *testing.T) {
	closed := []tracker.Issue{closedIssue(1, "a", "2026-10-01T00:00:00Z"), closedIssue(2, "b", "2026-10-02T00:00:00Z")}
	root, e, be, set := archFixture(t, 2, closed)
	ctx := context.Background()
	seedReview(t, root)
	first, err := e.Architecture(ctx, root, be, set, []Candidate{{ID: "9"}})
	if err != nil || !first.Due {
		t.Fatalf("first caller: %+v %v", first, err)
	}
	second, err := e.Architecture(ctx, root, be, set, []Candidate{{ID: "9"}})
	if err != nil || !second.Due {
		t.Fatalf("second caller: %+v %v", second, err)
	}
	if ids, err := e.MintReview(ctx, root, be, first, 3); err != nil || len(ids) != 2 {
		t.Fatalf("winner minted %v err %v", ids, err)
	}
	ids, err := e.MintReview(ctx, root, be, second, 3)
	if err != nil || len(ids) != 0 {
		t.Fatalf("loser minted %v err %v, want nothing", ids, err)
	}
	if len(be.made) != 2 {
		t.Fatalf("want one item per area, backend created %d", len(be.made))
	}
}

// A mint that failed part way leaves recorded items open with the review time
// unchanged; a caller holding older facts must not mint beside them.
func TestMintReviewStaleFactsAfterPartialMint(t *testing.T) {
	closed := []tracker.Issue{closedIssue(1, "a", "2026-10-01T00:00:00Z"), closedIssue(2, "b", "2026-10-02T00:00:00Z")}
	root, e, be, set := archFixture(t, 2, closed)
	ctx := context.Background()
	seedReview(t, root)
	stale, _ := e.Architecture(ctx, root, be, set, []Candidate{{ID: "9"}})
	be.add("101", ReviewTitle("cli"), "", false, "")
	if err := worker.Update(root, func(d *worker.Doc) { RecordReviewItems(d, []string{"101"}) }); err != nil {
		t.Fatal(err)
	}
	if ids, err := e.MintReview(ctx, root, be, stale, 3); err != nil || len(ids) != 0 || len(be.made) != 0 {
		t.Fatalf("minted %v err %v made %d, want nothing", ids, err, len(be.made))
	}
}

func TestRefactorPressureMatchesRoundCount(t *testing.T) {
	root, e, be, _ := archFixture(t, 3, []tracker.Issue{
		closedIssue(1, "a feature", "2026-10-01T00:00:00Z"),
		closedIssue(2, "labelled", "2026-10-01T00:00:00Z", RefactorLabel),
		closedIssue(3, "another", "2026-10-02T00:00:00Z"),
	})
	seedReview(t, root)
	n, err := e.RefactorPressure(context.Background(), root, be)
	if err != nil {
		t.Fatal(err)
	}
	if n != 2 {
		t.Fatalf("pressure %d, want 2", n)
	}
}

func TestRestartRefactorPressureStampsReviewTime(t *testing.T) {
	root, e, be, set := archFixture(t, 3, []tracker.Issue{
		closedIssue(1, "a feature", "2026-10-01T00:00:00Z"),
		closedIssue(2, "another", "2026-10-02T00:00:00Z"),
	})
	seedReview(t, root)
	changed, err := e.RestartRefactorPressure(context.Background(), root, be)
	if err != nil || !changed {
		t.Fatalf("changed %v err %v, want true nil", changed, err)
	}
	if got := ReviewSince(root); got != "2026-10-04T12:00:00Z" {
		t.Fatalf("review time %q, want the clock", got)
	}
	a, err := e.Architecture(context.Background(), root, be, set, nil)
	if err != nil {
		t.Fatal(err)
	}
	if a.Count != 0 {
		t.Fatalf("count after restart %d, want 0", a.Count)
	}
	changed, err = e.RestartRefactorPressure(context.Background(), root, be)
	if err != nil || changed {
		t.Fatalf("second restart changed %v err %v, want false nil", changed, err)
	}
}

func TestSkipReviewResetsCountAndRecordsNote(t *testing.T) {
	root, e, be, set := archFixture(t, 2, []tracker.Issue{
		closedIssue(1, "a feature", "2026-10-01T00:00:00Z"),
		closedIssue(2, "another", "2026-10-02T00:00:00Z"),
	})
	seedReview(t, root)
	ctx := context.Background()
	a, err := e.Architecture(ctx, root, be, set, nil)
	if err != nil || !a.Due {
		t.Fatalf("before skip: due %v err %v, want due", a.Due, err)
	}
	if err := e.SkipReview(ctx, root, be, "just landed a refactor slate"); err != nil {
		t.Fatal(err)
	}
	a, err = e.Architecture(ctx, root, be, set, nil)
	if err != nil {
		t.Fatal(err)
	}
	if a.Due || a.Count != 0 || a.Until != 2 {
		t.Fatalf("after skip: due %v count %d until %d, want false 0 2", a.Due, a.Count, a.Until)
	}
	if a.Since != "2026-10-04T12:00:00Z" {
		t.Fatalf("since %q, want the clock", a.Since)
	}
	if a.SkipAt != "2026-10-04T12:00:00Z" || a.SkipNote != "just landed a refactor slate" {
		t.Fatalf("skip %q %q, want clock and note", a.SkipAt, a.SkipNote)
	}
	if got := a.Line(); got != "architecture review in 2 issues" {
		t.Fatalf("status line %q must not report due", got)
	}
	if got := a.SkipLine(); !strings.Contains(got, "just landed a refactor slate") || !strings.Contains(got, "2026-10-04T12:00:00Z") {
		t.Fatalf("skip line %q lacks note or time", got)
	}
}

func TestSkipLineEmptyWithoutSkip(t *testing.T) {
	if got := (Architecture{}).SkipLine(); got != "" {
		t.Fatalf("skip line %q, want empty", got)
	}
}

// The area fallback needs subsystem names only, so it must not walk history
// for each map entry's staleness (#5967).
func TestReviewAreasReadsMapNamesWithoutGit(t *testing.T) {
	root := newRepo(t, nil)
	sha := strings.TrimSpace(gittest.Run(t, root, "rev-parse", "HEAD"))
	for _, name := range []string{"zeta", "alpha"} {
		gittest.Write(t, root, ".rota/map/"+name+".md", "---\nlast_mapped_commit: "+sha+"\n---\n# "+name+"\n")
	}
	real, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	log := filepath.Join(bin, "calls")
	shim := "#!/bin/sh\necho \"$*\" >> '" + log + "'\nexec '" + real + "' \"$@\"\n"
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte(shim), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))

	got, err := reviewAreas(root, roundcfg.Settings{})
	if err != nil || !slices.Equal(got, []string{"alpha", "zeta"}) {
		t.Fatalf("areas = %v, %v", got, err)
	}
	if calls, _ := os.ReadFile(log); len(calls) > 0 {
		t.Errorf("reading area names ran git:\n%s", calls)
	}
}
