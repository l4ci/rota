package extknowledge

import (
	"context"
	"strings"
	"testing"
)

func TestWrappedStampAmendAndRecheck(t *testing.T) {
	const in = "# Go\n\n- **One** — first\n  second <!-- 2026-01-01 source:rota seen:godot@4.2 -->\n\n- **Current** — kept <!-- 2026-01-02 seen:godot@4.8 -->\n"
	f := rulesFixture(t, in)
	c := f.clone()
	ctx := context.Background()
	if _, err := c.Amend(ctx, AmendIn{Topic: "Go", Fragment: "second", Text: "more"}); err != nil {
		t.Fatal(err)
	}
	const amended = "# Go\n\n- **One** — first\n  second more <!-- 2026-01-01 source:rota seen:godot@4.2 -->\n\n- **Current** — kept <!-- 2026-01-02 seen:godot@4.8 -->\n"
	if got := goFile(t, f); got != amended {
		t.Fatalf("text amend = %q, want %q", got, amended)
	}
	if _, err := c.Amend(ctx, AmendIn{Topic: "Go", Fragment: "second", Date: "2026-02-01"}); err != nil {
		t.Fatal(err)
	}
	const dated = "# Go\n\n- **One** — first\n  second more <!-- 2026-02-01 source:rota seen:godot@4.2 -->\n\n- **Current** — kept <!-- 2026-01-02 seen:godot@4.8 -->\n"
	if got := goFile(t, f); got != dated {
		t.Fatalf("date amend = %q, want %q", got, dated)
	}
	stats, _, err := c.StatsWithHits()
	if err != nil || len(stats) != 1 || len(stats[0].Items) != 2 || stats[0].Items[0].Date != "2026-02-01" {
		t.Fatalf("StatsWithHits = %+v, %v", stats, err)
	}
	project := map[string]string{"godot": "4.8"}
	res, err := c.QueryWith([]string{"Go"}, QueryOpts{Project: project})
	const queried = "## Go\n- **One** — first\n  second more (seen on godot 4.2, project on 4.8: recheck) <!-- 2026-02-01 source:rota seen:godot@4.2 -->\n\n- **Current** — kept <!-- 2026-01-02 seen:godot@4.8 -->\n"
	if err != nil || res.Text != queried || len(res.Recheck) != 1 || res.Recheck[0] != (Recheck{"Go", "One", "godot", "4.2", "4.8"}) {
		t.Fatalf("QueryWith = %+v, %v; want %q and One recheck", res, err, queried)
	}
	match, err := c.MatchWith([]string{"second"}, []string{"Go"}, project)
	if err != nil || match.N != 1 || len(match.Recheck) != 1 || !strings.Contains(match.Text, "second more (seen on godot 4.2") {
		t.Fatalf("MatchWith = %+v, %v", match, err)
	}
	if got := goFile(t, f); got != dated {
		t.Fatalf("query changed stored content: %q", got)
	}
	if _, err := c.Amend(ctx, AmendIn{Topic: "Go", Fragment: "second", Seen: seenOf(t, "godot@4.8")}); err != nil {
		t.Fatal(err)
	}
	res, err = c.QueryWith([]string{"Go"}, QueryOpts{Project: project})
	if err != nil || len(res.Recheck) != 0 || strings.Contains(res.Text, ": recheck)") {
		t.Fatalf("current bullet flagged: %+v, %v", res, err)
	}
}

func TestStampOnlyContinuationKeepsIndent(t *testing.T) {
	const in = "# Go\n\n- **One** — first\n  second\n\t<!-- 2026-01-01 seen:godot@4.2 -->\n  \n\nprose\n"
	f := rulesFixture(t, in)
	c := f.clone()
	if _, err := c.Amend(context.Background(), AmendIn{Topic: "Go", Fragment: "second", Date: "2026-02-01"}); err != nil {
		t.Fatal(err)
	}
	const dated = "# Go\n\n- **One** — first\n  second\n\t<!-- 2026-02-01 seen:godot@4.2 -->\n  \n\nprose\n"
	if got := goFile(t, f); got != dated {
		t.Fatalf("date amend = %q, want %q", got, dated)
	}
	res, err := c.QueryWith([]string{"Go"}, QueryOpts{Project: map[string]string{"godot": "4.8"}})
	const queried = "## Go\n- **One** — first\n  second\n\t(seen on godot 4.2, project on 4.8: recheck) <!-- 2026-02-01 seen:godot@4.2 -->\n  \n\nprose\n"
	if err != nil || res.Text != queried || len(res.Recheck) != 1 {
		t.Fatalf("QueryWith = %+v, %v; want %q", res, err, queried)
	}
	if _, err := c.Amend(context.Background(), AmendIn{Topic: "Go", Fragment: "second", Text: "more"}); err != nil {
		t.Fatal(err)
	}
	const amended = "# Go\n\n- **One** — first\n  second\n\tmore <!-- 2026-02-01 seen:godot@4.2 -->\n  \n\nprose\n"
	if got := goFile(t, f); got != amended {
		t.Fatalf("text amend = %q, want %q", got, amended)
	}
}
