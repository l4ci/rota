package hook

import (
	"strings"

	"github.com/l4ci/rota/internal/shlex"
)

// A small shell tokenizer for the guard (#702). It does not run or expand
// anything: it splits a command line into simple commands (argv word lists)
// and collects the scripts nested in $(...), backticks and process
// substitution, so the policy sees every command the line would run. Text in
// an argument is never a command; only argv[0] positions are.

// parsed is one script: its simple commands in order and the scripts nested
// inside it (command substitutions). nestedBy[i] is how many of nested were
// found by the end of cmds[i]: the substitutions of command i are
// nested[nestedBy[i-1]:nestedBy[i]], and they run before it, in the directory
// the commands before it left. lost[i][j] says word cmds[i][j] held a
// substitution, whose text the word no longer has.
type parsed struct {
	cmds     [][]string
	lost     [][]bool
	split    [][]bool // word held an unquoted expansion
	pattern  [][]bool // word held an unquoted brace group or glob
	opaque   [][]bool // word held a brace group with a quoted or escaped brace or comma
	nested   []string
	nestedBy []int
}

type scanner struct {
	shlex.Scanner
	pending []shlex.Heredoc
	opEnd   int // index just past the last redirect operator the scanner consumed
}

func parseScript(s string) (parsed, error) {
	sc := &scanner{Scanner: shlex.Scanner{S: s}}
	var p parsed
	var cur []string
	var curLost, curSplit, curPattern, curOpaque []bool
	lastEnd := -1 // index just past the last word, for `2>file` fd prefixes
	flush := func() {
		if len(cur) > 0 {
			p.cmds = append(p.cmds, cur)
			p.lost = append(p.lost, curLost)
			p.split = append(p.split, curSplit)
			p.pattern = append(p.pattern, curPattern)
			p.opaque = append(p.opaque, curOpaque)
			p.nestedBy = append(p.nestedBy, len(sc.Nested))
		}
		cur, curLost, curSplit, curPattern, curOpaque = nil, nil, nil, nil, nil
	}
	for sc.I < len(sc.S) {
		c := sc.S[sc.I]
		switch {
		case c == ' ' || c == '\t' || c == '\r':
			sc.I++
		case c == '\n':
			sc.I++
			// The body's substitutions expand before the command that owns the
			// heredoc runs, so they are collected ahead of its flush.
			if err := sc.skipHeredocs(); err != nil {
				return p, err
			}
			flush()
		case c == ';' || c == '(' || c == ')':
			sc.I++
			flush()
		case c == '|' || (c == '&' && !sc.ampersandIsRedirect()):
			sc.I++
			if sc.I < len(sc.S) && sc.S[sc.I] == c {
				sc.I++
			}
			flush()
		case c == '#' && (sc.I == 0 || strings.ContainsRune(" \t\n;|&()", rune(sc.S[sc.I-1]))):
			for sc.I < len(sc.S) && sc.S[sc.I] != '\n' {
				sc.I++
			}
		case c == '<' || c == '>':
			if (sc.Peek(1) == '(') && (c == '<' || c == '>') {
				sc.I++ // process substitution: the ( ends the command and starts a new one
				sc.opEnd = sc.I
				continue
			}
			if c == '<' && sc.Peek(1) == '<' && sc.Peek(2) != '<' {
				if err := sc.heredocHeader(); err != nil {
					return p, err
				}
				continue
			}
			cur = dropFdPrefix(cur, lastEnd, sc.I)
			curLost = curLost[:len(cur)]
			curSplit = curSplit[:len(cur)]
			curPattern = curPattern[:len(cur)]
			curOpaque = curOpaque[:len(cur)]
			if err := sc.redirect(); err != nil {
				return p, err
			}
		case c == '&':
			// Only reachable when ampersandIsRedirect: `&>file`, `<&3`.
			// word() stops on a break byte without advancing, so consume it here.
			if err := sc.redirect(); err != nil {
				return p, err
			}
		default:
			dropped, split, pattern, query, opaque := sc.Dropped, sc.Split, sc.Pattern, sc.Query, sc.Opaque
			w, err := sc.word()
			if err != nil {
				return p, err
			}
			cur = append(cur, w)
			curLost = append(curLost, sc.Dropped > dropped)
			curSplit = append(curSplit, sc.Split > split)
			curOpaque = append(curOpaque, sc.Opaque > opaque)
			curPattern = append(curPattern, patternWord(w, sc.Pattern-pattern, sc.Query-query))
			lastEnd = sc.I
		}
	}
	flush()
	p.nested = sc.Nested
	return p, nil
}

// patternWord reports whether a word with n unquoted brace groups or globs
// (q of them `?`) may become other words or file names. One `?` in front of a
// `key=value` query without a `/` (`issues?state=open`) is the URL query separator, which no
// file name expansion can turn into a path: such a word stays one word.
func patternWord(w string, n, q int) bool {
	if n == 0 {
		return false
	}
	i := strings.IndexByte(w, '?')
	return !(n == 1 && q == 1 && i > 0 && strings.Contains(w[i:], "=") && !strings.Contains(w[i:], "/"))
}

// dropFdPrefix removes a bare-digit word glued to a redirection (`2>x`).
func dropFdPrefix(cur []string, lastEnd, at int) []string {
	if n := len(cur); n > 0 && lastEnd == at && isDigits(cur[n-1]) {
		return cur[:n-1]
	}
	return cur
}

func isDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// ampersandIsRedirect: `2>&1`, `>&2` and `&>file` are redirections, not
// command separators.
func (sc *scanner) ampersandIsRedirect() bool {
	// The previous byte only counts when the scanner consumed it as an
	// operator: an escaped or quoted `>` (`echo \>&& cmd`) is a word byte.
	if sc.I > 0 && sc.opEnd == sc.I && (sc.S[sc.I-1] == '>' || sc.S[sc.I-1] == '<') {
		return true
	}
	return sc.Peek(1) == '>'
}

// redirect consumes a redirection operator and its target word.
func (sc *scanner) redirect() error {
	for sc.I < len(sc.S) && strings.IndexByte("<>&|", sc.S[sc.I]) >= 0 {
		sc.I++
	}
	sc.opEnd = sc.I
	for sc.I < len(sc.S) && (sc.S[sc.I] == ' ' || sc.S[sc.I] == '\t') {
		sc.I++
	}
	if sc.I >= len(sc.S) || shlex.IsWordBreak(sc.S[sc.I]) {
		return nil
	}
	_, err := sc.word()
	return err
}

// heredocHeader reads a here-document header and queues the body skip.
func (sc *scanner) heredocHeader() error {
	sc.opEnd = sc.I + 2
	h, err := sc.HeredocHeader()
	if err != nil {
		return err
	}
	sc.pending = append(sc.pending, h)
	return nil
}

// skipHeredocs drops the body lines of every queued here-document; text in a
// body (a commit message) is data, not commands. An unquoted body still
// expands, so its $(...) and backtick substitutions are queued as nested
// scripts.
func (sc *scanner) skipHeredocs() error {
	pending := sc.pending
	sc.pending = nil
	for _, h := range pending {
		body, _, err := sc.HeredocBody(h, false)
		if err != nil {
			return err
		}
		if h.Raw {
			continue
		}
		if err := sc.expandBody(body); err != nil {
			return err
		}
	}
	return nil
}

// expandBody collects the command substitutions of an unquoted here-document
// body, which bash expands like a double-quoted string.
func (sc *scanner) expandBody(body string) error {
	sub := &scanner{Scanner: shlex.Scanner{S: body}}
	for sub.I < len(sub.S) {
		switch {
		case sub.S[sub.I] == '\\':
			sub.I += 2
		case sub.S[sub.I] == '`':
			if err := sub.Backtick(); err != nil {
				return err
			}
		case sub.S[sub.I] == '$' && sub.Peek(1) == '(':
			if err := sub.Substitution(); err != nil {
				return err
			}
		default:
			sub.I++
		}
	}
	sc.Nested = append(sc.Nested, sub.Nested...)
	return nil
}

// word reads one shell word through the shared quote core.
func (sc *scanner) word() (string, error) { return sc.Word(shlex.IsWordBreak) }
