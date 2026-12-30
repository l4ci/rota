package cli

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/l4ci/rota/internal/blockedby"
	"github.com/l4ci/rota/internal/extknowledge"
	"github.com/l4ci/rota/internal/jsonx"
	"github.com/l4ci/rota/internal/knowledge"
	"github.com/l4ci/rota/internal/repos"
)

// knowledgeCommands is the `rota knowledge` group (A5, #49).
func knowledgeCommands() *Command {
	return &Command{Name: "knowledge", Summary: "read and write .rota/KNOWLEDGE.md", Subs: []*Command{
		{Name: "query", Fence: fenceAllowed, Summary: "print topic sections, tier-aware", Repo: true, Verb: knQuery},
		{Name: "stats", Fence: fenceAllowed, Summary: "bullet count and size per topic", Verb: knStatsVerb},
		{Name: "topics", Fence: fenceAllowed, Summary: "list topic headings with bullet counts", Verb: knTopics},
		{Name: "add", Fence: fenceRefused, Summary: "add a bullet under a topic", Repo: true, Verb: knAdd},
		{Name: "split", Fence: fenceRefused, Summary: "split an oversized external topic into subtopics", Verb: knSplit},
		{Name: "amend", Fence: fenceRefused, Summary: "append text to an existing bullet", Repo: true, Verb: knAmend},
		{Name: "replace", Fence: fenceRefused, Summary: "replace text inside one bullet", Repo: true, Verb: knReplace},
		{Name: "rm", Fence: fenceRefused, Summary: "delete one bullet and its tier entry", Repo: true, Verb: knRm},
		{Name: "rename-topic", Fence: fenceRefused, Summary: "rename a topic or move one bullet", Repo: true, Verb: knRename},
		{Name: "harvest", Fence: fenceInVerb, Summary: "list (or --mark) learning comments on merged issues", Verb: knHarvest},
		{Name: "hit", Fence: fenceAllowed, Summary: "register a consulted bullet (--external: on this machine only)", Repo: true, Verb: knHit},
		{Name: "tier", Summary: "read and write bullet tiers", Subs: []*Command{
			{Name: "get", Fence: fenceAllowed, Summary: "show one bullet's tier", Repo: true, Verb: knTierGet},
			{Name: "set", Fence: fenceRefused, Summary: "set one bullet's tier", Repo: true, Verb: knTierSet},
			{Name: "list", Fence: fenceAllowed, Summary: "list tracked bullets", Repo: true, Verb: knTierList},
			{Name: "fold", Fence: fenceRefused, Summary: "fold buffered hits into the tracked sidecar", Repo: true, Verb: knTierFold},
		}},
		{Name: "contradiction", Summary: "pending-contradiction queue", Subs: []*Command{
			{Name: "add", Fence: fenceRefused, Summary: "queue a contradiction candidate", Verb: knContraAdd},
			{Name: "list", Fence: fenceAllowed, Summary: "list the queue", Verb: noFlags(knContraList)},
			{Name: "clear", Fence: fenceRefused, Summary: "empty the queue, or drop one pair", Verb: knContraClear},
			{Name: "has", Fence: fenceAllowed, Summary: "exit 0 when the pair is queued", Verb: knContraHas},
		}},
	}}
}

// knCheckScope checks --repo as a knowledge scope: in an umbrella the word
// umbrella names the shared root file; anything else must be a registered
// sub-repo (exit 3, also outside umbrella mode).
func knCheckScope(c *Ctx) error {
	if c.Repo == knowledge.Umbrella {
		if _, paths, err := c.Repos(); err != nil || len(paths) > 0 {
			return err
		}
	}
	_, err := c.RepoPath()
	return err
}

// knStore builds the knowledge store for the project, plus the scope the verb
// acts on: --repo when given, else the sub-repo the working directory belongs
// to, else the umbrella.
func knStore(c *Ctx) (knowledge.Store, string, error) {
	if err := knCheckScope(c); err != nil {
		return knowledge.Store{}, "", err
	}
	root, paths, err := c.Repos()
	if err != nil {
		return knowledge.Store{}, "", err
	}
	st := knowledge.Store{Root: root, Repos: paths, Now: c.deps().Now, Today: c.deps().Today, Git: c.deps().Git, Config: c.deps().Config}
	if c.Repo != "" {
		return st, c.Repo, nil
	}
	cwd, err := c.deps().Getwd()
	if err != nil {
		return st, "", err
	}
	return st, knowledge.DefaultScope(c.deps().Git, cwd, repos.Load(root)), nil
}

// knErr maps knowledge sentinels to the exit codes of the verb contract.
func knErr(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, knowledge.ErrScope), errors.Is(err, knowledge.ErrNotFound):
		return Resolution("%s", trimSentinel(err))
	case errors.Is(err, knowledge.ErrExists), errors.Is(err, knowledge.ErrInvalid), errors.Is(err, knowledge.ErrAliasCollision), errors.Is(err, knowledge.ErrMultiMatch), errors.Is(err, knowledge.ErrLinkedWorktree):
		return Refused("%s", trimSentinel(err))
	case errors.Is(err, knowledge.ErrAmbiguous), errors.Is(err, knowledge.ErrManifest):
		return Usage("%s", trimSentinel(err))
	}
	return err
}

// trimSentinel drops the "sentinel: " prefix wrapping adds to a message.
func trimSentinel(err error) string {
	for _, s := range []error{knowledge.ErrScope, knowledge.ErrNotFound, knowledge.ErrExists, knowledge.ErrInvalid, knowledge.ErrAmbiguous, knowledge.ErrAliasCollision, knowledge.ErrMultiMatch, knowledge.ErrManifest, knowledge.ErrLinkedWorktree} {
		if errors.Is(err, s) {
			return strings.TrimPrefix(err.Error(), s.Error()+": ")
		}
	}
	return err.Error()
}

// knRequire returns a usage error naming the first empty required flag.
func knRequire(flags map[string]string, order ...string) error {
	for _, name := range order {
		if flags[name] == "" {
			return Usage("--%s is required", name)
		}
	}
	return nil
}

func knQuery(fs *flag.FlagSet) RunFunc {
	tier := fs.String("tier", "", "only bullets on this `tier` (provisional|confirmed|deprecated)")
	incl := fs.Bool("include-deprecated", false, "also print deprecated bullets")
	all := fs.Bool("all", false, "with --external: also print every subtopic of a split topic")
	match := fs.String("match", "", "with --external: only the bullets whose title or body hold every whitespace-separated `word` (case-insensitive); topics narrow the search")
	ext := externalFlag(fs)
	return func(c *Ctx, args []string) (Result, error) {
		matching := false
		fs.Visit(func(f *flag.Flag) { matching = matching || f.Name == "match" })
		if matching && !*ext {
			return Result{}, Usage("--match needs --external")
		}
		if matching && strings.TrimSpace(*match) == "" {
			return Result{}, Usage("--match needs at least one word")
		}
		if len(args) == 0 && !matching {
			return Result{}, Usage("name at least one topic")
		}
		if *all && !*ext {
			return Result{}, Usage("--all needs --external")
		}
		if matching && *all {
			return Result{}, Usage("--all does not apply to --match: a split topic's subtopics are searched anyway")
		}
		if *ext {
			if *tier != "" || *incl {
				return Result{}, Usage("--tier and --include-deprecated do not apply to --external: the external base has no tiers")
			}
			if matching {
				return knExtMatch(c, args, *match)
			}
			return knExtQuery(c, args, *all)
		}
		if *tier != "" && !knowledge.ValidTier(*tier) {
			return Result{}, Usage("--tier must be one of: provisional, confirmed, deprecated")
		}
		st, scope, err := knStore(c)
		if err != nil {
			return Result{}, err
		}
		text, missing, err := st.Query(scope, args, knowledge.QueryOpts{IncludeDeprecated: *incl, Tier: *tier})
		if err != nil {
			return knFail(err)
		}
		for _, m := range missing {
			c.Warn("no topic heading matches %q — no heading contains that text; run `rota knowledge topics` to list headings", m)
		}
		ms := []any{}
		for _, m := range missing {
			ms = append(ms, m)
		}
		return Result{Data: jsonx.Obj("text", text, "missing", ms), Text: text}, nil
	}
}

func knStatsVerb(fs *flag.FlagSet) RunFunc {
	ext := externalFlag(fs)
	return func(c *Ctx, args []string) (Result, error) {
		if *ext {
			if err := noArgs(args); err != nil {
				return Result{}, err
			}
			return knExtStats(c)
		}
		return knStats(c, args)
	}
}

func knStats(c *Ctx, args []string) (Result, error) {
	if err := noArgs(args); err != nil {
		return Result{}, err
	}
	st, _, err := knStore(c)
	if err != nil {
		return Result{}, err
	}
	stats, err := st.Stats()
	if err != nil {
		return knFail(err)
	}
	return statsResult(stats, "bullets"), nil
}

func knTopics(fs *flag.FlagSet) RunFunc {
	ext := externalFlag(fs)
	return func(c *Ctx, args []string) (Result, error) {
		if err := noArgs(args); err != nil {
			return Result{}, err
		}
		if *ext {
			return knExtTopics(c)
		}
		st, _, err := knStore(c)
		if err != nil {
			return Result{}, err
		}
		stats, err := st.Stats()
		if err != nil {
			return knFail(err)
		}
		return topicsResult(stats, "bullets"), nil
	}
}

// topicsResult is the heading list of knowledge topics and decisions topics.
// unit names what Stat.Count counts: "bullets" or "decisions".
func topicsResult(stats []knowledge.Stat, unit string) Result {
	topics := []any{}
	var lines []string
	for _, s := range stats {
		topics = append(topics, topicObj(s, unit))
		lines = append(lines, fmt.Sprintf("%s: %d %s", s.Name, s.Count, unit))
	}
	return Result{Data: jsonx.Obj("topics", topics), Text: strings.Join(lines, "\n")}
}

// statsResult is the topic list of knowledge stats and decisions stats.
func statsResult(stats []knowledge.Stat, unit string) Result {
	topics := []any{}
	var lines []string
	for _, s := range stats {
		o := topicObj(s, unit)
		o.Set("bytes", s.Bytes)
		topics = append(topics, o)
		lines = append(lines, fmt.Sprintf("%s: %d %s, %d bytes", s.Name, s.Count, unit, s.Bytes))
	}
	return Result{Data: jsonx.Obj("topics", topics), Text: strings.Join(lines, "\n")}
}

// topicObj is one topic's JSON. The count is always under "bullets", which the
// contract cannot drop; another unit is also named by its own key.
func topicObj(s knowledge.Stat, unit string) *jsonx.Object {
	o := jsonx.Obj("name", s.Name, "bullets", s.Count)
	if unit != "bullets" {
		o.Set(unit, s.Count)
	}
	return o
}

func knAdd(fs *flag.FlagSet) RunFunc {
	var paths stringList
	fs.Var(&paths, "path", "relative file glob to recall this bullet before editing (repeatable)")
	topic := fs.String("topic", "", "the `topic` heading to add under")
	title := fs.String("title", "", "bullet `title`")
	bodyFile := fs.String("body-file", "", "bullet body: a `path`, or - for stdin")
	date := fs.String("date", "", "bullet `date` (YYYY-MM-DD), default today")
	sha := fs.String("sha", "", "commit `sha` (7 to 40 hex digits) the bullet's claim about code was true at")
	hook := fs.String("hook", "", "with --external: one-line `hook` for the README.md entry of a new topic, default the bullet title")
	seen := fs.String("seen", "", "with --external: `tools` the learning was seen on, tool@version separated by spaces or commas; a bare tool takes the project's version")
	ext := externalFlag(fs)
	return func(c *Ctx, args []string) (Result, error) {
		if err := noArgs(args); err != nil {
			return Result{}, err
		}
		if err := knRequire(map[string]string{"topic": *topic, "title": *title, "body-file": *bodyFile}, "topic", "title", "body-file"); err != nil {
			return Result{}, err
		}
		if *hook != "" && !*ext {
			return Result{}, Usage("--hook needs --external")
		}
		if *seen != "" && !*ext {
			return Result{}, Usage("--seen needs --external")
		}
		if *ext && *sha != "" {
			return Result{}, Usage("--sha does not apply to --external")
		}
		if *ext && len(paths) > 0 {
			return Result{}, Usage("--path does not apply to --external")
		}
		if _, err := knowledge.PathField(paths); err != nil {
			return Result{}, Usage("%s", err)
		}
		normSha, err := knowledge.NormalizeSha(*sha)
		if err != nil {
			return Result{}, Usage(err.Error())
		}
		seenList, err := extSeen(c, *seen)
		if err != nil {
			return Result{}, err
		}
		body, err := readBodyText(c, "body-file", *bodyFile, ExitResolution)
		if err != nil {
			return Result{}, err
		}
		if *ext {
			return knExtAdd(c, *topic, *title, body, *date, *hook, seenList)
		}
		st, scope, err := knStore(c)
		if err != nil {
			return Result{}, err
		}
		res, err := st.Add(scope, *topic, *title, body, *date, normSha, paths...)
		if err != nil {
			return knFail(err)
		}
		text := fmt.Sprintf("added: %s :: %s", *topic, *title)
		if !res.Changed {
			text = fmt.Sprintf("unchanged: %s (title already present)", *topic)
		}
		return Result{Data: jsonx.Obj("topic", *topic, "title", *title, "changed", res.Changed), Text: text}, nil
	}
}

func knSplit(fs *flag.FlagSet) RunFunc {
	topic := fs.String("topic", "", "the `topic` to split")
	planFile := fs.String("plan", "", "the split plan, JSON {\"subtopics\":[{\"name\",\"hook\",\"titles\"}]}: a `path`, or - for stdin; optional only to fold a stray file into a topic that is already split")
	ext := externalFlag(fs)
	return func(c *Ctx, args []string) (Result, error) {
		if err := noArgs(args); err != nil {
			return Result{}, err
		}
		if !*ext {
			return Result{}, Usage("split needs --external: only the external knowledge base splits into subtopics")
		}
		if err := knRequire(map[string]string{"topic": *topic}, "topic"); err != nil {
			return Result{}, err
		}
		var plan *extknowledge.SplitPlan
		if *planFile != "" {
			raw, err := readBodyInput(c, "plan", *planFile, ExitResolution)
			if err != nil {
				return Result{}, err
			}
			plan = &extknowledge.SplitPlan{}
			dec := json.NewDecoder(bytes.NewReader(raw))
			dec.DisallowUnknownFields()
			if err := dec.Decode(plan); err != nil {
				return Result{}, Usage("--plan is not a split plan ({\"subtopics\":[{\"name\",\"hook\",\"titles\"}]}): %v", err)
			}
		}
		return knExtSplit(c, *topic, plan)
	}
}

func knAmend(fs *flag.FlagSet) RunFunc {
	topic := fs.String("topic", "", "the `topic` heading")
	fragment := fs.String("fragment", "", "`text` the bullet contains (case-sensitive)")
	mode := fs.String("mode", "", "how to amend: append")
	bodyFile := fs.String("body-file", "", "text to add: a `path`, or - for stdin")
	seen := fs.String("seen", "", "with --external: replace the bullet's seen `tools` (tool@version, a bare tool takes the project's version); \"\" drops them")
	date := fs.String("date", "", "with --external: set the bullet's stamp `date` (YYYY-MM-DD)")
	ext := externalFlag(fs)
	return func(c *Ctx, args []string) (Result, error) {
		if err := noArgs(args); err != nil {
			return Result{}, err
		}
		if err := knRequire(map[string]string{"topic": *topic, "fragment": *fragment}, "topic", "fragment"); err != nil {
			return Result{}, err
		}
		given := map[string]bool{}
		fs.Visit(func(f *flag.Flag) { given[f.Name] = true })
		if (given["seen"] || given["date"]) && !*ext {
			return Result{}, Usage("--seen and --date need --external")
		}
		stampEdit := given["seen"] || given["date"]
		var body string
		if !stampEdit || given["mode"] || given["body-file"] {
			if *ext && !given["mode"] && !given["body-file"] {
				return Result{}, Usage("nothing to change: pass --mode append --body-file, or --seen / --date")
			}
			if err := knRequire(map[string]string{"mode": *mode, "body-file": *bodyFile}, "mode", "body-file"); err != nil {
				return Result{}, err
			}
			if *mode != "append" {
				return Result{}, Usage("--mode must be append")
			}
			var err error
			if body, err = readBodyText(c, "body-file", *bodyFile, ExitResolution); err != nil {
				return Result{}, err
			}
			body = strings.TrimRight(body, "\n")
			if strings.TrimSpace(body) == "" {
				return Result{}, Usage("--body-file is empty; nothing to append")
			}
		}
		if *ext {
			var seenList *extknowledge.Seen
			if given["seen"] {
				list, err := extSeen(c, *seen)
				if err != nil {
					return Result{}, err
				}
				seenList = &list
			}
			return knExtAmend(c, *topic, *fragment, body, *date, seenList)
		}
		st, scope, err := knStore(c)
		if err != nil {
			return Result{}, err
		}
		file, changed, err := st.Amend(scope, c.Repo != "", *topic, *fragment, body)
		if err != nil {
			return knFail(err)
		}
		return Result{Data: jsonx.Obj("topic", *topic, "changed", changed), Text: "amended: " + file}, nil
	}
}

func knReplace(fs *flag.FlagSet) RunFunc {
	topic := fs.String("topic", "", "the `topic` heading")
	old := fs.String("old", "", "`text` to replace; must sit in exactly one bullet (case-sensitive)")
	repl := fs.String("new", "", "the replacement `text`")
	ext := externalFlag(fs)
	return func(c *Ctx, args []string) (Result, error) {
		if err := noArgs(args); err != nil {
			return Result{}, err
		}
		if err := knRequire(map[string]string{"topic": *topic, "old": *old}, "topic", "old"); err != nil {
			return Result{}, err
		}
		given := false
		fs.Visit(func(f *flag.Flag) { given = given || f.Name == "new" })
		if !given {
			return Result{}, Usage("--new is required (it may be empty to delete text)")
		}
		if *ext {
			return knExtReplace(c, *topic, *old, *repl)
		}
		st, scope, err := knStore(c)
		if err != nil {
			return Result{}, err
		}
		r, err := st.Replace(scope, *topic, *old, *repl)
		if err != nil {
			return knFail(err)
		}
		return Result{Data: jsonx.Obj("topic", *topic, "changed", r.Changed), Text: "replaced: " + r.File}, nil
	}
}

func knRm(fs *flag.FlagSet) RunFunc {
	topic := fs.String("topic", "", "the `topic` heading")
	title := fs.String("title", "", "bullet `title`")
	ext := externalFlag(fs)
	return func(c *Ctx, args []string) (Result, error) {
		if err := noArgs(args); err != nil {
			return Result{}, err
		}
		if err := knRequire(map[string]string{"topic": *topic, "title": *title}, "topic", "title"); err != nil {
			return Result{}, err
		}
		if *ext {
			return knExtRm(c, *topic, *title)
		}
		st, scope, err := knStore(c)
		if err != nil {
			return Result{}, err
		}
		res, err := st.Remove(scope, *topic, *title)
		if err != nil {
			return knFail(err)
		}
		return Result{Data: jsonx.Obj("topic", *topic, "title", *title, "changed", true), Text: fmt.Sprintf("removed: %s :: %s (%s)", *topic, *title, res.File)}, nil
	}
}

func knRename(fs *flag.FlagSet) RunFunc {
	from := fs.String("from", "", "the topic to rename or move from")
	to := fs.String("to", "", "the new topic name, or the topic to move into")
	title := fs.String("title", "", "move only the bullet with this `title`")
	return func(c *Ctx, args []string) (Result, error) {
		if err := noArgs(args); err != nil {
			return Result{}, err
		}
		if err := knRequire(map[string]string{"from": *from, "to": *to}, "from", "to"); err != nil {
			return Result{}, err
		}
		st, scope, err := knStore(c)
		if err != nil {
			return Result{}, err
		}
		res, err := st.RenameTopic(scope, *from, *to, *title)
		if err != nil {
			return knFail(err)
		}
		d := jsonx.Obj("from", *from, "to", *to)
		if *title != "" {
			d.Set("title", *title)
		}
		d.Set("mode", res.Mode)
		d.Set("changed", res.Changed)
		text := fmt.Sprintf("renamed: %s -> %s", *from, *to)
		if res.Mode == "bullet" {
			text = fmt.Sprintf("moved: %s :: %s -> %s", *from, *title, *to)
		}
		if !res.Changed {
			text = "unchanged: " + *from
		}
		return Result{Data: d, Text: text}, nil
	}
}

func knHit(fs *flag.FlagSet) RunFunc {
	topic := fs.String("topic", "", "the `topic` heading")
	title := fs.String("title", "", "bullet `title`")
	ext := externalFlag(fs)
	return func(c *Ctx, args []string) (Result, error) {
		if err := noArgs(args); err != nil {
			return Result{}, err
		}
		if err := knRequire(map[string]string{"topic": *topic, "title": *title}, "topic", "title"); err != nil {
			return Result{}, err
		}
		if *ext {
			return knExtHit(c, *topic, *title)
		}
		st, scope, err := knStore(c)
		if err != nil {
			return Result{}, err
		}
		res, err := st.Hit(scope, *topic, *title)
		if err != nil {
			return knFail(err)
		}
		if res.PromotionBlocked {
			c.Warn("skip-auto-promote: %s :: %s has pending contradiction", *topic, *title)
		}
		d := jsonx.Obj("topic", *topic, "title", res.Entry.Title, "hits", res.Entry.Hits, "tier", res.Entry.Tier,
			"promoted", res.Promoted, "promotionBlocked", res.PromotionBlocked, "changed", res.Changed)
		text := fmt.Sprintf("hit: %s :: %s (hits=%d, tier=%s)", *topic, res.Entry.Title, res.Entry.Hits, res.Entry.Tier)
		return Result{Data: d, Text: text}, nil
	}
}

func knTierGet(fs *flag.FlagSet) RunFunc {
	topic := fs.String("topic", "", "the `topic` heading")
	title := fs.String("title", "", "bullet `title`")
	return func(c *Ctx, args []string) (Result, error) {
		if err := noArgs(args); err != nil {
			return Result{}, err
		}
		if err := knRequire(map[string]string{"topic": *topic, "title": *title}, "topic", "title"); err != nil {
			return Result{}, err
		}
		st, scope, err := knStore(c)
		if err != nil {
			return Result{}, err
		}
		e, found, err := st.TierGet(scope, *topic, *title)
		if err != nil {
			return knFail(err)
		}
		stored := *title
		if found {
			stored = e.Title
		}
		d := jsonx.Obj("topic", *topic, "title", stored, "found", found)
		if !found {
			return Result{Data: d, Text: "untracked"}, nil
		}
		d.Set("tier", e.Tier)
		d.Set("hits", e.Hits)
		d.Set("lastSeen", e.LastSeen)
		return Result{Data: d, Text: fmt.Sprintf("%s (hits=%d, last seen %s)", e.Tier, e.Hits, e.LastSeen)}, nil
	}
}

func knTierSet(fs *flag.FlagSet) RunFunc {
	topic := fs.String("topic", "", "the `topic` heading")
	title := fs.String("title", "", "bullet `title`")
	tier := fs.String("tier", "", "the new `tier` (provisional|confirmed|deprecated)")
	return func(c *Ctx, args []string) (Result, error) {
		if err := noArgs(args); err != nil {
			return Result{}, err
		}
		if err := knRequire(map[string]string{"topic": *topic, "title": *title, "tier": *tier}, "topic", "title", "tier"); err != nil {
			return Result{}, err
		}
		if !knowledge.ValidTier(*tier) {
			return Result{}, Usage("--tier must be one of: provisional, confirmed, deprecated")
		}
		st, scope, err := knStore(c)
		if err != nil {
			return Result{}, err
		}
		res, err := st.TierSet(scope, *topic, *title, *tier)
		if err != nil {
			return knFail(err)
		}
		d := jsonx.Obj("topic", *topic, "title", res.Title, "tier", *tier)
		if res.Previous != "" {
			d.Set("previousTier", res.Previous)
		}
		d.Set("changed", res.Changed)
		text := fmt.Sprintf("tier: %s :: %s = %s", *topic, res.Title, *tier)
		if !res.Changed {
			text = fmt.Sprintf("unchanged: %s :: %s", *topic, res.Title)
		}
		return Result{Data: d, Text: text}, nil
	}
}

func knTierList(fs *flag.FlagSet) RunFunc {
	tier := fs.String("tier", "", "only entries on this `tier` (provisional|confirmed|deprecated)")
	return func(c *Ctx, args []string) (Result, error) {
		if err := noArgs(args); err != nil {
			return Result{}, err
		}
		if *tier != "" && !knowledge.ValidTier(*tier) {
			return Result{}, Usage("--tier must be one of: provisional, confirmed, deprecated")
		}
		st, scope, err := knStore(c)
		if err != nil {
			return Result{}, err
		}
		list, err := st.TierList(scope, *tier)
		if err != nil {
			return knFail(err)
		}
		entries := []any{}
		var lines []string
		for _, e := range list {
			entries = append(entries, jsonx.Obj("topic", e.Topic, "title", e.Title, "tier", e.Tier, "hits", e.Hits, "lastSeen", e.LastSeen))
			lines = append(lines, fmt.Sprintf("%s :: %s: %s (hits=%d)", e.Topic, e.Title, e.Tier, e.Hits))
		}
		return Result{Data: jsonx.Obj("entries", entries), Text: strings.Join(lines, "\n")}, nil
	}
}

func knTierFold(fs *flag.FlagSet) RunFunc {
	return func(c *Ctx, args []string) (Result, error) {
		if err := noArgs(args); err != nil {
			return Result{}, err
		}
		st, scope, err := knStore(c)
		if err != nil {
			return Result{}, err
		}
		res, err := st.FoldHits(scope)
		if err != nil {
			return knFail(err)
		}
		sidecar, err := st.TierPath(scope)
		if err != nil {
			return knFail(err)
		}
		if rel, err := filepath.Rel(st.Root, sidecar); err == nil {
			sidecar = filepath.ToSlash(rel)
		}
		text := "no buffered hits"
		if res.Dropped > 0 {
			text = "folded no hits"
		}
		if res.Changed {
			text = fmt.Sprintf("folded %d hit(s) into the sidecar: commit %s", res.Hits, sidecar)
		}
		if res.Dropped > 0 {
			text += fmt.Sprintf("; dropped %d hit(s) whose bullet no longer exists", res.Dropped)
		}
		if res.Skipped > 0 {
			text += fmt.Sprintf("; skipped %d malformed buffer line(s)", res.Skipped)
		}
		return Result{Data: jsonx.Obj("hits", res.Hits, "changed", res.Changed, "skipped", res.Skipped, "dropped", res.Dropped), Text: text}, nil
	}
}

func knContraAdd(fs *flag.FlagSet) RunFunc {
	topic := fs.String("topic", "", "the `topic` heading")
	title := fs.String("title", "", "bullet `title`")
	text := fs.String("text", "", "the correction `text`, one line")
	return func(c *Ctx, args []string) (Result, error) {
		if err := noArgs(args); err != nil {
			return Result{}, err
		}
		if err := knRequire(map[string]string{"topic": *topic, "title": *title, "text": *text}, "topic", "title", "text"); err != nil {
			return Result{}, err
		}
		st, _, err := knStore(c)
		if err != nil {
			return Result{}, err
		}
		n, err := st.AddContradiction(*topic, *title, *text)
		if err != nil {
			return knFail(err)
		}
		return Result{Data: jsonx.Obj("topic", *topic, "title", *title, "pending", n, "changed", true), Text: fmt.Sprintf("queued: %s :: %s (%d pending)", *topic, *title, n)}, nil
	}
}

func knContraList(c *Ctx, args []string) (Result, error) {
	if err := noArgs(args); err != nil {
		return Result{}, err
	}
	st, _, err := knStore(c)
	if err != nil {
		return Result{}, err
	}
	list, err := st.Contradictions()
	if err != nil {
		return knFail(err)
	}
	items := []any{}
	var lines []string
	for _, e := range list {
		items = append(items, jsonx.Obj("topic", e.Topic, "title", e.Title, "correctionText", e.Text, "loggedAt", e.LoggedAt))
		lines = append(lines, fmt.Sprintf("%s :: %s: %s", e.Topic, e.Title, e.Text))
	}
	return Result{Data: jsonx.Obj("items", items), Text: strings.Join(lines, "\n")}, nil
}

func knContraClear(fs *flag.FlagSet) RunFunc {
	topic := fs.String("topic", "", "clear only this `topic` (with --title)")
	title := fs.String("title", "", "clear only this bullet `title` (with --topic)")
	return func(c *Ctx, args []string) (Result, error) {
		if err := noArgs(args); err != nil {
			return Result{}, err
		}
		if (*topic == "") != (*title == "") {
			return Result{}, Usage("--topic and --title go together")
		}
		st, _, err := knStore(c)
		if err != nil {
			return Result{}, err
		}
		var n int
		if *topic == "" {
			n, err = st.ClearContradictions()
		} else {
			n, err = st.ClearContradiction(*topic, *title)
		}
		if err != nil {
			return knFail(err)
		}
		return Result{Data: jsonx.Obj("cleared", n, "changed", n > 0), Text: fmt.Sprintf("cleared %d", n)}, nil
	}
}

func knContraHas(fs *flag.FlagSet) RunFunc {
	topic := fs.String("topic", "", "the `topic` heading")
	title := fs.String("title", "", "bullet `title`")
	return func(c *Ctx, args []string) (Result, error) {
		if err := noArgs(args); err != nil {
			return Result{}, err
		}
		if err := knRequire(map[string]string{"topic": *topic, "title": *title}, "topic", "title"); err != nil {
			return Result{}, err
		}
		st, _, err := knStore(c)
		if err != nil {
			return Result{}, err
		}
		has, err := st.HasContradiction(*topic, *title)
		if err != nil {
			return knFail(err)
		}
		res := Result{Data: jsonx.Obj("has", has), Text: fmt.Sprintf("%v", has)}
		if !has {
			return res, Failed("%s :: %s is not in the contradiction queue", *topic, *title)
		}
		return res, nil
	}
}

// knFail is knErr for a verb that can also decline (exit 4): the failure
// data names what blocked it, per the contract's default exit-4 shape.
func knFail(err error) (Result, error) {
	return refusalData(err, knErr(err))
}

// knRefusals names what blocked each exit-4 knowledge sentinel. Both stores
// share the sentinels (extknowledge aliases the bulletfmt values), so one
// table serves knFail and extFail.
var knRefusals = []struct {
	sentinel  error
	blockedBy string
}{
	{knowledge.ErrAliasCollision, blockedby.AliasCollision},
	{knowledge.ErrExists, blockedby.Exists},
	{knowledge.ErrMultiMatch, blockedby.Ambiguous},
	{knowledge.ErrInvalid, blockedby.Invalid},
	{knowledge.ErrLinkedWorktree, blockedby.Worktree},
	// The external clone's own refusals; the project store never raises them.
	{extknowledge.ErrBusy, blockedby.Busy},
	{extknowledge.ErrDirty, blockedby.Dirty},
	{extknowledge.ErrDiverged, blockedby.Diverged},
	{extknowledge.ErrIdentity, blockedby.Identity},
}

// refusalData pairs e with the failure data of err's exit-4 sentinel.
func refusalData(err, e error) (Result, error) {
	for _, r := range knRefusals {
		if errors.Is(err, r.sentinel) {
			return blockedRefusalErr(nil, r.blockedBy, e)
		}
	}
	return Result{}, e
}
