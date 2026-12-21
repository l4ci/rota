package harness

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func BenchmarkTranscriptUsage(b *testing.B) {
	for _, tc := range []struct {
		name                string
		subs, rows, payload int
	}{
		{"Tiny", 0, 1, 16}, {"Subagents", 16, 4, 256}, {"Main", 0, 1500, 1024}, {"LongLine", 0, 2, 2 << 20},
	} {
		b.Run(tc.name, func(b *testing.B) {
			dir := b.TempDir()
			main := filepath.Join(dir, "main.jsonl")
			var input strings.Builder
			text := strings.Repeat("x", tc.payload)
			for i := 0; i < tc.rows; i++ {
				fmt.Fprintf(&input, "{\"message\":{\"id\":\"m%d\",\"content\":\"%s\",\"usage\":{\"input_tokens\":3,\"output_tokens\":1}}}\n", i, text)
			}
			write := func(path string) {
				if err := os.WriteFile(path, []byte(input.String()), 0600); err != nil {
					b.Fatal(err)
				}
			}
			write(main)
			if tc.subs > 0 {
				sub := filepath.Join(dir, "main", "subagents")
				if err := os.MkdirAll(sub, 0700); err != nil {
					b.Fatal(err)
				}
				for i := 0; i < tc.subs; i++ {
					write(filepath.Join(sub, fmt.Sprintf("agent-%d.jsonl", i)))
				}
			}
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				tok, subs, err := ClaudeUsage(main)
				if err != nil || len(subs) != tc.subs || tok.Output != int64((1+tc.subs)*tc.rows) {
					b.Fatal(tok, len(subs), err)
				}
			}
		})
	}
}
