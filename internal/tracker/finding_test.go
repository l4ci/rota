package tracker

import (
	"context"
	"errors"
	"strconv"
	"testing"
	"time"

	"github.com/l4ci/rota/internal/marker"
)

type findingTracker struct {
	claimComments
	rows    []Comment
	reads   int
	readErr error
}

func (f *findingTracker) Get(context.Context, IssueKey, bool) (Issue, error) { return Issue{}, nil }
func (f *findingTracker) Comments(context.Context, IssueKey) ([]Comment, error) {
	f.reads++
	return f.rows, f.readErr
}

func TestFindingSinceClaimPlainHistory(t *testing.T) {
	finding := marker.CommentHeader("finding") + "answer"
	for _, tc := range []struct {
		name   string
		bodies []string
		want   bool
	}{
		{"fresh", []string{"Claimed by ben@1", finding}, true},
		{"stale", []string{finding, "Claimed by ben@1"}, false},
		{"resume duplicate", []string{"Claimed by ben@1", finding, "Claimed by ben@1"}, true},
		{"same slot reassign", []string{marker.Release("ben@1"), finding, "Claimed by ben@1"}, false},
		{"fresh after reassign", []string{marker.Release("ben@1"), "Claimed by ben@1", finding}, true},
		{"partial rollback", []string{"Claimed by ben@1", finding, marker.Release("ben@1")}, false},
		{"finding after partial rollback", []string{"Claimed by ben@1", marker.Release("ben@1"), finding}, false},
		{"non authoritative marker", []string{marker.Claim("ben@1"), finding}, false},
		{"wrong holder", []string{"Claimed by dana@1", finding}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := &findingTracker{}
			for i, body := range tc.bodies {
				f.rows = append(f.rows, Comment{ID: strconv.Itoa(i + 1), Body: body, CreatedAt: time.Unix(1, 0)})
			}
			// Deliberately reverse the server list: comment IDs break timestamp ties.
			for i, j := 0, len(f.rows)-1; i < j; i, j = i+1, j-1 {
				f.rows[i], f.rows[j] = f.rows[j], f.rows[i]
			}
			f.claimComments = claimComments{list: f.Comments}
			got, err := FindingSinceClaim(context.Background(), f, "K-12", "ben@1")
			if f.reads != 1 {
				t.Fatalf("claim and finding must use one snapshot, got %d reads", f.reads)
			}
			if err != nil || got != tc.want {
				t.Fatalf("finding=%v err=%v want %v", got, err, tc.want)
			}
		})
	}
}

func TestFindingSinceClaimReadError(t *testing.T) {
	boom := errors.New("offline")
	f := &findingTracker{readErr: boom}
	if got, err := FindingSinceClaim(context.Background(), f, "K-12", "ben@1"); got || !errors.Is(err, boom) {
		t.Fatalf("finding=%v err=%v", got, err)
	}
}
