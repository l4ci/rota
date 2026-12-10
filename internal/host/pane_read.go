package host

import (
	"strings"
	"unicode"
)

// paneTail selects logical rows after the transport has joined its soft wraps.
// A trailing newline terminates the last row; it does not add an empty row.
func paneTail(text string, lines int) string {
	if lines <= 0 || text == "" {
		return text
	}
	end := len(text)
	if text[end-1] == '\n' {
		end--
	}
	for n, at := 1, end; at > 0; n++ {
		i := strings.LastIndexByte(text[:at], '\n')
		if i < 0 {
			break
		}
		if n == lines {
			return text[i+1:]
		}
		at = i
	}
	return text
}

// PaneRead describes the text the adapter could actually obtain. Rows counts
// returned text rows after any joining, without a trailing newline's phantom row.
// History says the transport can include scrollback; false means screen only.
// Unwrapped is a guarantee: Core's width-based reconstruction cannot distinguish
// a full-width hard newline, so Core and Orca leave it false.
type PaneRead struct {
	Text      string
	Rows      int
	Unwrapped bool
	History   bool
}

func paneRead(text string, lines int, unwrapped, history bool) PaneRead {
	text = paneTail(text, lines)
	rows := strings.Count(strings.TrimSuffix(text, "\n"), "\n") + 1
	if text == "" {
		rows = 0
	}
	return PaneRead{Text: text, Rows: rows, Unwrapped: unwrapped, History: history}
}

// coreUnwrap joins full-width token continuations using the terminal's columns,
// never a width inferred from neighbouring output. Screen text lacks wrap bits:
// leave prose and UI rows separate and report Unwrapped=false to the caller.
func coreUnwrap(text string, cols int) string {
	if cols <= 0 {
		return text
	}
	rows := strings.Split(text, "\n")
	var out strings.Builder
	for i, row := range rows {
		out.WriteString(row)
		if i+1 == len(rows) {
			break
		}
		next := rows[i+1]
		if coreColumns(row) == cols && next != "" && !strings.ContainsAny(next, " \t\r") && !strings.ContainsRune("●⏺•❯>┃╭╰│─┌└├⏵?", []rune(next)[0]) && !strings.HasPrefix(next, "ROTA-") {
			continue
		}
		out.WriteByte('\n')
	}
	return out.String()
}

func coreColumns(row string) (n int) {
	for _, r := range row {
		if unicode.Is(unicode.Mn, r) || unicode.Is(unicode.Me, r) {
			continue
		}
		width := 1
		if r >= 0x1100 && (r <= 0x115f || r >= 0x2e80 && r <= 0xa4cf || r >= 0xac00 && r <= 0xd7a3 || r >= 0xf900 && r <= 0xfaff || r >= 0xfe10 && r <= 0xfe6f || r >= 0xff01 && r <= 0xff60 || r >= 0x1f000) {
			width = 2
		}
		n += width
	}
	return n
}
