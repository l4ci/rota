package backlog

import (
	"errors"
	"github.com/l4ci/rota/internal/itemid"
	ms "github.com/l4ci/rota/internal/milestone"
	"os"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/l4ci/rota/internal/fsio"
	"github.com/l4ci/rota/internal/pystr"
	"github.com/l4ci/rota/internal/rotatree"
	"github.com/l4ci/rota/internal/section"
	"github.com/l4ci/rota/internal/status"
	"github.com/l4ci/rota/internal/strutil"
)

// Row is one open item as the listing views (the backlog, todo-by-milestone and
// find-milestone-for-items views) read it.
type Row struct {
	ID      string // data spelling: "B07" in file mode, "12" in issue mode, "repo:12" in umbrella issue mode
	Key     string // identity inside Related cells: "B07", and "F12" for issue 12
	Repo    string // umbrella issue mode: the owning sub-repo; "" otherwise
	Number  int    // issue mode: the issue number
	Type    string // "B" | "F" | "T"
	Tag     string
	Title   string
	Section string // "Bugs" | "Features" | "Tasks"
	Raw     string // the bullet line, "- **[B07] ..." (what --grep searches)
	Fields  Fields
	OnHold  bool // issue mode: carries the configured hold label
}

// issueRows is Rows for the tracker backends over their open items, each
// naming its sub-repo when umbrella.
func issueRows(items []Item, umbrella bool, onHold string) []Row {
	var rows []Row
	for _, it := range items {
		r := Row{ID: it.ID, Key: it.Key(), Number: it.Number, Type: it.Type, Tag: it.Tag,
			Title: it.Title, Section: sectionOfLetter(it.Type), Raw: it.Line, Fields: it.Fields,
			OnHold: onHold != "" && it.HasLabel(onHold)}
		if umbrella {
			r.Repo = it.Fields.Get("repos")
		}
		rows = append(rows, r)
	}
	return rows
}

// OpenRows lists the open items of be in section order. md is the file-mode
// backlog, used to preserve its active titles (including completed bullets);
// issue titles come from rows. ok is false when no BACKLOG.md exists in file mode.
func OpenRows(be Backend) (rows []Row, md string, ok bool, err error) {
	rows, err = be.Rows()
	if errors.Is(err, ErrNotFound) {
		return nil, "", false, nil
	}
	if err != nil {
		return nil, "", false, err
	}
	if f, isFile := be.(*File); isFile {
		if md, err = f.Markdown(0); err != nil {
			return nil, "", false, err
		}
	}
	return rows, md, true, nil
}

// matchesActive applies the same spelling and repo rules to active titles and
// table membership. Unqualified issue refs belong to the stream's repo, or all
// repos when the stream has none; qualified refs name their own repo.
func (r Row) matchesActive(id, repo string) bool {
	if r.Number == 0 {
		return r.ID == id // file ids and key-based trackers use exact spellings
	}
	if !r.IssueMatches(map[string]bool{id: true}) {
		return false
	}
	qualified := strings.Contains(id, ":") || strings.Index(id, "#") > 0
	return qualified || r.Repo == "" || repo == "" || repo == r.Repo
}

// IssueMatches is whether r is one of the wanted references, in every
// spelling an issue answers to: "12", "#12", "F12" and, in an umbrella,
// "repo:12", "repo:F12", "repo:#12" and "repo#12".
func (r Row) IssueMatches(wanted map[string]bool) bool {
	n := strconv.Itoa(r.Number)
	if wanted[r.ID] || wanted[r.Key] || wanted["#"+n] {
		return true
	}
	if r.Repo == "" {
		return false
	}
	return wanted[n] || wanted[r.Repo+":"+r.Key] || wanted[r.Repo+":#"+n] || wanted[r.Repo+"#"+n]
}

// IDsByMilestone is the todo-by-milestone view: the open items tagged with mid, in
// backlog order. A multi-valued "Milestone: M01, M03" matches either.
func IDsByMilestone(rows []Row, mid string) []string {
	ids := []string{}
	for _, r := range rows {
		if r.inMilestone(mid) {
			ids = append(ids, r.ID)
		}
	}
	return ids
}

func (r Row) inMilestone(mid string) bool {
	return slices.Contains(ms.IDs(r.Fields.Get("milestone")), mid)
}

// MilestoneRows is the open items of milestone mid, in backlog order. A
// milestone spans every sub-repo of an umbrella, and so do its status writes:
// this read covers them all, whatever --repo or the working directory says.
func MilestoneRows(be Backend, mid string) (rows []Row, err error) {
	if u, ok := be.(*Umbrella); ok {
		rows, err = u.rowsOf(u.repoNames())
	} else {
		rows, _, _, err = OpenRows(be)
	}
	return slices.DeleteFunc(rows, func(r Row) bool { return !r.inMilestone(mid) }), err
}

// MilestonesFor is the find-milestone-for-items view: the milestones the wanted
// items are tagged with, unique and numerically sorted. match says whether a
// row is one of the wanted items. Unknown or untagged items add nothing.
func MilestonesFor(rows []Row, match func(Row) bool) []string {
	set := map[string]bool{}
	for _, r := range rows {
		if !match(r) {
			continue
		}
		for _, m := range ms.IDs(r.Fields.Get("milestone")) {
			set[m] = true
		}
	}
	out := make([]string, 0, len(set))
	for m := range set {
		out = append(out, m)
	}
	num := func(m string) int { n, _ := itemid.Atoi(m[1:]); return n }
	sort.Slice(out, func(i, j int) bool {
		if a, b := num(out[i]), num(out[j]); a != b {
			return a < b
		}
		return out[i] < out[j]
	})
	return out
}

// ---- rota backlog list -----------------------------------------------------------

// Active is one active stream, as the backlog view reads status.json.
type Active struct {
	Branch    string
	Repo      string
	Items     []string
	StartedAt string
}

// InProgress is one row of the In Progress table.
type InProgress struct {
	ID, Type, Title, Branch, StartedAt, Repo string
}

// ListRow is one row of the Bugs, Features or Tasks table.
type ListRow struct {
	Row
	Related   string // the Related field without its trailing dots
	Milestone string // "M01, M03", "" when untagged
}

// Listing is what rota backlog list shows.
type Listing struct {
	InProgress []InProgress
	Bugs       []ListRow
	Features   []ListRow
	Tasks      []ListRow
	Clusters   [][]string // item IDs, data spelling

	text        string
	clusterKeys [][]string
	titles      map[string]string
	outIDs      map[string]string
}

var (
	progressTitleRe = regexp.MustCompile(`\]` + sp + `+([^.]+?)\.`)
	idInRelatedRe   = itemid.BracketedIDRe
)

// titleOf preserves file-mode titles: the text between the ID and the first
// "." of the item's bullet, including its [tag]; "?" when the ID has no bullet
// or no ".". Completed bullets still supply titles for active file items.
func titleOf(md, id string) string {
	m := boldRef(id).FindString(md)
	if m == "" {
		return "?"
	}
	t := progressTitleRe.FindStringSubmatch(m)
	if t == nil {
		return "?"
	}
	return pystr.Strip(t[1])
}

// BuildListing assembles rota backlog list. Items that are active appear only in
// In Progress. grep, when non-empty, keeps the Bugs, Features and Tasks rows
// whose bullet contains it, case-insensitively, and the clusters with a member
// that matched; In Progress is never filtered.
func BuildListing(rows []Row, md string, active []Active, grep string) *Listing {
	l := &Listing{Clusters: [][]string{}}
	activeRows := map[int]bool{}
	for _, e := range active {
		for _, id := range e.Items {
			p := InProgress{ID: id, Type: itemid.ItemType(id), Title: "?",
				Branch: e.Branch, StartedAt: e.StartedAt, Repo: e.Repo}
			if md != "" {
				p.Title = titleOf(md, id)
			}
			found := false
			for i, r := range rows {
				if !r.matchesActive(id, e.Repo) {
					continue
				}
				activeRows[i] = true
				if !found {
					if md == "" {
						p.Title = r.Title
					}
					if p.Type == "" {
						p.Type = r.Type
					}
					found = true
				}
			}
			l.InProgress = append(l.InProgress, p)
		}
	}
	pat := strings.ToLower(grep)
	match := func(r Row) bool { return pat == "" || strings.Contains(strings.ToLower(r.Raw), pat) }

	prio := map[string]int{"P0": 0, "P1": 1, "P2": 2}
	size := map[string]int{"Cosmetic": 0, "Minor": 1, "Major": 2}
	rank := func(m map[string]int, tag string) int {
		if n, ok := m[tag]; ok {
			return n
		}
		return 3
	}
	for i, r := range rows {
		if activeRows[i] || !match(r) {
			continue
		}
		lr := ListRow{Row: r, Related: strings.TrimRight(r.Fields.Get("related"), "."),
			Milestone: strings.Join(ms.IDs(r.Fields.Get("milestone")), ", ")}
		switch r.Section {
		case "Bugs":
			l.Bugs = append(l.Bugs, lr)
		case "Features":
			l.Features = append(l.Features, lr)
		default:
			l.Tasks = append(l.Tasks, lr)
		}
	}
	sort.SliceStable(l.Bugs, func(i, j int) bool { return rank(prio, l.Bugs[i].Tag) < rank(prio, l.Bugs[j].Tag) })
	sort.SliceStable(l.Features, func(i, j int) bool { return rank(size, l.Features[i].Tag) < rank(size, l.Features[j].Tag) })

	l.cluster(rows, match)
	l.render(active, grep)
	return l
}

// cluster finds the connected components of the Related graph, over every
// open item, active ones included.
func (l *Listing) cluster(rows []Row, match func(Row) bool) {
	// An umbrella's sub-repos number their items independently and Related
	// names items of the same sub-repo, so identity is the key plus the repo.
	// It sorts by key first, as the old helper's bare IDs did.
	ident := func(key, repo string) string { return key + "\x00" + repo }
	title := map[string]string{}
	outID := map[string]string{}
	for _, r := range rows {
		id := ident(r.Key, r.Repo)
		title[id], outID[id] = r.Title, r.ID
	}
	adj := map[string]map[string]bool{}
	link := func(a, b string) {
		if adj[a] == nil {
			adj[a] = map[string]bool{}
		}
		adj[a][b] = true
	}
	for _, r := range rows {
		self := ident(r.Key, r.Repo)
		for _, m := range idInRelatedRe.FindAllStringSubmatch(strings.TrimRight(r.Fields.Get("related"), "."), -1) {
			other := ident(m[1], r.Repo)
			if _, ok := title[other]; ok && other != self {
				link(self, other)
				link(other, self)
			}
		}
	}
	keys := strutil.SortedKeys(title)
	seen := map[string]bool{}
	var comps [][]string
	for _, k := range keys {
		if seen[k] {
			continue
		}
		var comp []string
		queue := []string{k}
		for len(queue) > 0 {
			n := queue[len(queue)-1]
			queue = queue[:len(queue)-1]
			if seen[n] {
				continue
			}
			seen[n] = true
			comp = append(comp, n)
			for nb := range adj[n] {
				queue = append(queue, nb)
			}
		}
		if len(comp) >= 2 {
			sort.Strings(comp)
			comps = append(comps, comp)
		}
	}
	sort.SliceStable(comps, func(i, j int) bool { return comps[i][0] < comps[j][0] })
	matched := map[string]bool{}
	for _, r := range rows {
		if match(r) {
			matched[ident(r.Key, r.Repo)] = true
		}
	}
	var kept [][]string
	for _, c := range comps {
		for _, k := range c {
			if matched[k] {
				kept = append(kept, c)
				break
			}
		}
	}
	comps = kept
	l.clusterKeys = comps
	l.titles, l.outIDs = title, outID
	for _, c := range comps {
		ids := make([]string, len(c))
		for i, k := range c {
			ids[i] = outID[k]
		}
		l.Clusters = append(l.Clusters, ids)
	}
}

// Text is the backlog view's Markdown, byte for byte.
func (l *Listing) Text() string { return l.text }

// Summary is the data behind `rota summary`: counts, active work, recent
// closures, milestones, topic indexes and the archive size. cli renders it.
type Summary struct {
	Bugs, Features, Tasks int
	Active                []SummaryActive
	Recent                []Item // the last closed items, at most 3
	Milestones            []SummaryMilestone
	Topics                []SummaryTopics // Knowledge, then Decisions; absent when the file has no topics
	Archive               int             // older items in ARCHIVE.md; 0 when none
}

// SummaryActive is one in-flight entry of status.json.
type SummaryActive struct {
	Items            []string
	Branch, Worktree string
	Repo             string
	Since            string // the start date, YYYY-MM-DD
}

// SummaryMilestone is an active milestone.
type SummaryMilestone struct{ ID, Title string }

// SummaryTopics is the topic index of a KNOWLEDGE.md or DECISIONS.md.
type SummaryTopics struct {
	Key, Label string
	Count      int
	Shown      []string // the first few topic names
}

// SummaryInputs is everything BuildSummary counts: the items (open and
// closed), the in-flight status entries, the milestones and the text of the
// knowledge, decisions and archive files ("" when a file is absent).
type SummaryInputs struct {
	Items                         []Item
	Active                        []status.Entry
	Milestones                    []ms.Entry
	Knowledge, Decisions, Archive string
}

// LoadSummaryInputs reads the summary inputs of the project at root. Milestones
// are read only in file mode; issue mode keeps them in the tracker. A missing
// knowledge, decisions or archive file is an empty input; an unreadable one
// and a milestone listing failure are returned.
func LoadSummaryInputs(root string, items []Item, fileMode bool) (SummaryInputs, error) {
	in := SummaryInputs{Items: items, Active: status.Entries(root)}
	if fileMode {
		list, err := ms.List(root)
		if err != nil {
			return SummaryInputs{}, err
		}
		in.Milestones = list
	}
	for _, r := range []struct {
		name string
		dst  *string
	}{{rotatree.KnowledgeFile, &in.Knowledge}, {rotatree.DecisionsFile, &in.Decisions}, {rotatree.ArchiveFile, &in.Archive}} {
		text, err := fsio.ReadUserText(rotatree.File(root, r.name))
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return SummaryInputs{}, err
		}
		*r.dst = text
	}
	return in, nil
}

// BuildSummary counts the summary of in. It reads no files.
func BuildSummary(in SummaryInputs) Summary {
	var sm Summary
	var closed []Item
	for _, it := range in.Items {
		if it.Closed {
			closed = append(closed, it)
			continue
		}
		switch it.Type {
		case "B":
			sm.Bugs++
		case "F":
			sm.Features++
		case "T":
			sm.Tasks++
		}
	}
	for _, e := range in.Active {
		sm.Active = append(sm.Active, SummaryActive{Items: e.Items, Branch: e.Branch, Worktree: e.Worktree, Repo: e.Repo, Since: first10(e.StartedAt)})
	}
	sm.Recent = closed[:min(3, len(closed))]
	for _, m := range in.Milestones {
		if m.Status == "active" {
			sm.Milestones = append(sm.Milestones, SummaryMilestone{m.ID, m.Title})
		}
	}
	for _, k := range []struct{ label, key, text string }{{"Knowledge", "knowledge", in.Knowledge}, {"Decisions", "decisions", in.Decisions}} {
		if t, ok := summaryTopics(k.text); ok {
			t.Key, t.Label = k.key, k.label
			sm.Topics = append(sm.Topics, t)
		}
	}
	for _, l := range pystr.Splitlines(in.Archive) {
		if strings.HasPrefix(l, "- ~~") {
			sm.Archive++
		}
	}
	return sm
}

// summaryTopics lists the ## sections of text; ok is false for empty text or
// text with no topics.
func summaryTopics(text string) (SummaryTopics, bool) {
	var names []string
	for _, t := range section.Topics(text) {
		names = append(names, t.Name)
	}
	if len(names) == 0 {
		return SummaryTopics{}, false
	}
	return SummaryTopics{Count: len(names), Shown: names[:min(4, len(names))]}, true
}

func first10(s string) string { return strutil.Clip(s, 10) }

// render builds the Markdown the backlog view prints, line by line as the helper
// does: each out entry is one joined segment, and a heading carries its own
// trailing newline.
func (l *Listing) render(active []Active, grep string) {
	var out []string
	if len(active) > 0 {
		showRepo := false
		for _, e := range active {
			showRepo = showRepo || e.Repo != ""
		}
		out = append(out, "### In Progress\n")
		if showRepo {
			out = append(out, "| ID | Title | Branch | Repo | Started |", "|----|-------|--------|------|---------|")
		} else {
			out = append(out, "| ID | Title | Branch | Started |", "|----|-------|--------|---------|")
		}
		for _, p := range l.InProgress {
			if showRepo {
				out = append(out, "| "+p.ID+" | "+p.Title+" | "+p.Branch+" | "+p.Repo+" | "+first10(p.StartedAt)+" |")
			} else {
				out = append(out, "| "+p.ID+" | "+p.Title+" | "+p.Branch+" | "+first10(p.StartedAt)+" |")
			}
		}
		out = append(out, "")
	}
	table := func(label string, rows []ListRow, headers []string, cells func(ListRow) []string) {
		if len(rows) == 0 {
			return
		}
		showMS := false
		for _, r := range rows {
			showMS = showMS || r.Milestone != ""
		}
		if showMS {
			headers = append(append([]string{}, headers...), "Milestone")
		}
		out = append(out, "### "+label+"\n", "| "+strings.Join(headers, " | ")+" |",
			"|"+strings.TrimSuffix(strings.Repeat("----|", len(headers)), "|")+"|")
		for _, r := range rows {
			c := cells(r)
			if showMS {
				c = append(c, r.Milestone)
			}
			out = append(out, "| "+strings.Join(c, " | ")+" |")
		}
		out = append(out, "")
	}
	title := func(r ListRow) string {
		if r.OnHold {
			return r.Title + " (on hold)"
		}
		return r.Title
	}
	table("Bugs", l.Bugs, []string{"ID", "Prio", "Title", "Related"},
		func(r ListRow) []string { return []string{r.ID, r.Tag, title(r), r.Related} })
	table("Features", l.Features, []string{"ID", "Size", "Title", "Related"},
		func(r ListRow) []string { return []string{r.ID, r.Tag, title(r), r.Related} })
	table("Tasks", l.Tasks, []string{"ID", "Title", "Related"},
		func(r ListRow) []string { return []string{r.ID, title(r), r.Related} })
	if len(l.clusterKeys) > 0 {
		out = append(out, "### Clusters\n")
		for _, c := range l.clusterKeys {
			sep := ", "
			if len(c) == 2 {
				sep = " \u2194 "
			}
			parts := make([]string, len(c))
			for i, k := range c {
				key, _, _ := strings.Cut(k, "\x00")
				parts[i] = "[" + key + "] " + l.titles[k]
			}
			out = append(out, "- "+strings.Join(parts, sep))
		}
		out = append(out, "")
	}
	if len(active) == 0 && len(l.Bugs) == 0 && len(l.Features) == 0 && len(l.Tasks) == 0 {
		if grep != "" {
			out = append(out, "No matches for pattern '"+grep+"'.")
		} else {
			out = append(out, "Backlog empty. Run /rota-capture to add items.")
		}
	}
	l.text = strings.Join(out, "\n") + "\n"
}
