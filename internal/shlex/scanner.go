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
// unterminated quote or substitution.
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
		case c == '\'':
			end := strings.IndexByte(sc.S[sc.I+1:], '\'')
			if end < 0 {
				return "", ErrUnbalanced
			}
			b.WriteString(sc.S[sc.I+1 : sc.I+1+end])
			sc.I += end + 2
		case c == '"':
			if err := sc.doubleQuoted(&b); err != nil {
				return "", err
			}
		case c == '`':
			if err := sc.Backtick(); err != nil {
				return "", err
			}
		case c == '$' && sc.Peek(1) == '(':
			if err := sc.Substitution(); err != nil {
				return "", err
			}
		case isBreak(c):
			return b.String(), nil
		default:
			b.WriteByte(c)
			sc.I++
		}
	}
	return b.String(), nil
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

// collectInner records the substitutions inside text that is not itself a
// script, such as the body of $((...)) arithmetic.
func (sc *Scanner) collectInner(text string) error {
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
			if err := sc.collectInner(body); err != nil {
				return err
			}
		}
	} else {
		sc.Nested = append(sc.Nested, sc.S[start:j-1])
	}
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
	// plain holds while the scan has passed nothing in which bash could read a
	// `<<` as other than a redirect. It never comes back: telling where an
	// expansion, subscript or comment ends needs a shell parser, and a `<<`
	// wrongly taken as a here-document hides the commands after it.
	plain := !arith
	var pending []announced
	for j < len(sc.S) && depth > 0 {
		switch sc.S[j] {
		case '\\':
			j++
		case '\'':
			if end := strings.IndexByte(sc.S[j+1:], '\''); end >= 0 {
				j += end + 1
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
				} else if sc.S[j] == '`' || strings.HasPrefix(sc.S[j:], "${") {
					plain = false // its own quotes can end this loop early
				}
			}
		case '#':
			plain = false
			comment = comment || strings.IndexByte(" \t\n;|&()", sc.S[j-1]) >= 0
		case '`':
			plain = false
		case '{':
			plain = plain && sc.S[j-1] != '$'
		case '[':
			// `$[` and a subscript; a `[` of its own is the test command.
			plain = plain && sc.S[j-1] != '$' && !isNameByte(sc.S[j-1])
		case '$':
			if j+1 < len(sc.S) && sc.S[j+1] == '\'' {
				plain = false // $'...' has escapes the quote rule below does not
			}
			if !comment && j+1 < len(sc.S) && sc.S[j+1] == '(' {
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
					pending = append(pending, announced{h, plain})
					if plain {
						j = hd.I
						continue
					}
				}
				j++
			}
		case '(':
			// `((` is arithmetic and `=(` an array: both can hold a shift.
			plain = plain && sc.S[j-1] != '=' && !strings.HasPrefix(sc.S[j:], "((")
			depth++
		case ')':
			if arith && depth == 2 && arithOpenClose == -1 {
				arithOpenClose = j
			}
			depth--
		}
		j++
	}
	if depth > 0 {
		return 0, 0, ErrUnbalanced
	}
	return j, arithOpenClose, nil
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
		body, found := b.HeredocBody(h.Heredoc, true)
		if !found {
			break
		}
		if !h.trusted {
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
