package harness

import (
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
)

func writeLines(t *testing.T, path string, lines ...string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
}

func claudeLine(id string, in, out, cr, cw int) string {
	return `{"type":"assistant","message":{"id":"` + id + `","usage":{"input_tokens":` + strconv.Itoa(in) + `,"output_tokens":` + strconv.Itoa(out) +
		`,"cache_read_input_tokens":` + strconv.Itoa(cr) + `,"cache_creation_input_tokens":` + strconv.Itoa(cw) + `}}}`
}

func TestClaudeUsageSumsMainAndSubagentsOnceAndListsSubagents(t *testing.T) {
	dir := t.TempDir()
	main := filepath.Join(dir, "abc.jsonl")
	writeLines(t, main,
		`{"type":"user","message":{"role":"user"}}`,
		claudeLine("m1", 10, 5, 100, 20),
		claudeLine("m1", 10, 5, 100, 20), // streamed twice: counted once
		claudeLine("m2", 1, 2, 3, 4))
	sub := filepath.Join(dir, "abc", "subagents", "agent-1.jsonl")
	writeLines(t, sub, claudeLine("s1", 7, 8, 9, 10))
	got, subs, err := ClaudeUsage(main)
	if err != nil {
		t.Fatal(err)
	}
	if want := (Tokens{Input: 18, Output: 15, CacheRead: 112, CacheWrite: 34}); got != want {
		t.Errorf("tokens %+v, want %+v", got, want)
	}
	if len(subs) != 1 || subs[0] != sub {
		t.Errorf("subagents %v", subs)
	}
}

func TestClaudeUsageMissingFileIsAnError(t *testing.T) {
	if _, _, err := ClaudeUsage(filepath.Join(t.TempDir(), "nope.jsonl")); err == nil {
		t.Fatal("a missing transcript must not read as zero tokens")
	}
}

func TestCodexUsageTakesTheLastTotal(t *testing.T) {
	p := filepath.Join(t.TempDir(), "rollout.jsonl")
	writeLines(t, p,
		`{"type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":10,"cached_input_tokens":4,"output_tokens":2}}}}`,
		`{"type":"event_msg","payload":{"type":"token_count","info":null}}`,
		`{"type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":50,"cached_input_tokens":40,"output_tokens":9,"cache_write_input_tokens":3}}}}`)
	got, err := CodexUsage(p)
	if err != nil {
		t.Fatal(err)
	}
	if want := (Tokens{Input: 50, Output: 9, CacheRead: 40, CacheWrite: 3}); got != want {
		t.Errorf("tokens %+v, want %+v", got, want)
	}
}

func TestCodexUsageWithoutTokenCountIsAnError(t *testing.T) {
	p := filepath.Join(t.TempDir(), "rollout.jsonl")
	writeLines(t, p, `{"type":"session_meta"}`)
	if _, err := CodexUsage(p); err == nil {
		t.Fatal("no token_count event must read as unavailable, not 0")
	}
}

func TestTranscriptUsageRefusesAKindWithoutAReader(t *testing.T) {
	if _, _, err := TranscriptUsage("opencode", "/x"); err == nil {
		t.Fatal("want an error")
	}
}

// Usage that cannot be read is unknown, not a measured zero.
func TestClaudeUsageWithoutUsableUsageIsAnError(t *testing.T) {
	for name, lines := range map[string][]string{
		"no usage at all":      {`{"type":"user","message":{"role":"user"}}`},
		"usage without counts": {`{"type":"assistant","message":{"id":"m1","usage":{}}}`},
		"null counts":          {`{"type":"assistant","message":{"id":"m1","usage":{"input_tokens":null}}}`},
	} {
		p := filepath.Join(t.TempDir(), "s.jsonl")
		writeLines(t, p, lines...)
		if tok, _, err := ClaudeUsage(p); err == nil {
			t.Errorf("%s: got %+v, want an error", name, tok)
		}
	}
}

func TestCodexUsageEmptyEventDoesNotOverwriteAValidTotal(t *testing.T) {
	p := filepath.Join(t.TempDir(), "rollout.jsonl")
	writeLines(t, p,
		`{"type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":50,"output_tokens":9}}}}`,
		`{"type":"event_msg","payload":{"type":"token_count","info":{}}}`,
		`{"type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{}}}}`)
	got, err := CodexUsage(p)
	if err != nil || got != (Tokens{Input: 50, Output: 9}) {
		t.Errorf("got %+v %v, want the earlier total", got, err)
	}
}

func TestCodexUsageOnlyEmptyEventsIsAnError(t *testing.T) {
	p := filepath.Join(t.TempDir(), "rollout.jsonl")
	writeLines(t, p, `{"type":"event_msg","payload":{"type":"token_count","info":{}}}`)
	if tok, err := CodexUsage(p); err == nil {
		t.Errorf("got %+v, want an error", tok)
	}
}

func TestEachLinePreservesFragmentsAndUnterminatedEOF(t *testing.T) {
	for _, size := range []int{0, 1, transcriptBufferSize - len("tail"), transcriptBufferSize - 1, transcriptBufferSize, transcriptBufferSize + 1, (2 << 20) + 113} {
		t.Run(strconv.Itoa(size), func(t *testing.T) {
			p := filepath.Join(t.TempDir(), "lines.jsonl")
			want := []string{"\n", strings.Repeat("x", size) + "\n", "\r\n", strings.Repeat("y", size) + "tail"}
			if err := os.WriteFile(p, []byte(strings.Join(want, "")), 0o600); err != nil {
				t.Fatal(err)
			}
			var got []string
			if err := eachLine(p, func(line []byte) { got = append(got, string(line)) }); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got, want) {
				t.Fatal("line contents or boundaries changed")
			}
		})
	}
}

func TestTranscriptUsageLongRowsWithMalformedNeighbors(t *testing.T) {
	pad := func(row string) string {
		return strings.TrimSuffix(row, "}") + `,"padding":"` + strings.Repeat("x", (2<<20)+113) + `"}`
	}
	for _, tc := range []struct {
		kind, first, last, empty string
		want                     Tokens
	}{
		{
			kind: Claude, first: claudeLine("first", 3, 1, 0, 0),
			last:  strings.Replace(claudeLine("last", 7, 2, 0, 0), `"usage"`, `"\u0075sage"`, 1),
			empty: `{"message":{"id":"last","usage":{}}}`,
			want:  Tokens{Input: 10, Output: 3},
		},
		{
			kind:  Codex,
			first: `{"payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":3,"output_tokens":1}}}}`,
			last:  `{"payload":{"type":"\u0074oken_count","info":{"total_token_usage":{"input_tokens":7,"output_tokens":2}}}}`,
			empty: `{"payload":{"type":"token_count","info":{"total_token_usage":{}}}}`,
			want:  Tokens{Input: 7, Output: 2},
		},
	} {
		for _, newline := range []bool{false, true} {
			t.Run(tc.kind+"/newline="+strconv.FormatBool(newline), func(t *testing.T) {
				p := filepath.Join(t.TempDir(), "session.jsonl")
				rows := []string{"", pad(tc.first), "{broken", " ", tc.empty}
				if tc.kind == Claude {
					rows = append(rows, claudeLine("first", 999, 999, 0, 0),
						pad(claudeLine("invalid", 111, 222, 0, 0))+"trailing garbage")
				}
				rows = append(rows, pad(tc.last))
				// A malformed event after the final total must not replace it.
				// Keep the other case ending on an unterminated valid row.
				if tc.kind == Codex && newline {
					rows = append(rows, pad(tc.first)+"trailing garbage")
				}
				input := strings.Join(rows, "\n")
				if newline {
					input += "\n"
				}
				if err := os.WriteFile(p, []byte(input), 0o600); err != nil {
					t.Fatal(err)
				}
				got, _, err := TranscriptUsage(tc.kind, p)
				if err != nil || got != tc.want {
					t.Fatalf("got %+v, %v; want %+v", got, err, tc.want)
				}
			})
		}
	}
}

func TestTranscriptUsageMeasuredZero(t *testing.T) {
	for kind, row := range map[string]string{
		Claude: `{"message":{"usage":{"input_tokens":0}}}`,
		Codex:  `{"payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":0}}}}`,
	} {
		t.Run(kind, func(t *testing.T) {
			p := filepath.Join(t.TempDir(), "zero.jsonl")
			writeLines(t, p, "", "{broken", row)
			got, _, err := TranscriptUsage(kind, p)
			if err != nil || got != (Tokens{}) {
				t.Fatalf("got %+v, %v; want a measured zero", got, err)
			}
		})
	}
}

func TestEachLineReadError(t *testing.T) {
	if err := eachLine(t.TempDir(), func([]byte) { t.Error("unexpected line") }); err == nil {
		t.Fatal("want an error reading a directory")
	}
}
