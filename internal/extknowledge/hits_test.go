package extknowledge

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/l4ci/rota/internal/bulletedit"
	"github.com/l4ci/rota/internal/fsio"
	"github.com/l4ci/rota/internal/gittest"
)

func statHits(t *testing.T, c Clone) (map[string]TopicHits, int) {
	t.Helper()
	got, torn, err := c.StatsWithHits()
	if err != nil {
		t.Fatal(err)
	}
	m := map[string]TopicHits{}
	for _, h := range got {
		m[h.Name] = h
	}
	return m, torn
}

func TestHitAppendsOutsideClone(t *testing.T) {
	f := newFixture(t, "")
	c := f.clone()
	_, n, err := c.Hit("go", "table tests", "game")
	if err != nil || n != 1 {
		t.Fatalf("Hit = %d, %v", n, err)
	}
	if _, n, err = c.Hit("Go", "Table tests", "app"); err != nil || n != 2 {
		t.Fatalf("second Hit = %d, %v", n, err)
	}
	if out := gittest.Run(t, f.a, "status", "--porcelain"); strings.TrimSpace(out) != "" {
		t.Fatalf("clone changed: %q", out)
	}
	raw, err := os.ReadFile(c.hitsPath())
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
	want := `{"topic":"Go","title":"Table tests","date":"2026-10-25","project":"game"}`
	if len(lines) != 2 || lines[0] != want {
		t.Fatalf("hits file = %q", raw)
	}
	for _, call := range f.calls {
		if strings.HasPrefix(call, "fetch") || strings.HasPrefix(call, "push") {
			t.Fatalf("hit touched the network: %v", f.calls)
		}
	}
}

func TestHitUnknownBulletIsNotFound(t *testing.T) {
	f := newFixture(t, "")
	c := f.clone()
	if _, _, err := c.Hit("Go", "No such bullet", ""); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown title: %v", err)
	}
	if _, _, err := c.Hit("Rust", "Table tests", ""); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown topic: %v", err)
	}
	if _, err := os.Stat(c.hitsPath()); err == nil {
		t.Fatal("a failed hit wrote the log")
	}
}

func TestStatsCountsHits(t *testing.T) {
	f := newFixture(t, "")
	gittest.Write(t, f.a, "topics/go.md", seedGo+"- **Second** — two. <!-- 2026-09-01 -->\n")
	c := f.clone()
	for _, title := range []string{"Table tests", "Table tests", "Second"} {
		if _, _, err := c.Hit("Go", title, ""); err != nil {
			t.Fatal(err)
		}
	}
	got, torn := statHits(t, c)
	g := got["Go"]
	if torn != 0 || g.Hits != 3 || len(g.Items) != 2 {
		t.Fatalf("Go = %+v torn %d", g, torn)
	}
	if b := g.Items[0]; b.Title != "Table tests" || b.Hits != 2 || b.LastHit != "2026-10-25" || b.Date != "2026-01-02" {
		t.Fatalf("bullet 0 = %+v", b)
	}
}

func TestHitsSurviveSplit(t *testing.T) {
	f := flatGodotFixture(t, "")
	c := f.clone()
	if _, _, err := c.Hit("Godot", "RPC authority", "game"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := c.Split(context.Background(), SplitIn{Topic: "Godot", Plan: netCorePlan()}); err != nil {
		t.Fatal(err)
	}
	got, _ := statHits(t, c)
	net := got["Godot: Networking"]
	if net.Hits != 1 || len(net.Items) == 0 || net.Items[0].Title != "RPC authority" || net.Items[0].Hits != 1 {
		t.Fatalf("Networking = %+v", net)
	}
	if core := got["Godot: Core"]; core.Hits != 0 {
		t.Fatalf("Core = %+v", core)
	}
	_, n, err := c.Hit("Godot: Networking", "RPC authority", "game")
	if err != nil || n != 2 {
		t.Fatalf("hit after split = %d, %v", n, err)
	}
}

func TestHitsTornLineSkipped(t *testing.T) {
	f := newFixture(t, "")
	c := f.clone()
	if _, _, err := c.Hit("Go", "Table tests", ""); err != nil {
		t.Fatal(err)
	}
	fh, err := os.OpenFile(c.hitsPath(), os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = fh.WriteString(`{"topic":"Go","tit` + "\n")
	fh.Close()
	got, torn := statHits(t, c)
	if torn != 1 || got["Go"].Hits != 1 {
		t.Fatalf("Go = %+v torn %d", got["Go"], torn)
	}
	if _, n, err := c.Hit("Go", "Table tests", ""); err != nil || n != 2 {
		t.Fatalf("hit after torn line = %d, %v", n, err)
	}
}

// A retitle moves the hits recorded on the bullet to its new title, so the
// stats do not show it as unused.
func TestReplaceRetitleKeepsHits(t *testing.T) {
	f := newFixture(t, "")
	c := f.clone()
	if _, n, err := c.Hit("Go", "Table tests", "game"); err != nil || n != 1 {
		t.Fatalf("Hit = %d, %v", n, err)
	}
	if _, err := c.Replace(context.Background(), ReplaceIn{Topic: "Go", Old: "**Table tests**", New: "**Subtests**"}); err != nil {
		t.Fatal(err)
	}
	m, _ := statHits(t, c)
	var got int
	for _, b := range m["Go"].Items {
		if b.Title == "Subtests" {
			got = b.Hits
		}
	}
	if got != 1 {
		t.Fatalf("hits under the new title = %d, want 1", got)
	}
}

func TestRemoveDropsHitsBeforeReAdd(t *testing.T) {
	f := newFixture(t, "")
	c := f.clone()
	ctx := context.Background()
	for _, in := range []AddIn{
		{Topic: "Go", Title: "Second", Body: "Keep these hits."},
		{Topic: "Rust", Title: "Table tests", Body: "Another family.", Hook: "testing"},
	} {
		if _, err := c.Add(ctx, in); err != nil {
			t.Fatal(err)
		}
	}
	for _, topic := range []string{"Go", "Go", "Rust"} {
		if _, _, err := c.Hit(topic, "Table tests", "game"); err != nil {
			t.Fatal(err)
		}
	}
	if _, _, err := c.Hit("Go", "Second", "app"); err != nil {
		t.Fatal(err)
	}
	if res, err := c.Remove(ctx, RmIn{Topic: "Go", Title: "tABLE TESTS"}); err != nil || !res.Changed || res.Branch != "" {
		t.Fatalf("Remove = %+v, %v", res, err)
	}
	rows, torn, err := c.readHits()
	if err != nil || torn != 0 || len(rows) != 2 {
		t.Fatalf("log after remove = %+v, torn %d, err %v; want two unrelated rows", rows, torn, err)
	}
	if rows[0].Topic != "Rust" || rows[0].Title != "Table tests" || rows[1].Title != "Second" || rows[1].Project != "app" {
		t.Fatalf("unrelated rows changed: %+v", rows)
	}
	if _, err := c.Add(ctx, AddIn{Topic: "Go", Title: "Table tests", Body: "A different bullet."}); err != nil {
		t.Fatal(err)
	}
	got, _ := statHits(t, c)
	var found bool
	for _, b := range got["Go"].Items {
		if b.Title == "Table tests" {
			found = true
			if b.Hits != 0 || b.LastHit != "" {
				t.Fatalf("re-added bullet inherited hits: %+v", b)
			}
		}
	}
	if !found {
		t.Fatal("re-added bullet missing from stats")
	}
}

func TestRemoveDropsHitsRecordedBeforeSplit(t *testing.T) {
	f := flatGodotFixture(t, "")
	c := f.clone()
	ctx := context.Background()
	if _, _, err := c.Hit("Godot", "RPC authority", "game"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := c.Split(ctx, SplitIn{Topic: "Godot", Plan: netCorePlan()}); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Remove(ctx, RmIn{Topic: "Godot: Networking", Title: "RPC authority"}); err != nil {
		t.Fatal(err)
	}
	rows, torn, err := c.readHits()
	if err != nil || torn != 0 || len(rows) != 0 {
		t.Fatalf("log after removing a moved bullet = %+v, torn %d, err %v", rows, torn, err)
	}
}

func TestPRModeRemoveLeavesHitsUntouched(t *testing.T) {
	f := newFixture(t, `{"write":"pr","branch":"main"}`)
	c := f.clone()
	if _, _, err := c.Hit("Go", "Table tests", "game"); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(c.hitsPath())
	if err != nil {
		t.Fatal(err)
	}
	if res, err := c.Remove(context.Background(), RmIn{Topic: "Go", Title: "Table tests"}); err != nil || !res.Changed || res.Branch == "" {
		t.Fatalf("Remove = %+v, %v", res, err)
	}
	after, err := os.ReadFile(c.hitsPath())
	if err != nil || string(after) != string(before) {
		t.Fatalf("pr removal changed hits: before %q, after %q, err %v", before, after, err)
	}
	got, _ := statHits(t, c)
	if b := got["Go"].Items[0]; b.Title != "Table tests" || b.Hits != 1 {
		t.Fatalf("base bullet after pr removal = %+v", b)
	}
}

// Replace with Old equal to New is a no-op in both stores: it selects nothing,
// so a fragment no bullet holds is no error.
func TestReplaceOldEqualsNewIsNoOp(t *testing.T) {
	f := editFixture(t, "")
	before, n := goFile(t, f), commitCount(t, f)
	res, err := f.clone().Replace(context.Background(), ReplaceIn{Topic: "Go", Old: "absent", New: "absent"})
	if err != nil || res.Changed {
		t.Fatalf("Replace = %+v, %v", res, err)
	}
	if goFile(t, f) != before || commitCount(t, f) != n {
		t.Fatal("a no-op replace wrote something")
	}
}

// The shared hit table (bulletedit.HitCases) gives the external store the same
// answers as the fake adapter and the local store.
func TestHitSharedCases(t *testing.T) {
	file := "# Go\n\n"
	for _, title := range bulletedit.HitBullets {
		file += "- **" + title + "** — body <!-- 2026-10-01 -->\n"
	}
	for _, tc := range bulletedit.HitCases {
		t.Run(tc.Name, func(t *testing.T) {
			f := newFixture(t, "")
			gittest.Commit(t, f.a, "seed hit cases", "topics/go.md", file)
			got, _, err := f.clone().Hit("Go", tc.Typed, "")
			if !errors.Is(err, tc.Err) || got != tc.Stored {
				t.Fatalf("Hit = %q, %v; want %q, %v", got, err, tc.Stored, tc.Err)
			}
		})
	}
}

// In pr mode the retitle is on a branch, so the hits stay under the title the
// base holds.
func TestPRModeRetitleLeavesHitsUnderBaseTitle(t *testing.T) {
	f := newFixture(t, `{"write":"pr","branch":"main"}`)
	c := f.clone()
	if _, _, err := c.Hit("Go", "Table tests", "game"); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Replace(context.Background(), ReplaceIn{Topic: "Go", Old: "**Table tests**", New: "**Subtests**"}); err != nil {
		t.Fatal(err)
	}
	m, _ := statHits(t, c)
	for _, b := range m["Go"].Items {
		if b.Title == "Table tests" && b.Hits != 1 {
			t.Fatalf("hits under the base title = %d, want 1", b.Hits)
		}
	}
}

// A hit appended while the log is locked (as rekeyHits holds it between its
// read and its rename) waits for the lock, so the rewrite cannot drop the row.
func TestHitWaitsForHitsLock(t *testing.T) {
	f := newFixture(t, "")
	c := f.clone()
	done := make(chan error, 1)
	early := false
	err := fsio.Locked(c.hitsPath(), fsio.LockTimeout, func() error {
		go func() {
			_, _, err := c.Hit("Go", "Table tests", "game")
			done <- err
		}()
		select {
		case err := <-done:
			early = true
			t.Errorf("Hit finished while the hits lock was held (err %v)", err)
		case <-time.After(300 * time.Millisecond):
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if !early {
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	}
	m, _ := statHits(t, c)
	if n := m["Go"].Items[0].Hits; n != 1 {
		t.Fatalf("hits after the lock released = %d, want 1", n)
	}
}

// The shared add table (bulletedit.AddCases) gives the external store the same
// Stored answers as the fake adapter and the local store.
func TestAddSharedCases(t *testing.T) {
	file := "# Go\n\n"
	for _, title := range bulletedit.HitBullets {
		file += "- **" + title + "** — body <!-- 2026-10-01 -->\n"
	}
	for _, tc := range bulletedit.AddCases {
		t.Run(tc.Name, func(t *testing.T) {
			f := newFixture(t, "")
			gittest.Commit(t, f.a, "seed add cases", "topics/go.md", file)
			c := f.clone()
			if err := c.mutate(context.Background(), func() error {
				top, raw, err := c.topicFile("Go")
				if err != nil {
					return err
				}
				a := &addTarget{c: c, t: top, raw: raw, known: true}
				if top.Split || top.Parent != "" {
					a.fam = family(top)
				}
				res, err := bulletedit.Add(a, tc.Typed, "- **"+tc.Typed+"** — x", "")
				if err != nil || res.Changed || res.Stored != tc.Stored {
					t.Fatalf("Add = %+v, %v; want stored %q", res, err, tc.Stored)
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
		})
	}
}
