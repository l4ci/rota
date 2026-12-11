package hook

import (
	"errors"
	"fmt"
	"maps"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/l4ci/rota/internal/shlex"
	"github.com/l4ci/rota/internal/strutil"
)

// GuardEnv is what the guard needs from the outside world. Every git question
// goes through a func so tests need no repository.
type GuardEnv struct {
	// Cwd is the working directory of the Bash call.
	Cwd string
	// Worktree is the slot's own worktree ("" when it could not be found). It
	// is a getter because finding it can cost a git run; the guard calls it
	// only once a line has reached a git check that needs it.
	Worktree func() string
	// Branch is the current branch of the repo at dir; Toplevel its worktree
	// root; Upstream what the current branch tracks, as remote/branch and the
	// branch's own name on that remote (both "" when none); Config every git
	// config value read there, by key as `git config --list` spells it.
	Branch   func(dir string) (string, error)
	Toplevel func(dir string) (string, error)
	Upstream func(dir string) (up, branch string, err error)
	Config   func(dir string) (map[string][]string, error)
	// Base returns the project base branch ("" when unknown); main and master
	// are always treated as base branches. A getter for the same reason as
	// Worktree. Nil means unknown.
	Base func() string
}

const maxGuardDepth = 8

// mentionsGit matches a line that names git, a forge CLI or `rota tracker call`,
// with any flags between tracker and call.
var mentionsGit = regexp.MustCompile(`(^|[^A-Za-z0-9_-])(git|gh|glab|tracker(\s+-\S+(\s+[^-\s]\S*)?)*\s+call)([^A-Za-z0-9_-]|$)`)

// ansiEscape matches an ANSI-C word with a backslash, whose escapes could hide a
// program name even when the parse fails before reaching it.
var ansiEscape = regexp.MustCompile(`\$'[^']*\\`)

// Guard returns "" when a worker may run the Bash command line, else the one-line
// reason it may not (#702). It is a guardrail against a mistaken agent, not a
// security boundary: a script that calls git is not seen.
//
// The effective directory follows cd, pushd/popd, `git -C`, and the chdir
// options of env (-C) and sudo (-D); GIT_DIR and GIT_WORK_TREE (inline or via
// env) redirect the git call they prefix, and an `export` (or `declare -x`)
// of them or of GIT_CONFIG* redirects every later call on the line until `unset`. A cd inside ( ... ) is not scoped:
// `(cd /repo); git reset --hard` stays denied, though the second command runs
// in the slot's worktree. That false deny is the safe direction, and the parser
// flattens groups, so scoping them is not worth a second parser.
//
// It fails closed for unreadable ANSI-C quoting, which can hide the program name,
// or when a line matching mentionsGit cannot be parsed or its repo state read.
// Other parse failures pass.
func Guard(command string, env GuardEnv) string {
	g := &guard{env: env, cwd: env.Cwd, line: command}
	if err := g.script(command, 0); err != nil {
		if errors.Is(err, shlex.ErrANSIQuote) || ansiEscape.MatchString(command) || mentionsGit.MatchString(command) {
			return "guard could not parse: " + err.Error() + "; run the command plainly"
		}
		return ""
	}
	return g.reason
}

type guard struct {
	env     GuardEnv
	cwd     string   // "" once a cd made it unknowable
	line    string   // the whole command line, for the mentions-git check
	lossy   bool     // the script being read came from a word that lost a substitution
	wrap    scope    // the scope every command of the script being read starts in (parallel)
	exp     exported // git variables an earlier export on the line set
	reason  string
	legacy  bool            // evaluate the old wrapper reading to preserve a refusal
	split   map[string]bool // words of the command being read that held an unquoted expansion
	pattern map[string]bool // words of the command being read that held an unquoted brace group or glob
	quoted  map[string]bool // words whose brace group holds a quoted or escaped brace or comma
}

type guardErr string

func (e guardErr) Error() string { return string(e) }

func (g *guard) deny(format string, a ...any) {
	if g.reason == "" {
		g.reason = fmt.Sprintf(format, a...)
	}
}

func (g *guard) script(s string, depth int) error {
	if depth > maxGuardDepth {
		return guardErr("nested too deeply")
	}
	p, err := parseScript(s)
	if err != nil {
		return err
	}
	done := 0 // substitutions already judged
	// subs judges the substitutions found up to index n, in the directory the
	// commands before them left (#3730).
	subs := func(n int) error {
		for ; done < n && g.reason == ""; done++ {
			// A substitution is a subshell: its cd does not move the line.
			// Its text is whole, whatever word it was found in.
			saved, lossy, wrap := g.cwd, g.lossy, g.wrap
			g.lossy, g.wrap = false, scope{}
			err := g.script(p.nested[done], depth+1)
			g.cwd, g.lossy, g.wrap = saved, lossy, wrap
			if err != nil {
				return err
			}
		}
		return nil
	}
	for i, w := range p.cmds {
		// A substitution runs before its command.
		if err := subs(p.nestedBy[i]); err != nil {
			return err
		}
		if g.reason != "" {
			return nil
		}
		saved, savedPattern, savedQuoted := g.split, g.pattern, g.quoted
		g.split, g.pattern, g.quoted = map[string]bool{}, map[string]bool{}, map[string]bool{}
		for j, sp := range p.split[i] {
			if sp {
				g.split[w[j]] = true
			}
		}
		for j, pt := range p.pattern[i] {
			if pt {
				g.pattern[w[j]] = true
			}
		}
		for j, op := range p.opaque[i] {
			if op {
				g.quoted[w[j]] = true
			}
		}
		err := g.command(w, p.lost[i], depth, g.wrap)
		g.split, g.pattern, g.quoted = saved, savedPattern, savedQuoted
		if err != nil {
			return err
		}
		if g.reason != "" {
			return nil
		}
	}
	// What follows the last command (a redirect target) runs where the line ends.
	return subs(len(p.nested))
}

var envAssign = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*=`)

// reserved words that may precede a command on the same line.
var shellKeywords = map[string]bool{
	"{": true, "}": true, "!": true, "if": true, "then": true, "else": true, "elif": true,
	"do": true, "while": true, "until": true, "fi": true, "done": true, "time": true,
}

// scope is what a prefix of one command changes for the command it wraps:
// a directory (env -C, sudo -D) and the GIT_DIR, GIT_WORK_TREE and GIT_CONFIG*
// variables.
type scope struct {
	dir              string // meaningful when chdir is set; "" then means unknown
	chdir            bool
	gitDir, workTree string
	configEnv        string // first GIT_CONFIG* variable set, "" for none
	configMap        string // first GIT_CONFIG* variable that may map a push source, "" for none
	configAlias      string // first GIT_CONFIG* variable that defines an alias, "" for none
	configOpaque     string // first GIT_CONFIG* variable whose key the guard cannot read, "" for none
	// supplier names the wrapper (xargs, parallel, find -exec) that adds
	// arguments the guard cannot read; "" for none.
	supplier string
	// replace is text the supplier replaces inside a word (find's {}): a word
	// holding one is read as lost.
	replace []string
	// probe marks a program rule the guard only assumes (expandedProgram): its
	// hidden words are the ordinary arguments of an unknown program.
	probe bool
}

// assign records an inline NAME=value that redirects git.
func (s *scope) assign(a string) {
	k, v, _ := strings.Cut(a, "=")
	switch k {
	case "GIT_DIR":
		s.gitDir = v
	case "GIT_WORK_TREE":
		s.workTree = v
	default:
		if strings.HasPrefix(k, "GIT_CONFIG") {
			if s.configEnv == "" {
				s.configEnv = k
			}
			if s.configMap == "" && mapsPushVar(k, v) {
				s.configMap = k
			}
			switch alias, opaque := aliasVar(k, v); {
			case alias && s.configAlias == "":
				s.configAlias = a
			case opaque && s.configOpaque == "":
				s.configOpaque = k
			}
		}
	}
}

// mapsPushVar reports a GIT_CONFIG* variable that can map a push source to
// another destination: a GIT_CONFIG_KEY_n naming a mapping key, or
// GIT_CONFIG_PARAMETERS, whose content the guard does not read. The other
// names (COUNT, VALUE_n, GLOBAL, SYSTEM) set nothing on their own.
func mapsPushVar(k, v string) bool {
	switch {
	case k == "GIT_CONFIG_PARAMETERS":
		return true
	case strings.HasPrefix(k, "GIT_CONFIG_KEY_"):
		return mapsPush(v)
	}
	return false
}

// aliasVar reports a GIT_CONFIG* variable that defines an alias: a
// GIT_CONFIG_KEY_n naming alias.*, or one that sets keys the guard cannot
// read (a GIT_CONFIG_KEY_n built by an expansion or naming include.*,
// GIT_CONFIG_PARAMETERS, or a config file: GIT_CONFIG, _GLOBAL, _SYSTEM).
func aliasVar(k, v string) (alias, opaque bool) {
	switch {
	case k == "GIT_CONFIG_PARAMETERS" || k == "GIT_CONFIG" || k == "GIT_CONFIG_GLOBAL" || k == "GIT_CONFIG_SYSTEM":
		return false, true
	case strings.HasPrefix(k, "GIT_CONFIG_KEY_"):
		if v == "" || strings.ContainsAny(v, "$`") || includesConfig(v) {
			return false, true
		}
		return isAliasKey(v), false
	}
	return false, false
}

// exported holds the GIT_DIR, GIT_WORK_TREE and GIT_CONFIG* variables an
// earlier `export` on the line left set, by name. They apply to every later
// command, as an inline prefix does to its own.
type exported map[string]string

// gitVar reports a name that redirects git.
func gitVar(k string) bool {
	return k == "GIT_DIR" || k == "GIT_WORK_TREE" || strings.HasPrefix(k, "GIT_CONFIG")
}

// seed adds the exported variables to sc, under the ones the command set
// inline. Names go in sorted order so the first-named config variable is stable.
func (e exported) seed(sc scope) scope {
	names := strutil.SortedKeys(e)
	for _, k := range names {
		switch k {
		case "GIT_DIR":
			if sc.gitDir == "" {
				sc.gitDir = e[k]
			}
		case "GIT_WORK_TREE":
			if sc.workTree == "" {
				sc.workTree = e[k]
			}
		default:
			sc.assign(k + "=" + e[k])
		}
	}
	return sc
}

// declare handles `export`, `declare -x` and `typeset -x` (set records each
// NAME=value that names a git variable) and `unset` (clears the names). A
// value the guard cannot read, a substitution or an expansion, is a guard error
// (Guard denies it on a line that names git): the variable could point anywhere.
func (g *guard) declare(prog string, args []string, lost []bool) error {
	switch prog {
	case "unset":
		for _, a := range args {
			if !strings.HasPrefix(a, "-") {
				delete(g.exp, a)
			}
		}
		return nil
	case "declare", "typeset":
		if !slices.ContainsFunc(args, func(a string) bool {
			return strings.HasPrefix(a, "-") && !strings.HasPrefix(a, "--") && strings.Contains(a, "x")
		}) {
			return nil
		}
	}
	for i, a := range args {
		k, v, hasValue := strings.Cut(a, "=")
		if strings.HasPrefix(a, "-") || !gitVar(k) || !hasValue {
			continue
		}
		if hidden(v, lost[i]) {
			return guardErr("export of " + k + " with a value the guard cannot read")
		}
		if g.exp == nil {
			g.exp = exported{}
		}
		g.exp[k] = v
	}
	return nil
}

// setDir applies a chdir option's value on top of base, the directory the
// wrapped command would otherwise start in.
func (s *scope) setDir(base, d string) {
	if s.chdir {
		base = s.dir
	}
	s.chdir, s.dir = true, resolveDir(base, d)
}

var shells = map[string]bool{"sh": true, "bash": true, "zsh": true, "dash": true, "ksh": true, "ash": true, "hush": true}

// multiCall names the multi-call binaries whose first argument is an applet:
// `busybox sh -c ...` is a shell like `sh -c ...`.
var multiCall = map[string]bool{"busybox": true, "toybox": true}

// command judges one simple command; lost is parallel to words (see parsed).
func (g *guard) command(words []string, lost []bool, depth int, sc scope) error {
	err := g.commandWords(words, lost, depth, sc)
	if err == nil {
		g.patternCommand(words, sc)
	}
	return err
}

func (g *guard) commandWords(words []string, lost []bool, depth int, sc scope) error {
	sc = g.exp.seed(sc)
	if len(sc.replace) > 0 {
		lost = slices.Clone(lost)
		for j, w := range words {
			lost[j] = lost[j] || slices.ContainsFunc(sc.replace, func(r string) bool { return strings.Contains(w, r) })
		}
	}
	// xargs executes argv directly: even a keyword or assignment-shaped
	// replacement can become the program name, so it must reach the loss check.
	for len(words) > 0 && sc.supplier == "" && (envAssign.MatchString(words[0]) || shellKeywords[words[0]]) {
		if envAssign.MatchString(words[0]) {
			sc.assign(words[0])
		}
		words, lost = words[1:], lost[1:]
	}
	if len(words) == 0 {
		if sc.supplier != "" {
			return g.expandedProgram(nil, sc)
		}
		return nil
	}
	if hidden(words[0], lost[0]) {
		if err := g.expandedProgram(words[1:], sc); err != nil || g.reason != "" {
			return err
		}
	}
	prog := filepath.Base(words[0])
	rest, restLost := words[1:], lost[1:]
	if multiCall[prog] && (len(rest) > 0 || sc.supplier != "") {
		// The applet is the real command: shell, wrapper (env, xargs), git, or
		// another multi-call binary.
		return g.command(rest, restLost, depth+1, sc)
	}
	switch {
	case prog == "cd":
		g.cd(rest)
		return nil
	case prog == "pushd":
		g.pushd(rest)
		return nil
	case prog == "popd":
		g.cwd = "" // the stack is not tracked
		return nil
	case prog == "export" || prog == "declare" || prog == "typeset" || prog == "unset":
		return g.declare(prog, rest, restLost)
	case prog == "eval":
		return g.nestedScript(strings.Join(rest, " "), slices.Contains(restLost, true), depth)
	case shells[prog]:
		if i, ok := shellScript(rest); ok {
			if g.positionalGit(rest[i], rest[i+1:], restLost[i+1:], sc) {
				g.deny("guard cannot read the git arguments a shell script takes from its positional parameters ($@, $1); run the command plainly")
				return nil
			}
			return g.nestedScript(rest[i], restLost[i], depth)
		}
		// A shell that reads its script from stdin (here-string, heredoc, pipe)
		// hides the commands from the parser (#3530).
		if shellReadsStdin(rest) && mentionsGit.MatchString(g.line) {
			return guardErr("a shell reading its script from stdin")
		}
		return nil
	case prog == "source" || prog == ".":
		// `source /dev/stdin` runs a script the parser never sees (#3530).
		for len(rest) > 0 && strings.HasPrefix(rest[0], "-") && rest[0] != "-" {
			rest = rest[1:] // skip -- and options
		}
		if len(rest) > 0 && isFdScriptPath(rest[0]) && mentionsGit.MatchString(g.line) {
			return guardErr("a shell reading its script from stdin")
		}
		return nil
	case prog == "git":
		return g.git(guardCall{program: prog, args: rest, lost: restLost, scope: sc})
	case prog == "xargs":
		return g.xargs(rest, restLost, depth, sc)
	case prog == "parallel":
		return g.parallel(words, lost, depth, sc)
	case prog == "find":
		return g.find(words, lost, depth, sc)
	case prog == "gh":
		return g.forge(ghCLI, guardCall{program: prog, args: rest, lost: restLost, scope: sc})
	case prog == "glab":
		return g.forge(glabCLI, guardCall{program: prog, args: rest, lost: restLost, scope: sc})
	}
	if _, ok := wrapperGrammars[prog]; ok {
		if err := g.preserveWrapperRefusal(prog, words, lost, depth, sc); err != nil || g.reason != "" {
			return err
		}
	}
	if prog == "env" {
		if o, i, v, ok := envSplit(rest); ok {
			// env -S splits one string into the command. A value with quotes,
			// escapes or ${VAR} is split by env's own rules: refuse it.
			if strings.ContainsAny(v, "\\'\"$") && mentionsGit.MatchString(g.line) {
				return guardErr("an env -S script with quoting or expansion")
			}
			// The options before -S (-C, assignments) set the scope it runs in.
			g.skipWrapped("env", rest[:o], restLost[:o], &sc, g.legacy)
			fields := strings.Fields(v)
			fieldsLost := make([]bool, len(fields))
			for j := range fieldsLost {
				fieldsLost[j] = restLost[i]
			}
			fields = append(fields, rest[i+1:]...)
			fieldsLost = append(fieldsLost, restLost[i+1:]...)
			return g.command(fields, fieldsLost, depth+1, sc)
		}
	}
	if _, ok := wrapperGrammars[prog]; ok {
		wrapped := g.skipWrapped(prog, rest, restLost, &sc, g.legacy) // a suffix of rest
		return g.command(wrapped, restLost[len(restLost)-len(wrapped):], depth+1, sc)
	}
	return g.opaque(words, lost, depth, sc)
}

// expandedProgram handles a command word that holds a substitution or a
// parameter expansion: the program is unknown until run time, and the guard does
// not run it (#5127). It reads the arguments as git's, and again as the arguments of `git push`. A guarded git call (or a
// git state it cannot read) is refused; any other arguments pass, so `$EDITOR f`
// stays allowed. The command is then judged as usual: an approximate lost flag
// (rg --pre, env -S) can mark a literal program.
func (g *guard) expandedProgram(args []string, sc scope) error {
	if sc.supplier != "" {
		g.deny("guard cannot read the program name or the arguments supplied by %s; run the command plainly", sc.supplier)
		return nil
	}
	sc.probe = true
	saved := g.reason
	g.reason = ""
	err := g.git(guardCall{program: "git", args: args, scope: sc})
	denied := g.reason != "" || err != nil
	if !denied {
		// The expansion may also yield the subcommand (`$(echo git push) -f`).
		// Only push is assumed: it reaches shared branches, and assuming branch
		// or clean would deny `$X -d foo` and `$X -f bar`.
		g.reason = ""
		err = g.git(guardCall{program: "git", args: append([]string{"push"}, pushProbeArgs(args)...), scope: sc})
		denied = g.reason != "" || err != nil
	}
	g.reason = saved
	if denied {
		g.deny("guard cannot read the program name, built by an expansion, and the arguments would be a guarded git call if it were git; run the command plainly")
		return nil
	}
	if g.legacy {
		return nil
	}
	// The same unknown program can be a forge CLI. Probe only literal
	// operations; hidden arguments of an ordinary editor remain data.
	for _, cli := range []forgeCLI{ghCLI, glabCLI} {
		g.reason = ""
		err = g.forge(cli, guardCall{program: cli.name, args: args, scope: sc})
		denied = g.reason != "" || err != nil
		g.reason = saved
		if denied {
			g.deny("guard cannot read the program name, built by an expansion, and the arguments would be a guarded merge call; run the command plainly")
			return nil
		}
	}
	if c, ok := trackerCallArgs(guardCall{program: "rota tracker call", args: args, scope: sc}, g.legacy); ok {
		g.reason = ""
		err = g.trackerCall(c)
		denied = g.reason != "" || err != nil
		g.reason = saved
		if denied {
			g.deny("guard cannot read the program name, built by an expansion, and the arguments would be a guarded merge call; run the command plainly")
		}
	}
	return nil
}

// pushProbeArgs are args read as the arguments of `git push`. A delete flag
// with at most one operand names no ref (`$X -d foo`: a remote, not a branch),
// so it is dropped; `-d origin topic` stays a deletion.
func pushProbeArgs(args []string) []string {
	operands := 0
	for _, a := range args {
		if !strings.HasPrefix(a, "-") {
			operands++
		}
	}
	if operands > 1 {
		return args
	}
	out := make([]string, 0, len(args))
	for _, a := range args {
		if a != "-d" && a != "--delete" {
			out = append(out, a)
		}
	}
	return out
}

// dataPrograms print or search their arguments and cannot run one (not sed, awk,
// man or less, which can): git or gh inside them is text.
var dataPrograms = map[string]bool{
	"echo": true, "printf": true, "grep": true, "egrep": true, "fgrep": true, "rg": true,
	"cat": true, "which": true, "type": true, "whereis": true, "head": true, "tail": true,
}

// ExecutedFlags maps a rota verb to the flag whose value it runs as a shell
// command. Every other rota flag value and positional before `--` is data
// (#4725). A test in internal/cli pins the set against the verb tree and the
// shell sinks.
var ExecutedFlags = map[string]string{
	"statusline dump": "then",
	"worker done":     "proof",
}

// rgPre checks the command of `--pre <cmd>` and `--pre=<cmd>`, the one way
// ripgrep runs a program; the rest of rg is a data program.
func (g *guard) rgPre(args []string, lost []bool, depth int, sc scope) error {
	for i, a := range args {
		// No stop at `--`: it can be the value of `-e` or `-g`, and a stray
		// `--pre` pattern after it is a rarer miss than a hidden command.
		var v string
		vLost := lost[i]
		switch {
		case a == "--pre" && i+1 < len(args):
			v, vLost = args[i+1], lost[i+1]
		case strings.HasPrefix(a, "--pre="):
			v = strings.TrimPrefix(a, "--pre=")
		default:
			continue
		}
		// Which field lost text is unknown, so all of them count as lossy.
		fields := strings.Fields(v)
		fieldsLost := make([]bool, len(fields))
		for j := range fieldsLost {
			fieldsLost[j] = vLost
		}
		if err := g.command(fields, fieldsLost, depth+1, sc); err != nil {
			return err
		}
	}
	return nil
}

// opaque handles a program the guard does not know. Any program can run its
// arguments as a command (flock, watch, su -c, chroot, script -c, python -c
// os.system), and a list of those would never be complete (#3626). So it reads
// the arguments instead: a git, gh, glab or `rota tracker call` word is a
// command from there on, and an argument with spaces that matches mentionsGit
// is parsed as a script. `rota tracker call` itself is read as the forge CLI,
// and the bare `rota` runs only its ExecutedFlags values and what follows `--`.
func (g *guard) opaque(words []string, lost []bool, depth int, sc scope) error {
	prog := filepath.Base(words[0])
	if prog == "rg" {
		// `rg --pre <cmd>` runs <cmd> on every file it searches.
		return g.rgPre(words[1:], lost[1:], depth, sc)
	}
	if dataPrograms[prog] {
		return nil
	}
	if prog == "rota" {
		if args, ok := trackerCallArgs(guardCall{program: "rota tracker call", args: words[1:], lost: lost[1:], scope: sc}, g.legacy); ok {
			// Only the bare `rota` is known to hand its arguments to the forge
			// and run nothing else; `./rota` may be any binary, so scan on.
			if err := g.trackerCall(args); err != nil || g.reason != "" || words[0] == "rota" {
				return err
			}
		}
	}
	// The bare `rota` command (not `./rota`, which may be any binary) reads
	// its own words as data up to `--`, where `rota review probe -- <prog>`
	// runs <prog> (#3646).
	start := 0
	if words[0] == "rota" {
		end := slices.Index(words, "--")
		if end < 0 {
			end = len(words)
		}
		if err := g.rotaExecuted(words[1:end], lost[1:end], depth, sc); err != nil {
			return err
		}
		start = end
	}
	for i := start; i < len(words); i++ {
		w := words[i]
		if g.reason != "" {
			return nil
		}
		if i > 0 {
			switch filepath.Base(w) {
			case "git", "gh", "glab":
				if err := g.command(words[i:], lost[i:], depth+1, sc); err != nil {
					return err
				}
			case "rota":
				// Not g.command: opaque would scan the rest once per rota word.
				if args, ok := trackerCallArgs(guardCall{program: "rota tracker call", args: words[i+1:], lost: lost[i+1:], scope: sc}, g.legacy); ok {
					if err := g.trackerCall(args); err != nil {
						return err
					}
				}
			}
		}
		if !strings.ContainsAny(w, " \t\n") || !mentionsGit.MatchString(w) {
			continue
		}
		if err := g.carried(w, lost[i], depth); err != nil {
			return err
		}
		// `--command=git push ...`: the script follows the first =.
		if _, v, ok := strings.Cut(w, "="); ok && g.reason == "" {
			if err := g.carried(v, lost[i], depth); err != nil {
				return err
			}
		}
	}
	return nil
}

// rotaExecuted judges every value of the flag the verb in args runs as a shell
// command (ExecutedFlags), in both the `--flag value` and `--flag=value` forms.
// It does not model which flag owns a word: no occurrence hides another, and
// each script is judged in the starting directory (after a wrapper's chdir) and
// in every -C/--cwd directory taken from there, so any of them can deny.
func (g *guard) rotaExecuted(args []string, lost []bool, depth int, sc scope) error {
	var verb []string
	for i := 0; i < len(args) && len(verb) < 2; i++ {
		if a := args[i]; len(a) < 2 || a[0] != '-' {
			verb = append(verb, a)
		} else if name, _, joined := strings.Cut(strings.TrimLeft(a, "-"), "="); !joined && rotaValueFlags[name] {
			i++ // only global flags come before the verb is complete
		}
	}
	flag, ok := ExecutedFlags[strings.Join(verb, " ")]
	if !ok {
		return nil
	}
	start := g.cwd
	if sc.chdir {
		start = sc.dir
	}
	dirs := []string{start}
	var scripts []string
	var scriptLost []bool
	for i, a := range args {
		if len(a) < 2 || a[0] != '-' {
			continue
		}
		name, v, joined := strings.Cut(strings.TrimLeft(a, "-"), "=")
		vLost := lost[i]
		if !joined {
			if i+1 >= len(args) {
				continue
			}
			v, vLost = args[i+1], lost[i+1]
		}
		switch name {
		case flag:
			scripts, scriptLost = append(scripts, v), append(scriptLost, vLost)
		case "C", "cwd":
			dirs = append(dirs, resolveDir(start, v))
		}
	}
	saved := g.cwd // the script's directory and its cd do not move the line
	defer func() { g.cwd = saved }()
	for i, s := range scripts {
		for _, dir := range dirs {
			g.cwd = dir
			if err := g.carried(s, scriptLost[i], depth); err != nil || g.reason != "" {
				return err
			}
		}
	}
	return nil
}

// carried runs the guard over a script found in a word; lost says the word
// held a substitution, so a shell script inside it may be built by one.
func (g *guard) carried(s string, lost bool, depth int) error {
	saved := g.lossy
	g.lossy = saved || lost
	defer func() { g.lossy = saved }()
	return g.script(s, depth+1)
}

// nestedScript runs the guard over the script of eval or `sh -c`. A script
// built by substitution (`eval "$(...)"`, `bash -c "$(...)"`) is produced at
// run time, and the scanner drops the substitution's text from the word, so a
// script whose own word held one is refused when the line mentions git (#4720).
func (g *guard) nestedScript(s string, lost bool, depth int) error {
	if (lost || g.lossy) && mentionsGit.MatchString(g.line) {
		return guardErr("a shell script built by command substitution")
	}
	return g.script(s, depth+1)
}

// preserveWrapperRefusal keeps the old interpretation's refusal when a
// corrected operand boundary or joined directory would otherwise remove it.
// Both readings use the same grammar. The compatibility reading recurses with
// legacy set, then restores walk state before the corrected reading runs.
func (g *guard) preserveWrapperRefusal(prog string, words []string, lost []bool, depth int, sc scope) error {
	if g.legacy {
		return nil
	}
	before, after := sc, sc
	oldWords := g.skipWrapped(prog, words[1:], lost[1:], &before, true)
	newWords := g.skipWrapped(prog, words[1:], lost[1:], &after, false)
	if len(oldWords) == len(newWords) && before.chdir == after.chdir && before.dir == after.dir {
		return nil
	}
	return g.preserveLegacyRefusal(func() error { return g.command(words, lost, depth, sc) })
}

// preserveLegacyRefusal isolates the legacy reading's walk state and retains
// its reason before a corrected reading may introduce a new refusal.
func (g *guard) preserveLegacyRefusal(check func() error) error {
	saved := *g
	g.legacy, g.exp = true, maps.Clone(g.exp)
	err := check()
	reason := g.reason
	*g = saved
	if reason != "" {
		g.reason = reason
	}
	return err
}

// skipWrapped drops a wrapper's own options (and assignments, for env) so the
// wrapped command is left.
// A chdir option and NAME=value assignments are recorded in sc.
func (g *guard) skipWrapped(prog string, args []string, lost []bool, sc *scope, legacy bool) []string {
	i, pos := 0, wrapperGrammars[prog].pos
	for i < len(args) {
		a := args[i]
		if sc.supplier != "" && lost[i] {
			// A replaced option or assignment may actually be the program.
			return args[i:]
		}
		r := readWrapperOptionMode(prog, args[i:], lost[i:], legacy)
		if r.consumed > 0 {
			for _, v := range r.values {
				if v.name == "chdir" {
					dir := v.value
					if i+v.index < len(lost) && lost[i+v.index] {
						dir = ""
					}
					sc.setDir(g.cwd, dir)
				}
			}
			i = min(i+r.consumed, len(args))
			if r.end {
				return args[i:]
			}
			continue
		}
		if pos > 0 && !envAssign.MatchString(a) {
			pos--
			i++
		} else if envAssign.MatchString(a) {
			sc.assign(a)
			i++
		} else {
			return args[i:]
		}
	}
	return nil
}

// envSplit finds env's split-string option using the same grammar as the
// wrapper walk. The returned indices retain the value's loss marker.
func envSplit(args []string) (opt, val int, v string, ok bool) {
	for i := 0; i < len(args); {
		r := readWrapperOption("env", args[i:], nil)
		if r.end {
			break
		}
		for _, value := range r.values {
			if value.name == "split" {
				return i, i + value.index, value.value, true
			}
		}
		if r.consumed == 0 {
			if !envAssign.MatchString(args[i]) {
				break
			}
			i++
		} else {
			i += r.consumed
		}
	}
	return 0, 0, "", false
}

// shellScript finds the index of the script of `sh -c '<script>'`, with options
// like -lc or `-o pipefail` before the -c.
func shellScript(args []string) (int, bool) {
	for i := 0; i < len(args); i++ {
		a := args[i]
		isOpt := (strings.HasPrefix(a, "-") || strings.HasPrefix(a, "+")) && len(a) > 1
		if !isOpt {
			return 0, false
		}
		switch {
		case strings.HasPrefix(a, "--"):
			if a == "--rcfile" || a == "--init-file" {
				i++
			}
		case strings.HasPrefix(a, "-") && strings.Contains(a, "c"):
			if i+1 < len(args) {
				return i + 1, true
			}
			return 0, false
		case strings.HasSuffix(a, "o") || strings.HasSuffix(a, "O"):
			i++ // -o / -O take an option name
		}
	}
	return 0, false
}

// shellReadsStdin reports a shell call with neither -c nor a script file, so it
// reads the script from stdin; `-s` forces that even with positional arguments.
func shellReadsStdin(args []string) bool {
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "-" {
			return true // a lone - reads the script from stdin
		}
		isOpt := (strings.HasPrefix(a, "-") || strings.HasPrefix(a, "+")) && len(a) > 1
		if !isOpt {
			return isFdScriptPath(a) // a script file, unless it is an fd
		}
		switch {
		case strings.HasPrefix(a, "--"):
			if a == "--rcfile" || a == "--init-file" {
				i++
			}
		case strings.HasPrefix(a, "-") && strings.Contains(a, "s"):
			return true
		case strings.HasSuffix(a, "o") || strings.HasSuffix(a, "O"):
			i++
		}
	}
	return true
}

// isFdScriptPath reports a script path the guard cannot read: standard input
// or any other file descriptor (`bash /dev/fd/3 3<<<'...'`, a process
// substitution at /dev/fd/63).
func isFdScriptPath(p string) bool {
	p = filepath.Clean(p)
	if strings.HasPrefix(p, "/dev/fd/") {
		return p != "/dev/fd/"
	}
	if p == "/dev/stdin" {
		return true
	}
	// /proc/<pid>/fd/N and /proc/self/fd/N
	if !strings.HasPrefix(p, "/proc/") {
		return false
	}
	i := strings.LastIndex(p, "/fd/")
	return i > 0 && i+4 < len(p)
}

// pushd: options come before the directory and end at `--`. -n leaves the
// directory alone. Anything the guard does not model (no argument, +N/-N stack
// rotation, other options, extra words) makes the directory unknown, which
// fails closed.
func (g *guard) pushd(args []string) {
	noChdir := false
	i := 0
	for ; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			i++
			break
		}
		if a == "-n" {
			noChdir = true
			continue
		}
		if len(a) > 1 && (a[0] == '-' || a[0] == '+') {
			g.cwd = ""
			return
		}
		break
	}
	rest := args[i:]
	switch {
	case noChdir && len(rest) <= 1:
		return
	case len(rest) != 1:
		g.cwd = ""
	default:
		g.cwd = resolveDir(g.cwd, rest[0])
	}
}

func (g *guard) cd(args []string) {
	var dir string
	for _, a := range args {
		if !strings.HasPrefix(a, "-") || a == "-" {
			dir = a
			break
		}
	}
	g.cwd = resolveDir(g.cwd, dir)
}

// resolveDir is base moved to dir, or "" when dir is not a literal path
// (`cd -`, `$VAR`, `~`) or base is unknown.
func resolveDir(base, dir string) string {
	if dir == "" || dir == "-" || strings.ContainsAny(dir, "$~") {
		return ""
	}
	return joinDir(base, dir)
}

func joinDir(base, dir string) string {
	if filepath.IsAbs(dir) {
		return filepath.Clean(dir)
	}
	if base == "" {
		return ""
	}
	return filepath.Join(base, dir)
}
