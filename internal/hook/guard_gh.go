package hook

import (
	"net/url"
	"path/filepath"
	"slices"
	"strings"
)

// forgeCLI is what the merge rule needs to know about one forge CLI.
type forgeCLI struct {
	name, group string   // the program and its merge-request command group
	merge       []string // the subcommands of group that merge
	mutations   []string // the GraphQL mutations that merge
}

var (
	ghCLI   = forgeCLI{"gh", "pr", []string{"merge"}, []string{"mergePullRequest", "enablePullRequestAutoMerge", "enqueuePullRequest", "mergeBranch", "updateRef"}}
	glabCLI = forgeCLI{"glab", "mr", []string{"merge", "accept"}, []string{"mergeRequestAccept"}}
)

// forge denies a merge through gh or glab, by subcommand or by API write.
func (g *guard) forge(cli forgeCLI, c guardCall) error {
	unreadable, err := g.forgeChecks(cli, c)
	if err == nil && g.reason == "" && unreadable {
		g.unreadableCall(c)
	}
	return err
}

// forgeChecks runs the specific checks and returns unreadability separately.
// A tracker call must check both providers before emitting that catch-all.
func (g *guard) forgeChecks(cli forgeCLI, c guardCall) (bool, error) {
	args := c.args
	uncertain := c.prefixHidden
	pos, idx := forgePositionals(args, func(i int) { uncertain = uncertain || c.hidden(i) })
	if len(pos) == 2 && pos[0] == cli.group && slices.Contains(cli.merge, pos[1]) {
		g.deny("workers never merge: %s %s %s is the orchestrator's seat", cli.name, pos[0], pos[1])
	}
	if cli.name == "gh" && len(pos) == 2 && pos[0] == "alias" {
		g.ghAlias(c, pos[1], idx[1]+1)
	}
	if len(pos) >= 1 && pos[0] == "api" {
		apiHidden := g.forgeAPI(cli, c)
		if g.reason != "" {
			return false, nil
		}
		queryHidden, err := g.graphQL(cli, c)
		if err != nil || g.reason != "" {
			return false, err
		}
		uncertain = uncertain || apiHidden || queryHidden
	}
	// Literal refusals above retain their reason. Only positions which can
	// select the group or operation need a literal; a view's data arguments
	// do not become merge commands merely because they are hidden.
	unreadable := (uncertain || (c.scope.supplier != "" && (len(pos) == 0 ||
		(pos[0] == cli.group && len(pos) < 2) || pos[0] == "api")))
	// A brace group or glob is refused last (#5351): the specific refusals and
	// the unreadable catch-all keep the reasons they give on main.
	if !unreadable && !c.scope.probe {
		g.patternPositions(cli, pos, idx, c.args)
	}
	return unreadable, nil
}

// forgePositionals returns the first two positional words of a forge call (one
// when that is `api`, whose options and endpoint have their own positions),
// skipping flags and the values of the flags that take one. visit sees each
// index the walk reads. idx holds the index of each positional word.
func forgePositionals(args []string, visit func(i int)) (pos []string, idx []int) {
	for i := 0; i < len(args) && len(pos) < 2; i++ {
		a := args[i]
		if visit != nil {
			visit(i)
		}
		switch {
		case a == "-R" || a == "--repo" || a == "--hostname":
			i++
		case strings.HasPrefix(a, "-"):
		default:
			pos, idx = append(pos, a), append(idx, i)
		}
		if len(pos) == 1 && pos[0] == "api" {
			break // API options and its endpoint have their own literal positions.
		}
	}
	return pos, idx
}

// patternRefusal is the reason for a word whose unquoted brace group or glob
// the shell rewrites before the forge CLI sees it (#5351).
const patternRefusal = "guard cannot read unquoted %q in a %s call: a brace group or glob can build a merge call; quote it"

// patternPositions denies a brace group or glob among the words that select
// the group and the subcommand: the positionals and the flags and flag values
// before them (`gh -R {o/r,pr} merge 12`). For an api call it covers every
// argument.
func (g *guard) patternPositions(cli forgeCLI, pos []string, idx []int, args []string) {
	end := len(args)
	switch {
	case len(pos) > 0 && pos[0] == "api":
	case len(pos) == 2 && pos[0] == cli.group:
		end = idx[1] + 1
	case len(pos) > 0:
		end = idx[0] + 1
	}
	for _, a := range args[:end] {
		if g.flags[a].pattern {
			g.deny(patternRefusal, a, cli.name)
			return
		}
	}
}

// patternCommand denies a brace group or glob in the command word, whatever
// words follow: `{gh,pr} merge 12` runs gh, and so can `{gh,pr,merge,12}`. It
// also denies one in the first words of `rota tracker call`, which name the
// verb. It runs after the other rules, so their reasons win.
func (g *guard) patternCommand(words []string, sc scope) {
	if g.reason != "" {
		return
	}
	i := 0
	for sc.supplier == "" && i < len(words) && (envAssign.MatchString(words[i]) || shellKeywords[words[i]]) {
		i++
	}
	if i == len(words) {
		return
	}
	if g.flags[words[i]].pattern {
		g.deny("guard cannot read unquoted command word %q: a brace group or glob can name a forge CLI; write the program name plainly", words[i])
		return
	}
	// Whatever program the line runs, a word the shell expands may become a
	// forge CLI: judge it by content, not by the wrapper in front (#5351).
	// A bare wildcard is allowed only after a program the guard reads (ls, rm,
	// cp, mkdir, go, git ...) or a wrapper it unwraps, which is judged on its own.
	prog := filepath.Base(words[i])
	_, wrapper := wrapperGrammars[prog]
	skipWild := readProgs[prog] || wrapper || shells[prog]
	for _, w := range words {
		if g.flags[w].opaque {
			g.deny("guard cannot read unquoted %q: its brace group holds a quoted or escaped brace or comma; quote the whole word or write it plainly", w)
			return
		}
		if g.flags[w].pattern && patternNames(w, forgeNames, skipWild) {
			g.deny("guard cannot read unquoted %q: a brace group, letter sequence or glob can name gh, glab or rota; quote it (a bare wildcard is allowed only after a program the guard reads, such as ls, rm, cp, mkdir, go or git)", w)
			return
		}
	}
	if prog != "rota" {
		return
	}
	// Flag values shift the verb positions, so look at every word before `--`
	// for one that can build a tracker call verb.
	for _, w := range words[i+1:] {
		if w == "--" {
			break
		}
		if g.flags[w].pattern && patternNames(w, trackerNames, false) {
			g.deny("guard cannot read unquoted rota word %q: a brace group or glob can build a tracker call; write the verb plainly", w)
			return
		}
	}
}

// rotaValueFlags are the flags `rota tracker call` accepts that take the next
// word as their value.
var rotaValueFlags = map[string]bool{"C": true, "cwd": true, "repo": true, "provider": true}

// trackerCallArgs reads the arguments of a rota call. For `tracker call` it
// returns the arguments rota hands to the forge CLI: everything after `--`, or
// else the first positional after the verb and every word that follows it.
func trackerCallArgs(c guardCall) (guardCall, bool) {
	verb := []string{"tracker", "call"}
	n := 0
	for i := 0; i < len(c.args); i++ {
		a := c.args[i]
		switch {
		case n < len(verb) && c.hidden(i):
			// An expansion may be an option rather than the next verb
			// word. Stop matching: its effect on the verb is unreadable.
			out := c.after(i)
			out.prefixHidden = true
			return out, true
		case a == "--":
			if n == len(verb) {
				return c.after(i + 1), true
			}
			return guardCall{}, false
		case len(a) > 1 && a[0] == '-' && !c.hidden(i):
			if name, _, joined := strings.Cut(strings.TrimLeft(a, "-"), "="); !joined && rotaValueFlags[name] {
				i++
			}
		case n == len(verb):
			return c.after(i), true
		case a == verb[n]:
			n++
		default:
			return guardCall{}, false
		}
	}
	if n == len(verb) || c.scope.supplier != "" {
		return c.after(len(c.args)), true
	}
	return guardCall{}, false
}

// trackerCall judges the arguments of `rota tracker call`. The provider can
// come from config, so both CLIs' rules apply.
func (g *guard) trackerCall(c guardCall) error {
	if c.prefixHidden {
		if !c.scope.probe {
			g.deny("guard cannot read the rota tracker call verb built by expansions; run the command plainly")
		}
		return nil
	}
	unreadable := false
	for _, cli := range []forgeCLI{ghCLI, glabCLI} {
		hidden, err := g.forgeChecks(cli, c)
		if err != nil || g.reason != "" {
			return err
		}
		unreadable = unreadable || hidden
	}
	if unreadable {
		g.unreadableCall(c)
	}
	return nil
}

// forgeAPI denies API writes that merge or update a protected base ref. Both
// CLIs default to GET, or POST once a body field is given.
func (g *guard) forgeAPI(cli forgeCLI, c guardCall) bool {
	args := c.args
	method, endpoint, fields := "", "", false
	uncertain, endpointHidden, endpointSeen := false, false, false
	optionValueHidden := false
	for i := 0; i < len(args); i++ {
		a := args[i]
		joined := ghJoinedField(a)
		wordHidden := (c.hidden(i) && joined == "") || c.loss(i)
		if joined != "" {
			wordHidden = wordHidden || hiddenForgeField(joined)
		}
		switch {
		case a == "-X" || a == "--method":
			if i+1 < len(args) {
				method = strings.ToUpper(args[i+1])
				uncertain = uncertain || c.hidden(i+1)
				i++
			}
		case strings.HasPrefix(a, "--method="):
			method = strings.ToUpper(strings.TrimPrefix(a, "--method="))
		case strings.HasPrefix(a, "-X") && len(a) > 2:
			method = strings.ToUpper(a[2:])
		case a == "--input" || a == "--form" || ghSplitField(a):
			fields = true
			if ghSplitField(a) && i+1 < len(args) {
				uncertain = uncertain || c.loss(i+1) || hiddenForgeField(args[i+1])
			}
			i++
		case ghJoinedField(a) != "" || strings.HasPrefix(a, "--input=") || strings.HasPrefix(a, "--form="):
			fields = true
		case a == "-R" || a == "--repo" || a == "--hostname" || a == "-H" || a == "--header" || a == "-q" || a == "--jq" || a == "-t" || a == "--template" || a == "--cache" || a == "--output" || a == "--placeholder" || a == "-p" || a == "--preview":
			if i+1 < len(args) {
				optionValueHidden = optionValueHidden || c.hidden(i+1)
			}
			i++
		case strings.HasPrefix(a, "-"):
		default:
			// api takes one endpoint. A hidden word before a later
			// positional may instead be an option selecting the method.
			uncertain = uncertain || (endpointSeen && endpointHidden)
			if a != "api" && endpoint == "" {
				endpoint, endpointHidden, endpointSeen = a, c.hidden(i), true
				continue
			}
		}
		uncertain = uncertain || wordHidden
	}
	if method == "" && fields {
		method = "POST"
	}
	path, _, _ := strings.Cut(endpoint, "?")
	trimmedPath := strings.TrimRight(path, "/")
	mergeEndpoint := strings.HasSuffix(trimmedPath, "/merge") || strings.Contains(path, "/merge_trains/") ||
		(cli.name == "gh" && strings.HasSuffix(trimmedPath, "/merges"))
	baseRefEndpoint := cli.name == "gh" && g.baseRefEndpoint(trimmedPath, args)
	protectedEndpoint := mergeEndpoint || baseRefEndpoint
	// An option's expansion may supply further options, including the method.
	// Preserve literal non-merge reads; an unknown or merge endpoint is unsafe.
	uncertain = uncertain || (optionValueHidden &&
		(endpointHidden || protectedEndpoint || strings.HasSuffix(trimmedPath, "/merge_trains")))
	readOnly := !fields && (method == "" || method == "GET" || method == "HEAD") &&
		!strings.HasSuffix(strings.TrimRight(path, "/"), "graphql")
	uncertain = uncertain || (endpointHidden && !readOnly)
	write := method != "" && method != "GET" && method != "HEAD"
	if write && protectedEndpoint {
		if baseRefEndpoint {
			g.deny("workers never update base refs: %s api %s %s is the orchestrator's seat", cli.name, method, path)
		} else {
			g.deny("workers never merge: %s api %s %s is the orchestrator's seat", cli.name, method, path)
		}
		return uncertain
	}
	// Any hidden word can carry the method or a body (--input, -f after -X
	// GET), so a call that can reach a merge path is refused for every one.
	// Do not list the options (#5322). Refusals above keep their reasons.
	if !uncertain && (protectedEndpoint || strings.HasSuffix(trimmedPath, "/merge_trains")) {
		for i, a := range args {
			if c.hidden(i) {
				kind := "merge"
				if baseRefEndpoint {
					kind = "base-ref"
				}
				g.deny("guard cannot read %q in a %s api call that can reach a %s path; run the command plainly", a, cli.name, kind)
				return true
			}
		}
	}
	// An unquoted expansion is word-split: $N may become `12/merge -XPUT`.
	if !uncertain {
		for _, a := range args {
			if g.flags[a].split {
				g.deny("guard cannot read unquoted %q in a %s api call: word splitting or brace expansion can add a merge path or option; quote it", a, cli.name)
				return true
			}
		}
	}
	return uncertain
}

// baseRefEndpoint recognizes ref updates/deletes and literal ref creations.
// Body files are not inspected by this command-line guardrail.
func (g *guard) baseRefEndpoint(path string, args []string) bool {
	if decoded, err := url.PathUnescape(path); err == nil {
		path = decoded
	}
	if _, branch, ok := strings.Cut(path, "/git/refs/heads/"); ok {
		return g.isBase(branch)
	}
	if !strings.HasSuffix(path, "/git/refs") {
		return false
	}
	for i, a := range args {
		field := ghJoinedField(a)
		if field == "" && i > 0 && ghSplitField(args[i-1]) {
			field = a
		}
		if branch, ok := strings.CutPrefix(field, "ref=refs/heads/"); ok && g.isBase(branch) {
			return true
		}
	}
	return false
}

// graphQL denies an api graphql call that carries a merge mutation: the
// same seat as the merge subcommand (#3531). Queries and other mutations pass.
// The endpoint is not parsed for the mutation scan: any api argument naming
// a merge mutation is denied. A graphql query the guard cannot read (a @file,
// --input, or a value from a variable or substitution) fails closed (#3580).
func (g *guard) graphQL(cli forgeCLI, c guardCall) (bool, error) {
	args := c.args
	// Scanned on every api call, whatever spelling the endpoint takes
	// (/graphql, the full URL, a trailing slash).
	graphql := false
	for _, a := range args {
		for _, m := range cli.mutations {
			if strings.Contains(a, m) {
				g.deny("workers never merge: %s api graphql %s is the orchestrator's seat", cli.name, m)
				return false, nil
			}
		}
		if !strings.HasPrefix(a, "-") && strings.HasSuffix(strings.TrimRight(a, "/"), "graphql") {
			graphql = true
		}
	}
	if !graphql {
		return false, nil
	}
	unreadable := false
	for i, a := range args {
		if a == "--input" || strings.HasPrefix(a, "--input=") {
			return false, guardErr(cli.name + " api graphql --input reads a query the guard cannot see")
		}
		field := ghJoinedField(a)
		if field == "" && i > 0 {
			if ghSplitField(args[i-1]) {
				field = a
			}
		}
		if field == "" {
			continue
		}
		a = field
		if v, ok := strings.CutPrefix(a, "query="); ok && (v == "" || strings.ContainsAny(v[:1], "@$`")) {
			return false, guardErr(cli.name + " api graphql query " + a + " is not a literal")
		}
		unreadable = unreadable || c.loss(i)
	}
	return unreadable, nil
}

// A hidden field name can select query and supply a merge mutation. Values
// of known non-query fields are data. Literal GraphQL text may contain $id;
// preserve that syntax and let graphQL check query prefixes and loss markers.
func hiddenForgeField(field string) bool {
	key, value, assigned := strings.Cut(field, "=")
	if hidden(key, false) {
		return true
	}
	return assigned && key == "query" && strings.HasPrefix(value, "$")
}

// ghJoinedField returns the key=value of a gh field flag written as one word
// (--field=k=v, --raw-field=k=v, -Fk=v, -fk=v), or "" for any other word.
func ghJoinedField(a string) string {
	v, _ := ghFieldWord(a)
	return v
}

// ghFieldWord classifies a gh field flag word: joined is its key=value when
// written as one word; split reports a flag whose value is the next word
// (-f, -F, --field, --raw-field, or an -i cluster ending in f/F like -if).
func ghFieldWord(a string) (joined string, split bool) {
	if a == "--field" || a == "--raw-field" {
		return "", true
	}
	for _, p := range []string{"--field=", "--raw-field="} {
		if v, ok := strings.CutPrefix(a, p); ok && v != "" {
			return v, false
		}
	}
	if len(a) < 2 || a[0] != '-' || a[1] == '-' {
		return "", false
	}
	// A shorthand cluster: skip the boolean -i, then f/F takes the rest of the
	// word as its value (pflag strips one leading '=').
	for i := 1; i < len(a); i++ {
		switch a[i] {
		case 'i':
		case 'f', 'F':
			if i == len(a)-1 {
				return "", true
			}
			return strings.TrimPrefix(a[i+1:], "="), false
		default:
			return "", false
		}
	}
	return "", false
}

func ghSplitField(a string) bool {
	_, split := ghFieldWord(a)
	return split
}

// ghAlias judges `gh alias set` and `gh alias import`. An import reads its
// aliases from a file or stdin, so it is refused. A set is refused when its
// target is missing, `-` (stdin) or hidden; any other target is run through the
// main walk like a git alias (#5749).
func (g *guard) ghAlias(c guardCall, sub string, from int) {
	if sub == "import" {
		g.deny("gh alias import reads aliases the guard cannot see; define them with gh alias set")
		return
	}
	if sub != "set" {
		return
	}
	// cobra reads flags anywhere, so a shell flag after the target counts too.
	// A =VALUE form may be false: judge the target both ways.
	shell, maybeShell := false, false
	for _, a := range c.args[from:] {
		if a == "--" {
			break
		}
		switch {
		case a == "--shell":
			shell = true
		case strings.HasPrefix(a, "--shell="):
			maybeShell = true
		case len(a) > 1 && a[0] == '-' && a[1] != '-' && strings.Contains(a, "s"):
			// pflag reads a shorthand cluster (-ss) as flags; -s is the only
			// shorthand gh alias set defines.
			shell = true
		}
	}
	options, words := true, 0
	for i := from; i < len(c.args); i++ {
		a := c.args[i]
		if options && a == "--" {
			options = false
			continue
		}
		if options && strings.HasPrefix(a, "-") && a != "-" {
			continue
		}
		if words++; words == 1 {
			continue // the alias name
		}
		switch {
		case a == "" || c.loss(i): // an expansion in the text is judged by the walk below
			g.deny("gh alias set has a target the guard cannot read; write it out")
		case a == "-":
			g.deny("gh alias set reads its target from stdin, which the guard cannot read; write it out")
		default:
			bang := strings.HasPrefix(a, "!")
			if why := g.aliasLands("gh "+a, shell || bang, a); why != "" {
				g.deny("gh alias set target is refused: %s", why)
			} else if maybeShell && !shell && !bang {
				if why := g.aliasLands("gh "+a, true, a); why != "" {
					g.deny("gh alias set target is refused: %s", why)
				}
			}
		}
		return
	}
	g.deny("gh alias set has no target the guard can read; write it out")
}
