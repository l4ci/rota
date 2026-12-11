package hook

import (
	"path"
	"strings"
)

// maxBraceWords caps the words one brace word expands to. A larger word is
// treated as naming everything: the guard fails closed.
const maxBraceWords = 512

var (
	forgeNames = []string{"gh", "glab", "rota"}
	// The words of `rota tracker call` that a brace group or glob could build.
	trackerNames = []string{"tracker", "call", "--"}
)

// patternNames reports whether an unquoted brace or glob word may expand to a
// word whose base name is one of names (#5351). The shell expands it before
// any wrapper starts, so the guard cannot tell by the wrapper's name whether
// the expansion becomes a program. A glob made only of wildcards (`*`) names
// nothing in particular and is not counted.
func patternNames(word string, names []string) bool {
	alts, ok := expandBraces(word)
	if !ok {
		return true
	}
	for _, alt := range alts {
		base := path.Base(alt)
		if !strings.ContainsAny(base, "*?[") {
			for _, n := range names {
				if base == n {
					return true
				}
			}
			continue
		}
		if strings.Trim(base, "*?[]") == "" {
			continue
		}
		// Bash negates a class with `!`, Go with `^`; POSIX classes
		// (`[[:alpha:]]`) are not Go syntax at all, so they match anything.
		if strings.Contains(base, "[:") || strings.Contains(base, "[=") || strings.Contains(base, "[.") {
			return true
		}
		base = strings.ReplaceAll(base, "[!", "[^")
		for _, n := range names {
			if m, err := path.Match(base, n); m || err != nil {
				return true
			}
		}
	}
	return false
}

// expandBraces expands the brace groups of w that hold a top-level comma, as
// the shell does. A group without a comma stays literal. It reports false when
// the result would pass maxBraceWords.
func expandBraces(w string) ([]string, bool) {
	out, ok := expandBracesN(w, maxBraceWords)
	return out, ok
}

func expandBracesN(w string, limit int) ([]string, bool) {
	start := strings.IndexByte(w, '{')
	for start >= 0 {
		depth, end := 0, -1
		var commas []int
	scan:
		for i := start; i < len(w); i++ {
			switch w[i] {
			case '{':
				depth++
			case '}':
				if depth--; depth == 0 {
					end = i
					break scan
				}
			case ',':
				if depth == 1 {
					commas = append(commas, i)
				}
			}
		}
		if end < 0 || len(commas) == 0 {
			// Not a group (no close or no comma): the `{` is literal.
			next := strings.IndexByte(w[start+1:], '{')
			if next < 0 {
				return []string{w}, true
			}
			start += 1 + next
			continue
		}
		prefix, suffix := w[:start], w[end+1:]
		var out []string
		from := start + 1
		for _, to := range append(commas, end) {
			alts, ok := expandBracesN(prefix+w[from:to]+suffix, limit)
			if !ok || len(out)+len(alts) > limit {
				return nil, false
			}
			out = append(out, alts...)
			from = to + 1
		}
		return out, true
	}
	return []string{w}, true
}
