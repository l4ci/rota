package worker

import (
	"context"
	"testing"

	"github.com/l4ci/rota/internal/tracker"
)

// keyBased is an issue source of a key-based tracker: it has no PushTrust.
type keyBased struct{}

// A display-name clash must not make a comment trusted on a tracker that names
// accounts by id: with no PushTrust no author is a writer (#4845).
func TestMarkerTrustFailsClosedOnKeyBasedTracker(t *testing.T) {
	trust := NewMarkerTrust(context.Background(), keyBased{})
	if ok, err := trust.Writer("alice"); ok || err != nil {
		t.Fatalf("Writer = %v, %v; want false, nil", ok, err)
	}
	comments := []tracker.Comment{{
		Author: "alice", AuthorID: "acct-2",
		Body: "<!-- rota:comment relay -->\n<!-- rota:relay round=2 -->\nuse the shared cache",
	}}
	if got := RelaysFromComments(context.Background(), trust, comments); len(got) != 0 {
		t.Errorf("relays = %v; want none", got)
	}
}
