package hook

import "strings"

type wrapperValueMode uint8

const (
	wrapperFlag wrapperValueMode = iota
	wrapperRequired
	wrapperOptionalAttached
	wrapperOptionalNext
)

// wrapperOptionSpec groups aliases with the same operand grammar. key names
// values whose meaning the caller needs (replace, chdir and split).
type wrapperOptionSpec struct {
	short, long string
	mode        wrapperValueMode
	key         string
	fallback    string
	terminal    bool
}

type wrapperGrammar struct {
	options                                           []wrapperOptionSpec
	pos                                               int
	rejectUnknown, bundles, hiddenOptions, flagEquals bool
}

// wrapperGrammars owns option arity, joined values and unknown-option policy
// for every command wrapper. Simple wrappers preserve their permissive policy;
// input suppliers refuse options whose operand boundaries cannot be read.
var wrapperGrammars = map[string]wrapperGrammar{
	"sudo":  {options: []wrapperOptionSpec{{short: "ugChprtURT", mode: wrapperRequired}, {short: "D", long: "--chdir", mode: wrapperRequired, key: "chdir"}}},
	"doas":  {options: []wrapperOptionSpec{{short: "uC", mode: wrapperRequired}}},
	"env":   {options: []wrapperOptionSpec{{short: "u", mode: wrapperRequired}, {long: "--unset", mode: wrapperRequired}, {short: "C", long: "--chdir", mode: wrapperRequired, key: "chdir"}, {short: "S", long: "--split-string", mode: wrapperRequired, key: "split"}}},
	"nohup": {}, "command": {}, "builtin": {}, "setsid": {},
	"exec":    {options: []wrapperOptionSpec{{short: "a", mode: wrapperRequired}}},
	"nice":    {options: []wrapperOptionSpec{{short: "n", mode: wrapperRequired}}},
	"ionice":  {options: []wrapperOptionSpec{{short: "cnp", mode: wrapperRequired}}},
	"stdbuf":  {options: []wrapperOptionSpec{{short: "ioe", mode: wrapperRequired}}},
	"timeout": {options: []wrapperOptionSpec{{short: "sk", mode: wrapperRequired}}, pos: 1},
	"xargs": {rejectUnknown: true, bundles: true, flagEquals: true, options: []wrapperOptionSpec{
		{short: "0rtpxo", long: "--eof --max-lines --null --verbose --interactive --no-run-if-empty --exit --open-tty --show-limits"},
		{long: "--help --version", terminal: true},
		{short: "i", long: "--replace", mode: wrapperOptionalAttached, key: "replace", fallback: "{}"},
		{short: "el", mode: wrapperOptionalAttached},
		{short: "I", mode: wrapperRequired, key: "replace"},
		{short: "nPdLEsa", long: "--arg-file --delimiter --max-args --max-procs --max-chars --process-slot-var", mode: wrapperRequired},
	}},
	"parallel": {rejectUnknown: true, bundles: true, hiddenOptions: true, options: []wrapperOptionSpec{
		{short: "0kqvturXmgp", long: "--null --keep-order --quote --bar --progress --eta --verbose --tag --line-buffer --lb --ungroup --group --dry-run --no-run-if-empty --shuf --will-cite --xargs --plain --plus --pipe --interactive --version --help"},
		{short: "jPnNaCdSElsL", long: "--jobs --max-procs --max-args --max-replace-args --max-lines --arg-file --colsep --delimiter --joblog --results --res --timeout --retries --delay --halt --nice --sshlogin --tmpdir --memfree --load --block --block-size --tagstring --header --workdir --wd --eof --max-chars", mode: wrapperRequired},
		{short: "i", long: "--replace", mode: wrapperOptionalNext, key: "replace", fallback: "{}"},
		{short: "I", long: "--extensionreplace --er --basenamereplace --bnr --dirnamereplace --dnr --basenameextensionreplace --bner --seqreplace --slotreplace", mode: wrapperRequired, key: "replace"},
	}},
}

type wrapperOptionValue struct {
	name, value string
	index       int // value word, relative to the option suffix
}

type wrapperOptionRead struct {
	consumed          int
	values            []wrapperOptionValue
	end, terminal, ok bool
}

// readWrapperOption reads one option word, including its bundle and operands.
// A non-option has consumed == 0; -- has end set. Callers own assignments,
// leading positional operands and the command following the options.
func readWrapperOption(prog string, args []string, lost []bool) wrapperOptionRead {
	g := wrapperGrammars[prog]
	r := wrapperOptionRead{ok: true}
	if len(args) == 0 || args[0] == "-" || !strings.HasPrefix(args[0], "-") {
		return r
	}
	a := args[0]
	isLost := func(i int) bool { return i < len(lost) && lost[i] }
	if g.rejectUnknown && ((g.hiddenOptions && hidden(a, isLost(0))) || (!g.hiddenOptions && isLost(0) && (!strings.HasPrefix(a, "--") || !strings.Contains(a, "=")))) {
		r.ok = false
		return r
	}
	r.consumed = 1
	if a == "--" {
		r.end = true
		return r
	}
	long := strings.HasPrefix(a, "--")
	name, value, attached := strings.Cut(a, "=")
	for j := 1; j < len(a); j++ {
		var spec *wrapperOptionSpec
		for k := range g.options {
			s := &g.options[k]
			if (long && strings.Contains(" "+s.long+" ", " "+name+" ")) || (!long && strings.IndexByte(s.short, a[j]) >= 0) {
				spec = s
				break
			}
		}
		if spec == nil {
			r.ok = !g.rejectUnknown
			return r
		}
		if !long {
			value = a[j+1:]
			attached = value != ""
		}
		if spec.mode == wrapperFlag {
			if long && attached && !g.flagEquals {
				r.ok = false
				return r
			}
			r.terminal = r.terminal || spec.terminal
			if long || !g.bundles {
				return r
			}
			continue
		}
		index := 0
		if !attached {
			value = spec.fallback
			if spec.mode == wrapperOptionalNext && len(args) > 1 && args[1] == "-" {
				// GNU parallel consumes this value and can replace option dashes
				// or the git subcommand. Refuse this ambiguous reading.
				r.ok = false
				return r
			}
			takeNext := spec.mode == wrapperRequired || (spec.mode == wrapperOptionalNext && len(args) > 1 && !strings.HasPrefix(args[1], "-") && !parallelSeps[args[1]])
			if takeNext {
				if len(args) < 2 {
					r.ok = !g.rejectUnknown
					r.consumed = 2
					if spec.key != "" && r.ok {
						r.values = append(r.values, wrapperOptionValue{spec.key, "", 0})
					}
					return r
				}
				value, index = args[1], 1
				r.consumed = 2
			}
		}
		if spec.key != "" {
			if spec.key == "replace" && hidden(value, isLost(index)) {
				r.ok = false
				return r
			}
			r.values = append(r.values, wrapperOptionValue{spec.key, value, index})
		}
		return r
	}
	return r
}

// readWrapperOptions reads a wrapper's leading options, up to the first
// non-option word, `--` or a terminal option (--help, --version). It returns the
// words consumed, the option values read and whether the grammar could read
// them all. The caller owns what follows.
func readWrapperOptions(prog string, args []string, lost []bool) (n int, values []wrapperOptionValue, terminal, ok bool) {
	for n < len(args) {
		o := readWrapperOption(prog, args[n:], lost[n:])
		if !o.ok {
			return n, nil, false, false
		}
		if o.consumed == 0 {
			break
		}
		n += o.consumed
		if o.terminal {
			return n, nil, true, true
		}
		values = append(values, o.values...)
		if o.end {
			break
		}
	}
	return n, values, false, true
}
