package knowledge

import (
	"regexp"
	"strings"

	"github.com/l4ci/rota/internal/bulletfmt"
)

// The local dated bullet is "- **Title** — body <!-- YYYY-MM-DD -->", with an
// optional commit sha beside the date ("<!-- YYYY-MM-DD sha:abc1234 -->").
// The stamp is always the last thing on the line: Add renders it, Amend keeps
// it final, and Query recognizes a dated span by it. The title and line
// render are shared with the external format (internal/bulletfmt); this file owns
// the stamp, which extknowledge writes with its own fields.

// stampRe is the stamp a local bullet ends with: a date and an optional sha.
var stampRe = regexp.MustCompile(`^\s*<!-- ` + bulletfmt.DatePattern + `( sha:[0-9a-f]{7,40})?\s*-->\s*$`)

// renderBullet is the line Add writes for a new entry.
func renderBullet(title, body, date, sha string) string {
	stamp := date
	if sha != "" {
		stamp += " sha:" + sha
	}
	return bulletfmt.Render(title, body, stamp)
}

// parseBullet splits a bullet line (right-trimmed) into its title, body and
// stamp through bulletfmt.Parse; ok is false when the line is not a dated
// bullet: no title, no " — " after it, or a stamp that is not date and sha.
func parseBullet(line string) (title, body, stamp string, ok bool) {
	p := bulletfmt.Parse(line)
	if !p.Titled || !p.Dashed || !stampRe.MatchString(p.Stamp) {
		return "", "", "", false
	}
	return p.Title, p.Body, p.Stamp, true
}

// datedSpan reads a bullet with its continuation lines (a bulletfmt span) as a
// dated bullet. The whole stamp ends either the first line or the last non-blank
// one; stampAt is the index of that line.
func datedSpan(lines []string) (title string, stampAt int, ok bool) {
	last := len(lines) - 1
	for last > 0 && strings.TrimSpace(lines[last]) == "" {
		last--
	}
	for _, at := range []int{0, last} {
		// A stamp broken across lines would join into one that no line holds.
		if _, s := bulletfmt.SplitStamp(lines[at]); !stampRe.MatchString(s) {
			continue
		}
		joined := lines[0]
		for _, l := range lines[1 : at+1] {
			joined += " " + strings.TrimSpace(l)
		}
		if title, _, _, ok = parseBullet(strings.TrimRight(joined, " \t\r\f\v")); ok {
			return title, at, true
		}
	}
	return "", 0, false
}

// markProvisional puts " (provisional)" ahead of the final stamp of line.
func markProvisional(line string) string {
	i := strings.LastIndex(line, "<!--")
	head := line[:i]
	// A stamp alone on its line keeps the indent that makes it a continuation.
	if strings.TrimSpace(head) != "" {
		head = strings.TrimRight(head, " \t") + " "
	}
	return head + "(provisional) " + line[i:]
}

// appendToBullet adds text on a dated span's stamp line, ahead of its stamp.
// An undated span gets the text at the end of its first line, as before.
func appendToBullet(lines []string, text string) {
	_, at, ok := datedSpan(lines)
	if !ok {
		lines[0] += " " + text
		return
	}
	line := strings.TrimRight(lines[at], " \t\r\f\v")
	i := strings.LastIndex(line, "<!--")
	head := line[:i]
	if strings.TrimSpace(head) != "" {
		head = strings.TrimRight(head, " \t") + " "
	}
	lines[at] = head + text + " " + line[i:]
}
