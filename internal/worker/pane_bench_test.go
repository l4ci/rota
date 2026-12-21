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
		suffix        string
	}{
		{"ShortIdle", "claude", 7, 80, "❯ "},
		{"ShortDone", "claude", 7, 80, "● ROTA-DONE w2 https://github.com/example/repo/pull/12\n"},
		{"FullBusy", "claude", 80, 0, "✻ Working… (esc to interrupt)"},
		{"FullDone", "codex", 80, 0, "ROTA-DONE w2 branch\n"},
		{"TailBusy", "codex", 1800, 40, "esc to interrupt\n"},
		{"TailDone", "claude", 1800, 40, "ROTA-DONE w2 branch\r\n"},
		{"TailIdle", "claude", 1800, 40, "❯ "},
		{"Quota", "claude", 48, 40, "You've hit your usage limit. resets at 5pm\n"},
	} {
		bm.Run(tc.name, func(bm *testing.B) {
			s := strings.Repeat(line, tc.count) + tc.suffix
			bm.ReportAllocs()
			bm.ResetTimer()
			for i := 0; i < bm.N; i++ {
				ClassifyFor(tc.kind, s, false, tc.window, host.AgentStatus{})
			}
		})
	}
}
