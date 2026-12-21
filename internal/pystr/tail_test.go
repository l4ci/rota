package pystr

import (
	"math"
	"strings"
	"testing"
)

func checkTail(t *testing.T, s string, n int) {
	t.Helper()
	lines := Splitlines(s)
	if n > 0 && len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	if got, want := TailText(s, n), strings.Join(lines, "\n"); got != want {
		t.Fatalf("TailText(%q, %d) = %q, want %q", s, n, got, want)
	}
}

func TestTailTextSplitlinesParity(t *testing.T) {
	terms := []string{"", "\n", "\r", "\r\n", "\v", "\f", "\x1c", "\x1d", "\x1e", "\u0085", "\u2028", "\u2029", "\x85", "\xe2\x80", "\xa8", "\xff"}
	for _, a := range terms {
		for _, b := range terms {
			for _, n := range []int{math.MinInt, 0, 1, 2, 3, math.MaxInt} {
				checkTail(t, "α"+a+b+"🙂"+a+b, n)
				checkTail(t, a+b, n)
			}
		}
	}
}

func FuzzTailText(f *testing.F) {
	f.Add("x\r\n\n\u2028y\r", 2)
	f.Add("a\x85\xff\v\r\rb\n", 0)
	f.Fuzz(checkTail)
}
