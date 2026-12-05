package shlex

import "strings"

// Heredoc is one here-document announced on a line; its body follows that line.
type Heredoc struct {
	Delim string
	Strip bool // <<- strips leading tabs from body lines
	Raw   bool // a quoted delimiter: the body is literal, nothing expands
}

// IsWordBreak reports whether c ends an unquoted shell word.
func IsWordBreak(c byte) bool { return strings.IndexByte(" \t\r\n;|&()<>", c) >= 0 }

// HeredocHeader reads `<<[-] [quote]DELIM[quote]` at the cursor.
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
	w, err := sc.Word(IsWordBreak)
	if err != nil {
		return h, err
	}
	h.Delim = w
	h.Raw = strings.ContainsAny(sc.S[start:sc.I], `'"\`)
	return h, nil
}

// HeredocBody consumes the body of h, starting at the cursor, and its
// delimiter line. found is false when no delimiter line exists; the body then
// runs to the end. Inside $(...) bash also ends a body at `DELIM)`: with
// inSubst the cursor is then left on that parenthesis.
func (sc *Scanner) HeredocBody(h Heredoc, inSubst bool) (body string, found bool) {
	start := sc.I
	for sc.I < len(sc.S) {
		lineStart, next := sc.I, len(sc.S)
		line := sc.S[lineStart:]
		if end := strings.IndexByte(line, '\n'); end >= 0 {
			line, next = line[:end], lineStart+end+1
		}
		if h.Strip {
			line = strings.TrimLeft(line, "\t")
		}
		if line == h.Delim {
			sc.I = next
			return sc.S[start:lineStart], true
		}
		if inSubst && strings.HasPrefix(line, h.Delim+")") {
			tabs := len(sc.S[lineStart:]) - len(strings.TrimLeft(sc.S[lineStart:], "\t"))
			if !h.Strip {
				tabs = 0
			}
			sc.I = lineStart + tabs + len(h.Delim)
			return sc.S[start:lineStart], true
		}
		sc.I = next
	}
	return sc.S[start:], false
}
