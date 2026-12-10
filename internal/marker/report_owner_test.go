package marker

import (
	"os"
	"strings"
	"testing"

	"github.com/l4ci/rota/internal/sourceguard"
)

// Report grammar belongs here; callers may keep literal whole-report fixtures.
func TestReportGrammarOwnedByMarker(t *testing.T) {
	err := sourceguard.Walk("..", func(path, rel string) error {
		if strings.HasPrefix(rel, "marker/") && !strings.Contains(strings.TrimPrefix(rel, "marker/"), "/") || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		body, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if strings.Contains(string(body), "rota:report") || strings.Contains(string(body), "marker.KindReport") {
			t.Errorf("%s owns report marker grammar outside marker", path)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
