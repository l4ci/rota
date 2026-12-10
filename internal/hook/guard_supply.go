package hook

import (
	"regexp"
	"slices"
	"strings"
)

// Wrappers other than xargs that hand a command arguments the guard cannot
// read (#5133): a shell script's positional parameters, GNU parallel and
// find -exec. Each fails closed in the shape of xargs (guard_xargs.go).

// positionalRef matches a read of a shell positional parameter: $@, $*, $0-$9
// and their ${...} forms, ${#@} and ${!1} included.
var positionalRef = regexp.MustCompile(`\$(?:[@*0-9]|\{[#!]?[@*0-9])`)

// positionalGit reports a `sh -c` script that reads its positional parameters
// where they can make a git call: the script names git, or the parameters do,
// or on a line that names git the parameters are hidden (an expansion, or
// supplied by a wrapper). The guard does not substitute them into the script.
func (g *guard) positionalGit(script string, params []string, lost []bool, sc scope) bool {
	if !positionalRef.MatchString(script) {
		return false
	}
	if mentionsGit.MatchString(script) || slices.ContainsFunc(params, mentionsGit.MatchString) {
		return true
	}
	hiddenParams := sc.supplier != ""
	for j, p := range params {
		hiddenParams = hiddenParams || hidden(p, lost[j])
	}
	return hiddenParams && mentionsGit.MatchString(g.line)
}

// parallelSeps start GNU parallel's input sources.
var parallelSeps = map[string]bool{":::": true, "::::": true, ":::+": true, "::::+": true}

// GNU parallel options the guard reads: those that take a value (as the next
// word or after `=`), and those that take none. Any other option is
// unreadable.
var (
	parallelValueShort = "jPnNaCdSElsL"
	parallelFlagShort  = "0kqvturXmgp"
	parallelValueLong  = map[string]bool{
		"--jobs": true, "--max-procs": true, "--max-args": true, "--max-replace-args": true,
		"--max-lines": true, "--arg-file": true, "--colsep": true, "--delimiter": true,
		"--joblog": true, "--results": true, "--res": true, "--timeout": true, "--retries": true,
		"--delay": true, "--halt": true, "--nice": true, "--sshlogin": true, "--tmpdir": true,
		"--memfree": true, "--load": true, "--block": true, "--block-size": true,
		"--tagstring": true, "--header": true, "--workdir": true, "--wd": true, "--eof": true,
		"--max-chars": true,
	}
	parallelFlagLong = map[string]bool{
		"--null": true, "--keep-order": true, "--quote": true, "--bar": true, "--progress": true,
		"--eta": true, "--verbose": true, "--tag": true, "--line-buffer": true, "--lb": true,
		"--ungroup": true, "--group": true, "--dry-run": true, "--no-run-if-empty": true,
		"--shuf": true, "--will-cite": true, "--xargs": true, "--plain": true, "--plus": true,
		"--pipe": true, "--interactive": true, "--version": true, "--help": true,
	}
	// parallelReplaceLong rename a replacement string; the value is the new one.
	parallelReplaceLong = map[string]bool{
		"--replace": true, "--extensionreplace": true, "--er": true, "--basenamereplace": true,
		"--bnr": true, "--dirnamereplace": true, "--dnr": true, "--basenameextensionreplace": true,
		"--bner": true, "--seqreplace": true, "--slotreplace": true,
	}
)

// parallelOptions reads GNU parallel's options from args (after the program
// word). It returns the index the command starts at, the replacement strings
// the options define, and false when an option is unknown or hidden.
func parallelOptions(args []string, lost []bool) (int, []string, bool) {
	var replace []string
	i := 0
	// optReplace reads the optional replacement string of -i and --replace:
	// the next word unless it starts with "-" or is a separator, else {}.
	optReplace := func() bool {
		if i >= len(args) || strings.HasPrefix(args[i], "-") || parallelSeps[args[i]] {
			replace = append(replace, "{}")
			return true
		}
		value := args[i]
		i++
		replace = append(replace, value)
		return !hidden(value, lost[i-1])
	}
	for i < len(args) {
		a := args[i]
		if parallelSeps[a] || !strings.HasPrefix(a, "-") || a == "-" {
			break
		}
		if hidden(a, lost[i]) {
			return i, nil, false
		}
		i++
		if a == "--" {
			break
		}
		if strings.HasPrefix(a, "--") {
			name, value, hasValue := strings.Cut(a, "=")
			switch {
			case parallelFlagLong[name] && !hasValue:
			case parallelValueLong[name] || parallelReplaceLong[name]:
				if !hasValue {
					if name == "--replace" { // optional value
						if !optReplace() {
							return i, nil, false
						}
						continue
					}
					if i >= len(args) {
						return i, nil, false
					}
					value, i = args[i], i+1
					if hidden(value, lost[i-1]) && parallelReplaceLong[name] {
						return i, nil, false
					}
				}
				if parallelReplaceLong[name] {
					replace = append(replace, value)
				}
			default: // --rpl and anything unknown
				return i, nil, false
			}
			continue
		}
		for j := 1; j < len(a); j++ {
			switch opt := a[j]; {
			case strings.IndexByte(parallelFlagShort, opt) >= 0:
				continue
			case opt == 'i': // optional replacement string
				if j+1 < len(a) {
					replace = append(replace, a[j+1:])
				} else if !optReplace() {
					return i, nil, false
				}
			case opt == 'I' || strings.IndexByte(parallelValueShort, opt) >= 0:
				value := a[j+1:]
				if value == "" {
					if i >= len(args) {
						return i, nil, false
					}
					value, i = args[i], i+1
					if opt == 'I' && hidden(value, lost[i-1]) {
						return i, nil, false
					}
				}
				if opt == 'I' {
					replace = append(replace, value)
				}
			default:
				return i, nil, false
			}
			break // a value-taking option ends the bundle
		}
	}
	return i, replace, true
}

// parallel judges GNU parallel. It joins its command words with spaces and
// runs the result through a shell, once per input, adding the input as
// arguments or in place of a replacement string ({}, {1}, {.} ...). With no
// command, each input is itself a command line. So the command is read as a
// script whose calls all take arguments the guard cannot read, and an input
// that names git refuses the line. The old opaque scan still runs after it.
func (g *guard) parallel(words []string, lost []bool, depth int, sc scope) error {
	args, argsLost := words[1:], lost[1:]
	someHidden := false
	for j, a := range args {
		someHidden = someHidden || hidden(a, argsLost[j])
	}
	if sc.supplier != "" {
		// An outer wrapper can add options, a command or inputs.
		g.deny("guard cannot read the parallel arguments supplied by %s; run the command plainly", sc.supplier)
		return nil
	}
	start, replace, ok := parallelOptions(args, argsLost)
	if !ok {
		if mentionsGit.MatchString(g.line) || someHidden {
			g.deny("guard cannot read the parallel options; run the command plainly")
			return nil
		}
		return g.opaque(words, lost, depth, sc)
	}
	end := start
	for end < len(args) && !parallelSeps[args[end]] {
		end++
	}
	cmd, cmdLost := args[start:end], argsLost[start:end]
	var inputs []string
	inputsHidden := false
	for j := end; j < len(args); j++ {
		if !parallelSeps[args[j]] {
			inputs = append(inputs, args[j])
			inputsHidden = inputsHidden || hidden(args[j], argsLost[j])
		}
	}
	gitInput := slices.ContainsFunc(inputs, mentionsGit.MatchString)
	switch {
	case gitInput:
		g.deny("guard cannot read the command parallel builds from inputs that name git; run the command plainly")
		return nil
	case len(cmd) == 0 && end == len(args) && mentionsGit.MatchString(g.line):
		// No command and no ::: inputs: the command lines come from stdin.
		g.deny("guard cannot read the commands parallel reads from its input; run the command plainly")
		return nil
	case len(cmd) == 0 && inputsHidden:
		g.deny("guard cannot read the commands parallel takes from hidden inputs; run the command plainly")
		return nil
	}
	if len(cmd) > 0 {
		// A lost word keeps a `$` so the script still reads it as hidden.
		parts := make([]string, len(cmd))
		for j, w := range cmd {
			if cmdLost[j] {
				w = "$_" + w
			}
			parts[j] = w
		}
		saved := g.wrap
		g.wrap = sc
		g.wrap.supplier, g.wrap.replace = "parallel", append([]string{"{"}, replace...)
		err := g.script(strings.Join(parts, " "), depth+1)
		g.wrap = saved
		if err != nil || g.reason != "" {
			return err
		}
	}
	return g.opaque(words, lost, depth, sc)
}

// findExec are the find actions that run a command up to `;` (or `{} +`).
var findExec = map[string]bool{"-exec": true, "-execdir": true, "-ok": true, "-okdir": true}

// find judges the commands of find's -exec, -execdir, -ok and -okdir. find
// runs each one directly, putting the found path where {} stands, so a
// command holding {} takes an argument the guard cannot read. -execdir and
// -okdir run it in the found file's directory, which the guard does not know.
// The old opaque scan still runs after it.
func (g *guard) find(words []string, lost []bool, depth int, sc scope) error {
	args, argsLost := words[1:], lost[1:]
	for i := 0; i < len(args); i++ {
		if !findExec[args[i]] {
			continue
		}
		start, end := i+1, i+1
		for end < len(args) && args[end] != ";" && (args[end] != "+" || end == start || args[end-1] != "{}") {
			end++
		}
		cmd := args[start:end]
		inner := sc // find runs the command where it runs, with its environment
		if inner.supplier == "" && slices.ContainsFunc(cmd, func(w string) bool { return strings.Contains(w, "{}") }) {
			inner.supplier, inner.replace = "find "+args[i], []string{"{}"}
		}
		if strings.HasSuffix(args[i], "dir") {
			inner.chdir, inner.dir = true, ""
		}
		if err := g.command(cmd, argsLost[start:end], depth+1, inner); err != nil || g.reason != "" {
			return err
		}
		i = end
	}
	return g.opaque(words, lost, depth, sc)
}
