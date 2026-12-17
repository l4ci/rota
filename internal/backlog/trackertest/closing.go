package trackertest

import (
	"context"

	"github.com/l4ci/rota/internal/tracker"
)

// GitHubClosedNumbers lets fake forges use the real GitHub closing convention.
func GitHubClosedNumbers(body string) []int {
	a, err := tracker.New(context.Background(), tracker.Settings{}, "github", "")
	if err != nil {
		panic(err)
	}
	return a.ClosedNumbers(body)
}
