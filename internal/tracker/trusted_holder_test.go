package tracker

import (
	"context"
	"testing"

	"github.com/l4ci/rota/internal/marker"
)

// holderTracker keeps marker claims; holderStore keeps the plain claim comments
// of the key trackers.
type holderTracker struct{}

func (holderTracker) Get(context.Context, IssueKey, bool) (Issue, error) { return Issue{}, nil }

type holderStore struct {
	holderTracker
	claimComments
}

func TestTrustedHolder(t *testing.T) {
	trust := func(c Comment) (bool, error) { return c.Author == "me", nil }
	for _, plain := range []bool{false, true} {
		claim := func(author, id string) Comment {
			if plain {
				return Comment{Author: author, Body: claimText + id}
			}
			return Comment{Author: author, Body: marker.Claim(id)}
		}
		for name, tc := range map[string]struct {
			comments []Comment
			want     string
		}{
			"none":             {[]Comment{{Author: "me", Body: "hello"}}, ""},
			"mine":             {[]Comment{claim("me", "rota/7-x")}, "rota/7-x"},
			"a stranger's":     {[]Comment{claim("eve", "rota/7-x")}, ""},
			"stranger's first": {[]Comment{claim("eve", "side"), claim("me", "rota/7-x")}, ""},
			"stranger's later": {[]Comment{claim("me", "rota/7-x"), claim("eve", "side")}, "rota/7-x"},
		} {
			var tr ClaimReader = holderTracker{}
			if plain {
				tr = holderStore{claimComments: claimComments{list: func(context.Context, IssueKey) ([]Comment, error) { return append([]Comment(nil), tc.comments...), nil }}}
			}
			got, err := TrustedHolder(context.Background(), tr, NumKey(7), tc.comments, trust)
			if err != nil || got != tc.want {
				t.Errorf("plain %v, %s: %q, %v; want %q", plain, name, got, err, tc.want)
			}
		}
	}
}
