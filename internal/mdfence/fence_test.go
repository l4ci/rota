package mdfence

import (
	"reflect"
	"testing"
)

func TestScanner(t *testing.T) {
	for _, tc := range []struct {
		name   string
		lines  []string
		want   []bool
		inside bool
	}{
		{
			name:  "backtick in backtick info is not an opener",
			lines: []string{"```lang`invalid", "heading", "~~~valid", "text", "~~~", "outside"},
			want:  []bool{false, false, true, true, true, false},
		},
		{
			name:  "tilde info allows backticks",
			lines: []string{"~~~lang`valid", "text", "~~~~", "outside"},
			want:  []bool{true, true, true, false},
		},
		{
			name:  "longer backtick close",
			lines: []string{"````go", "```", "still literal", "`````", "outside"},
			want:  []bool{true, true, true, true, false},
		},
		{
			name:  "tilde close needs matching width and no text",
			lines: []string{"~~~~go", "~~~", "````", "~~~~ trailing", "still literal", "~~~~~", "outside"},
			want:  []bool{true, true, true, true, true, true, false},
		},
		{
			name:  "backtick close rejects trailing text",
			lines: []string{"```", "``` trailing", "still literal", "```", "outside"},
			want:  []bool{true, true, true, true, false},
		},
		{
			name:  "three spaces and closing whitespace",
			lines: []string{"   ```go\r", "text\r", "   ```` \t\r", "outside"},
			want:  []bool{true, true, true, false},
		},
		{
			name:  "four spaces and short markers do not open",
			lines: []string{"    ```", "    ~~~", "``", "~~", "text"},
			want:  []bool{false, false, false, false, false},
		},
		{
			name:   "unclosed fence stays literal",
			lines:  []string{"```go", "text", "~~~", "text"},
			want:   []bool{true, true, true, true},
			inside: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var fence Scanner
			for i, line := range tc.lines {
				if got := fence.Literal(line); got != tc.want[i] {
					t.Errorf("line %d (%q): Literal = %v, want %v", i, line, got, tc.want[i])
				}
			}
			if got := fence.Inside(); got != tc.inside {
				t.Errorf("Inside = %v, want %v", got, tc.inside)
			}
		})
	}
}

func TestLineStarts(t *testing.T) {
	for _, tc := range []struct {
		name, text string
		want       map[int]bool
	}{
		{"empty", "", map[int]bool{}},
		{"CRLF and byte offsets", "é\n~~~go\r\nx\r\n~~~~\r\nend", map[int]bool{3: true, 10: true, 13: true}},
		{"invalid info", "```bad`info\nreal", map[int]bool{}},
		{"unclosed without final newline", "```go\nx", map[int]bool{0: true, 6: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := LineStarts(tc.text); !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("LineStarts = %v, want %v", got, tc.want)
			}
		})
	}
}
