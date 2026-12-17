package hook

import (
	"fmt"
	"slices"
	"strings"

	"github.com/l4ci/rota/internal/fsio"
)

// gitCall is one git invocation after its global options.
type gitCall struct {
	dir        string // effective directory (cwd with every -C applied)
	gitDir     string
	workTree   string
	sub        string
	args       []string
	dirUnknown bool
	config     configFacts
	hid        []bool // parallel to args: the word held a substitution the scanner dropped
	supplier   string // the wrapper that adds arguments the guard cannot read
}

var guardedGitSubcommands = []string{"push", "reset", "branch", "clean", "add"}

func (g *guard) git(call guardCall) error {
	args, lost, sc := call.args, call.lost, call.scope
	c := gitCall{dir: g.cwd, gitDir: sc.gitDir, workTree: sc.workTree, config: sc.config}
	if sc.chdir {
		c.dir = sc.dir
	}
	c.dirUnknown = c.dir == ""
	i := 0
loop:
	for i < len(args) {
		a := args[i]
		switch {
		case sc.supplier != "" && call.hidden(i):
			// A replacement-bearing word can become the subcommand even
			// when its original text looks like a global option.
			if !g.aliased(c, "") {
				g.suppliedGitDeny(sc.supplier)
			}
			return nil
		case a == "-C":
			if i+1 >= len(args) {
				return guardErr("git -C without a directory")
			}
			c.chdir(args[i+1])
			i += 2
		case a == "-c" || a == "--config-env":
			if i+1 < len(args) {
				c.config.addFlag(a+" ", args[i+1], call.hidden(i+1))
			}
			i += 2
		case strings.HasPrefix(a, "--config-env="):
			c.config.addFlag("--config-env=", strings.TrimPrefix(a, "--config-env="), call.hidden(i))
			i++
		case strings.HasPrefix(a, "-c"):
			c.config.addFlag("-c", a[2:], call.hidden(i))
			i++
		case a == "--super-prefix" || a == "--namespace":
			i += 2
		case a == "--git-dir" || a == "--work-tree":
			if i+1 >= len(args) {
				return guardErr("git " + a + " without a path")
			}
			c.set(a, args[i+1])
			i += 2
		case strings.HasPrefix(a, "--git-dir=") || strings.HasPrefix(a, "--work-tree="):
			k, v, _ := strings.Cut(a, "=")
			c.set(k, v)
			i++
		case strings.HasPrefix(a, "-"):
			i++
		default:
			if call.hidden(i) {
				if g.aliased(c, "") {
					return nil
				}
				// An unquoted expansion can carry the arguments as well as the
				// subcommand. With none visible, or another one hidden, the
				// remaining words say nothing about the call (#5133).
				if !sc.probe && (i+1 == len(args) || call.hiddenFrom(i+1)) {
					g.deny("guard cannot read the git subcommand and its arguments, built by expansions; run the command plainly")
					return nil
				}
				return g.expandedGitSubcommand(c, args[i+1:], lost[min(i+1, len(lost)):], sc)
			}
			break loop
		}
	}
	if i >= len(args) {
		if sc.supplier != "" {
			g.suppliedGitDeny(sc.supplier)
		}
		return nil
	}
	c.sub, c.args, c.supplier = args[i], args[i+1:], sc.supplier
	for j := range c.args {
		c.hid = append(c.hid, call.loss(i+1+j))
	}
	if g.aliased(c, c.sub) {
		return nil
	}
	if sc.supplier != "" && slices.Contains(guardedGitSubcommands, c.sub) {
		g.suppliedGitDeny(sc.supplier)
		return nil
	}
	if err := g.gitCall(c); err != nil || g.reason != "" {
		return err
	}
	// A hidden word can be any option, --force or --mirror among them (#5133).
	if c.sub == "push" && !sc.probe && call.hiddenFrom(i+1) {
		g.deny("guard cannot read a git push argument built by an expansion; run the command plainly")
	}
	return nil
}

// aliased denies a call whose subcommand an alias may rename: a config pair
// or variable that defines alias.*, or one whose key the guard cannot read
// when sub is not a git builtin, which git never lets an alias replace. An
// unknown sub ("") is not a builtin.
func (g *guard) aliased(c gitCall, sub string) bool {
	switch {
	case c.config.alias != "":
		g.deny("git %s defines an alias, which can rename the subcommand; run the command plainly", c.config.alias)
	case c.config.opaque != "" && !gitBuiltins[sub]:
		g.deny("guard cannot read the config key in %s, which could define an alias; run the command plainly", c.config.opaque)
	default:
		return false
	}
	return true
}

// isAliasKey reports a config key in the alias section (section names are
// case-insensitive).
func isAliasKey(key string) bool {
	return strings.HasPrefix(strings.ToLower(key), "alias.")
}

// aliasLands returns why the target of a persistent alias is refused, or "":
// the target runs through the main walk, as `prog target` or, for a shell alias
// (`!cmd`, gh alias set --shell), as a script, with every git push refused. An
// unparsable target is refused. It does not resolve other aliases or load
// config files.
func (g *guard) aliasLands(plain string, shell bool, target string) string {
	script := plain
	if shell {
		script = strings.TrimPrefix(target, "!")
	}
	saved := *g
	g.aliasTarget = true
	defer func() {
		reason := saved.reason
		*g = saved
		g.reason = reason
	}()
	g.reason = ""
	err := g.script(script, 1)
	switch {
	case g.reason != "":
		return g.reason
	case err != nil:
		return err.Error()
	}
	return ""
}

// includesConfig reports an include.* or includeIf.* key: the file it names
// can set any key, an alias among them.
func includesConfig(key string) bool {
	section, _, _ := strings.Cut(strings.ToLower(key), ".")
	return section == "include" || section == "includeif"
}

// gitBuiltins are the commands of `git --list-cmds=builtins`: git runs them
// before it looks for an alias of the same name.
var gitBuiltins = func() map[string]bool {
	m := map[string]bool{}
	for _, c := range strings.Fields(`add am annotate apply archive bisect blame branch bugreport bundle
		cat-file check-attr check-ignore check-mailmap check-ref-format checkout checkout-index cherry
		cherry-pick clean clone column commit commit-graph commit-tree config count-objects credential
		describe diagnose diff diff-files diff-index diff-tree difftool fast-export fast-import fetch
		fetch-pack fmt-merge-msg for-each-ref for-each-repo format-patch fsck gc grep hash-object help
		hook index-pack init interpret-trailers log ls-files ls-remote ls-tree mailinfo mailsplit
		maintenance merge merge-base merge-file merge-tree mktag mktree multi-pack-index mv name-rev
		notes pack-objects pack-refs patch-id prune pull push range-diff read-tree rebase reflog remote
		repack replace rerere reset restore rev-list rev-parse revert rm shortlog show show-branch
		show-ref sparse-checkout stash status stripspace switch symbolic-ref tag update-index update-ref
		var verify-commit verify-pack verify-tag version whatchanged worktree write-tree`) {
		m[c] = true
	}
	return m
}()

// expandedGitSubcommand judges the remaining words under each guarded operation
// without expanding or executing the unknown word. Keep the global options and
// directory already read: reset and push depend on that scope. The unknown
// word may instead be global options (`-C dir`, `--git-dir`, `-c alias.p=push`),
// so the remaining words are also read as a git call of their own, in a
// directory and with a config key the guard cannot read (#5133).
func (g *guard) expandedGitSubcommand(c gitCall, args []string, lost []bool, sc scope) error {
	c.args = args
	denied := false
	for _, sub := range guardedGitSubcommands {
		c.sub = sub
		if g.probe(func() error { return g.gitCall(c) }) {
			denied = true
			break
		}
	}
	if !denied && !sc.probe {
		o := sc
		o.chdir, o.dir = true, ""
		o.gitDir, o.workTree = c.gitDir, c.workTree
		o.config = c.config
		if o.config.opaque == "" {
			o.config.opaque = "an expanded word"
		}
		denied = g.probe(func() error { return g.git(guardCall{program: "git", args: args, lost: lost, scope: o}) })
	}
	if denied {
		g.deny("guard cannot read the git subcommand, built by an expansion, and the remaining arguments would be a guarded git call; run the command plainly")
	}
	return nil
}

func (g *guard) gitCall(c gitCall) error {
	if c.config.hooks != "" {
		g.deny("git %s overrides core.hooksPath and disables worker hooks", c.config.hooks)
		return nil
	}
	if c.config.loads != "" && runsHooks(c.sub) && c.sub != "push" {
		g.denyLoads(c)
		return nil
	}
	switch c.sub {
	case "push":
		if err := g.push(c); err != nil || g.reason != "" {
			return err
		}
		// After push, so its specific reasons win; a named refspec is judged
		// by its destination only, and the file can still set core.hooksPath
		// or a pushurl (#5729).
		if c.config.loads != "" {
			g.denyLoads(c)
		}
		return nil
	case "config":
		g.config(c)
	case "reset":
		return g.reset(c)
	case "branch":
		return g.branch(c)
	case "clean":
		g.clean(c)
	case "add":
		g.add(c)
	}
	return nil
}

// hookRunners are the builtin subcommands that run a client-side hook. A
// subcommand outside gitBuiltins is an external git-<name>, which may run one.
var hookRunners = map[string]bool{
	"commit": true, "merge": true, "rebase": true, "am": true, "checkout": true,
	"switch": true, "push": true, "pull": true, "cherry-pick": true, "revert": true,
	"clone": true, "worktree": true, "gc": true, "maintenance": true, "hook": true,
}

func runsHooks(sub string) bool { return hookRunners[sub] || !gitBuiltins[sub] }

// denyLoads refuses a call whose per-call config names a file or an include
// the guard cannot read. Reading it is out of scope: it can change between the
// guard and the call.
func (g *guard) denyLoads(c gitCall) {
	g.deny("git %s under per-call config %s: the file it names can set core.hooksPath or redirect the push; run the command plainly", c.sub, c.config.loads)
}

func (c *gitCall) chdir(d string) {
	if c.dirUnknown {
		return
	}
	c.dir = joinDir(c.dir, d)
	c.dirUnknown = c.dir == ""
}

// redirectsPush reports a config key that can move the target of a push with no
// refspec: push.*, what picks the remote or the upstream, a remote's push
// refspec or mirror mode, and an include that can set any of them.
func redirectsPush(key string) bool {
	k := strings.ToLower(key)
	section, rest, _ := strings.Cut(k, ".")
	name := rest[strings.LastIndex(rest, ".")+1:]
	switch section {
	case "push", "include", "includeif":
		return true
	case "remote":
		return name == "push" || name == "mirror" || name == "pushdefault"
	case "branch":
		return name == "remote" || name == "pushremote" || name == "merge"
	}
	return k == "" || strings.ContainsAny(k, "$`")
}

// mapsPush reports a config key that can map a push source to another
// destination: push.*, a remote's push refspec, an include that can set one,
// or a key the guard cannot read.
func mapsPush(key string) bool {
	k := strings.ToLower(key)
	section, rest, _ := strings.Cut(k, ".")
	switch section {
	case "push", "include", "includeif":
		return true
	case "remote":
		return rest[strings.LastIndex(rest, ".")+1:] == "push"
	}
	return k == "" || strings.ContainsAny(k, "$`")
}

// readDir is the directory to read git state from, with workTree ("" for
// none) applied on the call's own. An unknown one is a guard error: git would
// read "" as the hook process's directory, normally the worker's own worktree.
func (c gitCall) readDir(what, workTree string) (string, error) {
	dir := c.dir
	if workTree != "" {
		dir = joinDir(dir, workTree)
	}
	if dir == "" {
		return "", guardErr(what + " in a directory the guard cannot resolve")
	}
	return dir, nil
}

func (c *gitCall) set(flag, v string) {
	if flag == "--git-dir" {
		c.gitDir = v
	} else {
		c.workTree = v
	}
}

// Long options per git subcommand the guard judges. Git accepts any
// unambiguous prefix of one (`--mirr`), so flagsOf resolves prefixes against
// these lists (#4829). A name missing here stays exact-match only.
var (
	pushLongs = []string{"--all", "--branches", "--mirror", "--prune", "--delete", "--tags",
		"--follow-tags", "--force", "--force-with-lease", "--force-if-includes", "--dry-run",
		"--verbose", "--quiet", "--repo", "--porcelain", "--thin", "--receive-pack", "--exec",
		"--set-upstream", "--progress", "--signed", "--atomic", "--push-option",
		"--recurse-submodules", "--verify", "--ipv4", "--ipv6"}
	resetLongs  = []string{"--hard", "--soft", "--mixed", "--merge", "--keep", "--quiet", "--patch", "--recurse-submodules", "--pathspec-from-file", "--pathspec-file-nul", "--refresh"}
	branchLongs = []string{"--delete", "--force", "--move", "--copy", "--list", "--all", "--remotes", "--verbose", "--quiet", "--create-reflog", "--set-upstream-to", "--unset-upstream", "--track", "--edit-description", "--merged", "--no-merged", "--contains", "--no-contains", "--show-current", "--sort", "--format", "--points-at", "--ignore-case", "--column", "--abbrev", "--color", "--omit-empty"}
	cleanLongs  = []string{"--force", "--dry-run", "--quiet", "--exclude"}
	addLongs    = []string{"--all", "--force", "--dry-run", "--verbose", "--interactive", "--patch", "--edit", "--update", "--renormalize", "--intent-to-add", "--refresh", "--ignore-errors", "--ignore-missing", "--ignore-removal", "--sparse", "--chmod", "--pathspec-from-file", "--pathspec-file-nul", "--no-warn-embedded-repo"}
)

// expandLong returns every option of known that name (no `=value`) can mean:
// the name itself on an exact match, else each option it prefixes. A name
// matching none comes back as itself. An ambiguous prefix means all of its
// options, the strict reading, though git would refuse it.
func expandLong(name string, known []string) []string {
	if slices.Contains(known, name) {
		return []string{name}
	}
	// An exact `--no-<option>` negates that option only, as in git.
	if rest, ok := strings.CutPrefix(name, "--no-"); ok && slices.Contains(known, "--"+rest) {
		return []string{name}
	}
	var out []string
	for _, k := range known {
		if len(name) > 2 && strings.HasPrefix(k, name) {
			out = append(out, k)
		}
	}
	if out == nil {
		// `--no-<prefix>` negates an option; record it as `--no-<option>`.
		if rest, ok := strings.CutPrefix(name, "--no-"); ok && rest != "" {
			for _, k := range known {
				if strings.HasPrefix(k, "--"+rest) {
					out = append(out, "--no-"+k[2:])
				}
			}
		}
	}
	if out == nil {
		return []string{name}
	}
	return out
}

// negated is the opposite long option: `--no-x` for `--x` and back.
func negated(name string) string {
	if rest, ok := strings.CutPrefix(name, "--no-"); ok {
		return "--" + rest
	}
	return "--no-" + name[2:]
}

// flagsOf returns the letters of every short option cluster (`-fd` is f, d),
// and the long options, among args before a `--`. A long option is recorded
// under every name of known its prefix can mean. Git takes the last of an
// option and its `--no-` form, so recording one clears the other (#4874).
func flagsOf(args, known []string) (short map[rune]bool, long map[string]bool, positional []string) {
	short, long = map[rune]bool{}, map[string]bool{}
	rest := false
	for _, a := range args {
		switch {
		case rest:
			positional = append(positional, a)
		case a == "--":
			rest = true
		case strings.HasPrefix(a, "--"):
			for _, n := range expandLong(strings.SplitN(a, "=", 2)[0], known) {
				long[n] = true
				delete(long, negated(n))
			}
		case strings.HasPrefix(a, "-") && len(a) > 1:
			for _, r := range a[1:] {
				short[r] = true
			}
		default:
			positional = append(positional, a)
		}
	}
	return short, long, positional
}

func (g *guard) add(c gitCall) {
	short, long, pos := flagsOf(c.args, addLongs)
	if short['A'] || long["--all"] || long["--no-ignore-removal"] {
		g.deny("git add -A/--all stages every file: stage explicit paths")
		return
	}
	for _, p := range pos {
		if p == "." || p == "./" || p == ":/" {
			g.deny("git add . stages every file: stage explicit paths")
			return
		}
	}
}

func (g *guard) clean(c gitCall) {
	short, long, _ := flagsOf(c.args, cleanLongs)
	// Order is not tracked: any `--no-dry-run` counts, the strict reading.
	if (short['n'] || long["--dry-run"]) && !long["--no-dry-run"] {
		return
	}
	if short['f'] || long["--force"] {
		g.deny("git clean -f deletes untracked files: not for workers")
	}
}

func (g *guard) branch(c gitCall) error {
	short, long, pos := flagsOf(c.args, branchLongs)
	force := short['f'] || long["--force"]
	del := short['d'] || long["--delete"]
	move := short['m'] || short['M'] || long["--move"]
	// -C (or -c with -f) force-copies over the destination, the same seat as -M (#3580).
	if short['C'] || ((short['c'] || long["--copy"]) && force) {
		move = true
	}
	switch {
	case short['D']:
		g.deny("git branch -D force-deletes a branch: use -d on a merged branch")
	case del && force:
		g.deny("git branch -d -f force-deletes a branch: use -d on a merged branch")
	case (force || move) && !del && len(pos) > 0:
		// -f rewrites the first branch; -m/-M renames the current branch or
		// the first of two, and -M overwrites the second. Each name touched
		// must be the worker's own and not a base (#3531).
		cur, own, err := g.branches(c, "git branch "+branchFlag(short, long))
		if err != nil {
			return err
		}
		touched := pos[:1]
		if move {
			touched = pos
			if len(pos) == 1 {
				touched = []string{cur, pos[0]}
			}
		}
		for _, name := range touched {
			if g.isBase(name) || name != own {
				g.deny("git branch %s rewrites %s: a worker may only rewrite its own branch (%s)", branchFlag(short, long), name, own)
				return nil
			}
		}
	}
	return nil
}

func branchFlag(short map[rune]bool, long map[string]bool) string {
	switch {
	case short['C']:
		return "-C"
	case short['c'] || long["--copy"]:
		return "-c"
	case short['M']:
		return "-M"
	case short['m'] || long["--move"]:
		return "-m"
	}
	return "-f"
}

func (g *guard) reset(c gitCall) error {
	_, long, _ := flagsOf(c.args, resetLongs)
	if !long["--hard"] {
		return nil
	}
	worktree := g.worktree()
	if worktree == "" {
		return guardErr("could not find this slot's worktree for git reset --hard")
	}
	if c.workTree == "" && c.gitDir != "" {
		return guardErr("git --git-dir with reset --hard")
	}
	dir, err := c.readDir("git reset --hard", c.workTree)
	if err != nil {
		return err
	}
	top, err := g.env.Toplevel(dir)
	if err != nil {
		return guardErr("could not resolve the repo for git reset --hard: " + err.Error())
	}
	if !fsio.SameDir(top, worktree) {
		g.deny("git reset --hard outside this worktree (%s): it would discard work elsewhere", worktree)
	}
	return nil
}

func (g *guard) push(c gitCall) error {
	if g.aliasTarget {
		g.deny("a git alias target runs git push; run the push plainly")
		return nil
	}
	args, repo, hasRepo := pushArgs(c.args)
	short, long, pos := flagsOf(args, pushLongs)
	if long["--no-verify"] {
		g.deny("git push --no-verify disables the worker pre-push hook")
		return nil
	}
	if long["--mirror"] {
		g.deny("git push --mirror overwrites every remote ref")
		return nil
	}
	if short['d'] || long["--delete"] {
		g.deny("git push --delete removes a remote ref: not for workers")
		return nil
	}
	if long["--prune"] {
		g.deny("git push --prune deletes every remote branch absent locally: not for workers")
		return nil
	}
	force := short['f'] || long["--force"] || long["--force-with-lease"] || long["--force-if-includes"]
	remote, named := repo, hasRepo
	if len(pos) > 0 {
		remote, pos, named = pos[0], pos[1:], true
	}
	if len(pos) == 0 {
		every := long["--all"] || long["--branches"]
		switch {
		case force && every:
			g.deny("git push --force --all rewrites every branch")
		case force:
			return g.refspecless(c, remote, named, true)
		case every:
			g.deny("git push --all updates every branch, a base branch included: push your own branch by name")
		case !long["--tags"]: // --tags alone does not push the branch
			return g.refspecless(c, remote, named, false)
		}
		return nil
	}
	forced, readsHead := force, false
	for _, spec := range pos {
		// A substitution (`...` or $(...)) leaves an empty word behind.
		if spec == "" || strings.ContainsAny(spec, "$`~{*?[") {
			return guardErr("git push refspec " + spec + " is not a literal")
		}
		if strings.HasPrefix(spec, ":") {
			g.deny("git push %s deletes a remote ref: not for workers", spec)
			return nil
		}
		forced = forced || strings.HasPrefix(spec, "+")
		readsHead = readsHead || pushesHead(spec)
	}
	var lits []pushDest
	for _, spec := range pos {
		lits = append(lits, pushDest{
			ref:    pushDst(spec),
			head:   pushesHead(spec),
			forced: force || strings.HasPrefix(spec, "+"),
			onBase: func(dst string) string {
				return fmt.Sprintf("git push to %s: workers never land code on the base branch; open a PR", dst)
			},
			onForce: func(dst, own string) string {
				return fmt.Sprintf("force-push to %s: a worker may force only its own branch (%s)", dst, own)
			},
		})
	}
	if err := g.judgePush(c, lits); err != nil || g.reason != "" {
		return err
	}
	for _, spec := range pos {
		if !strings.Contains(spec, ":") && !pushesHead(spec) {
			mapped, err := g.mappedPush(c, remote, named, spec, force)
			if err == nil && g.reason == "" {
				err = g.judgePush(c, mapped)
			}
			if err != nil || g.reason != "" {
				return err
			}
		}
	}
	return nil
}

// pushDest is one branch a push may update, as a reader found it, with the
// wording of each refusal so the deny reasons stay those of the route.
type pushDest struct {
	ref    string // branch name; "" when unknown, which no own branch matches
	head   bool   // the push names HEAD: ref is the current branch
	forced bool
	src    string // when set, the branch being sent, which a forced push also needs to be the own branch
	// onBase words the refusal of a push to the base branch dst; onForce
	// words that of a forced push to dst that is not the own branch.
	onBase  func(dst string) string
	onForce func(dst, own string) string
	// baseFirst puts the base refusal before the force refusal when both apply.
	baseFirst bool
}

// judgePush is the one place the push rules live: no push to a base branch, and
// a forced push only to the worker's own branch. The readers above find the
// destinations; this decides. A plain push to a base-branch name needs no
// branch lookup, so those are refused before any lookup is made.
func (g *guard) judgePush(c gitCall, dests []pushDest) error {
	forced, readsHead := false, false
	for _, d := range dests {
		if !d.forced && !d.head && g.isBase(d.ref) {
			g.deny("%s", d.onBase(d.ref))
			return nil
		}
		forced, readsHead = forced || d.forced, readsHead || d.head
	}
	if !forced && !readsHead {
		return nil
	}
	what := "a push of HEAD"
	if forced {
		what = "a forced push"
	}
	cur, own, err := g.branches(c, what)
	if err != nil {
		return err
	}
	for _, d := range dests {
		if d.head {
			d.ref = cur
		}
		base := g.isBase(d.ref)
		notOwn := d.ref != own || (d.src != "" && d.src != own)
		switch {
		case base && d.baseFirst:
			g.deny("%s", d.onBase(d.ref))
		case d.forced && (base || notOwn):
			g.deny("%s", d.onForce(d.ref, own))
		case base:
			g.deny("%s", d.onBase(d.ref))
		}
		if g.reason != "" {
			return nil
		}
	}
	return nil
}

// pushDst is the destination branch name of one push refspec.
func pushDst(spec string) string {
	spec = strings.TrimPrefix(spec, "+")
	src, dst, hasDst := strings.Cut(spec, ":")
	if !hasDst {
		dst = src
	}
	return branchName(dst)
}

// branchName is the branch a refspec side names. Git resolves `heads/main` to
// refs/heads/main, so the bare, heads/ and refs/heads/ spellings all name main.
func branchName(ref string) string {
	if rest, ok := strings.CutPrefix(ref, "refs/heads/"); ok {
		return rest
	}
	return strings.TrimPrefix(ref, "heads/")
}

// pushesHead reports a refspec whose destination is the current branch: HEAD
// itself, or a bare `HEAD` source with no destination.
func pushesHead(spec string) bool {
	spec = strings.TrimPrefix(spec, "+")
	src, dst, hasDst := strings.Cut(spec, ":")
	return dst == "HEAD" || dst == "@" || ((src == "HEAD" || src == "@") && !hasDst)
}

// isBase reports a branch workers must never push to: main, master, or one of
// the bases the caller passed in GuardEnv.Bases.
func (g *guard) isBase(name string) bool {
	return name == "main" || name == "master" || (name != "" && slices.Contains(g.bases(), name))
}

// worktree and base read the lazy GuardEnv getters; nil reads as unknown.
func (g *guard) worktree() string {
	if g.env.Worktree == nil {
		return ""
	}
	return g.env.Worktree()
}

func (g *guard) bases() []string {
	if g.env.Bases == nil {
		return nil
	}
	return g.env.Bases()
}

// branches returns the branch checked out where c runs and the worker's own branch,
// the one checked out in its worktree. They differ when -C or a cd points at
// another worktree, so a force from there must not pass as the worker's own.
// An unknown directory is a guard error naming what, and so is another git dir
// or work tree: the branch is read from the call's directory (#4827).
func (g *guard) branches(c gitCall, what string) (cur, own string, err error) {
	if c.gitDir != "" || c.workTree != "" {
		return "", "", guardErr("git --git-dir or --work-tree with " + what)
	}
	cur, err = g.current(c, what)
	if err != nil {
		return "", "", err
	}
	own = cur
	if wt := g.worktree(); wt != "" {
		own, err = g.env.Branch(wt)
		if err != nil || own == "" {
			return "", "", guardErr("could not read the worker's own branch for " + what)
		}
	}
	return cur, own, nil
}

// current is the branch checked out where c runs.
func (g *guard) current(c gitCall, what string) (string, error) {
	dir, err := c.readDir(what, "")
	if err != nil {
		return "", err
	}
	cur, err := g.env.Branch(dir)
	if err != nil || cur == "" {
		return "", guardErr("could not read the current branch for " + what)
	}
	return cur, nil
}

// upstream is the upstream of the branch checked out where c runs, as
// remote/branch, and the branch name alone; both "" when there is none.
func (g *guard) upstream(c gitCall, what string) (up, name string, err error) {
	up, name, err = g.env.Upstream(c.dir)
	if err != nil {
		return "", "", guardErr("could not read the upstream for " + what)
	}
	return up, name, nil
}

// refspecless judges a push that names no refspec: git picks the target from
// the branch and its config, so no per-call pair may redirect it, and both the
// upstream and the configured target are judged (#4826). named says the line
// spells out the remote.
func (g *guard) refspecless(c gitCall, remote string, named, force bool) error {
	if c.config.push != "" {
		g.deny("git push with no refspec under per-call config %s: it can redirect the push; name your own branch", c.config.push)
		return nil
	}
	check := g.barePush
	if force {
		check = g.forceUpstream
	}
	dests, err := check(c)
	if err == nil && g.reason == "" {
		err = g.judgePush(c, dests)
	}
	if err != nil || g.reason != "" {
		return err
	}
	if named && (remote == "" || strings.ContainsAny(remote, "$`")) {
		remote = "" // not a literal: every remote counts
	}
	dests, err = g.configuredPush(c, remote, named, force)
	if err != nil || g.reason != "" {
		return err
	}
	return g.judgePush(c, dests)
}

// configuredPush reads what remote.<name>.push, or else push.default, sends a
// refspec-less push to, and returns those destinations for judgePush. remote is the one the line names, "" to resolve it.
func (g *guard) configuredPush(c gitCall, remote string, named, force bool) ([]pushDest, error) {
	const what = "a push with no refspec"
	cur, err := g.current(c, what)
	if err != nil {
		return nil, err
	}
	cfg, err := g.env.Config(c.dir)
	if err != nil {
		return nil, guardErr("could not read the push config for " + what)
	}
	last := func(key string) string {
		if v := cfg[key]; len(v) > 0 {
			return v[len(v)-1]
		}
		return ""
	}
	remotes := pushRemotes(cfg, cur, remote, named)
	var specs []struct{ key, ref string }
	for _, r := range remotes {
		// A key with no value is true to git and arrives as "", so only an
		// explicit false spelling turns mirror mode off.
		if key := "remote." + r + ".mirror"; len(cfg[key]) > 0 {
			switch strings.ToLower(last(key)) {
			case "false", "no", "off", "0":
			default:
				g.deny("%s makes this push update every ref, a base branch included: push your own branch by name", key)
				return nil, nil
			}
		}
		key := "remote." + r + ".push"
		for _, ref := range cfg[key] {
			specs = append(specs, struct{ key, ref string }{key, ref})
		}
	}
	if len(specs) == 0 {
		mode := last("push.default")
		switch mode {
		case "matching":
			g.deny("push.default=matching pushes every matching branch, a base branch included: push your own branch by name")
		case "upstream", "tracking", "simple", "":
			// Git can push to branch.<cur>.merge even when a missing or
			// narrow fetch mapping leaves both upstream atoms empty.
			if mode == "" {
				mode = "simple (default)"
			}
			key := "branch." + cur + ".merge"
			var dests []pushDest
			for _, ref := range cfg[key] {
				dests = append(dests, pushDest{
					ref: strings.TrimPrefix(ref, "refs/heads/"),
					onBase: func(string) string {
						return fmt.Sprintf("push.default=%s uses %s=%s, a base branch: workers never land code there; name your own branch", mode, key, ref)
					},
				})
			}
			return dests, nil
		}
		return nil, nil
	}
	var dests []pushDest
	for _, entry := range specs {
		spec := entry.ref
		setting := entry.key + "=" + spec
		bare := strings.TrimPrefix(spec, "+")
		switch {
		case strings.HasPrefix(bare, "^"): // excludes refs, pushes none
			continue
		case bare == ":":
			g.deny("%s pushes every matching branch, a base branch included: push your own branch by name", setting)
			return nil, nil
		case strings.HasPrefix(bare, ":"):
			g.deny("%s deletes a remote ref: not for workers", setting)
			return nil, nil
		case strings.Contains(bare, "*"):
			return nil, guardErr("cannot read the target of " + setting)
		}
		dst := pushDst(spec)
		if pushesHead(spec) {
			dst = cur
		}
		dests = append(dests, pushDest{
			ref:       dst,
			forced:    force || strings.HasPrefix(spec, "+"),
			baseFirst: true,
			onBase: func(dst string) string {
				return fmt.Sprintf("%s targets %s, a base branch: workers never land code there; name your own branch", setting, dst)
			},
			onForce: func(dst, own string) string {
				return fmt.Sprintf("%s force-pushes %s: a worker may force only its own branch (%s)", setting, dst, own)
			},
		})
	}
	return dests, nil
}

// pushRemotes lists the remotes a push may go to. remote is the one the line
// names, "" when it names none or not a literal: the branch's push remote then
// decides, and when none is set git may pick any remote the guard cannot name.
func pushRemotes(cfg map[string][]string, cur, remote string, named bool) []string {
	last := func(key string) string {
		if v := cfg[key]; len(v) > 0 {
			return v[len(v)-1]
		}
		return ""
	}
	if remote == "" && !named {
		for _, key := range []string{"branch." + cur + ".pushremote", "remote.pushdefault", "branch." + cur + ".remote"} {
			if remote = last(key); remote != "" {
				break
			}
		}
	}
	if remote != "" {
		return []string{remote}
	}
	var remotes []string
	for key := range cfg {
		if rest, ok := strings.CutPrefix(key, "remote."); ok && strings.Contains(rest, ".") {
			remotes = append(remotes, rest[:strings.LastIndex(rest, ".")])
		}
	}
	slices.Sort(remotes)
	return slices.Compact(remotes)
}

// mappedPush reads the destination of a refspec that names none: git then looks the
// source up in remote.<name>.push and pushes to the destination found there.
// A per-call config pair may add such a mapping the guard cannot read.
func (g *guard) mappedPush(c gitCall, remote string, named bool, spec string, force bool) ([]pushDest, error) {
	if c.config.maps != "" {
		g.deny("git push %s under per-call config %s: it can redirect the push; name the destination", spec, c.config.maps)
		return nil, nil
	}
	if c.dir == "" {
		return nil, nil // no repository to read: judged by name only, as before
	}
	cfg, err := g.env.Config(c.dir)
	if err != nil {
		return nil, guardErr("could not read the push config for a push of " + spec)
	}
	src := branchName(strings.TrimPrefix(spec, "+"))
	if named && (remote == "" || strings.ContainsAny(remote, "$`")) {
		remote = ""
	}
	cur := ""
	if remote == "" && !named {
		if cur, err = g.current(c, "a push of "+spec); err != nil {
			return nil, err
		}
	}
	var dests []pushDest
	for _, r := range pushRemotes(cfg, cur, remote, named) {
		key := "remote." + r + ".push"
		for _, ref := range cfg[key] {
			from, to, ok := strings.Cut(strings.TrimPrefix(ref, "+"), ":")
			if !ok || strings.HasPrefix(from, "^") {
				continue
			}
			from, to = branchName(from), branchName(to)
			if star := strings.Index(from, "*"); star >= 0 {
				pre, post := from[:star], from[star+1:]
				if !strings.HasPrefix(src, pre) || !strings.HasSuffix(src, post) || len(src) < len(pre)+len(post) {
					continue
				}
				to = strings.Replace(to, "*", src[len(pre):len(src)-len(post)], 1)
			} else if from != src {
				continue
			}
			dests = append(dests, pushDest{
				ref:    to,
				forced: force || strings.HasPrefix(spec, "+"),
				onBase: func(to string) string {
					return fmt.Sprintf("%s=%s sends git push %s to %s, a base branch: workers never land code there; name the destination", key, ref, spec, to)
				},
				onForce: func(to, own string) string {
					return fmt.Sprintf("%s=%s sends git push %s to %s: a worker may force only its own branch (%s)", key, ref, spec, to, own)
				},
				baseFirst: true,
			})
		}
	}
	return dests, nil
}

// barePush returns the destinations of a push with no refspec and no force:
// the current branch and its upstream.
func (g *guard) barePush(c gitCall) ([]pushDest, error) {
	const what = "a push with no refspec"
	// The branch is read from the call's directory, not from another git dir.
	if c.gitDir != "" {
		return nil, guardErr("git --git-dir with " + what)
	}
	cur, err := g.current(c, what)
	if err != nil {
		return nil, err
	}
	up, name, err := g.upstream(c, what)
	if err != nil {
		return nil, err
	}
	return []pushDest{
		{ref: cur, onBase: func(cur string) string {
			return fmt.Sprintf("git push from %s: workers never land code on the base branch; open a PR", cur)
		}},
		{ref: name, onBase: func(string) string {
			return fmt.Sprintf("git push to upstream %s: workers never land code on the base branch; name your own branch (git push -u origin %s)", up, cur)
		}},
	}, nil
}

// forceUpstream returns the destination of `git push --force[-with-lease]` with
// no refspec: the current branch goes to its upstream.
func (g *guard) forceUpstream(c gitCall) ([]pushDest, error) {
	cur, _, err := g.branches(c, "a forced push")
	if err != nil {
		return nil, err
	}
	up, name, err := g.upstream(c, "a forced push")
	if err != nil || up == "" {
		return nil, err
	}
	return []pushDest{{
		ref:    name,
		src:    cur,
		forced: true,
		onForce: func(_, own string) string {
			return fmt.Sprintf("force-push to upstream %s: a worker may force only its own branch (%s)", up, own)
		},
	}}, nil
}

// pushArgs drops the values of push options that take one, so they are not read
// as the remote or a refspec. repo is the value of --repo, the remote of a push
// that names none, and hasRepo whether the flag is there at all.
func pushArgs(args []string) (out []string, repo string, hasRepo bool) {
	takesValue := []string{"--push-option", "--receive-pack", "--exec", "--recurse-submodules"}
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			return append(out, args[i:]...), repo, hasRepo
		}
		name, v, hasV := strings.Cut(a, "=")
		var opts []string // the long options a can mean; -o is --push-option
		if strings.HasPrefix(a, "--") {
			opts = expandLong(name, pushLongs)
		} else if a == "-o" {
			opts = []string{"--push-option"}
		}
		switch {
		case slices.Equal(opts, []string{"--repo"}) && hasV:
			repo, hasRepo = v, true
			out = append(out, a)
		case slices.Equal(opts, []string{"--repo"}):
			if i+1 < len(args) {
				repo, hasRepo = args[i+1], true
			}
			i++
		// An ambiguous prefix consumes a word when any option it means does.
		case !hasV && slices.ContainsFunc(opts, func(o string) bool { return slices.Contains(takesValue, o) }):
			i++
		default:
			out = append(out, a)
		}
	}
	return out, repo, hasRepo
}

// configKeyHidden refuses a git config write whose key the guard cannot read: a
// hidden or `{}` key word followed by a value, or a supplier (xargs, find -exec)
// with no literal key, could name alias.* or core.hooksPath. A lone hidden key
// reads its value and stays allowed (#5749).
func (g *guard) configKeyHidden(c gitCall, words []int) bool {
	if len(words) > 0 && c.args[words[0]] == "set" {
		words = words[1:]
	}
	if len(words) == 0 {
		if c.supplier != "" {
			g.deny("git config takes its key from %s, which the guard cannot read; write it out", c.supplier)
			return true
		}
		return false
	}
	k := words[0]
	key := c.args[k]
	unread := key == "" || (k < len(c.hid) && c.hid[k]) || hidden(key, false) ||
		(c.supplier != "" && strings.Contains(key, "{}"))
	if unread && len(words) > 1 {
		g.deny("git config has a key the guard cannot read, which could name an alias; write it out")
		return true
	}
	return false
}

// configValueFlags are the git config options whose next word is their value,
// so that word is never the action.
var configValueFlags = map[string]bool{"-f": true, "--file": true, "--blob": true, "--type": true, "-t": true, "--default": true, "--comment": true, "--value": true}

// config judges `git config`: core.hooksPath, include and alias writes. The
// get, list and unset words are the action only in the first word position, so
// `git config alias.p push unset` is a write of the alias (#5749).
func (g *guard) config(c gitCall) {
	read, remove, rename, action := false, false, false, ""
	var words []int // indexes of the positional words
	for i := 0; i < len(c.args); i++ {
		a := c.args[i]
		switch {
		case a == "--get" || a == "--get-all" || a == "--get-regexp" || a == "--get-urlmatch" || a == "--list" || a == "-l":
			read = true
		case a == "--unset" || a == "--unset-all":
			remove = true
		case a == "--rename-section":
			rename = true
		case configValueFlags[a]:
			i++
		case !strings.HasPrefix(a, "-"):
			words = append(words, i)
			if action == "" {
				action = a
			}
		}
	}
	switch action {
	case "get", "list":
		read = true
	case "unset":
		remove = true
	}
	if read {
		return
	}
	if rename && len(words) > 1 && includesConfig(c.args[words[1]]) {
		g.deny("git config --rename-section %s %s creates an include that can disable worker hooks or redirect a push", c.args[words[0]], c.args[words[1]])
		return
	}
	if !remove && g.configKeyHidden(c, words) {
		return
	}
	keys := words
	if action == "set" || action == "unset" {
		keys = keys[1:]
	}
	if len(keys) > 0 && includesConfig(c.args[keys[0]]) && (remove || len(keys) > 1 || c.supplier != "") {
		g.deny("git config %s includes a file that can disable worker hooks or redirect a push", c.args[keys[0]])
		return
	}
	for i, a := range c.args {
		if strings.EqualFold(a, "core.hooksPath") || strings.HasPrefix(strings.ToLower(a), "core.hookspath=") {
			g.deny("git config core.hooksPath disables worker hooks")
			return
		}
		if remove || !isAliasKey(a) {
			continue
		}
		switch {
		case i+1 >= len(c.args):
			// A bare key reads its value, unless a wrapper supplies the value.
			if c.supplier != "" {
				g.deny("git config %s takes its value from %s, which the guard cannot read; write it out", a, c.supplier)
				return
			}
		case c.args[i+1] == "" || (i+1 < len(c.hid) && c.hid[i+1]):
			g.deny("git config %s has a value the guard cannot read; write it out", a)
			return
		case c.args[i+1] == "-":
			g.deny("git config %s reads its value from stdin, which the guard cannot read; write it out", a)
			return
		default:
			if why := g.aliasLands("git "+c.args[i+1], strings.HasPrefix(c.args[i+1], "!"), c.args[i+1]); why != "" {
				g.deny("git config %s target is refused: %s", a, why)
				return
			}
		}
	}
}
