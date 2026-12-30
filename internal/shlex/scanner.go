package shlex

import "strings"

// Scanner reads shell words from S starting at I without running or expanding
// anything. Unlike Split it knows the shell's quoting well enough to record the
// scripts nested in $(...) and backticks, so a caller that splits on operators
// itself (the guard tokenizer) can reuse the quote rules instead of copying
// them. Quoting rules live here once.
type Scanner struct {
	S string
	I int
	// Nested collects the script text of every command substitution and
	// backtick the scan passed, in order. $((...)) arithmetic is not a script, but
	// the substitutions inside it are collected.
	Nested []string
	// Dropped counts the substitutions whose text was left out of a word,
	// including arithmetic that records nothing in Nested.
	Dropped int
	// Split counts the unquoted expansions the scan passed in a word: text
	// that the shell word-splits and globs, so one word may become several.
	Split int
	// Pattern counts the unquoted brace expansions and pathname globs (`?`,
	// `*`, `[...]`) the scan passed in a word: the shell rewrites the word
	// into other words, or into file names, before the program runs.
	Pattern int
	// Query counts the `?` globs among them.
	Query int
	// Opaque counts the brace groups among them that hold a quoted or escaped
	// brace or comma, which the unquoted text of the word no longer shows.
	Opaque int
}

// Peek returns the byte n past the cursor, or 0 past the end.
func (sc *Scanner) Peek(n int) byte {
	if sc.I+n < len(sc.S) {
		return sc.S[sc.I+n]
	}
	return 0
}

// Word reads one word, resolving quotes and escapes, until a byte for which
// isBreak is true (left unconsumed) or the end. It returns ErrUnbalanced for an
// unterminated quote or substitution, and ErrANSIQuote for ANSI-C quotes with
// backslashes, whose escapes this scanner does not decode.
func (sc *Scanner) Word(isBreak func(byte) bool) (string, error) {
	var b strings.Builder
	for sc.I < len(sc.S) {
		c := sc.S[sc.I]
		switch {
		case c == '\\':
			if sc.I+1 < len(sc.S) {
				if sc.S[sc.I+1] != '\n' {
					b.WriteByte(sc.S[sc.I+1])
				}
				sc.I += 2
			} else {
				sc.I++
			}
		case c == '\'' || c == '$' && sc.Peek(1) == '\'':
			ansi := c == '$'
			if ansi {
				sc.I++ // $'...' removes the dollar as well as the quotes
			}
			end := strings.IndexByte(sc.S[sc.I+1:], '\'')
			if end < 0 {
				return "", ErrUnbalanced
			}
			body := sc.S[sc.I+1 : sc.I+1+end]
			if ansi && strings.ContainsRune(body, '\\') {
				return "", ErrANSIQuote
			}
			b.WriteString(body)
			sc.I += end + 2
		case c == '"' || c == '$' && sc.Peek(1) == '"':
			if c == '$' {
				sc.I++ // $"..." uses double-quote rules without the dollar
			}
			if err := sc.doubleQuoted(&b); err != nil {
				return "", err
			}
		case c == '`':
			sc.Split++
			if err := sc.Backtick(); err != nil {
				return "", err
			}
		case c == '$' && sc.Peek(1) == '(':
			sc.Split++
			if err := sc.Substitution(); err != nil {
				return "", err
			}
		case c == '$' && sc.Peek(1) == '{':
			sc.Split++
			// An unquoted parameter expansion is one word: a `<` or `;` in
			// `${v#<<A}` does not end it or open a here-document.
			if err := sc.paramExpansion(&b); err != nil {
				return "", err
			}
		case isBreak(c):
			return b.String(), nil
		default:
			group, opaque := false, false
			if c == '{' {
				group, opaque = sc.braceExpansion()
			}
			if c == '$' && isExpansionStart(sc.Peek(1)) || group {
				sc.Split++
				if c == '{' {
					sc.Pattern++
					if opaque {
						sc.Opaque++
					}
				}
			}
			if c == '$' && strings.IndexByte("@*?#!-$", sc.Peek(1)) >= 0 && sc.Peek(1) != 0 {
				// $@, $*, $?, $$ ...: the next byte names the parameter, it is not a glob.
				b.WriteByte(c)
				sc.I++
				c = sc.S[sc.I]
			} else if c == '*' || c == '?' || c == '[' && sc.globClass() {
				sc.Pattern++
				if c == '?' {
					sc.Query++
				}
			}
			b.WriteByte(c)
			sc.I++
		}
	}
	return b.String(), nil
}

// braceExpansion reports whether the unquoted `{` at the cursor may open a
// brace expansion (`{a,b}` or `{1..3}`), which the shell turns into several
// words. It reads the group with the shell's quoting rules (quoted spans and
// escapes do not end it, nesting counts, only unquoted blanks end the word)
// and fails closed: a comma or `..` anywhere inside counts, even a quoted one.
func (sc *Scanner) braceExpansion() (group, opaque bool) {
	depth, sep := 0, false
	for i := sc.I; i < len(sc.S); i++ {
		switch c := sc.S[i]; {
		case c == '\\':
			if i+1 < len(sc.S) && strings.IndexByte("{},", sc.S[i+1]) >= 0 {
				opaque = true
			}
			i++
		case c == '\'' || c == '"':
			end := strings.IndexByte(sc.S[i+1:], c)
			// An unterminated span, or one with an escape or expansion the
			// scan does not model, fails closed.
			if end < 0 {
				return true, true
			}
			body := sc.S[i+1 : i+1+end]
			if strings.ContainsAny(body, "\\$`") {
				return true, true
			}
			opaque = opaque || strings.ContainsAny(body, "{},")
			sep = sep || strings.ContainsAny(body, ",") || strings.Contains(body, "..")
			i += end + 1
		case c == '$' || c == '`':
			return true, opaque // $'..', ${..}, $(..) and backticks are not modelled
		case c == '{':
			depth++
		case c == '}':
			if depth--; depth == 0 {
				return sep, opaque && sep
			}
		case c == ',':
			sep = true
		case c == '.' && i+1 < len(sc.S) && sc.S[i+1] == '.':
			sep = true
		case c == ' ' || c == '\t' || c == '\n':
			return false, false
		}
	}
	return false, false
}

// globClass reports whether the unquoted `[` at the cursor has a closing `]`
// before the word ends, so the shell may read it as a pathname pattern. It
// fails closed: quotes and escapes inside are not modelled.
func (sc *Scanner) globClass() bool {
	for i := sc.I + 1; i < len(sc.S); i++ {
		switch sc.S[i] {
		case ']', '\'', '"', '\\':
			return true // quoted or escaped text inside is not modelled: fail closed
		case ' ', '\t', '\n', ';', '|', '&', '<', '>', '(', ')':
			return false
		}
	}
	return false
}

// isExpansionStart reports whether b can follow a `$` to start a parameter.
func isExpansionStart(b byte) bool {
	return b == '_' || b == '@' || b == '*' || b == '?' || b == '#' || b == '!' || b == '-' ||
		b >= '0' && b <= '9' || b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z'
}

// paramExpansion copies `${...}` at the cursor into b verbatim, up to its
// matching brace. Quotes, escapes and nested `${` and `$(` inside it are
// skipped over; an unterminated expansion is ErrUnbalanced.
func (sc *Scanner) paramExpansion(b *strings.Builder) error {
	start := sc.I
	sc.I += 2
	depth := 1
	for sc.I < len(sc.S) && depth > 0 {
		switch c := sc.S[sc.I]; {
		case c == '\\':
			sc.I += 2
		case c == '\'':
			end := strings.IndexByte(sc.S[sc.I+1:], '\'')
			if end < 0 {
				return ErrUnbalanced
			}
			sc.I += end + 2
		case c == '"':
			if err := sc.doubleQuoted(&strings.Builder{}); err != nil {
				return err
			}
		case c == '`':
			if err := sc.Backtick(); err != nil {
				return err
			}
		case c == '$' && sc.Peek(1) == '(':
			if err := sc.Substitution(); err != nil {
				return err
			}
		case c == '$' && sc.Peek(1) == '{':
			depth++
			sc.I += 2
		case c == '}':
			depth--
			sc.I++
		default:
			sc.I++
		}
	}
	if depth > 0 {
		return ErrUnbalanced
	}
	b.WriteString(sc.S[start:sc.I])
	return nil
}

func (sc *Scanner) doubleQuoted(b *strings.Builder) error {
	sc.I++ // opening quote
	for sc.I < len(sc.S) {
		c := sc.S[sc.I]
		switch {
		case c == '"':
			sc.I++
			return nil
		case c == '\\' && sc.I+1 < len(sc.S):
			n := sc.S[sc.I+1]
			if strings.IndexByte("$`\"\\\n", n) >= 0 {
				if n != '\n' {
					b.WriteByte(n)
				}
			} else {
				b.WriteByte('\\')
				b.WriteByte(n)
			}
			sc.I += 2
		case c == '`':
			if err := sc.Backtick(); err != nil {
				return err
			}
		case c == '$' && sc.Peek(1) == '(':
			if err := sc.Substitution(); err != nil {
				return err
			}
		default:
			b.WriteByte(c)
			sc.I++
		}
	}
	return ErrUnbalanced
}

// Backtick consumes a backtick substitution at the cursor and records its body.
func (sc *Scanner) Backtick() error {
	j := sc.I + 1
	for j < len(sc.S) && sc.S[j] != '`' {
		if sc.S[j] == '\\' {
			j++
		}
		j++
	}
	if j >= len(sc.S) {
		return ErrUnbalanced
	}
	sc.Nested = append(sc.Nested, unescapeBacktick(sc.S[sc.I+1:j]))
	sc.Dropped++
	sc.I = j + 1
	return nil
}

// unescapeBacktick undoes the escapes bash removes from a backtick body before
// running it: \` , \\ and \$ lose their backslash. Without this an escaped
// nested backtick stays literal and the command inside it is never collected.
func unescapeBacktick(body string) string {
	if !strings.Contains(body, "\\") {
		return body
	}
	var b strings.Builder
	for i := 0; i < len(body); i++ {
		if body[i] == '\\' && i+1 < len(body) && strings.IndexByte("`\\$", body[i+1]) >= 0 {
			i++
		}
		b.WriteByte(body[i])
	}
	return b.String()
}

// CollectSubstitutions records the substitutions inside text that bash expands
// but does not run as a script: the body of $((...)) arithmetic, or of an
// unquoted here-document. It does not move the cursor.
func (sc *Scanner) CollectSubstitutions(text string) error {
	sub := &Scanner{S: text}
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

// Substitution consumes `$(...)` at the cursor and records its body; `$((...))`
// arithmetic is consumed and only the substitutions inside it are recorded,
// unless the arithmetic opener closes before the final `))`. Parentheses
// inside quotes do not count, nor do those in the body of a here-document
// announced by a plain command (see substitutionEnd).
func (sc *Scanner) Substitution() error {
	arith := sc.Peek(2) == '('
	start := sc.I + 2
	j, arithOpenClose, err := sc.substitutionEnd(sc.I)
	if err != nil {
		return err
	}
	if arith {
		body := sc.S[start : j-1]
		if arithOpenClose != j-2 {
			sc.Nested = append(sc.Nested, body)
		} else {
			if err := sc.CollectSubstitutions(body); err != nil {
				return err
			}
		}
	} else {
		sc.Nested = append(sc.Nested, sc.S[start:j-1])
	}
	sc.Dropped++
	sc.I = j
	return nil
}

// substitutionEnd finds where the `$(` at index at ends: end is the index just
// past its closing parenthesis. For `$((`, arithOpenClose is the index of the
// parenthesis that closes the one right after `$(`: bash treats the body as
// command substitution if it closes before the final two.
func (sc *Scanner) substitutionEnd(at int) (end, arithOpenClose int, err error) {
	arith := at+2 < len(sc.S) && sc.S[at+2] == '('
	j := at + 2
	depth := 1
	arithOpenClose = -1
	comment := false
	// plain holds while the scan has passed only text it can prove cannot give a
	// `<<` another meaning (see isPlainByte). It never comes back: telling where
	// any other construct ends needs a shell parser, and a `<<` wrongly taken as
	// a here-document hides the commands after it.
	plain := !arith
	var pending []announced
	for j < len(sc.S) && depth > 0 {
		switch sc.S[j] {
		case '\\':
			plain = false
			j++
		case '\'':
			if end := strings.IndexByte(sc.S[j+1:], '\''); end >= 0 {
				j += end + 1
			} else {
				plain = false
			}
		case '"':
			for j++; j < len(sc.S) && sc.S[j] != '"'; j++ {
				if sc.S[j] == '\\' {
					j++
				} else if strings.HasPrefix(sc.S[j:], "$(") {
					// Its quotes and here-documents are its own.
					inner, _, err := sc.substitutionEnd(j)
					if err != nil {
						return 0, 0, err
					}
					j = inner - 1
				} else if sc.S[j] == '`' || strings.HasPrefix(sc.S[j:], "${") || strings.HasPrefix(sc.S[j:], "$[") {
					plain = false // its own quotes can end this loop early
				}
			}
		case '#':
			plain = false
			comment = comment || strings.IndexByte(" \t\n;|&()", sc.S[j-1]) >= 0
		case '$':
			// Only `$name` and `$(` are modelled.
			nested := j+1 < len(sc.S) && sc.S[j+1] == '('
			plain = plain && (nested || j+1 < len(sc.S) && isNameByte(sc.S[j+1]))
			if nested && !comment {
				// A nested substitution is scanned on its own, also inside $((...)).
				inner, _, err := sc.substitutionEnd(j)
				if err != nil {
					return 0, 0, err
				}
				j = inner
				continue
			}
		case '\n':
			comment = false
			if len(pending) > 0 {
				next, err := sc.skipBodies(j+1, pending)
				if err != nil {
					return 0, 0, err
				}
				j, pending = next, nil
				continue
			}
		case '<':
			if strings.HasPrefix(sc.S[j:], "<<<") {
				j += 2
			} else if strings.HasPrefix(sc.S[j:], "<<") {
				hd := &Scanner{S: sc.S, I: j}
				if h, err := hd.HeredocHeader(); err == nil && hd.I > j+2 {
					trusted := plain && !h.dollar && followsWord(sc.S, j)
					pending = append(pending, announced{h, trusted})
					if trusted {
						j = hd.I
						continue
					}
				}
				j++
			}
		case '(':
			plain = false
			depth++
		case ')':
			if arith && depth == 2 && arithOpenClose == -1 {
				arithOpenClose = j
			}
			plain = false
			depth--
		default:
			plain = plain && isPlainByte(sc.S[j])
		}
		j++
	}
	if depth > 0 {
		return 0, 0, ErrUnbalanced
	}
	return j, arithOpenClose, nil
}

// isPlainByte reports whether an unquoted c is ordinary command text. Anything
// not listed, such as `[`, `{` or a parenthesis, opens or ends a construct the
// scan does not model.
func isPlainByte(c byte) bool {
	return isNameByte(c) || strings.IndexByte(" \t\r-./:,%+=~@*?!^;&|<>", c) >= 0
}

// followsWord reports whether the `<<` at index at comes after a word of its
// command, not at the start of one.
func followsWord(s string, at int) bool {
	before := strings.TrimRight(s[:at], " \t")
	return before != "" && strings.IndexByte("(;&|<>\n", before[len(before)-1]) < 0
}

func isNameByte(c byte) bool {
	return c == '_' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9'
}

// announced is a `<<` seen inside a substitution; trusted when only plain
// command text came before it.
type announced struct {
	Heredoc
	trusted bool
}

// skipBodies returns the index after the trusted bodies that start at at. A
// body with no delimiter line is not skipped: its text is scanned as before, so
// a `<<` that was no here-document cannot swallow the closing parenthesis. An
// untrusted body is never skipped. It is ErrAmbiguous when it holds a byte that
// would be counted differently if it were one: either reading could then hide
// commands.
func (sc *Scanner) skipBodies(at int, pending []announced) (int, error) {
	b := &Scanner{S: sc.S, I: at}
	end, skip := at, true
	for _, h := range pending {
		body, found, err := b.HeredocBody(h.Heredoc, true)
		if err != nil {
			return 0, err
		}
		if !found {
			break
		}
		if !h.trusted || !skip {
			if strings.ContainsAny(h.Delim+body, "'\"()\\`") {
				return 0, ErrAmbiguous
			}
			skip = false
		}
		if skip {
			end = b.I
		}
	}
	return end, nil
}
