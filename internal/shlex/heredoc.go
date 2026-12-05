package shlex

import "strings"

// Heredoc is one here-document announced on a line; its body follows that line.
type Heredoc struct {
	Delim  string
	Strip  bool // <<- strips leading tabs from body lines
	Raw    bool // a quoted delimiter: the body is literal, nothing expands
	dollar bool // the delimiter has a $ outside the exact $'A' and $"A" forms
}

// IsWordBreak reports whether c ends an unquoted shell word.
func IsWordBreak(c byte) bool { return strings.IndexByte(" \t\r\n;|&()<>", c) >= 0 }

// HeredocHeader reads `<<[-] DELIM` at the cursor. It returns ErrAmbiguous for a
// delimiter spelling it cannot read the way bash does.
func (sc *Scanner) HeredocHeader() (Heredoc, error) {
	sc.I += 2
	h := Heredoc{}
	if sc.Peek(0) == '-' {
		h.Strip = true
		sc.I++
	}
	for sc.I < len(sc.S) && (sc.S[sc.I] == ' ' || sc.S[sc.I] == '\t') {
		sc.I++
	}
	start := sc.I
	err := sc.delimiter(&h)
	if text := sc.S[start:sc.I]; strings.Contains(text, "$") {
		h.dollar = !isDollarQuoted(text, h.Delim)
	}
	return h, err
}

// isDollarQuoted reports whether text is exactly $'delim' or $"delim".
func isDollarQuoted(text, delim string) bool {
	return text == "$'"+delim+"'" || text == `$"`+delim+`"`
}

// delimiter reads the delimiter word. Bash removes its quotes and expands
// nothing, so this is not Word: $A stays $A, while $'A' and $"A" are a quoted
// A. A carriage return is part of the word.
func (sc *Scanner) delimiter(h *Heredoc) error {
	var b strings.Builder
	defer func() { h.Delim = b.String() }()
	// quoted reads up to the closing q and returns what is between.
	quoted := func(q byte) (string, error) {
		end := strings.IndexByte(sc.S[sc.I+1:], q)
		if end < 0 {
			return "", ErrUnbalanced
		}
		body := sc.S[sc.I+1 : sc.I+1+end]
		sc.I += end + 2
		h.Raw = true
		return body, nil
	}
	for sc.I < len(sc.S) {
		switch c, n := sc.S[sc.I], sc.Peek(1); {
		case c != '\r' && IsWordBreak(c):
			return nil
		case c == '\\':
			if n != '\n' && sc.I+1 < len(sc.S) { // a continued line quotes nothing
				b.WriteByte(n)
				h.Raw = true
			}
			sc.I = min(sc.I+2, len(sc.S))
		case c == '\'':
			body, err := quoted('\'')
			if err != nil {
				return err
			}
			b.WriteString(body)
		case c == '"':
			if err := sc.doubleQuotedDelim(&b); err != nil {
				return err
			}
			h.Raw = true
		case c == '`':
			return ErrAmbiguous
		case c == '$' && (n == '\'' || n == '"'):
			sc.I++
			body, err := quoted(n)
			if err != nil {
				return err
			}
			// Escapes and expansions in these forms are not decoded here.
			if strings.ContainsAny(body, "\\$`") {
				return ErrAmbiguous
			}
			b.WriteString(body)
		case c == '$' && n == '{':
			end := sc.I + 2
			for end < len(sc.S) && isNameByte(sc.S[end]) {
				end++
			}
			if end >= len(sc.S) || sc.S[end] != '}' {
				return ErrAmbiguous
			}
			b.WriteString(sc.S[sc.I : end+1])
			sc.I = end + 1
		case c == '$' && (n == '(' || n == '[' || n == '$'):
			return ErrAmbiguous
		case c == '#' && b.Len() == 0 && !h.Raw:
			return nil // a comment: no delimiter at all
		default:
			b.WriteByte(c)
			sc.I++
		}
	}
	return nil
}

func (sc *Scanner) doubleQuotedDelim(b *strings.Builder) error {
	for sc.I++; sc.I < len(sc.S); sc.I++ {
		switch c := sc.S[sc.I]; {
		case c == '"':
			sc.I++
			return nil
		case c == '\\' && sc.I+1 < len(sc.S) && strings.IndexByte("$`\"\\\n", sc.S[sc.I+1]) >= 0:
			sc.I++
			if sc.S[sc.I] != '\n' {
				b.WriteByte(sc.S[sc.I])
			}
		case c == '`' || c == '$' && (sc.Peek(1) == '(' || sc.Peek(1) == '{'):
			return ErrAmbiguous // quotes may nest in these
		default:
			b.WriteByte(c)
		}
	}
	return ErrUnbalanced
}

// HeredocBody consumes the body of h, starting at the cursor, and its
// delimiter line. found is false when no delimiter line exists; the body then
// runs to the end. In the body of an unquoted delimiter a trailing backslash
// joins two lines, as in bash.
//
// Inside $(...) bash also ends a body on a line that starts with the delimiter
// and holds a `)` later. With inSubst, `DELIM)` leaves the cursor on that
// parenthesis; any text between the two is ErrAmbiguous, since the script
// handed on would read it as body.
func (sc *Scanner) HeredocBody(h Heredoc, inSubst bool) (body string, found bool, err error) {
	start := sc.I
	for sc.I < len(sc.S) {
		lineStart := sc.I
		line, joined := "", false
		for {
			part, next := sc.S[sc.I:], len(sc.S)
			if end := strings.IndexByte(part, '\n'); end >= 0 {
				part, next = part[:end], sc.I+end+1
			}
			sc.I = next
			slashes := len(part) - len(strings.TrimRight(part, `\`))
			if h.Raw || slashes%2 == 0 || next == len(sc.S) {
				line += part
				break
			}
			line, joined = line+part[:len(part)-1], true
		}
		if h.Strip {
			line = strings.TrimLeft(line, "\t")
		}
		if line == h.Delim {
			return sc.S[start:lineStart], true, nil
		}
		rest, ok := strings.CutPrefix(line, h.Delim)
		if !inSubst || !ok || !strings.Contains(rest, ")") {
			continue
		}
		if joined || !strings.HasPrefix(strings.TrimLeft(rest, " \t"), ")") {
			return "", false, ErrAmbiguous
		}
		sc.I = lineStart + strings.Index(sc.S[lineStart:], h.Delim) + len(h.Delim)
		return sc.S[start:lineStart], true, nil
	}
	return sc.S[start:], false, nil
}
