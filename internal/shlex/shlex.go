// Package shlex splits a command line the way Python's shlex.split does in
// POSIX mode: whitespace separates words, single quotes are literal, double
// quotes allow \" and \\ escapes, and a bare backslash escapes the next rune.
package shlex

import (
	"errors"
	"strings"
)

// ErrUnbalanced is returned for an unterminated quote or a trailing backslash.
var ErrUnbalanced = errors.New("shlex: no closing quotation")

// ErrAmbiguous is returned when a substitution holds a `<<` that may or may not
// announce a here-document, and the two readings differ.
var ErrAmbiguous = errors.New("shlex: cannot tell where a here-document ends")

// ErrANSIQuote is returned for ANSI-C quoting with escapes Scanner cannot decode.
// The decoded text could name a command absent from the source spelling.
var ErrANSIQuote = errors.New("shlex: cannot read ANSI-C quoting with backslashes")

// Split breaks s into words. A word that is quoted but empty ("") stays an
// empty word, as in Python.
func Split(s string) ([]string, error) {
	var (
		words []string
		cur   strings.Builder
		have  bool
	)
	rs := []rune(s)
	for i := 0; i < len(rs); i++ {
		r := rs[i]
		switch {
		case r == ' ' || r == '\t' || r == '\n' || r == '\r':
			if have {
				words = append(words, cur.String())
				cur.Reset()
				have = false
			}
		case r == '\\':
			if i+1 >= len(rs) {
				return nil, errors.New("shlex: no escaped character")
			}
			i++
			cur.WriteRune(rs[i])
			have = true
		case r == '\'':
			have = true
			j := i + 1
			for ; j < len(rs) && rs[j] != '\''; j++ {
				cur.WriteRune(rs[j])
			}
			if j >= len(rs) {
				return nil, ErrUnbalanced
			}
			i = j
		case r == '"':
			have = true
			j := i + 1
			for ; j < len(rs) && rs[j] != '"'; j++ {
				if rs[j] == '\\' && j+1 < len(rs) && (rs[j+1] == '"' || rs[j+1] == '\\') {
					j++
				}
				cur.WriteRune(rs[j])
			}
			if j >= len(rs) {
				return nil, ErrUnbalanced
			}
			i = j
		default:
			cur.WriteRune(r)
			have = true
		}
	}
	if have {
		words = append(words, cur.String())
	}
	return words, nil
}

// Join is the inverse of Split: it quotes each word so a POSIX shell reads the
// line back as the same words. A word of only safe characters stays bare.
func Join(words []string) string {
	out := make([]string, len(words))
	for i, w := range words {
		out[i] = Quote(w)
	}
	return strings.Join(out, " ")
}

// Quote quotes w for a POSIX shell; a word of only safe characters stays bare.
func Quote(w string) string {
	if w != "" && strings.IndexFunc(w, func(r rune) bool {
		return !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("@%+=:,./-_", r))
	}) < 0 {
		return w
	}
	return QuoteAlways(w)
}

// QuoteAlways single-quotes w, escaping embedded single quotes, even when w
// is safe bare.
func QuoteAlways(w string) string {
	return "'" + strings.ReplaceAll(w, "'", `'\''`) + "'"
}
