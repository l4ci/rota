package shlex

import (
	"reflect"
	"strings"
	"testing"
)

func TestSplit(t *testing.T) {
	cases := []struct {
		in   string
		want []string
		bad  bool
	}{
		{"claude --model sonnet", []string{"claude", "--model", "sonnet"}, false},
		{`sh -c "claude -c"`, []string{"sh", "-c", "claude -c"}, false},
		{`a 'b c' d\ e`, []string{"a", "b c", "d e"}, false},
		{`a "" b`, []string{"a", "", "b"}, false},
		{`a "b \" c"`, []string{"a", `b " c`}, false},
		{`a "b \n c"`, []string{"a", `b \n c`}, false},
		{`claude "oops`, nil, true},
		{`a \`, nil, true},
		{"", nil, false},
	}
	for _, c := range cases {
		got, err := Split(c.in)
		if (err != nil) != c.bad {
			t.Errorf("Split(%q) err = %v, want bad=%v", c.in, err, c.bad)
			continue
		}
		if !c.bad && !reflect.DeepEqual(got, c.want) && !(len(got) == 0 && len(c.want) == 0) {
			t.Errorf("Split(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestQuote(t *testing.T) {
	for in, want := range map[string]string{"abc/d-e.f": "abc/d-e.f", "": "''", "a b": "'a b'", "it's": `'it'\''s'`, "$x": "'$x'"} {
		if got := Quote(in); got != want {
			t.Errorf("Quote(%q) = %s, want %s", in, got, want)
		}
	}
}

func TestQuoteAlways(t *testing.T) {
	for in, want := range map[string]string{"abc": "'abc'", "": "''", "it's": `'it'\''s'`} {
		if got := QuoteAlways(in); got != want {
			t.Errorf("QuoteAlways(%q) = %s, want %s", in, got, want)
		}
	}
}

func TestScannerWord(t *testing.T) {
	isBreak := func(c byte) bool { return c == ' ' || c == ';' }
	for _, tc := range []struct {
		in, word string
		rest     string
		nested   []string
	}{
		{`a'b c'"d\"e"f g`, `ab cd"ef`, " g", nil},
		{`x\;y;z`, `x;y`, ";z", nil},
		{`'a\b' tail`, `a\b`, " tail", nil},
		{`$'A' tail`, `A`, " tail", nil},
		{`$'' tail`, ``, " tail", nil},
		{`$"git" tail`, `git`, " tail", nil},
		{`pre$" a ; b"post tail`, `pre a ; bpost`, " tail", nil},
		{`$"a\"b\qc" tail`, `a"b\qc`, " tail", nil},
		{`$"$(inner)" tail`, ``, " tail", []string{`inner`}},
		{`"$\"git\"" tail`, `$"git"`, " tail", nil},
		{`pre$' a ; $x $(cmd)'post tail`, `pre a ; $x $(cmd)post`, " tail", nil},
		{`${v#';'} tail`, `${v#';'}`, " tail", nil},
		{`"$(echo "$(inner)")" tail`, ``, " tail", []string{`echo "$(inner)"`}},
		{"`cmd`;", ``, ";", []string{"cmd"}},
		{`$((1+2)) z`, ``, " z", nil},
	} {
		sc := &Scanner{S: tc.in}
		got, err := sc.Word(isBreak)
		if err != nil {
			t.Fatalf("%q: %v", tc.in, err)
		}
		if got != tc.word {
			t.Errorf("%q: word %q, want %q", tc.in, got, tc.word)
		}
		if sc.S[sc.I:] != tc.rest {
			t.Errorf("%q: rest %q, want %q", tc.in, sc.S[sc.I:], tc.rest)
		}
		if strings.Join(sc.Nested, "|") != strings.Join(tc.nested, "|") {
			t.Errorf("%q: nested %q, want %q", tc.in, sc.Nested, tc.nested)
		}
	}
	for _, bad := range []string{`'open`, `"open`, "`open", `$(open`, `$'open`, `$'`, `$"open`} {
		if _, err := (&Scanner{S: bad}).Word(isBreak); err != ErrUnbalanced {
			t.Errorf("%q: err %v", bad, err)
		}
	}
	for _, ambiguous := range []string{`$'\''`, `$'\\'`, `$'a\nb'`} {
		if _, err := (&Scanner{S: ambiguous}).Word(isBreak); err != ErrANSIQuote {
			t.Errorf("%q: err %v, want ErrANSIQuote", ambiguous, err)
		}
	}
}

func TestSubstitutionHeredoc(t *testing.T) {
	for _, tc := range []struct{ in, body, rest string }{
		{"$(cat <<EOF\n' \" ) (\nEOF\n) z", "cat <<EOF\n' \" ) (\nEOF\n", " z"},
		{"$(cat << 'E F'\n)\nE F\n)z", "cat << 'E F'\n)\nE F\n", "z"},
		{"$(cat <<-EOF\n\t)\n\tEOF\n)z", "cat <<-EOF\n\t)\n\tEOF\n", "z"},
		{"$(cat <<EOF\n'\nEOF) z", "cat <<EOF\n'\nEOF", " z"},
		{"$(a \"$(cat <<EOF\n\"\nEOF\n)\") z", "a \"$(cat <<EOF\n\"\nEOF\n)\"", " z"},
		{"$(echo $(($(cat <<EOF\n)\nEOF\n)))) z", "echo $(($(cat <<EOF\n)\nEOF\n)))", " z"},
		{"$(cat <<$'A'\nA\n) $A\n)", "cat <<$'A'\nA\n", " $A\n)"},
		{"$(cat <<$\"A\"\nA\n) $A\n)", "cat <<$\"A\"\nA\n", " $A\n)"},
		{"$(cat <<\\A\n)\nA\n) z", "cat <<\\A\n)\nA\n", " z"},
		{"$(cat <<A'B'\nA\n)\nAB\n) z", "cat <<A'B'\nA\n)\nAB\n", " z"},
		{"$(cat <<A\nx\\\nA\n)\nA\n) z", "cat <<A\nx\\\nA\n)\nA\n", " z"},
		{"$(cat <<EOF\nm\nEOF )z", "cat <<EOF\nm\nEOF ", "z"},
		// No delimiter line, a here-string, a shift and a comment are not bodies.
		{"$(cat <<EOF) z", "cat <<EOF", " z"},
		{"$(cat <<EOF\n) z", "cat <<EOF\n", " z"},
		{"$(cat <<<x\n) x\n", "cat <<<x\n", " x\n"},
		{"$(echo $((1<<2))\n) 2\n", "echo $((1<<2))\n", " 2\n"},
		{"$(echo # <<A\n) A\n", "echo # <<A\n", " A\n"},
		{"$(test -d \"$d\" && cd $HOME; cat <<A >f 2>&1\n)\nA\n) z", "test -d \"$d\" && cd $HOME; cat <<A >f 2>&1\n)\nA\n", " z"},
		// After ${...} the scan no longer trusts a `<<`.
		{"$(echo ${v}; cat <<A\n) A\n", "echo ${v}; cat <<A\n", " A\n"},
		{"$(echo '<<A'\n) A\n", "echo '<<A'\n", " A\n"},
	} {
		sc := &Scanner{S: tc.in}
		if err := sc.Substitution(); err != nil {
			t.Errorf("%q: %v", tc.in, err)
			continue
		}
		if len(sc.Nested) != 1 || sc.Nested[0] != tc.body || sc.S[sc.I:] != tc.rest {
			t.Errorf("%q: nested %q rest %q, want %q %q", tc.in, sc.Nested, sc.S[sc.I:], tc.body, tc.rest)
		}
	}
}

func TestSubstitutionAmbiguousHeredoc(t *testing.T) {
	// Each `<<` here is not provably a here-document, and the two readings differ.
	for _, in := range []string{
		"$([[ x =~ (<<A) ]]\n); y\nA\n)",
		"$([[ x == @(<<A|b) ]]\n); y\nA\n)",
		"$(echo @(<<A|b)\n); y\nA\n)",
		"$(echo ${v}; cat <<A\n)\nA\n)",
		"$([ -f x ] && cat <<A\n)\nA\n)",
		"$(<<A cat\n)\nA\n)",
		"$(cat x; <<A\n)\nA\n)",
		"$(echo \\x; cat <<A\n'\nA\n)",
		"$(echo \"$[1]\"; cat <<A\n'\nA\n)",
		"$(echo ${v}; cat <<\")\"\n)\n)",
	} {
		sc := &Scanner{S: in}
		if err := sc.Substitution(); err != ErrAmbiguous {
			t.Errorf("%q: err %v, nested %q; want ErrAmbiguous", in, err, sc.Nested)
		}
	}
}

func TestHeredocHeader(t *testing.T) {
	// want is the delimiter bash 5.2 ends the body at.
	for _, tc := range []struct {
		in, want string
		raw      bool
	}{
		{"<<A", "A", false}, {"<<-A", "A", false}, {"<< 'A B'", "A B", true},
		{`<<\A`, "A", true}, {"<<A'B'", "AB", true}, {`<<A"B"`, "AB", true},
		{"<<$'A'", "A", true}, {`<<$"A"`, "A", true}, {"<<A$'B'", "AB", true},
		{"<<$A", "$A", false}, {"<<${A}", "${A}", false}, {"<<A$", "A$", false},
		{`<<"a\$b"`, "a$b", true}, {`<<"a\b"`, `a\b`, true},
		{"<<A\\\nB", "AB", false}, {"<<A\r\n", "A\r", false},
	} {
		sc := &Scanner{S: tc.in}
		h, err := sc.HeredocHeader()
		if err != nil || h.Delim != tc.want || h.Raw != tc.raw {
			t.Errorf("%q: %q raw=%v err=%v, want %q raw=%v", tc.in, h.Delim, h.Raw, err, tc.want, tc.raw)
		}
	}
	for _, in := range []string{`<<$'A\tB'`, `<<$"A$B"`, "<<$$'A'", "<<$(x)", "<<`x`", `<<"$(x)"`, "<<${A B}", "<<$[1]"} {
		if h, err := (&Scanner{S: in}).HeredocHeader(); err != ErrAmbiguous {
			t.Errorf("%q: %q err=%v, want ErrAmbiguous", in, h.Delim, err)
		}
	}
}
func TestScannerPatternCount(t *testing.T) {
	for _, c := range []struct {
		in      string
		pattern int
	}{
		{`a{b,c}`, 1}, {`a?`, 1}, {`a*`, 1}, {`a[b]`, 1}, {`a[b`, 0}, {`a[g' ']e`, 1}, {`a[g\" \"]e`, 1}, {`a[g\\ ]e`, 1}, {`{owner}`, 0},
		{`"a?*"`, 0}, {`'a[b]'`, 0}, {`a\?`, 0}, {`$?`, 0}, {`$*`, 0}, {`a?b*`, 2}, {`$$?`, 1}, {`$$$?`, 0},
	} {
		sc := &Scanner{S: c.in}
		if _, err := sc.Word(func(byte) bool { return false }); err != nil {
			t.Fatalf("Word(%q): %v", c.in, err)
		}
		if sc.Pattern != c.pattern {
			t.Errorf("Word(%q) Pattern = %d, want %d", c.in, sc.Pattern, c.pattern)
		}
	}
}

func TestScannerOpaqueBraces(t *testing.T) {
	for _, c := range []struct {
		in     string
		opaque int
	}{
		{`{a,b}`, 0}, {`{a,"b c"}`, 0}, {`{a,"{"}`, 1}, {`{a,b\}}`, 1}, {`{a,'}'}`, 1}, {`{a,"x,y"}`, 1}, {`"{"a`, 0},
	} {
		sc := &Scanner{S: c.in}
		if _, err := sc.Word(func(byte) bool { return false }); err != nil {
			t.Fatalf("Word(%q): %v", c.in, err)
		}
		if sc.Opaque != c.opaque {
			t.Errorf("Word(%q) Opaque = %d, want %d", c.in, sc.Opaque, c.opaque)
		}
	}
}
