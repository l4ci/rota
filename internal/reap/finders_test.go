package reap

import (
	"context"
	"testing"
)

func TestRemoveUnknownKind(t *testing.T) {
	err := (&state{}).remove(context.Background(), Candidate{Kind: "bogus"})
	if err == nil || err.Error() != "unknown kind bogus" {
		t.Fatalf("err = %v, want unknown kind bogus", err)
	}
}
