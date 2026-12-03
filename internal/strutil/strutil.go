// Package strutil holds the small text helpers several packages used to carry
// their own copies of: the first meaningful line of command output, a
// rune-safe clip, the last lines of a text, a short commit SHA, the first
// non-empty string and a default for an empty one.
package strutil

import (
	"fmt"
	"slices"
	"strings"
	"unicode"

	"github.com/l4ci/rota/internal/pystr"
)

// shaLen is how many characters of a commit SHA the messages show.
const shaLen = 7

// SortedKeys returns the map's string keys in ascending order, with a non-nil
// empty slice for a nil or empty map.
func SortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}

// FirstLine returns the first line of s that has text, stripped of Python
// whitespace, or "" when there is none. It trims a failed command's stderr to
// the line worth quoting.
func FirstLine(s string) string {
	for _, l := range pystr.Splitlines(s) {
		if l = pystr.Strip(l); l != "" {
			return l
		}
	}
	return ""
}

// Clip is Python's s[:n] on characters: it cuts s to n runes and never splits
// one.
func Clip(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n])
	}
	return s
}

// Cut bounds s to limit runes and marks a cut with suffix. Text of limit runes
// or fewer comes back as is. A longer text keeps its first keep runes (never
// fewer than 0) followed by suffix, so the caller decides whether the suffix
// counts toward limit. A limit of 0 or less gives "".
func Cut(s string, limit, keep int, suffix string) string {
	if limit <= 0 {
		return ""
	}
	r := []rune(s)
	if len(r) <= limit {
		return s
	}
	return string(r[:max(keep, 0)]) + suffix
}

// ShortSHA abbreviates a commit or tree SHA to 7 characters; a shorter value
// comes back as is.
func ShortSHA(sha string) string {
	if len(sha) > shaLen {
		return sha[:shaLen]
	}
	return sha
}

// FirstNonEmpty returns the first of vs that is not "", or "" when there is
// none. A whitespace-only value counts as non-empty.
func FirstNonEmpty(vs ...string) string {
	for _, v := range vs {
		if v != "" {
			return v
		}
	}
	return ""
}

// OrDefault returns v, or d when v is "".
func OrDefault(v, d string) string {
	if v == "" {
		return d
	}
	return v
}

// TailLines returns the last n lines of s, ignoring trailing newlines.
func TailLines(s string, n int) string {
	lines := strings.Split(strings.TrimRight(s, "\n"), "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, "\n")
}

// isControl is the one rule for untrusted display text: control runes (escape
// sequences, backspace, bell, DEL, C1) and format runes (zero-width, bidi,
// soft hyphen, tag characters), which hide or reorder what a reader sees.
func isControl(r rune) bool { return unicode.IsControl(r) || unicode.Is(unicode.Cf, r) }

// HasControl reports whether s holds a control or format rune.
func HasControl(s string) bool { return strings.ContainsFunc(s, isControl) }

// StripControls drops the control and format runes of s except those in keep.
func StripControls(s string, keep ...rune) string {
	return strings.Map(func(r rune) rune {
		if isControl(r) && !slices.Contains(keep, r) {
			return -1
		}
		return r
	}, s)
}

// Display strips control and format runes from untrusted text and bounds it to
// limit runes, ending a cut text in an ellipsis.
func Display(s string, limit int) string {
	return Cut(StripControls(s), limit, limit-1, "…")
}

// HumanBytes is a size in the largest unit that keeps it above 1.
func HumanBytes(n uint64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := uint64(unit), 0
	for m := n / unit; m >= unit; m /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %ciB", float64(n)/float64(div), "KMGTPE"[exp])
}

// MinSHA is the shortest abbreviation SameSHA accepts as naming a commit.
const MinSHA = 7

// SameSHA reports whether two commit ids name the same commit. Ids may be
// abbreviated, so either may be the prefix of the other, but each must carry at
// least MinSHA characters: an empty or very short id never matches.
func SameSHA(a, b string) bool {
	if len(a) < MinSHA || len(b) < MinSHA {
		return false
	}
	return strings.HasPrefix(a, b) || strings.HasPrefix(b, a)
}
