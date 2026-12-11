package extknowledge

import (
	"context"
	"strings"
	"testing"

	"github.com/l4ci/rota/internal/gittest"
)

func TestReplaceRefusesATitleTakenInSplitFamily(t *testing.T) {
	for _, tc := range []struct{ topic, old, title string }{
		{"Godot", "Autoload order", "RPC AUTHORITY"},
		{"Godot: Networking", "RPC authority", "Signals"},
		{"Godot: Networking", "RPC authority", "Old write"},
	} {
		t.Run(tc.topic+"/"+tc.title, func(t *testing.T) {
			f := strayFixture(t)
			before := headSHA(t, f)
			_, err := f.clone().Replace(context.Background(), ReplaceIn{Topic: tc.topic, Old: "**" + tc.old + "**", New: "**" + tc.title + "**"})
			if !errorsIs(err, ErrExists) {
				t.Fatalf("replace = %v, want ErrExists", err)
			}
			if headSHA(t, f) != before || strings.TrimSpace(gittest.Run(t, f.a, "status", "--porcelain")) != "" {
				t.Fatal("refused replace changed the clone")
			}
		})
	}
}

func TestReplaceAllowsCaseAndFreeTitlesInSplitFamily(t *testing.T) {
	f := splitFixture(t, "")
	c := f.clone()
	for _, edit := range []struct{ old, title string }{
		{"RPC authority", "RPC AUTHORITY"},
		{"RPC AUTHORITY", "Host authority"},
	} {
		res, err := c.Replace(context.Background(), ReplaceIn{Topic: "Godot: Networking", Old: "**" + edit.old + "**", New: "**" + edit.title + "**"})
		if err != nil || !res.Changed {
			t.Fatalf("replace to %q = %+v, %v", edit.title, res, err)
		}
		if got := readIn(t, f, "topics/godot/networking.md"); got != strings.Replace(splitNet, "RPC authority", edit.title, 1) {
			t.Fatalf("replaced file = %q", got)
		}
	}
}

// Replace refuses a title another bullet of the topic holds and writes nothing;
// a case change in place stays allowed.
// rota:tree-scan
func TestReplaceRefusesATakenTitle(t *testing.T) {
	f := editFixture(t, "")
	c := f.clone()
	ctx := context.Background()
	before, n := goFile(t, f), commitCount(t, f)
	for _, title := range []string{"**Tween leak**", "**TWEEN LEAK**"} {
		if _, err := c.Replace(ctx, ReplaceIn{Topic: "Go", Old: "**Legacy**", New: title}); !errorsIs(err, ErrExists) {
			t.Errorf("%s: err = %v, want ErrExists", title, err)
		}
	}
	if goFile(t, f) != before || commitCount(t, f) != n {
		t.Fatal("a refused replace wrote something")
	}
	res, err := c.Replace(ctx, ReplaceIn{Topic: "Go", Old: "**Legacy**", New: "**LEGACY**"})
	if err != nil || !res.Changed {
		t.Fatalf("case change = %+v, %v", res, err)
	}
}
