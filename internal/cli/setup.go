package cli

import (
	"bufio"
	"flag"
	"fmt"
	"io"
	"strconv"
	"strings"

	"github.com/l4ci/rota/internal/blockedby"
	"github.com/l4ci/rota/internal/cfgdir"
	"github.com/l4ci/rota/internal/config"
	"github.com/l4ci/rota/internal/doctor"
	"github.com/l4ci/rota/internal/exitmap"
	"github.com/l4ci/rota/internal/fsio"
	"github.com/l4ci/rota/internal/jsonx"
	"github.com/l4ci/rota/internal/rotatree"
	"github.com/l4ci/rota/internal/roundcfg"
)

// `rota setup` is rota init with the main config choices asked up front. It is
// the one verb that reads a terminal (the maintainer's call on #25): bare
// `rota` in a directory without .rota/ is meant to land here. The questions
// come from config.Prompts, so choices, help and defaults follow the schema.
// Without a terminal it never blocks: --list prints the questions, --yes takes
// the defaults, --set key=value answers one.

func setupCommand() *Command {
	return &Command{Name: "setup", Fence: fenceInVerb, Summary: "init this directory, asking for the main config choices", Verb: setupVerb}
}

type setAnswers struct{ pairs [][2]string }

func (s *setAnswers) String() string { return "" }
func (s *setAnswers) Set(v string) error {
	k, val, ok := strings.Cut(v, "=")
	if !ok || k == "" {
		return fmt.Errorf("want key=value")
	}
	s.pairs = append(s.pairs, [2]string{k, val})
	return nil
}

func setupVerb(fs *flag.FlagSet) RunFunc {
	var sets setAnswers
	yes := fs.Bool("yes", false, "take the default for every question not given with --set; never prompt")
	list := fs.Bool("list", false, "print the questions and how to answer them; write nothing")
	saveGlobal := fs.Bool("save-global", false, "save the answers as the global defaults without asking (only those that differ from the global config)")
	force := fs.Bool("force", false, "set up even in your home directory")
	fs.Var(&sets, "set", "answer a question: `key=value` (repeatable)")
	return func(c *Ctx, args []string) (Result, error) {
		if err := noArgs(args); err != nil {
			return Result{}, err
		}
		if *list {
			dir, err := initDir(c)
			if err != nil {
				return Result{}, err
			}
			defs, sigs := setupSuggestions(c, dir, setupProject(c, dir), nil)
			return setupList(defs, sigs), nil
		}
		if err := refuseHomeInit(c, "setup", *force); err != nil {
			return Result{}, err
		}
		dir, err := initDir(c)
		if err != nil {
			return Result{}, err
		}
		given := map[string]string{}
		for _, kv := range sets.pairs {
			p := config.PromptFor(kv[0])
			if p == nil {
				return Result{}, Usage("--set %s: not a setup question", kv[0]).WithHint("run: rota setup --list")
			}
			val := setupValue(*p, kv[1])
			if !p.Valid(val) {
				if p.Free {
					return Result{}, Usage("--set %s: %q is not a valid value", kv[0], kv[1]).WithHint("run: rota config show --schema " + kv[0])
				}
				return Result{}, Usage("--set %s: %q is not one of %s", kv[0], kv[1], choiceValues(*p)).WithHint("run: rota setup --list")
			}
			given[kv[0]] = val
		}
		interactive := !*yes && !c.JSON && c.deps().IsTerminal(c.Stdin)
		proj := setupProject(c, dir)
		// The main path inits dir, so an enclosing support project refuses it
		// as it refuses `rota init`, before anything is written.
		mainStop := func() (Result, error) {
			if rotatree.Exists(proj) {
				if res, err := supportRefusal(c, proj, c.Path); err != nil {
					return res, err
				}
			}
			if rotatree.Exists(dir) {
				return Result{}, initializedStop(dir)
			}
			return Result{}, nil
		}
		defs, sigs := setupSuggestions(c, dir, proj, given)
		// The role picks the path. Off a terminal it is known now, so an
		// initialized main project is refused before anything else.
		role, roleKnown := given[config.RoundRoleKey], true
		if role == "" {
			role, roleKnown = defs[config.RoundRoleKey], !interactive
		}
		if roleKnown && role != roundcfg.RoleSupport {
			if res, err := mainStop(); err != nil {
				return res, err
			}
		}
		if !interactive && !*yes && len(given) == 0 {
			return Result{}, Usage("setup needs answers and there is no terminal").
				WithHint("run: rota setup --list to see the questions, rota setup --yes for the defaults")
		}
		in := bufio.NewReader(c.Stdin)
		if interactive {
			fmt.Fprintln(c.Stderr, "rota setup: Enter takes the default [in brackets]; Ctrl-C aborts before anything is written.")
		}
		if !roleKnown {
			if role, err = setupAnswer(c, in, *config.PromptFor(config.RoundRoleKey), given, interactive, defs, sigs); err != nil {
				return Result{}, err
			}
		}
		if role == roundcfg.RoleSupport {
			return setupSupport(c, proj, in, given, interactive, defs, sigs)
		}
		if res, err := mainStop(); err != nil {
			return res, err
		}
		answers, err := resolveAnswers(c, in, given, interactive, defs, sigs, role)
		if err != nil {
			return Result{}, err
		}
		res, err := runInit(c, false, false)
		if err != nil {
			return res, err
		}
		root, _ := res.Data.(*jsonx.Object)
		out := jsonx.NewObject()
		lines := []string{res.Text}
		globalVals, globalOK := loadGlobalValues(c.deps().projectsEnv())
		for _, p := range config.Prompts {
			v, ok := answers[p.Key]
			// Main is round.role's default, and the tracked config may not hold the key.
			if !ok || (p.Optional && v == "") || p.Key == config.RoundRoleKey {
				continue
			}
			if g, has := globalVals[p.Key]; has && sameAnswer(g, v) {
				// The project inherits the global value; copying it would pin it.
				out.Set(p.Key, config.Coerce(v))
				continue
			}
			// A machine or taste answer at the value the project inherits pins
			// nothing; one that differs goes where its scope says (#1786). A
			// taste key reaches the tracked config only as a deliberate pin: a
			// --set value, or a typed answer other than the suggestion. A signal
			// or default taken by --yes or Enter stays a suggestion.
			scope := config.ScopeOf(p.Key)
			_, set := given[p.Key]
			deliberate := set || (interactive && v != defs[p.Key])
			_, has := globalVals[p.Key]
			if (!has && scope != config.ScopeProject && v == p.DefaultChoice()) || (scope == config.ScopeTaste && !deliberate) {
				out.Set(p.Key, config.Coerce(v))
				continue
			}
			layer, where := config.LayerFor(p.Key, false, false), ""
			if layer == config.LayerLocal {
				where = " (config.local.json, this machine only)"
			}
			_, err := config.SetIn(dir, p.Key, v, layer)
			c.configWritten()
			if err != nil {
				return Result{}, err
			}
			out.Set(p.Key, config.Coerce(v))
			lines = append(lines, fmt.Sprintf("set %s = %s%s", p.Key, v, where))
		}
		root.Set("answers", out)
		// A broken global file was already warned about; offering to save into it would fail.
		// test.slots is no question: an unset global value is offered beside the
		// answers at the roster size, as `rota init` seeds it (#4241).
		slotsDir, slots := "", 0
		if globalOK {
			slotsDir, slots = pendingTestSlots(c, dir)
		}
		if cands := globalCandidates(answers, globalVals); globalOK && (len(cands) > 0 || slots > 0) {
			save := *saveGlobal
			if !save && interactive {
				save = askSaveGlobal(in, c.Stderr, cands, answers, len(globalVals) == 0, slots)
			}
			if save {
				saved := []string{}
				if len(cands) > 0 {
					var err error
					if saved, err = saveGlobalAnswers(c.deps().projectsEnv(), cands, answers); err != nil {
						return Result{}, err
					}
				}
				if slots > 0 {
					if _, err := config.SetGlobal(slotsDir, testSlotsKey, strconv.Itoa(slots)); err != nil {
						return Result{}, configFail(err, exitmap.ConfigInternal)
					}
					saved = append(saved, testSlotsKey)
				}
				root.Set("savedGlobal", jsonx.Strings(saved))
				lines = append(lines, fmt.Sprintf("saved %d answers as global defaults", len(saved)))
			}
		}
		return Result{Data: root, Text: strings.Join(lines, "\n")}, nil
	}
}

// resolveAnswers settles every question setup for role asks, role itself
// already settled: the --set value, else the typed answer when interactive,
// else the default. A question whose condition does not hold, or that role
// does not ask, is skipped, and --set naming it is a usage error.
func resolveAnswers(c *Ctx, in *bufio.Reader, given map[string]string, interactive bool, defs map[string]string, sigs map[string]setupSignal, role string) (map[string]string, error) {
	answers := map[string]string{config.RoundRoleKey: role}
	for _, p := range config.Prompts {
		if p.Key == config.RoundRoleKey {
			continue
		}
		_, ok := given[p.Key]
		if !p.ForRole(role) {
			if ok {
				return nil, Usage("--set %s is not asked on a %s machine", p.Key, role).WithHint("run: rota setup --list")
			}
			continue
		}
		if p.IfKey != "" && answers[p.IfKey] != p.IfValue {
			if ok {
				return nil, Usage("--set %s only applies when %s=%s", p.Key, p.IfKey, p.IfValue)
			}
			continue
		}
		v, err := setupAnswer(c, in, p, given, interactive, defs, sigs)
		if err != nil {
			return nil, err
		}
		answers[p.Key] = v
	}
	return answers, nil
}

// setupAnswer is p's answer: the --set value, else the typed answer when
// interactive, else the default.
func setupAnswer(c *Ctx, in *bufio.Reader, p config.Prompt, given map[string]string, interactive bool, defs map[string]string, sigs map[string]setupSignal) (string, error) {
	if v, ok := given[p.Key]; ok {
		return v, nil
	}
	if interactive {
		return ask(in, c.Stderr, p, defs[p.Key], sigs[p.Key])
	}
	return defs[p.Key], nil
}

// setupProject is the project setup acts on: the one enclosing dir, else dir
// itself (a fresh directory). The support path reads and writes its config.
func setupProject(c *Ctx, dir string) string {
	if root, err := c.Root(); err == nil {
		return root
	}
	return dir
}

func initializedStop(dir string) error {
	return Refused("%s is already initialized", dir).WithHint("run: rota config set <key> <value>, or on a support machine: rota setup --set round.role=support")
}

// setupSupport is the support path (#1774): a clone of a project main
// already set up. It asks only the questions a support machine answers for
// itself and writes them, with round.role, to .rota/config.local.json; the
// tracked config is main's and arrives with the clone. It refuses before
// asking when main has not named the support machine or there is no tracker.
func setupSupport(c *Ctx, dir string, in *bufio.Reader, given map[string]string, interactive bool, defs map[string]string, sigs map[string]setupSignal) (Result, error) {
	if res, err := supportSetupStop(c, dir); err != nil {
		return res, err
	}
	answers, err := resolveAnswers(c, in, given, interactive, defs, sigs, roundcfg.RoleSupport)
	if err != nil {
		return Result{}, err
	}
	vals := map[string]string{}
	out := jsonx.NewObject()
	lines := []string{"support machine: answers go to .rota/config.local.json, this machine only"}
	inherited := c.deps().Config(dir)
	for _, p := range config.Prompts {
		v, ok := answers[p.Key]
		if !ok || (p.Optional && v == "") {
			continue
		}
		// A list the clone already reads is not copied: that would pin it.
		if cur, err := config.Value(inherited, p.Key); err == nil {
			if _, list := cur.([]any); list && sameAnswer(cur, v) {
				out.Set(p.Key, config.Coerce(v))
				continue
			}
		}
		vals[p.Key] = v
		out.Set(p.Key, config.Coerce(v))
		lines = append(lines, fmt.Sprintf("local: set %s = %s", p.Key, v))
	}
	if err := config.SaveLocal(dir, vals); err != nil {
		return Result{}, configFail(err, exitmap.ConfigInternal)
	}
	doc, line := setupDoctor(c)
	lines = append(lines, line)
	data := jsonx.Obj("role", roundcfg.RoleSupport, "file", rotatree.DirName+"/"+rotatree.ConfigLocalFile, "answers", out, "doctor", doc)
	return Result{Data: data, Text: strings.Join(lines, "\n")}, nil
}

// setupDoctor runs the doctor after the support path and reports its first
// failing check with the hint, or pass. Setup succeeded either way.
func setupDoctor(c *Ctx) (*jsonx.Object, string) {
	rep := doctor.Run(c.Context(), doctorInput(c.Context(), c.deps()))
	for _, ch := range rep.Checks {
		if ch.Status == doctor.Fail {
			return jsonx.Obj("ok", false, "check", ch.Name, "hint", ch.Hint), fmt.Sprintf("doctor: %s: %s", ch.Name, ch.Hint)
		}
	}
	return jsonx.Obj("ok", true), "doctor: pass"
}

// supportSetupStop refuses the support path when the clone's tracked config
// does not name the support machine (main runs `round support enable`
// first) or the project has no tracker.
func supportSetupStop(c *Ctx, dir string) (Result, error) {
	tracked := config.Project(dir)
	if roundcfg.SupportName(tracked) == "" {
		return blockedRefusal(nil, blockedby.Config, "the support path needs round.support in the tracked .rota/config.json, and it is empty",
			"on the main machine run: rota round support enable <name>, commit and push; then pull here and run rota setup again",
			"key", config.RoundSupportKey)
	}
	issue, err := issueBackend(c.deps(), dir)
	if err != nil {
		return Result{}, err
	}
	if !issue {
		return supportFileModeStop()
	}
	return Result{}, nil
}

// ask prints p and reads until the answer is a choice number, a choice value
// or empty (the default). End of input is a usage error, not a default: a
// closed pipe must not silently configure the project.
func ask(in *bufio.Reader, out io.Writer, p config.Prompt, def string, sig setupSignal) (string, error) {
	fmt.Fprintf(out, "\n%s (%s)\n", p.Title, p.Key)
	if sig.Value != "" {
		fmt.Fprintf(out, "  suggested: %s (%s)\n", sig.Value, sig.Evidence)
	}
	if p.Free {
		return askFree(in, out, p, def)
	}
	defN := 0
	for i, ch := range p.Choices {
		mark := ""
		if ch.Value == def {
			mark, defN = " (default)", i+1
		}
		fmt.Fprintf(out, "  %d) %s%s: %s\n", i+1, ch.Value, mark, ch.Desc)
	}
	for {
		if defN == 0 && p.Optional {
			fmt.Fprint(out, "Choose, or Enter to leave it unset: ")
		} else {
			fmt.Fprintf(out, "Choose [%d]: ", defN)
		}
		line, err := in.ReadString('\n')
		line = strings.TrimSpace(line)
		if err != nil && line == "" {
			return "", Usage("input ended before setup was answered; nothing was written").WithHint("run: rota setup --yes for the defaults")
		}
		if line == "" {
			return def, nil
		}
		if n, convErr := strconv.Atoi(line); convErr == nil && n >= 1 && n <= len(p.Choices) {
			return p.Choices[n-1].Value, nil
		}
		if p.Valid(line) {
			return line, nil
		}
		fmt.Fprintf(out, "  not a choice: %s\n", line)
	}
}

// askFree reads a free-text answer: Enter takes def (leaves the key unset when
// def is empty), anything else must pass the key's validation. As in ask, end
// of input is a usage error.
func askFree(in *bufio.Reader, out io.Writer, p config.Prompt, def string) (string, error) {
	for {
		if def == "" {
			fmt.Fprint(out, "Type a value, or Enter to leave it unset: ")
		} else {
			fmt.Fprintf(out, "Enter takes %s, or type a value: ", def)
		}
		line, err := in.ReadString('\n')
		line = strings.TrimSpace(line)
		if err != nil && line == "" {
			return "", Usage("input ended before setup was answered; nothing was written").WithHint("run: rota setup --yes for the defaults")
		}
		if line == "" {
			return def, nil
		}
		if v := setupValue(p, line); p.Valid(v) {
			return v, nil
		}
		fmt.Fprintf(out, "  not a valid value: %s\n", line)
	}
}

// setupValue is raw as the config value a free-text prompt stores: a list key
// given one bare command becomes a one-element JSON list. Choice prompts and
// values already JSON pass through.
func setupValue(p config.Prompt, raw string) string {
	k, ok := config.SchemaKey(p.Key)
	if !p.Free || !ok || k.Type != config.TypeList {
		return raw
	}
	if _, isList := config.Coerce(raw).([]any); isList {
		return raw
	}
	b, err := jsonx.MarshalCompact([]any{raw})
	if err != nil {
		return raw
	}
	return string(b)
}

// answerText is a config value as setup's answer text: a list in compact JSON,
// the form --set takes and `config` shows, anything else as Go prints it.
func answerText(v any) string {
	if list, ok := v.([]any); ok {
		return compact(list)
	}
	return fmt.Sprint(v)
}

// sameAnswer is whether the answer text names the config value v. A list
// answer is compared as JSON, so its spacing does not matter.
func sameAnswer(v any, answer string) bool {
	if _, ok := v.([]any); ok {
		return answerText(config.Coerce(answer)) == answerText(v)
	}
	return answerText(v) == answer
}

// setupSuggestions settles what each question starts from. Precedence per
// question: --set (given), then the value the checkout already holds in
// .rota/config.local.json or .rota/config.json (a clone on the support path),
// then the global config's value when it is one of
// the question's choices (a hand-edited bad value is ignored), then the value
// read from the project, then the schema default. dir is where the project
// signals are read; proj is the enclosing project whose config files count. defs is the starting value;
// sigs is what the prompt and --list show beside it: the project's signal,
// noting a stored value that differs, or the global value noting a signal that
// differs. A broken global file warns and counts as empty.
func setupSuggestions(c *Ctx, dir, proj string, given map[string]string) (defs map[string]string, sigs map[string]setupSignal) {
	defs = map[string]string{}
	for _, p := range config.Prompts {
		defs[p.Key] = p.DefaultChoice()
	}
	globals := map[string]string{}
	gdir, err := cfgdir.Dir(c.deps().projectsEnv())
	var vals map[string]any
	if err == nil {
		vals, err = config.LoadGlobal(gdir)
	}
	if err != nil {
		c.Warn("ignoring the global config: %v", err)
	} else {
		// runInit migrates the global after the answers are taken, so a pre-0.21
		// auto must default to the roundtrip it is about to become.
		if config.GlobalAutoStale(gdir, vals) {
			vals[config.AutonomyLevelKey] = "roundtrip"
		}
		for _, p := range config.Prompts {
			if v, ok := vals[p.Key]; ok && p.Valid(answerText(v)) {
				globals[p.Key] = answerText(v)
			}
		}
	}
	// A clone (the support path) starts from what the checkout already
	// holds: this machine's config.local.json, then main's tracked config.
	// Else a default would override main's choice locally.
	existing := map[string]setupSignal{}
	for _, layer := range []struct{ path, name string }{
		{rotatree.ConfigLocal(proj), rotatree.ConfigLocalFile}, {rotatree.Config(proj), rotatree.ConfigFile},
	} {
		vals := fsio.LoadJSON(layer.path, jsonx.NewObject())
		for _, p := range config.Prompts {
			if _, seen := existing[p.Key]; seen {
				continue
			}
			if v, ok := config.Lookup(vals, p.Key); ok && p.Valid(answerText(v)) {
				existing[p.Key] = setupSignal{answerText(v), rotatree.Rel(layer.name)}
			}
		}
	}
	answered := map[string]bool{}
	for k := range given {
		answered[k] = true
	}
	for k := range globals {
		// A stored value beats the global one, but it may be the default that
		// init seeded, so it does not settle what the project suggests.
		if _, stored := existing[k]; !stored {
			answered[k] = true
		}
	}
	sigs = readSetupSignals(c, dir, answered)
	for _, p := range config.Prompts {
		sig, hasSig := sigs[p.Key]
		g, hasGlobal := globals[p.Key]
		cur, stored := existing[p.Key]
		switch {
		case stored:
			defs[p.Key] = cur.Value
			switch {
			case !hasSig || sig.Value == cur.Value:
			case p.Key == "issues.source" && sig.Value == "file":
				// The forge CLI is not ready: no reason to leave a stored tracker.
				delete(sigs, p.Key)
			default:
				sigs[p.Key] = setupSignal{sig.Value, fmt.Sprintf("%s; current %s in %s", sig.Evidence, cur.Value, cur.Evidence)}
			}
		case hasGlobal:
			defs[p.Key] = g
			if hasSig && sig.Value != g {
				sigs[p.Key] = setupSignal{g, fmt.Sprintf("global config; project suggests %s: %s", sig.Value, sig.Evidence)}
			} else {
				delete(sigs, p.Key)
			}
		case hasSig:
			defs[p.Key] = sig.Value
		}
	}
	return defs, sigs
}

// loadGlobalValues is the global config's values. ok is false when the dir or
// file cannot be read or parsed; a missing file is ok with no values.
func loadGlobalValues(env cfgdir.Env) (vals map[string]any, ok bool) {
	dir, err := cfgdir.Dir(env)
	if err != nil {
		return nil, false
	}
	vals, err = config.LoadGlobal(dir)
	return vals, err == nil
}

// globalCandidates are the answers worth saving globally: all of them when the
// global config holds nothing yet, else those whose value differs from (or is
// missing in) it. An unset optional answer has nothing to save. Project-owned
// keys are not questions; the global eligibility rule also excludes local-only keys.
func globalCandidates(answers map[string]string, global map[string]any) []config.Prompt {
	var out []config.Prompt
	for _, p := range config.Prompts {
		v, ok := answers[p.Key]
		if !ok || p.Free || (p.Optional && v == "") || config.GlobalKeyError(p.Key) != nil {
			continue
		}
		if g, has := global[p.Key]; len(global) > 0 && has && sameAnswer(g, v) {
			continue
		}
		out = append(out, p)
	}
	return out
}

func saveGlobalAnswers(env cfgdir.Env, cands []config.Prompt, answers map[string]string) ([]string, error) {
	vals := map[string]any{}
	for _, p := range cands {
		vals[p.Key] = config.Coerce(answers[p.Key])
	}
	dir, err := cfgdir.Dir(env)
	if err != nil {
		return nil, Resolution("%v", err)
	}
	return config.MergeGlobal(dir, vals)
}

// askSaveGlobal lists the candidate answers and asks y/N. Anything but yes,
// including end of input, is no: the project is already set up either way.
func askSaveGlobal(in *bufio.Reader, out io.Writer, cands []config.Prompt, answers map[string]string, first bool, slots int) bool {
	if first {
		fmt.Fprintln(out, "\nNo global defaults yet. Save these answers as defaults for every project that does not set the key itself?")
	} else {
		fmt.Fprintln(out, "\nThese answers differ from your global defaults. Save them as the new defaults for every project that does not set the key itself?")
	}
	for _, p := range cands {
		fmt.Fprintf(out, "  %s = %s\n", p.Key, answers[p.Key])
	}
	if slots > 0 {
		fmt.Fprintf(out, "  %s = %d (roster size, so workers do not queue on one test slot)\n", testSlotsKey, slots)
	}
	fmt.Fprint(out, "Save as global defaults? [y/N]: ")
	line, _ := in.ReadString('\n')
	switch strings.ToLower(strings.TrimSpace(line)) {
	case "y", "yes":
		return true
	}
	return false
}

func choiceValues(p config.Prompt) string {
	vals := make([]string, len(p.Choices))
	for i, ch := range p.Choices {
		vals[i] = ch.Value
	}
	return strings.Join(vals, "|")
}

// setupList is `setup --list`: every question with its choices, default and
// the flag that answers it.
func setupList(defs map[string]string, sigs map[string]setupSignal) Result {
	var qs []any
	var lines []string
	for _, p := range config.Prompts {
		var chs []any
		for _, ch := range p.Choices {
			chs = append(chs, jsonx.Obj("value", ch.Value, "description", ch.Desc))
		}
		q := jsonx.Obj("key", p.Key, "title", p.Title, "default", defs[p.Key], "choices", chs)
		line := fmt.Sprintf("%s  %s  [%s]  default %s", p.Key, p.Title, choiceValues(p), defs[p.Key])
		if p.Free {
			q.Set("free", true)
			line = fmt.Sprintf("%s  %s  (free text)", p.Key, p.Title)
			if defs[p.Key] != "" {
				line += "  default " + defs[p.Key]
			}
		}
		if sig, ok := sigs[p.Key]; ok {
			q.Set("suggestion", sig.Value)
			q.Set("evidence", sig.Evidence)
			line += fmt.Sprintf("  suggested %s (%s)", sig.Value, sig.Evidence)
		}
		if p.IfKey != "" {
			q.Set("if", p.IfKey+"="+p.IfValue)
			line += fmt.Sprintf("  (only when %s=%s)", p.IfKey, p.IfValue)
		}
		roles := p.RoleNames()
		q.Set("roles", jsonx.Strings(roles))
		if p.Roles == nil {
			line += "  roles: both"
		} else {
			line += "  roles: " + strings.Join(roles, ", ")
		}
		qs = append(qs, q)
		lines = append(lines, line)
	}
	lines = append(lines, "", "answer with: rota setup --set <key>=<value> (repeatable); rota setup --yes takes the defaults shown")
	return Result{Data: jsonx.Obj("questions", qs), Text: strings.Join(lines, "\n")}
}

func compact(v any) string {
	b, err := jsonx.MarshalCompact(v)
	if err != nil {
		return fmt.Sprint(v)
	}
	return string(b)
}
