package hook

import (
	"slices"
	"strings"
)

func (g *guard) suppliedGitDeny(supplier string) {
	g.deny("guard cannot read the git arguments supplied by %s; run the command plainly", supplier)
}

// xargs reads arguments from stdin (or -a), including options and subcommands.
// Unlike the other wrappers it also replaces text in command words with -I.
// Read its options before handing the visible command back to the normal path.
func (g *guard) xargs(args []string, lost []bool, depth int, sc scope) error {
	i, replace := 0, ""
	unreadable := func() error {
		g.deny("guard cannot read the xargs options; run the command plainly")
		return nil
	}
	for i < len(args) {
		o := readWrapperOption("xargs", args[i:], lost[i:])
		if !o.ok {
			return unreadable()
		}
		if o.consumed == 0 {
			break
		}
		i += o.consumed
		if o.terminal {
			return nil
		}
		for _, v := range o.values {
			if v.name == "replace" {
				replace = v.value
			}
		}
		if o.end {
			break
		}
	}
	words, wordLost := args[i:], slices.Clone(lost[i:])
	if len(words) == 0 {
		if sc.supplier != "" {
			// An outer xargs can supply this xargs' program, instead of its
			// default echo. It is not a known data-only command in that case.
			return g.expandedProgram(nil, sc)
		}
		return nil // no explicit program: xargs defaults to echo
	}
	if replace != "" {
		for j, word := range words {
			wordLost[j] = wordLost[j] || strings.Contains(word, replace)
		}
	}
	sc.supplier = "xargs"
	return g.command(words, wordLost, depth+1, sc)
}
