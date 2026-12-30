package trackertest

import (
	"context"

	"github.com/l4ci/rota/internal/tracker"
)

func gitHub() tracker.Adapter {
	a, err := tracker.New(context.Background(), tracker.Settings{}, "github", "")
	if err != nil {
		panic(err)
	}
	return a
}

// GitHubClosedNumbers lets fake forges use the real GitHub closing convention.
func GitHubClosedNumbers(body string) []int { return gitHub().ClosedNumbers(body) }

// GitHubClosedKeys is GitHubClosedNumbers for a fake's issue side.
func GitHubClosedKeys(c tracker.ClosingSource) []tracker.IssueKey { return gitHub().ClosedKeys(c) }
