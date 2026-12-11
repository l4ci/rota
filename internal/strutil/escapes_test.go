package strutil

import "testing"

func TestStripHandlesNonSGRCSI(t *testing.T) {
	for _, tc := range []struct {
		in, want string
		width    int
	}{
		{"a\x1b[2Kb text\x1b[31mred", "ab textred", 10},
		{"\x1b[1;5Hx\x1b[?25ly", "xy", 2},
		// Text after a non-SGR CSI holds an 'm': the old first-m rule would eat up to it.
		{"a\x1b[2Kmore", "amore", 5},
		{"\x1b[Hmmm\x1b[Jm", "mmm" + "m", 4},
		// Unterminated: the rest is dropped from Strip and from Width's count (as stripDim did).
		{"a\x1b[31", "a", 1},
		{"a\x1b[31 12", "a", 1},
		// Width counts runes, not bytes.
		{"é☃日\x1b[31m本", "é☃日本", 4},
		// ESC not starting a CSI passes through: bare, OSC, charset select.
		{"a\x1bb", "a\x1bb", 3},
		{"a\x1b", "a\x1b", 2},
		{"\x1b]0;t\x07x", "\x1b]0;t\x07x", 7},
		{"\x1b(Bx", "\x1b(Bx", 4},
	} {
		if got := Strip(tc.in); got != tc.want {
			t.Errorf("Strip(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestSanitize(t *testing.T) {
	for _, tc := range []struct {
		in     string
		keepNL bool
		want   string
	}{
		{"a\nb\tc", true, "a\nb c"},
		{"a\nb\tc", false, "a b c"},
		{"a\x1b[2Kb\x1b[31mc\x07\x7f\u0085d", true, "abcd"},
		{"ok é ☃", false, "ok é ☃"},
		// OSC 8 hyperlinks: untrusted text cannot smuggle its own link, ST- or BEL-terminated.
		{"a\x1b]8;;https://evil.example\x1b\\click\x1b]8;;\x1b\\ b", false, "aclick b"},
		{"a\x1b]8;;https://evil.example\x07click\x1b]8;;\x07 b", false, "aclick b"},
		// Format runes (unicode.Cf) hide or reorder text: bidi override, zero-width space, tag character.
		{"a‮b", false, "ab"},
		{"a​b", false, "ab"},
		{"a\U000e0041b", false, "ab"},
		{"a­b", true, "ab"},
		{"ünï ß 日本", false, "ünï ß 日本"},
	} {
		if got := Sanitize(tc.in, tc.keepNL); got != tc.want {
			t.Errorf("Sanitize(%q, %v) = %q, want %q", tc.in, tc.keepNL, got, tc.want)
		}
	}
}
