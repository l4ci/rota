package pystr

import (
	"strings"
	"unicode/utf8"
)

// TailText is strings.Join(Splitlines(s)[last n lines], "\n"). A nonpositive
// n keeps all lines. Walk backwards so even large scrollback only costs as
// much as the requested window. LF-only windows are slices of the input.
func TailText(s string, n int) string {
	start, end, mixed := 0, len(s), false
	for i := len(s) - 1; i >= 0; i-- {
		after := i + 1
		r := rune(s[i])
		if r >= utf8.RuneSelf {
			var size int
			r, size = utf8.DecodeLastRuneInString(s[:after])
			i = after - size
		}
		if !isLineBreak(r) {
			continue
		}
		if r == '\n' && i > 0 && s[i-1] == '\r' {
			i--
		}
		// A final terminator ends the last line without adding a blank one.
		if after == len(s) {
			end = i
			continue
		}
		if n == 1 {
			start = after
			break
		}
		if n > 1 {
			n--
		}
		mixed = mixed || s[i] != '\n'
	}
	if !mixed {
		return s[start:end]
	}
	var b strings.Builder
	b.Grow(end - start)
	for start < end {
		stop, next := lineEnd(s[start:end])
		b.WriteString(s[start : start+stop])
		if next > stop {
			b.WriteByte('\n')
		}
		start += next
	}
	return b.String()
}
