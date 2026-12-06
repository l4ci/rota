//go:build paneperf

package worker

import (
	"strings"
	"testing"
	"time"

	"github.com/l4ci/rota/internal/host"
)

// Run the wall-clock acceptance check explicitly, without race instrumentation:
// go test -tags paneperf ./internal/worker -run '^TestClassifyLargeCapture$' -count=1 -v
func TestClassifyLargeCapture(t *testing.T) {
	text := strings.Repeat("worker is reading the source and running checks\n", 10000)
	start := time.Now()
	state, evidence := ClassifyPane(nil, text, false, 10000, host.AgentStatus{})
	elapsed := time.Since(start)
	t.Logf("10000-line classification: %s", elapsed)
	if state != StateIdle || evidence != "static pane, no sentinel" {
		t.Fatalf("got %s %q, want IDLE without a sentinel", state, evidence)
	}
	if elapsed >= 100*time.Millisecond {
		t.Fatalf("10000-line classification took %s, want less than 100ms", elapsed)
	}
}
