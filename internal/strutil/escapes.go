package strutil

import "strings"

// LinkEnd reports where the hyperlink escape (OSC 8) starting at s[i] ends,
// past its BEL or ESC \ terminator (len(s) when unterminated), or -1 when s[i:]
// does not start one. Other OSC sequences are not touched here.
func LinkEnd(s string, i int) int {
	if s[i] != 0x1b || !strings.HasPrefix(s[i:], "\x1b]8;") {
		return -1
	}
	for j := i + 2; j < len(s); j++ {
		switch {
		case s[j] == 0x07:
			return j + 1
		case s[j] == 0x1b && j+1 < len(s) && s[j+1] == '\\':
			return j + 2
		}
	}
	return len(s)
}

// CSIEnd reports where the CSI escape starting at s[i] ends: the index just
// past its final byte (0x40-0x7e), or len(s) when it is unterminated. It
// returns -1 when s[i:] does not start a CSI sequence. Every terminal-safe
// text path in rota scans escapes through it.
func CSIEnd(s string, i int) int {
	if s[i] != 0x1b || i+1 >= len(s) || s[i+1] != '[' {
		return -1
	}
	j := i + 2
	for j < len(s) && (s[j] < 0x40 || s[j] > 0x7e) {
		j++
	}
	if j < len(s) {
		j++
	}
	return j
}

// Strip removes every CSI escape sequence and every hyperlink: the SGR and links
// Style writes and any other CSI (cursor moves, erases) that text from outside
// could carry.
func Strip(s string) string {
	if !strings.Contains(s, "\x1b[") && !strings.Contains(s, "\x1b]8;") {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); {
		if end := CSIEnd(s, i); end >= 0 {
			i = end
			continue
		}
		if end := LinkEnd(s, i); end >= 0 {
			i = end
			continue
		}
		b.WriteByte(s[i])
		i++
	}
	return b.String()
}

// Sanitize makes text from outside (a forge title, a registry line) safe to
// print: CSI sequences are removed, then the remaining control characters
// (C0, DEL, C1) and format runes (zero-width, bidi, soft hyphen, tag
// characters), by the same isControl rule. Tabs become spaces; newlines stay with keepNL and become
// spaces without it.
func Sanitize(s string, keepNL bool) string {
	return strings.Map(func(r rune) rune {
		switch {
		case r == '\n' && keepNL:
			return r
		case r == '\n' || r == '\t':
			return ' '
		case isControl(r):
			return -1
		}
		return r
	}, Strip(s))
}
