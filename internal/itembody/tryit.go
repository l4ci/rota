package itembody

import (
	"fmt"
	"strings"

	"github.com/l4ci/rota/internal/bulletfmt"
)

// TryItHeadRe matches a "Try it" heading: the commands a user would run to
// see the item work, which the merge gate runs on the merged tree (#899).
var TryItHeadRe = sectionHeading("Try it")

// TryStep is one step of an item's "Try it" section: a command, the
// substrings its output must contain, and the body line it starts on.
type TryStep struct {
	Run    string
	Expect []string
	Line   int
}

// ParseTryIt reads the "Try it" section of body. Each "- " or "* " bullet is a
// step, its command with one pair of surrounding backticks trimmed; each
// `expect: <substring>` line after it (bare or as a nested bullet) adds a
// substring the step's output must contain. Other lines are prose. ok is false
// when the body has no such section; an expect line before any step, or one
// with no text, is an error naming its line, since a check the author thinks
// is there must not silently vanish.
func ParseTryIt(body string) (steps []TryStep, ok bool, err error) {
	v := viewBody(body)
	loc := v.heading(TryItHeadRe, 0)
	if loc == nil {
		return nil, false, nil
	}
	sec := body[loc[1]:v.sectionEnd(loc[0], loc[1])]
	first := strings.Count(body[:loc[1]], "\n") + 1 // the line the section text starts on
	pos := loc[1]
	for i, raw := range strings.SplitAfter(sec, "\n") {
		literal := v.fenced[pos]
		pos += len(raw)
		if literal {
			continue
		}
		line := strings.TrimSpace(raw)
		text := line
		item, bullet := bulletfmt.CutMarker(line, bulletfmt.DashStar)
		if bullet {
			text = strings.TrimSpace(item)
		}
		if rest, isExpect := strings.CutPrefix(text, "expect:"); isExpect {
			sub := unquote(rest)
			switch {
			case len(steps) == 0:
				return nil, true, fmt.Errorf("Try it line %d: expect: comes before any step", first+i)
			case sub == "":
				return nil, true, fmt.Errorf("Try it line %d: expect: has no text", first+i)
			}
			steps[len(steps)-1].Expect = append(steps[len(steps)-1].Expect, sub)
			continue
		}
		if !bullet {
			continue
		}
		if run := unquote(text); run != "" {
			steps = append(steps, TryStep{Run: run, Line: first + i})
		}
	}
	return steps, true, nil
}

// unquote trims s and one pair of backticks wrapping all of it.
func unquote(s string) string {
	s = strings.TrimSpace(s)
	if len(s) >= 2 && strings.HasPrefix(s, "`") && strings.HasSuffix(s, "`") {
		s = strings.TrimSpace(s[1 : len(s)-1])
	}
	return s
}
