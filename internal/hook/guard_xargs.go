package hook

import (
	"slices"
	"strings"
)

// hidden reports whether a word's text is unknown until the shell runs.
func hidden(w string, lost bool) bool { return lost || strings.ContainsAny(w, "$`") }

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
		a := args[i]
		if !strings.HasPrefix(a, "-") || a == "-" {
			break
		}
		// A dropped substitution can hide an option name or consume the
		// following program as a value. A visible long-option '=' keeps
		// its attached value separate from the following words.
		if lost[i] && (!strings.HasPrefix(a, "--") || !strings.Contains(a, "=")) {
			return unreadable()
		}
		if a == "--" {
			i++
			break
		}
		i++
		if strings.HasPrefix(a, "--") {
			name, value, hasValue := strings.Cut(a, "=")
			switch name {
			case "--help", "--version":
				return nil
			case "--replace": // optional value must be attached
				replace = "{}"
				if hasValue {
					if hidden(value, lost[i-1]) {
						return unreadable()
					}
					replace = value
				}
			case "--arg-file", "--delimiter", "--max-args", "--max-procs", "--max-chars", "--process-slot-var":
				if !hasValue {
					if i >= len(args) {
						return unreadable()
					}
					i++
				}
			case "--eof", "--max-lines", "--null", "--verbose", "--interactive", "--no-run-if-empty", "--exit", "--open-tty", "--show-limits":
			default:
				return unreadable()
			}
			continue
		}
		// Short options may be bundled. Required values consume the rest of
		// their word, or the next word; -i/-e/-l have attached optional values.
		for j := 1; j < len(a); j++ {
			opt := a[j]
			switch opt {
			case '0', 'r', 't', 'p', 'x', 'o':
				continue
			case 'i', 'e', 'l':
				if opt == 'i' {
					replace = "{}"
					if j+1 < len(a) {
						if hidden(a[j+1:], lost[i-1]) {
							return unreadable()
						}
						replace = a[j+1:]
					}
				}
			case 'I', 'n', 'P', 'd', 'L', 'E', 's', 'a':
				value, valueLost := a[j+1:], lost[i-1]
				if value == "" {
					if i >= len(args) {
						return unreadable()
					}
					value, valueLost = args[i], lost[i]
					i++
				}
				if opt == 'I' {
					if hidden(value, valueLost) {
						return unreadable()
					}
					replace = value
				}
			default:
				return unreadable()
			}
			break // a value-taking option ends the short-option bundle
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
