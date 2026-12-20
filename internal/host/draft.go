package host

import (
	"errors"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/l4ci/rota/internal/harness"
	"github.com/l4ci/rota/internal/strutil"
)

// ErrDraftOnPrompt: the slot's prompt line holds text rota did not type (a
// human mid-draft); nothing was sent. Retry once the draft is sent or cleared.
var ErrDraftOnPrompt = errors.New("a human draft is on the prompt line, so nothing was typed")

// Draft retries: a human may be about to press Enter, so Send waits a little
// before it refuses. Three settles of two seconds is inside the time a brief
// already gets (4 Enter attempts, 3s each).
const (
	draftRetries = 3
	draftWait    = 2 * time.Second
)

// promptMarkers come from the harness adapters, including legacy captures.
var promptMarkers = harness.ComposerMarkers()

// promptLine returns the text after the pane's last prompt marker, up to the
// end of that line, "" when the pane has no marker or the line is empty or a
// placeholder.
func promptLine(pane string) string {
	p, ok := parsePromptRegion(pane)
	if !ok || isDialog(p.line, p.rest) || p.isPlaceholder(p.line) {
		return "" // a dialog's selected option or a placeholder, not a prompt
	}
	return p.line
}

// clearDialog dismisses a dialog on the prompt line once when its dismissal is
// known and re-reads; a dialog it cannot dismiss, or one that survives, is
// refused as a *DialogError.
func clearDialog(d *Deps, read func() string, press func(key string)) error {
	dlg, ok := ReadDialog(stripDim(read()))
	if !ok {
		return nil
	}
	if dlg.Dismiss == nil {
		return &DialogError{First: dlg.First}
	}
	for _, k := range dlg.Dismiss {
		press(k)
	}
	d.settle(time.Second)
	if again, ok := ReadDialog(stripDim(read())); ok {
		return &DialogError{First: again.First}
	}
	return nil
}

// stripDim turns a styled capture into plain text with the dim runs removed.
// Claude Code renders its ghost suggestion faint (SGR 2) or gray on an idle
// prompt, and nobody typed it. Prompt glyphs are kept even when dimmed, since
// promptLine anchors on them. Every escape sequence is dropped.
func stripDim(s string) string {
	plain, _ := readScreen(s)
	return plain
}

// readScreen is the one reader of a styled capture. It returns the plain text
// with the dim runs removed and, per output row, whether any visible text sat
// on a background colour. A composer paints its rows on a background and its
// footer rows on none, which plain text cannot show.
func readScreen(s string) (string, []bool) {
	var b strings.Builder
	var dim sgrDimState
	bg := false
	rows := []bool{false}
	for i := 0; i < len(s); {
		if end := strutil.CSIEnd(s, i); end >= 0 {
			if end > i+2 && s[end-1] == 'm' {
				dim = sgrDim(s[i+2:end-1], dim)
				bg = sgrBackground(s[i+2:end-1], bg)
			}
			i = end
			continue
		}
		r, size := utf8.DecodeRuneInString(s[i:])
		if !dim.active() || r == '\n' || strings.ContainsRune(promptMarkers, r) {
			b.WriteString(s[i : i+size])
			if r == '\n' {
				rows = append(rows, false)
			} else if bg && !unicode.IsSpace(r) {
				rows[len(rows)-1] = true
			}
		}
		i += size
	}
	return b.String(), rows
}

// sgrBackground applies one SGR parameter list to the background state: a 48
// group or a 40-47 / 100-107 colour sets it; reset (0, empty) and 49 clear it.
// Foreground and underline colour groups are skipped whole.
func sgrBackground(params string, bg bool) bool {
	if params == "" {
		return false
	}
	p := strings.Split(params, ";")
	for i := 0; i < len(p); i++ {
		n, err := strconv.Atoi(p[i])
		if err != nil {
			if p[i] == "" {
				bg = false
			}
			continue
		}
		switch {
		case n == 0, n == 49:
			bg = false
		case (n >= 40 && n <= 47) || (n >= 100 && n <= 107):
			bg = true
		case (n == 38 || n == 48 || n == 58) && i+1 < len(p):
			if n == 48 {
				bg = true
			}
			switch p[i+1] {
			case "5":
				i += 2
			case "2":
				i += 4
			}
		}
	}
	return bg
}

// midGray: equal channels (within a few units) in the middle of the range.
// White, black and near-extremes are ordinary text colours, and missing a
// real draft is worse than a false refusal.
func midGray(r, g, b int) bool {
	lo, hi := min(r, g, b), max(r, g, b)
	return hi-lo <= 8 && lo >= 90 && hi <= 200
}

// Codex can set the foreground after SGR 2. A colour change affects only
// the gray heuristic, leaving explicit faint intensity in effect.
type sgrDimState struct {
	faint bool
	gray  bool
}

func (s sgrDimState) active() bool { return s.faint || s.gray }

// sgrDim applies one SGR parameter list. Reset (0, empty) and normal
// intensity (22) clear both signals. Background and underline colours
// never contribute to either signal.
func sgrDim(params string, dim sgrDimState) sgrDimState {
	if params == "" {
		return sgrDimState{}
	}
	p := strings.Split(params, ";")
	for i := 0; i < len(p); i++ {
		if p[i] == "" {
			dim = sgrDimState{} // an empty parameter is a reset
			continue
		}
		n, err := strconv.Atoi(p[i])
		if err != nil {
			continue
		}
		switch {
		case n == 0, n == 22:
			dim = sgrDimState{}
		case n == 2:
			dim.faint = true
		case n == 90:
			dim.gray = true
		case n == 39, n >= 30 && n <= 37, n >= 91 && n <= 97:
			dim.gray = false
		case (n == 48 || n == 58) && i+1 < len(p):
			// Background and underline colours never change faintness, and
			// their parameters can be 2 or 22: skip the whole group.
			switch p[i+1] {
			case "5":
				i += 2
			case "2":
				i += 4
			}
		case n == 38 && i+1 < len(p):
			mode := p[i+1]
			if mode == "5" && i+2 < len(p) {
				c, _ := strconv.Atoi(p[i+2])
				// The gray ramp 232-255 runs 8..238 in steps of 10; only its
				// middle (about 90-200) reads as a suggestion.
				dim.gray = c >= 241 && c <= 250
				i += 2
			} else if mode == "2" && i+4 < len(p) {
				r, _ := strconv.Atoi(p[i+2])
				g, _ := strconv.Atoi(p[i+3])
				bl, _ := strconv.Atoi(p[i+4])
				dim.gray = midGray(r, g, bl)
				i += 4
			}
		}
	}
	return dim
}

// humanDraft returns the prompt line's text when it is neither empty nor the
// brief rota itself left there (its tail, or a paste placeholder), else "".
func humanDraft(pane, brief string) string {
	line := promptLine(pane)
	if line == "" {
		return ""
	}
	// A multi-line brief runs past the first prompt line, so look for its tail
	// in everything after the marker.
	p, _ := parsePromptRegion(pane)
	if briefInPrompt(line, brief) || briefInPrompt(p.rest, brief) {
		return ""
	}
	return line
}

// pastePlaceholder is how Claude Code shows a long paste on the prompt line.
var pastePlaceholder = regexp.MustCompile(`\[Pasted text #\d+( \+\d+ lines)?\]`)

// briefOnPrompt reports whether the pane's last prompt holds the brief's tail
// or a paste placeholder. A brief already sent in scrollback never counts.
func briefOnPrompt(pane, brief string) bool {
	p, ok := parsePromptRegion(pane)
	return ok && briefInPrompt(p.rest, brief)
}

func squeeze(s string) string {
	return strings.Join(strings.Fields(s), "")
}

// briefInPrompt: prompt holds a paste placeholder or the brief's tail. The tail
// is the brief's last line: it is typed last, so it is there only when the whole
// brief is. Whitespace is dropped on both sides so soft wraps do not matter.
func briefInPrompt(prompt, brief string) bool {
	if pastePlaceholder.MatchString(prompt) {
		return true
	}
	tail := briefTail(brief)
	return tail != "" && strings.Contains(squeeze(prompt), tail)
}

func briefTail(brief string) string {
	tail, prev := "", ""
	for _, l := range strings.Split(brief, "\n") {
		if t := squeeze(l); t != "" {
			prev, tail = tail, t
		}
	}
	// Every brief ends in the same closing line, which any earlier echo holds;
	// the line above it makes the tail this brief's own.
	if tail == harness.RelayClose {
		tail = prev + tail
	}
	if len(tail) > 80 {
		tail = tail[len(tail)-80:]
	}
	return tail
}

// ComposerClass says what a pane's composer holds. Every host reads it the same way.
type ComposerClass int

const (
	ComposerEmpty         ComposerClass = iota // no prompt text (placeholder and ghost text included)
	ComposerHumanDraft                         // text rota did not type
	ComposerDialog                             // a dialog owns the prompt line
	ComposerStartupNotice                      // a one-time banner over an empty prompt
)

// composerClass is the one reading rule behind every host's draft check. It
// takes the host's styled capture (plain text works too): the
// dialog rule, the startup-notice rule and the human-draft rule. The returned
// text is the draft for ComposerHumanDraft, else "".
func composerClass(raw, brief string) (ComposerClass, string) {
	pane, bg := readScreen(raw)
	if _, ok := ReadDialog(pane); ok {
		return ComposerDialog, ""
	}
	if d := humanDraft(pane, brief); d != "" {
		return ComposerHumanDraft, d
	}
	if d := composerRowDraft(pane, bg, brief); d != "" {
		return ComposerHumanDraft, d
	}
	if isStartupNotice(pane) {
		return ComposerStartupNotice, ""
	}
	return ComposerEmpty, ""
}

// composerRowDraft reads the composer by rows, for the draft shapes the
// first-row rule misses: a marker row with an empty first line and the text
// on the rows below it, and a draft that ends in a prompt glyph (so the last
// marker in the pane is the draft's own tail). The composer starts at the last
// row that begins with a prompt marker. Rows below a bare marker are the draft
// only when they sit on a background colour (bg, from readScreen): a footer
// under the composer has none. It returns "" when the composer holds no text
// rota did not type.
func composerRowDraft(pane string, bg []bool, brief string) string {
	rows := strings.Split(pane, "\n")
	start, marker := -1, rune(0)
	for i, row := range rows {
		if r, _ := utf8.DecodeRuneInString(strings.TrimLeft(row, " \t\r")); r != utf8.RuneError && strings.ContainsRune(promptMarkers, r) {
			start, marker = i, r
		}
	}
	if start < 0 {
		return ""
	}
	first := strings.TrimLeft(rows[start], " \t\r")
	_, size := utf8.DecodeRuneInString(first)
	draft := trimRow(first[size:])
	if draft == "" {
		var below []string
		for i := start + 1; i < len(rows) && i < len(bg) && bg[i]; i++ {
			if t := strings.TrimSpace(rows[i]); t != "" {
				below = append(below, t)
			}
		}
		draft = strings.Join(below, "\n")
	}
	// rest is everything after the marker, as parsePromptRegion reads it.
	rest := strings.Join(append([]string{first[size:]}, rows[start+1:]...), "\n")
	region := promptRegion{marker: marker, rest: rest, line: draft}
	if draft == "" || isDialog(draft, rest) || region.isPlaceholder(draft) {
		return ""
	}
	if briefInPrompt(draft, brief) || briefInPrompt(rest, brief) {
		return ""
	}
	return draft
}

// waitNoDraft polls read until the prompt line holds no human draft, settling
// between polls. It returns the draft still there after the last poll, "" when
// the line cleared.
func waitNoDraft(d *Deps, read func() string, brief string) string {
	draft := ""
	for i := 0; i < draftRetries; i++ {
		class, text := composerClass(read(), brief)
		if class != ComposerHumanDraft {
			return ""
		}
		draft = text
		if i+1 < draftRetries {
			d.settle(draftWait)
		}
	}
	return draft
}
