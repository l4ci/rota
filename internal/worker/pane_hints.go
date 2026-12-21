package worker

import (
	"regexp"
	"regexp/syntax"
	"strings"
	"sync"

	"github.com/l4ci/rota/internal/harness"
)

// A negative filter only: take one required literal from every alternative
// in the registered vocabulary. A fragment within a line must still occur
// in the original text when the dialog drops entire lines. If any pattern
// has no such literal, fall back to the full matcher for that group.
type paneHints [256][]string

// Most CLI invocations never inspect a pane. Build these only on first use.
var pollingHints = sync.OnceValues(func() (*paneHints, *paneHints) {
	dialog := harness.SharedLimitPhrases()
	for _, re := range permissionPatterns {
		dialog = append(dialog, re.String())
	}
	var activity []string
	for _, kind := range harness.Kinds() {
		v := harness.ResolvePane(kind).PaneVocab()
		dialog = append(dialog, v.Limits...)
		if v.LoggedOut != "" {
			dialog = append(dialog, v.LoggedOut)
		}
		activity = append(activity, v.Busy...)
		activity = append(activity, v.Waiting...)
		activity = append(activity, v.Background...)
	}
	return compileHints(dialog), compileHints(activity)
})

func compileHints(patterns []string) *paneHints {
	// ASCII except K and S (their Unicode simple folds include non-ASCII
	// letters), and fixed terminal symbols. All have stable byte widths.
	word := regexp.MustCompile(`[A-JL-RT-Za-jl-rt-z ,]{3,}|[⏵⎿•]+`)
	h := new(paneHints)
	for _, pat := range patterns {
		re, err := syntax.Parse(pat, syntax.Perl|syntax.FoldCase)
		if err != nil {
			return nil
		}
		alts := []*syntax.Regexp{re}
		if re.Op == syntax.OpAlternate {
			alts = re.Sub
		}
		for _, alt := range alts {
			parts := []*syntax.Regexp{alt}
			if alt.Op == syntax.OpConcat {
				parts = alt.Sub
			}
			var best string
			for _, part := range parts {
				if part.Op == syntax.OpLiteral {
					if s := word.FindString(string(part.Rune)); len(s) > len(best) {
						best = s
					}
				}
			}
			if best == "" {
				return nil
			}
			key := best[0] | 0x20 // same bucket for upper and lower case
			h[key] = append(h[key], best)
		}
	}
	return h
}

func (h *paneHints) possible(text string) bool {
	if h == nil {
		return true
	}
	for i := 0; i < len(text); i++ {
		for _, literal := range h[text[i]|0x20] {
			if len(text)-i >= len(literal) && strings.EqualFold(text[i:i+len(literal)], literal) {
				return true
			}
		}
	}
	return false
}
