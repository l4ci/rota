// Package migrate moves file-backed project data to tracker issues and also
// migrates legacy labels and milestone bodies. Run plans the open backlog and
// planned or active milestones, including notes, plans, references and proof
// sections. Without Options.Apply it only previews the work; the tracker
// adapter is built lazily on the first write. An apply saves progress in the
// issue map so interrupted runs can resume, then freezes the backlog when
// migration completes.
//
// Run returns ErrNothingToMigrate when the backlog is missing (CLI exit 3),
// ErrUmbrellaMigrate when the project registers sub-repos (CLI exit 4), and
// ErrBadMap when the issue map is not a JSON object (CLI exit 70), and
// ErrSourceUnreadable for unreadable planning inputs (CLI exit 5). Tracker
// and filesystem errors propagate with any progress already made.
//
// The dependencies follow the data being converted: backlog parses file items
// and provides the issue backend; config resolves label names; frontmatter
// reads milestone metadata; milestone supplies milestone IDs and storage;
// section extracts proof sections; tracker supplies issue keys, errors and
// remote operations; worker retargets active tasks and queued PRs after issue
// creation; roundcfg recognizes machine pins while labels migrate. fsio reads
// and atomically writes project files, jsonx handles the issue map, repos
// detects umbrella projects, rotatree locates project files, pystr preserves
// legacy text rules, and stamp formats the backlog freeze date.
package migrate

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/l4ci/rota/internal/itemid"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/l4ci/rota/internal/backlog"
	"github.com/l4ci/rota/internal/config"
	"github.com/l4ci/rota/internal/fsio"
	"github.com/l4ci/rota/internal/jsonx"
	"github.com/l4ci/rota/internal/pystr"
	"github.com/l4ci/rota/internal/repos"
	"github.com/l4ci/rota/internal/rotatree"
	"github.com/l4ci/rota/internal/stamp"
	"github.com/l4ci/rota/internal/tracker"
	"github.com/l4ci/rota/internal/worker"
)

// Migration errors; the verb maps them to exits 3, 4, 5 and 70.
var (
	// ErrNothingToMigrate: .rota/BACKLOG.md does not exist.
	ErrNothingToMigrate = errors.New("nothing to migrate")
	// ErrUmbrellaMigrate: .rota/repos.json registers sub-repos.
	ErrUmbrellaMigrate = errors.New("umbrella mode: migrate each sub-repo separately")
	// ErrBadMap: .rota/issue-map.json is valid JSON but not an object.
	ErrBadMap = errors.New("issue-map.json is not a JSON object")
	// ErrSourceUnreadable distinguishes planning inputs from migration progress.
	ErrSourceUnreadable = errors.New("migration source unreadable")
)

// Tracker is the part of tracker.Adapter the migration calls: the
// issue backend's subset plus the native milestone calls.
type Tracker = backlog.MilestoneTracker

// Options are the inputs of one run.
type Options struct {
	Root  string // the project root, the directory that holds .rota/
	Apply bool   // false only reports what it would do
	Limit int    // create at most this many items; negative is no limit
	Cfg   any    // loaded config
	// Tracker builds the forge adapter on first use. A preview never calls it.
	Tracker func() (Tracker, error)
	Sleep   func(time.Duration) // the bulk pace pause; nil is time.Sleep
	Warn    func(string)        // notices (dropped tags and milestones, duplicate tracking issues)
	Today   func() string       // YYYY-MM-DD; nil is the local date
	Ctx     context.Context     // for every tracker call; nil is context.Background()
	// NoteLimit is the ROTA_NOTE_LIMIT value; see backlog.Issues.NoteLimit.
	NoteLimit string
}

// Op is one planned or run operation: Action names it (create-issue, note,
// ...), Text is the rest of its report line.
type Op struct{ Action, Text string }

// Result is what a run did. It is returned with the error too, so a
// failed run still reports its progress.
type Result struct {
	Lines    []string // the old helper's stdout, line by line
	Ops      []Op
	Map      *jsonx.Object // preview: the would-be map; apply: .rota/issue-map.json afterwards
	Migrated int           // items with an issue in .rota/issue-map.json
	Total    int           // open items found
	Changed  bool          // the map or BACKLOG.md was written
	Done     bool          // apply only: every item and milestone exists and BACKLOG.md is frozen
}

type migrator struct {
	o      Options
	ctx    context.Context
	apply  bool
	items  []*migItem
	ms     []*migMilestone
	msIDs  map[string]bool
	imap   *jsonx.Object
	mapRel string
	frozen bool // BACKLOG.md carries the banner: an earlier run finished
	res    *Result

	tr      Tracker
	be      *backlog.Issues
	doneOps int
	pending int
	created int
	msCache map[string]bool
	// noMS holds the milestones the tracker has no place for (issues.source
	// itsaplan): reported and skipped, not a failure.
	noMS map[string]bool
}

var (
	migItemKey = regexp.MustCompile(`\A` + itemid.IDPattern(1) + `\z`)
)

// frozenPrefix starts the banner a finished migration puts on BACKLOG.md.
const frozenPrefix = "> Frozen:"

// Run runs the migration. The error is ErrNothingToMigrate,
// ErrUmbrellaMigrate, ErrBadMap, ErrSourceUnreadable, a *tracker.Error when the
// forge stopped the run (the map keeps the progress), or another failure of a
// write; the result is non-nil whenever a run got as far as planning.
func Run(o Options) (*Result, error) {
	if o.Sleep == nil {
		o.Sleep = time.Sleep
	}
	if o.Warn == nil {
		o.Warn = func(string) {}
	}
	if o.Today == nil {
		o.Today = func() string { return stamp.Date(time.Now()) }
	}
	backlogPath := rotatree.Backlog(o.Root)
	text, err := fsio.ReadText(backlogPath)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, fmt.Errorf("%w: .rota/BACKLOG.md not found", ErrNothingToMigrate)
		}
		return nil, err
	}
	if repos.Umbrella(o.Root) {
		return nil, ErrUmbrellaMigrate
	}
	m := &migrator{o: o, ctx: migrateCtx(o.Ctx), apply: o.Apply, msCache: map[string]bool{}, noMS: map[string]bool{},
		mapRel: rotatree.IssueMap(o.Root), res: &Result{},
		frozen: strings.HasPrefix(strings.TrimLeftFunc(text, pystr.IsSpace), frozenPrefix)}
	plans := planCatalog(o.Root)
	archive, err := fsio.ReadText(rotatree.File(o.Root, rotatree.ArchiveFile))
	if err != nil && !os.IsNotExist(err) {
		return m.res, fmt.Errorf("%w: %w", ErrSourceUnreadable, err)
	}
	m.items, err = planItems(o.Root, backlog.DropClosed(text, archive), o.Warn, plans)
	if err != nil {
		return m.res, fmt.Errorf("%w: %w", ErrSourceUnreadable, err)
	}
	m.ms, err = planMilestones(o.Root, plans)
	if err != nil {
		return m.res, fmt.Errorf("%w: %w", ErrSourceUnreadable, err)
	}
	m.msIDs = map[string]bool{}
	for _, ms := range m.ms {
		m.msIDs[ms.id] = true
	}
	m.res.Total = len(m.items)
	m.imap = jsonx.NewObject()
	if _, statErr := os.Stat(m.mapRel); statErr == nil {
		// a file that does not parse is refused, not replaced: its rows hold
		// the old-ID to issue mapping
		if err := fsio.CheckJSONStrictBlank(m.mapRel); err != nil {
			return m.res, err
		}
		switch v := fsio.LoadJSON(m.mapRel, jsonx.NewObject()).(type) {
		case *jsonx.Object:
			m.imap = v
		default:
			return m.res, ErrBadMap
		}
	}
	before := m.state()
	if o.Apply {
		defer func() { m.res.Changed = m.state() != before }()
	}

	complete, runErr := m.run()
	var te *tracker.Error
	if runErr != nil && !errors.As(runErr, &te) {
		return m.finish(), runErr
	}
	if te != nil {
		migrated := 0
		for _, it := range m.items {
			if m.entryID(it.id) != "" {
				migrated++
			}
		}
		if te.Kind == tracker.KindRateLimited {
			m.say(fmt.Sprintf("rate limited: %d of %d items migrated; the map is saved in .rota/issue-map.json", migrated, len(m.items)))
			m.say("re-run to continue")
		} else {
			m.say("stopped on a tracker error; the map is saved in .rota/issue-map.json; fix the cause and re-run to continue")
		}
	}
	if !m.apply {
		m.say("would-be map:")
		shown := jsonx.NewObject()
		inItems := map[string]bool{}
		for _, it := range m.items {
			inItems[it.id] = true
		}
		for _, k := range m.imap.Keys() {
			if !inItems[k] && !m.msIDs[k] {
				continue
			}
			e, _ := m.imap.Get(k)
			eo, _ := e.(*jsonx.Object)
			row := jsonx.NewObject()
			for _, f := range []string{"id", "number", "url"} {
				if eo != nil {
					if v, ok := eo.Get(f); ok {
						row.Set(f, v)
						continue
					}
				}
				row.Set(f, "")
			}
			shown.Set(k, row)
		}
		b, _ := jsonx.Marshal(shown)
		m.say(string(b))
		m.res.Map = shown
		m.finish()
		return m.res, nil
	}
	if te != nil {
		m.finish()
		return m.res, runErr
	}
	if !complete {
		m.say(fmt.Sprintf("%d items remaining; notes, plans and ID rewrites run once every item exists. re-run to continue", m.pending))
		return m.finish(), nil
	}
	if !m.frozen {
		banner := fmt.Sprintf("%s this backlog moved to the issue tracker on %s (see .rota/issue-map.json). Edit issues, not this file.", frozenPrefix, o.Today())
		if err := fsio.WriteFileAtomic(backlogPath, []byte(banner+"\n\n"+text)); err != nil {
			return m.finish(), err
		}
		m.say("froze .rota/BACKLOG.md")
	}
	if err := m.remapRegistry(); err != nil {
		return m.finish(), err
	}
	// itsaplan is no forge: its source must already be set for the run to find
	// the project, so there is no step left to take.
	if name := m.sourceName(); name != "itsaplan" {
		m.say("Next: rota config set issues.source " + name)
	}
	m.res.Done = true
	return m.finish(), nil
}

// remapRegistry rewrites the file-mode IDs a mid-round registry still holds to
// the issue numbers the map gives them: a slot's task and a queued PR's issue.
// Without it the slot keeps `B31`, which no tracker call resolves, and the
// round cannot release or reassign it. A claimId is `<agent>@<round>`, not an
// item ID, so it stays. It runs only once every item exists, since until then
// the backlog is still the file backend and the old IDs still resolve.
func (m *migrator) remapRegistry() error {
	if _, err := os.Stat(worker.RegistryPath(m.o.Root)); err != nil {
		return nil
	}
	to := func(raw string) (string, bool) {
		old := strings.ToUpper(strings.TrimPrefix(strings.TrimSpace(raw), "#"))
		e := m.entry(old)
		if e == nil || !migItemKey.MatchString(old) {
			return "", false
		}
		if n, ok := e.Get("number"); ok && jsonx.Truthy(n) {
			return fmt.Sprint(n), true
		}
		return "", false
	}
	var notes []string
	err := worker.Update(m.o.Root, func(doc *worker.Doc) {
		for _, s := range doc.Slots() {
			if n, ok := to(s.Task()); ok {
				notes = append(notes, fmt.Sprintf("remap slot %s task %s -> %s", s.Name(), s.Task(), tracker.RefOf(n)))
				s.SetTask(n)
			}
		}
		doc.RetargetQueued(func(q worker.QueuedPR) (string, bool) {
			n, ok := to(q.Issue)
			if ok {
				notes = append(notes, fmt.Sprintf("remap queued PR %s issue %s -> %s", q.PR, q.Issue, tracker.RefOf(n)))
			}
			return n, ok
		})
	})
	for _, n := range notes {
		m.say(n)
	}
	return err
}

// finish loads the map as it is on disk and counts what it holds.
func (m *migrator) finish() *Result {
	disk, _ := fsio.LoadJSON(m.mapRel, jsonx.NewObject()).(*jsonx.Object)
	if disk == nil {
		disk = jsonx.NewObject()
	}
	if m.res.Map == nil {
		m.res.Map = disk
	}
	m.res.Migrated = 0
	for _, k := range disk.Keys() {
		if !migItemKey.MatchString(k) {
			continue
		}
		if e, ok := disk.Get(k); ok {
			if eo, ok := e.(*jsonx.Object); ok {
				if id, _ := eo.Get("id"); jsonx.Truthy(id) {
					m.res.Migrated++
				}
			}
		}
	}
	return m.res
}

// state is the map file and BACKLOG.md as bytes, to tell whether a run wrote.
func (m *migrator) state() string {
	a, _ := os.ReadFile(m.mapRel)
	b, _ := os.ReadFile(rotatree.Backlog(m.o.Root))
	return string(a) + "\x00" + string(b)
}

// say records one output line that is not an operation (progress, banners,
// the would-be map).
func (m *migrator) say(line string) {
	m.res.Lines = append(m.res.Lines, line)
}

// record notes one operation as a value and renders its report line from it:
// the action with its hyphens as spaces, then the text.
func (m *migrator) record(action, text string) {
	m.res.Ops = append(m.res.Ops, Op{action, text})
	m.say(strings.ReplaceAll(action, "-", " ") + " " + text)
}

// op announces (preview) or runs (apply, paced) one operation.
func (m *migrator) op(action, text string, fn func() error) error {
	if !m.apply {
		m.record(action, text)
		return nil
	}
	if m.doneOps > 0 {
		if d := m.pace(); d > 0 {
			m.o.Sleep(d)
		}
	}
	m.doneOps++
	m.record(action, text)
	return fn()
}

// BulkPace is the pause between bulk tracker writes, to stay under the
// forges' secondary rate limits. It is a variable only so tests can zero it;
// the rotatest build tag (test/runner.sh) also reads ROTA_ISSUES_BULK_PACE_MS.
var BulkPace = time.Second

// pace is the pause between bulk writes.
func (m *migrator) pace() time.Duration { return BulkPace }

// backend is the issue backend over the lazily built tracker.
func (m *migrator) backend() (*backlog.Issues, error) {
	if m.be != nil {
		return m.be, nil
	}
	tr, err := m.o.Tracker()
	if err != nil {
		return nil, err
	}
	m.tr = tr
	m.be = &backlog.Issues{Cfg: m.o.Cfg, Tracker: tr, Ctx: m.ctx, Warn: m.o.Warn, NoteLimit: m.o.NoteLimit, NoChildSync: true}
	return m.be, nil
}

// ---- the map ------------------------------------------------------------------

func (m *migrator) entry(old string) *jsonx.Object {
	if v, ok := m.imap.Get(old); ok {
		if e, ok := v.(*jsonx.Object); ok {
			return e
		}
	}
	return nil
}

// entryID is the issue ID the map holds for old, or "".
func (m *migrator) entryID(old string) string {
	if e := m.entry(old); e != nil {
		if v, ok := e.Get("id"); ok {
			if s, ok := v.(string); ok {
				return s
			}
		}
	}
	return ""
}

func (m *migrator) save() error { return fsio.WriteJSONAtomic(m.mapRel, m.imap) }

func (m *migrator) setEntry(old, id string, number any, url string) error {
	e := jsonx.NewObject()
	e.Set("id", id)
	e.Set("number", number)
	e.Set("url", url)
	e.Set("done", []any{})
	m.imap.Set(old, e)
	return m.save()
}

func (m *migrator) hasStep(old, step string) bool {
	if e := m.entry(old); e != nil {
		if d, ok := e.Get("done"); ok {
			if list, ok := d.([]any); ok {
				for _, s := range list {
					if s == step {
						return true
					}
				}
			}
		}
	}
	return false
}

// addStep records a finished step (setdefault of the entry and its done list).
func (m *migrator) addStep(old, step string) {
	e := m.entry(old)
	if e == nil {
		e = jsonx.NewObject()
		m.imap.Set(old, e)
	}
	d, ok := e.Get("done")
	list, isList := d.([]any)
	if !ok || !isList {
		list = []any{}
	}
	for _, s := range list {
		if s == step {
			e.Set("done", list)
			return
		}
	}
	e.Set("done", append(list, step))
}

func (m *migrator) stepDone(old, step string) error {
	m.addStep(old, step)
	return m.save()
}

// step runs one resumable phase step for old: nothing when the map already
// records it, else desc is announced (and fn run on --apply), the step is
// persisted after fn succeeds, and a preview marks it in memory so later
// phases see it as done.
func (m *migrator) step(old, name, action, text string, fn func() error) error {
	if m.hasStep(old, name) {
		return nil
	}
	if err := m.op(action, text, func() error {
		if err := fn(); err != nil {
			return err
		}
		return m.stepDone(old, name)
	}); err != nil {
		return err
	}
	if !m.apply {
		m.addStep(old, name)
	}
	return nil
}

// newIDs is the old ID to new ID mapping of the migrated items.
func (m *migrator) newIDs() map[string]string {
	out := map[string]string{}
	for _, k := range m.imap.Keys() {
		if migItemKey.MatchString(k) {
			out[k] = m.entryID(k)
		}
	}
	return out
}

// rewrite swaps old item IDs for the new ones (exact tokens only; bracketedOnly
// leaves bare IDs alone).
func (m *migrator) rewrite(text string, bracketedOnly bool) string {
	ids := m.newIDs()
	if bracketedOnly {
		return bracketedRe.ReplaceAllStringFunc(text, func(s string) string {
			id := s[1 : len(s)-1]
			if n, ok := ids[id]; ok {
				return "[" + n + "]"
			}
			return s
		})
	}
	var b strings.Builder
	last := 0
	for _, t := range tokenMatches(text) {
		b.WriteString(text[last:t.start])
		if n, ok := ids[t.id]; ok {
			b.WriteString(n)
		} else {
			b.WriteString(t.id)
		}
		last = t.end
	}
	b.WriteString(text[last:])
	return b.String()
}

// ---- the run --------------------------------------------------------------------

func (m *migrator) labelNames(it *migItem) []string {
	role := map[string]string{"bugs": "types.bug", "features": "types.feature", "tasks": "types.task"}[it.kind]
	labels := []string{config.Label(m.o.Cfg, role)}
	if it.tag != "" && it.kind == "bugs" {
		labels = append(labels, config.Label(m.o.Cfg, "priorityPrefix")+it.tag[1:])
	} else if it.tag != "" {
		labels = append(labels, config.Label(m.o.Cfg, "sizePrefix")+it.tag)
	}
	return labels
}

func (m *migrator) milestoneAvailable(mid string) (bool, error) {
	if m.noMS[mid] {
		return false, nil
	}
	if _, ok := m.imap.Get(mid); ok || m.msIDs[mid] {
		return true, nil
	}
	if !m.apply {
		return false, nil
	}
	if v, ok := m.msCache[mid]; ok {
		return v, nil
	}
	be, err := m.backend()
	if err != nil {
		return false, err
	}
	_, found, err := be.Tracker.FindMilestone(m.ctx, mid)
	if err != nil {
		return false, err
	}
	m.msCache[mid] = found
	return found, nil
}

// run is the three phases: milestones, items, then (once every item exists)
// item bodies, notes, slice plans, milestone bodies and Related rewrites. It
// returns false when --limit left items for the next run.
func (m *migrator) run() (bool, error) {
	// phase 1: milestones
	for _, ms := range m.ms {
		mid := ms.id
		if _, ok := m.imap.Get(mid); !ok {
			ms := ms
			err := m.op("create-milestone", fmt.Sprintf("%s (%s)", mid, ms.status), func() error {
				if err := m.milestoneAdd(mid, ms); err != nil {
					if tracker.IsNoMilestones(err) {
						m.noMS[mid] = true
						m.o.Warn(fmt.Sprintf("milestone %s skipped, its items migrate without a Milestone field: %v", mid, err))
						return nil
					}
					return err
				}
				is, err := m.trackerIssue(mid)
				if err != nil {
					return err
				}
				return m.setEntry(mid, mid, jk(is.Key), is.URL)
			})
			if err != nil {
				return false, err
			}
			if !m.apply && !m.noMS[mid] {
				e := jsonx.NewObject()
				e.Set("id", mid)
				e.Set("number", "?")
				e.Set("url", "")
				e.Set("done", []any{})
				m.imap.Set(mid, e)
			}
		}
		if m.noMS[mid] {
			continue
		}
		if ms.status != "planned" {
			ms := ms
			err := m.step(mid, "status", "set", fmt.Sprintf("milestone %s status %s", mid, ms.status), func() error {
				return m.milestoneStatus(mid, ms.status)
			})
			if err != nil {
				return false, err
			}
		}
	}
	// phase 2: items
	for _, it := range m.items {
		old := it.id
		if _, ok := m.imap.Get(old); ok {
			m.record("skip", fmt.Sprintf("%s (already migrated as %s)", old, m.entryID(old)))
			continue
		}
		if m.o.Limit >= 0 && m.created >= m.o.Limit {
			m.pending++
			continue
		}
		if it.adopt > 0 {
			if err := m.adopt(it); err != nil {
				return false, err
			}
			continue
		}
		fields := []backlog.Field{}
		for _, n := range migOrder {
			if v := it.fields[n]; v != "" {
				fields = append(fields, backlog.Field{Name: n, Value: v})
			}
		}
		note := ""
		if it.milestone != "" {
			ok, err := m.milestoneAvailable(it.milestone)
			if err != nil {
				return false, err
			}
			if ok {
				fields = append(fields, backlog.Field{Name: "Milestone", Value: it.milestone})
				note = " milestone " + it.milestone
			} else if !m.noMS[it.milestone] {
				m.o.Warn(fmt.Sprintf("%s: milestone %s is not on the tracker (shipped/archived milestones are not migrated); Milestone field dropped", old, it.milestone))
			}
		}
		if len(it.unmapped) > 0 {
			note += " (Related not migrated: " + strings.Join(it.unmapped, ", ") + ")"
		}
		if len(it.unmappedDeps) > 0 {
			note += " (Depends on not migrated: " + strings.Join(it.unmappedDeps, ", ") + ")"
		}
		it, fields := it, fields
		text := fmt.Sprintf("%s → %s \"%s\" [%s]%s", old, strings.TrimSuffix(it.kind, "s"), it.title,
			strings.Join(m.labelNames(it), ", "), note)
		err := m.op("create-issue", text, func() error {
			be, err := m.backend()
			if err != nil {
				return err
			}
			in := backlog.CreateInput{Kind: it.kind, Title: it.title, Tag: it.tag, Desc: it.desc, Fields: fields, Since: it.since}
			if it.body != nil {
				in.Body, in.HasBody = []byte(*it.body), true
			}
			res, createErr := be.Create(in)
			if res.ID == "" {
				return createErr
			}
			key, ok := tracker.ParseKey(res.ID)
			if !ok {
				return fmt.Errorf("the tracker created %q, which is not an issue key", res.ID)
			}
			// Record the key before any further tracker read, so a re-run skips this item.
			if err := m.setEntry(old, backlog.KeyTag(res.Type, key), jk(key), ""); err != nil {
				return err
			}
			if createErr != nil {
				return createErr
			}
			got, err := be.Tracker.Get(m.ctx, key, false)
			if err != nil {
				return err
			}
			return m.setEntry(old, backlog.KeyTag(res.Type, key), jk(key), got.URL)
		})
		if err != nil {
			return false, err
		}
		m.created++
		it.created = true
		if !m.apply {
			e := jsonx.NewObject()
			e.Set("id", old[:1]+"?")
			e.Set("number", "?")
			e.Set("url", "")
			e.Set("done", []any{})
			m.imap.Set(old, e)
		}
	}
	if m.pending > 0 {
		return false, nil
	}
	// phase 3
	for _, it := range m.items {
		old, nid := it.id, m.entryID(it.id)
		if err := m.rewriteBody(it); err != nil {
			return false, err
		}
		for _, n := range []struct {
			kind string
			text *string
		}{{"proof", it.proof}, {"design", it.design}, {"plan", it.plan}} {
			if n.text == nil || pystr.Strip(*n.text) == "" {
				continue
			}
			n := n
			err := m.step(old, n.kind, "note", fmt.Sprintf("%s on %s", n.kind, old), func() error {
				body := *n.text
				if n.kind != "proof" {
					body = m.rewrite(body, false)
				}
				be, err := m.backend()
				if err != nil {
					return err
				}
				_, err = be.NotePut(nid, n.kind, body)
				return err
			})
			if err != nil {
				return false, err
			}
		}
		rel := it.fields["Related"]
		if rel != "" && !m.hasStep(old, "related") {
			newRel := m.rewrite(rel, false)
			var ids []string
			for _, t := range tokenMatches(rel) {
				if m.entry(t.id) != nil {
					ids = append(ids, t.id)
				}
			}
			if newRel != rel || (!m.apply && len(ids) > 0) {
				var shown []string
				for _, t := range ids {
					to := "#?"
					if m.apply {
						to = m.entryID(t)
					}
					shown = append(shown, t+" → "+to)
				}
				newRel := newRel
				err := m.step(old, "related", "rewrite", fmt.Sprintf("Related on %s: %s", old, strings.Join(shown, ", ")), func() error {
					be, err := m.backend()
					if err != nil {
						return err
					}
					_, err = be.SetField(nid, "related", newRel)
					return err
				})
				if err != nil {
					return false, err
				}
			} else if m.apply {
				if err := m.stepDone(old, "related"); err != nil {
					return false, err
				}
			}
		}
	}
	for _, ms := range m.ms {
		mid, ms := ms.id, ms
		if m.noMS[mid] {
			continue
		}
		if err := m.step(mid, "body", "set", fmt.Sprintf("plan body of milestone %s", mid), func() error {
			return m.putMilestone(mid, ms)
		}); err != nil {
			return false, err
		}
		for _, s := range ms.slices {
			step := "plan:" + s.unit
			if pystr.Strip(s.text) == "" {
				continue
			}
			s := s
			err := m.step(mid, step, "note", fmt.Sprintf("%s on %s", step, mid), func() error {
				be, err := m.backend()
				if err != nil {
					return err
				}
				is, err := m.trackerIssue(mid)
				if err != nil {
					return err
				}
				_, err = be.NotePut(is.Key.String(), step, m.rewrite(s.text, true))
				return err
			})
			if err != nil {
				return false, err
			}
		}
	}
	return true, nil
}

// rewriteBody puts the new IDs in the body of a created issue. It writes from
// the source text, not the live body: a body mapped twice would name other
// items, since old and new IDs overlap. An issue from a run that froze the
// backlog is the source by now and stays; an adopted issue keeps its own body.
func (m *migrator) rewriteBody(it *migItem) error {
	if m.frozen && !it.created || it.adopt > 0 {
		return nil
	}
	in := backlog.CreateInput{Desc: it.desc}
	if it.body != nil {
		in.Body, in.HasBody = []byte(*it.body), true
	}
	var ids []string
	for _, id := range dependsIDRe.FindAllString(in.IssueText(), -1) {
		if m.entry(id) != nil && !slices.Contains(ids, id) {
			ids = append(ids, id)
		}
	}
	if len(ids) == 0 {
		return nil
	}
	return m.step(it.id, "body", "rewrite", fmt.Sprintf("body of %s: %s", it.id, strings.Join(ids, ", ")), func() error {
		// #N, not B3: readiness reads no one-digit item ID in Depends on.
		body := mapDepends(string(in.Body), func(id string) string {
			if e := m.entry(id); e != nil {
				if n, ok := e.Get("number"); ok {
					return tracker.RefOf(fmt.Sprint(n))
				}
			}
			return id
		})
		in.Desc, in.Body = m.rewrite(in.Desc, false), []byte(m.rewrite(body, false))
		be, err := m.backend()
		if err != nil {
			return err
		}
		nid := m.entryID(it.id)
		err = be.UpdateDetail(nid, func(string) (string, error) {
			return strings.ReplaceAll(in.IssueText(), "{ID}", nid), nil
		})
		if errors.Is(err, backlog.ErrClosed) {
			return nil // closed since an earlier run: nothing reads its refs, and a refusal would block the freeze
		}
		return err
	})
}

// adopt maps an item that already has a tracker issue (a `GH: #N` tag) onto
// it instead of creating a duplicate. Only the type and size or priority
// labels are added; the issue keeps its own title and body, and the notes and Related rewrites of phase 3 run on it.
func (m *migrator) adopt(it *migItem) error {
	old, n := it.id, it.adopt
	labels := m.labelNames(it)
	text := fmt.Sprintf("%s → #%d \"%s\" [%s]", old, n, it.title, strings.Join(labels, ", "))
	err := m.op("adopt", text, func() error {
		be, err := m.backend()
		if err != nil {
			return err
		}
		got, err := be.Tracker.Get(m.ctx, tracker.NumKey(n), false)
		if err != nil {
			return err
		}
		if err := be.Tracker.EnsureLabels(m.ctx, labels, be.AutoCreate()); err != nil {
			return err
		}
		if err := be.Tracker.AddLabels(m.ctx, tracker.NumKey(n), labels, be.AutoCreate()); err != nil {
			return err
		}
		return m.setEntry(old, old[:1]+strconv.Itoa(n), jn(n), got.URL)
	})
	if err != nil {
		return err
	}
	m.created++
	if !m.apply {
		e := jsonx.NewObject()
		e.Set("id", old[:1]+strconv.Itoa(n))
		e.Set("number", jn(n))
		e.Set("url", "")
		e.Set("done", []any{})
		m.imap.Set(old, e)
	}
	return nil
}

// jk is an issue key as the map spells its number: a JSON number for a
// numbered issue, the key text for a key-based one.
func jk(k tracker.IssueKey) any {
	if n, ok := k.Number(); ok {
		return jn(n)
	}
	return k.String()
}

// jn is an int as a JSON number.
func jn(n int) json.Number { return json.Number(strconv.Itoa(n)) }

// ---- milestones: a native milestone and a tracking issue ----------------------------

// The milestone calls live on backlog.Issues (milestones.go), shared with rota
// milestone; the migrator only builds the backend and passes its inputs.

func (m *migrator) trackerIssue(mid string) (backlog.Issue, error) {
	be, err := m.backend()
	if err != nil {
		return backlog.Issue{}, err
	}
	return be.TrackerIssue(mid)
}

func (m *migrator) milestoneAdd(mid string, ms *migMilestone) error {
	be, err := m.backend()
	if err != nil {
		return err
	}
	_, err = be.MilestoneAdd(mid, ms.title, ms.summary, ms.depends, "delivery", m.o.Today())
	return err
}

func (m *migrator) milestoneStatus(mid, status string) error {
	be, err := m.backend()
	if err != nil {
		return err
	}
	_, err = be.MilestoneStatus(mid, status)
	return err
}

// putMilestone copies the milestone plan text to the tracking issue; a text
// without `id: <mid>` frontmatter is skipped with a notice.
func (m *migrator) putMilestone(mid string, ms *migMilestone) error {
	be, err := m.backend()
	if err != nil {
		return err
	}
	_, err = be.MilestonePut(mid, m.rewrite(ms.text, false))
	if errors.Is(err, backlog.ErrMilestoneText) {
		m.o.Warn(fmt.Sprintf("%s: plan body not copied (%s)", mid, err.Error()))
		return nil
	}
	return err
}

func migrateCtx(ctx context.Context) context.Context {
	if ctx == nil {
		return context.Background()
	}
	return ctx
}

// sourceName is the issues.source value that points at the tracker the items
// moved to: the adapter's provider, else a pointer to the choices.
func (m *migrator) sourceName() string {
	if p, ok := m.tr.(interface{ Provider() string }); ok {
		if name := p.Provider(); name == "github" || name == "gitlab" || name == "itsaplan" {
			return name
		}
	}
	return "github|gitlab"
}
