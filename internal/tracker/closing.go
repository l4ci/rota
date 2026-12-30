package tracker

import (
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/l4ci/rota/internal/pystr"
)

// The closing-keyword patterns of hvlib_tracker. Go's regexp has no
// lookbehind, so "not preceded by a word character" is checked by hand, and
// \s is spelled out as Python's Unicode whitespace.
const (
	pySpace    = `[\t\n\v\f\r\x{1c}-\x{1f}\x{85}\p{Z}]`
	closeVerbs = `close[sd]?|fix(?:es|ed)?|resolve[sd]?`
)

var (
	reClosingGH = regexp.MustCompile(`(?i)(?:` + closeVerbs + `)\b:?` + pySpace + `+#([0-9]+)`)
	reClosingGL = regexp.MustCompile(`(?i)(?:` + closeVerbs + `|implement(?:s|ed)?)\b:?` + pySpace + `+#([0-9]+)`)
)

func closingGH(body string) []int { return closedNumbers(reClosingGH, body) }
func closingGL(body string) []int { return closedNumbers(reClosingGL, body) }

func closedNumbers(re *regexp.Regexp, body string) []int {
	var out []int
	seen := map[int]bool{}
	for _, m := range re.FindAllStringSubmatchIndex(body, -1) {
		if r, _ := utf8.DecodeLastRuneInString(body[:m[0]]); m[0] > 0 && pystr.IsWord(r) {
			continue
		}
		n, err := strconv.Atoi(body[m[2]:m[3]])
		if err != nil || seen[n] {
			continue
		}
		seen[n] = true
		out = append(out, n)
	}
	return out
}

// startsWithWord reports whether s begins with a word character.
func startsWithWord(s string) bool {
	r, n := utf8.DecodeRuneInString(s)
	return n > 0 && pystr.IsWord(r)
}

// keyClosing is the closing convention of a key-based tracker: a PR closes an
// issue by naming its key in the head branch or the title, as the tracker's own
// development panel links them. project is the prefix of the tracker's own keys.
type keyClosing struct{ project string }

func (keyClosing) ClosesIssue(key IssueKey, c ClosingSource) bool { return ClosesByKey(key, c) }

// ClosedKeys leaves out other prefixes: UTF-8 in a title is no issue.
func (k keyClosing) ClosedKeys(c ClosingSource) []IssueKey {
	return slices.DeleteFunc(NamedKeys(c), func(key IssueKey) bool { return !strings.EqualFold(key.Project(), k.project) })
}

// ClosesByKey is the closing convention of a key-based tracker (Jira, Linear):
// a PR closes the issue its key names in the head branch or the title,
// compared without case and not inside a longer key (PROJ-12 is not PROJ-123).
func ClosesByKey(key IssueKey, c ClosingSource) bool {
	return slices.ContainsFunc(NamedKeys(c), func(k IssueKey) bool { return strings.EqualFold(string(k), string(key)) })
}

// CloseStep tells the author of a PR how to make it close keys, all of one
// tracker: a closing keyword each in the body for numbered issues, the keys in
// the title or branch on a key-based tracker, which reads no body.
func CloseStep(keys []IssueKey) string {
	refs, lines := make([]string, len(keys)), make([]string, len(keys))
	numbered := false
	for i, k := range keys {
		refs[i], lines[i] = k.Ref(), "`Closes "+k.Ref()+"`"
		_, numbered = k.Number()
	}
	switch {
	case !numbered:
		return "put " + strings.Join(refs, ", ") + " in the PR title or branch"
	case len(keys) == 1:
		return "add a line " + lines[0] + " to the PR body"
	}
	return "add the lines " + strings.Join(lines, ", ") + " to the PR body"
}

// reKeyToken finds key-shaped tokens (PROJ-12) not inside a longer word; `-`
// and `_` may precede one (fix-PROJ-12), so the leading boundary is any
// character but a letter or digit.
var reKeyToken = regexp.MustCompile(`(?:^|[^A-Za-z0-9])([A-Za-z][A-Za-z0-9_]*-[0-9]+)`)

// NamedKeys is the distinct key-shaped tokens of a PR's head branch, then its
// title, whatever their prefix.
func NamedKeys(c ClosingSource) []IssueKey {
	var out []IssueKey
	for _, text := range []string{c.Branch, c.Title} {
		for _, m := range reKeyToken.FindAllStringSubmatch(text, -1) {
			if key, ok := ParseKey(m[1]); ok && !slices.Contains(out, key) {
				out = append(out, key)
			}
		}
	}
	return out
}
