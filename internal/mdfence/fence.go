// Package mdfence classifies lines inside Markdown backtick and tilde fences.
// Callers remove any container indentation before scanning nested blocks.
package mdfence

import "strings"

// Scanner tracks a fenced block. The zero value is outside a fence. Openers
// allow up to three spaces before three or more matching backticks or tildes.
// A backtick opener's info string cannot contain a backtick. A close must use
// the opening character, at least its width, and no trailing non-whitespace.
type Scanner struct {
	char  byte
	width int
}

// Inside reports whether the last scanned line left a fence open.
func (f *Scanner) Inside() bool { return f.char != 0 }

// Literal advances the fence state and reports whether line is literal text,
// including opening and closing fence lines.
func (f *Scanner) Literal(line string) bool {
	inside := f.Inside()
	t := strings.TrimLeft(line, " ")
	if len(line)-len(t) > 3 || len(t) < 3 || (t[0] != '`' && t[0] != '~') {
		return inside
	}
	n := 0
	for n < len(t) && t[n] == t[0] {
		n++
	}
	if n < 3 {
		return inside
	}
	if !inside {
		if t[0] == '`' && strings.Contains(t[n:], "`") {
			return false
		}
		f.char, f.width = t[0], n
		return true
	}
	if t[0] == f.char && n >= f.width && strings.TrimSpace(t[n:]) == "" {
		f.char, f.width = 0, 0
	}
	return true
}

// LineStarts returns the byte offsets of literal line starts, fence lines
// included. It keeps offsets in the original text, including CRLF newlines.
func LineStarts(content string) map[int]bool {
	out := map[int]bool{}
	var fence Scanner
	for pos := 0; pos < len(content); {
		end, next := len(content), len(content)
		if eol := strings.IndexByte(content[pos:], '\n'); eol >= 0 {
			end = pos + eol
			next = end + 1
		}
		if fence.Literal(strings.TrimRight(content[pos:end], "\r")) {
			out[pos] = true
		}
		pos = next
	}
	return out
}
