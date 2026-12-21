package worker

import (
	"strings"
	"testing"

	"github.com/l4ci/rota/internal/host"
)

func BenchmarkClassifyPane(bm *testing.B) {
	line := "  Running go test ./internal/worker -run TestDispatch (elapsed 2.4s)\n"
	for _, tc := range []struct {
		name, kind    string
		count, window int
		suffix, want  string
	}{
		{"ShortIdle", "claude", 7, 80, "❯ ", StateIdle},
		{"ShortDone", "claude", 7, 80, "● ROTA-DONE w2 https://github.com/example/repo/pull/12\n", StateDone},
		{"FullBusy", "claude", 80, 0, "✻ Working… (esc to interrupt)", StateBusy},
		{"FullDone", "codex", 80, 0, "ROTA-DONE w2 branch\n", StateDone},
		{"TailBusy", "codex", 1800, 40, "• Waiting for background terminal (42s)\n", StateBusy},
		{"TailDone", "claude", 1800, 40, "ROTA-DONE w2 branch\r\n", StateDone},
		{"TailIdle", "claude", 1800, 40, "❯ ", StateIdle},
		{"Quota", "claude", 48, 40, "You've hit your usage limit. resets at 5pm\n", StateLimited},
	} {
		bm.Run(tc.name, func(bm *testing.B) {
			s := strings.Repeat(line, tc.count) + tc.suffix
			if got, ev := ClassifyFor(tc.kind, s, false, tc.window, host.AgentStatus{}); got != tc.want {
				bm.Fatalf("wrong workload: got %s (%s), want %s", got, ev, tc.want)
			}
			bm.ReportAllocs()
			bm.ResetTimer()
			for i := 0; i < bm.N; i++ {
				ClassifyFor(tc.kind, s, false, tc.window, host.AgentStatus{})
			}
		})
	}
}
