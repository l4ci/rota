package backlog

import (
	"context"
	"errors"
	"fmt"
	"github.com/l4ci/rota/internal/itemid"
	"regexp"
	"slices"
	"sort"
	"strings"

	"github.com/l4ci/rota/internal/blockedby"
	"github.com/l4ci/rota/internal/config"
	"github.com/l4ci/rota/internal/frontmatter"
	"github.com/l4ci/rota/internal/labels"
	"github.com/l4ci/rota/internal/marker"
	ms "github.com/l4ci/rota/internal/milestone"
	"github.com/l4ci/rota/internal/pystr"
	"github.com/l4ci/rota/internal/strutil"
	"github.com/l4ci/rota/internal/tracker"
)

// Milestones in issue mode (ported from the retired Python IssueBackend's milestone block): a
// milestone is a native milestone plus a tracking issue labelled
// milestone-tracker, whose body is the milestone plan, whose status:<s>
// label is the milestone status, and whose comments carry the slice plans
// (`plan:S<NN>` notes). rota milestone and rota plan use this, and so does the
// issue migration.

// MilestoneTracker is the part of tracker.Adapter the milestone calls need on
// top of Tracker: the native milestones.
type MilestoneTracker interface {
	Tracker
	Milestones(ctx context.Context, state string) ([]tracker.Milestone, error)
	CreateMilestone(ctx context.Context, title, description string) (int, error)
	EditMilestone(ctx context.Context, number int, e tracker.MilestoneEdit) error
}

// ErrMilestoneText is wrapped by MilestonePut when the text lacks frontmatter
// with `id: <mid>`.
var ErrMilestoneText = errors.New("milestone text needs frontmatter with its id")

// MilestoneStatuses are the legal milestone statuses.
var MilestoneStatuses = labels.MilestoneStatuses()

const msStatusPrefix = labels.StatusPrefix

var (
	sliceUnitRe = regexp.MustCompile(`\Aplan:(S\p{Nd}+)\z`)
)

func (b *Issues) warn(msg string) {
	if b.Warn != nil {
		b.Warn(msg)
	}
}

func (b *Issues) milestoneTracker() (MilestoneTracker, error) {
	return capability[MilestoneTracker](b, noMilestoneSupport)
}

// selectNativeMilestone prefers the issue's assigned title, otherwise the first
// milestone with mid's parsed ID, with non-closed milestones before closed ones.
// Equal-state matches keep the tracker's order.
func selectNativeMilestone(found []tracker.Milestone, mid, assignedTitle string) *tracker.Milestone {
	for i := range found {
		if assignedTitle != "" && found[i].Title == assignedTitle {
			return &found[i]
		}
	}
	var best *tracker.Milestone
	for i := range found {
		id, _, ok := ms.ParseTitle(found[i].Title)
		if !ok || id != mid {
			continue
		}
		if best == nil || (best.State == "closed" && found[i].State != "closed") {
			best = &found[i]
		}
	}
	return best
}

// nativeStateOf is the native milestone state a tracking-issue status maps to.
func nativeStateOf(status string) string {
	if status == "shipped" || status == "archived" {
		return "closed"
	}
	return "open"
}

// highestMilestoneNumber is the highest NN over the M<NN> title prefixes of
// found, 0 when none parses.
func highestMilestoneNumber(found []tracker.Milestone) int {
	highest := 0
	for _, nm := range found {
		if id, _, ok := ms.ParseTitle(nm.Title); ok {
			if n, err := itemid.Atoi(id[1:]); err == nil {
				highest = max(highest, n)
			}
		}
	}
	return highest
}

// trackingIssues is {MNN: issue} for every tracking issue, open and closed.
// The lowest open number wins per MNN (the lowest closed when none is open);
// duplicates are reported through Warn.
func (b *Issues) trackingIssues() (map[string]Issue, error) {
	return b.lookupTrackingIssues(false, b.warn)
}

// lookupTrackingIssues shares selection while preserving the callers' policies:
// normal milestone reads warn on duplicates; sub-milestone creation re-checks
// labels returned by the home tracker and stays silent about duplicates.
func (b *Issues) lookupTrackingIssues(recheckLabel bool, warn func(string)) (map[string]Issue, error) {
	tr, err := b.tracker()
	if err != nil {
		return nil, err
	}
	label := config.Label(b.Cfg, "milestoneTracker")
	list, err := tr.List(b.ctx(), tracker.ListFilter{State: "all", Labels: []string{label}})
	if err != nil {
		return nil, err
	}
	groups := map[string][]Issue{}
	var order []string
	for _, is := range list {
		if recheckLabel && !tracker.HasLabel(tr, is.Labels, label) {
			continue
		}
		if id, _, ok := ms.ParseTitle(is.Title); ok {
			if _, seen := groups[id]; !seen {
				order = append(order, id)
			}
			groups[id] = append(groups[id], is)
		}
	}
	out := map[string]Issue{}
	for _, mid := range order {
		g := groups[mid]
		sort.SliceStable(g, func(i, j int) bool { return trackerBefore(g[i], g[j]) })
		out[mid] = g[0]
		if len(g) > 1 && warn != nil {
			keys := make([]tracker.IssueKey, len(g))
			for i, is := range g {
				keys[i] = is.Key
			}
			tracker.SortKeys(keys)
			var parts []string
			for _, k := range keys {
				parts = append(parts, k.Ref())
			}
			warn(fmt.Sprintf("%d tracking issues carry %s (%s); using %s", len(g), mid, strings.Join(parts, ", "), g[0].Key.Ref()))
		}
	}
	return out, nil
}

// trackerBefore orders tracking issues: open before closed, then lower key.
func trackerBefore(a, b Issue) bool {
	if (a.State == "open") != (b.State == "open") {
		return a.State == "open"
	}
	return tracker.CompareKeys(a.Key, b.Key) < 0
}

// TrackerIssue is the tracking issue of milestone mid; the error wraps
// ErrNotFound when there is none.
func (b *Issues) TrackerIssue(mid string) (Issue, error) {
	all, err := b.trackingIssues()
	if err != nil {
		return Issue{}, err
	}
	is, ok := all[mid]
	if !ok {
		return Issue{}, errf(ErrNotFound, "milestone %s not found on the issue tracker", mid)
	}
	return is, nil
}

// NextMilestoneID is MNN with NN one above the highest M<digits> title prefix
// over every native milestone.
func (b *Issues) NextMilestoneID() (string, error) {
	mt, err := b.milestoneTracker()
	if err != nil {
		return "", err
	}
	found, err := mt.Milestones(b.ctx(), "all")
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("M%02d", highestMilestoneNumber(found)+1), nil
}

// milestoneHeld reports which halves of milestone mid the tracker already has,
// so an add that stopped between its two writes can finish. Only an open native
// milestone titled native, and one open tracking issue of that title in it,
// count as that add's work; anything else that carries mid is refused.
func (b *Issues) milestoneHeld(mt MilestoneTracker, mid, native string) (hasNative, hasIssue bool, err error) {
	found, err := mt.Milestones(b.ctx(), "all")
	if err != nil {
		return false, false, err
	}
	issues, err := mt.List(b.ctx(), tracker.ListFilter{State: "all", Labels: []string{config.Label(b.Cfg, "milestoneTracker")}})
	if err != nil {
		return false, false, err
	}
	var held []string
	ours := true
	for _, m := range found {
		if id, _, ok := ms.ParseTitle(m.Title); ok && id == mid {
			held = append(held, fmt.Sprintf("%s native milestone %q", m.State, m.Title))
			ours = ours && !hasNative && m.Title == native && m.State != "closed"
			hasNative = true
		}
	}
	for _, is := range issues {
		if id, _, ok := ms.ParseTitle(is.Title); ok && id == mid {
			held = append(held, fmt.Sprintf("%s tracking issue %s %q in milestone %q", is.State, is.Key.Ref(), is.Title, is.Milestone))
			ours = ours && !hasIssue && is.Title == native && is.State != "closed" && is.Milestone == native
			hasIssue = true
		}
	}
	if !ours {
		return false, false, &RefusedError{BlockedBy: blockedby.Ambiguous,
			Msg:  fmt.Sprintf("milestone %s is already on the tracker and is not one unfinished %q: %s", mid, native, strings.Join(held, "; ")),
			Hint: "rename or delete what should not carry " + mid + " on the tracker, then retry"}
	}
	return hasNative, hasIssue, nil
}

// MilestoneAdd creates the native milestone and its tracking issue and
// returns the ID. An empty mid mints the next one; a given mid creates only
// what an earlier, interrupted add left out.
func (b *Issues) MilestoneAdd(mid, title, summary string, depends []string, kind, today string) (string, error) {
	if err := ms.CheckKind(kind); err != nil {
		return "", err
	}
	mt, err := b.milestoneTracker()
	if err != nil {
		return "", err
	}
	minted := mid == ""
	if minted {
		if mid, err = b.NextMilestoneID(); err != nil {
			return "", err
		}
	}
	// Probe the title before anything is created: a refusal after the native
	// milestone exists leaves an orphan that NextMilestoneID still counts.
	stub, err := ms.StubOn(mid, title, summary, depends, today)
	if err != nil {
		return "", err
	}
	native := ms.Title(mid, title)
	var hasNative, hasIssue bool
	if !minted {
		if hasNative, hasIssue, err = b.milestoneHeld(mt, mid, native); err != nil {
			return "", err
		}
	}
	if hasIssue {
		return mid, nil
	}
	labels := []string{config.Label(b.Cfg, "milestoneTracker"), msStatusPrefix + "planned"}
	if err := mt.EnsureLabels(b.ctx(), labels, b.AutoCreate()); err != nil {
		return "", err
	}
	if !hasNative {
		if _, err := mt.CreateMilestone(b.ctx(), native, oneLine(summary)); err != nil {
			return "", err
		}
	}
	body := RenderFieldsBlock(ms.WithKind(stub, kind),
		[]string{"Depends"}, map[string]string{"Depends": strings.Join(depends, ", ")})
	if _, err := mt.Create(b.ctx(), native, body, labels, native); err != nil {
		return "", err
	}
	return mid, nil
}

func (b *Issues) msStatusOf(is Issue) string {
	for _, name := range is.Labels {
		for _, status := range MilestoneStatuses {
			if tracker.HasLabel(b.Tracker, []string{name}, msStatusPrefix+status) {
				return status
			}
		}
	}
	if is.State == "closed" {
		if is.StateReason == tracker.CloseNotPlanned {
			return "archived"
		}
		return "shipped"
	}
	return "planned"
}

// MilestoneList is every milestone in ID order. ready is true when each
// dependency is shipped.
func (b *Issues) MilestoneList() ([]ms.Entry, error) {
	all, err := b.trackingIssues()
	if err != nil {
		return nil, err
	}
	ids := strutil.SortedKeys(all)
	rows := []ms.Entry{}
	for _, id := range ids {
		is := all[id]
		_, block, _ := ParseFieldsBlock(is.Body)
		_, rest, _ := ms.ParseTitle(is.Title)
		title := rest
		if title == "" {
			title = is.Title
		}
		r := ms.Entry{ID: id, Title: pystr.Strip(title), Status: b.msStatusOf(is), Depends: ms.IDs(block["Depends"])}
		if r.Depends == nil {
			r.Depends = []string{}
		}
		rows = append(rows, r)
	}
	ms.MarkReady(rows)
	return rows, nil
}

// MilestoneShow is the milestone plan text: the issue body without its
// fields block, trailing newlines trimmed.
func (b *Issues) MilestoneShow(mid string) (string, error) {
	if err := ms.CheckID(mid); err != nil {
		return "", err
	}
	is, err := b.TrackerIssue(mid)
	if err != nil {
		return "", err
	}
	return milestonePlanText(is.Body), nil
}

// milestonePlanText is the plan text of a tracking issue body: the body
// without its fields block and child list, trailing newlines trimmed.
func milestonePlanText(body string) string {
	text, _, _ := ParseFieldsBlock(body)
	text, _, _ = ms.SplitChildren(text)
	return strings.TrimRight(text, "\n")
}

// MilestoneStatus moves milestone mid to planned, active, shipped or
// archived: it swaps the status label, syncs the body frontmatter, closes
// (shipped: completed, archived: not planned) or reopens the tracking issue,
// and does the same to the native milestone. It reports whether it wrote
// anything, also when a later write fails.
func (b *Issues) MilestoneStatus(mid, status string) (bool, error) {
	if !slices.Contains(MilestoneStatuses, status) {
		return false, errf(ErrInvalid, "status must be one of: %s", strings.Join(MilestoneStatuses, " "))
	}
	mt, err := b.milestoneTracker()
	if err != nil {
		return false, err
	}
	is, err := b.TrackerIssue(mid)
	if err != nil {
		return false, err
	}
	changed := false
	summary := ""
	if status == "shipped" && (is.State != "closed" || is.StateReason != tracker.CloseCompleted) {
		children, err := b.closedIn(is.Milestone)
		if err != nil {
			return changed, err
		}
		var closed []string
		for _, child := range children {
			closed = append(closed, ms.ClosedItemBullet(child.Key.Ref(), oneLine(child.Title), ""))
		}
		if b.ClosedElsewhere != nil {
			more, err := b.ClosedElsewhere(mid)
			if err != nil {
				return changed, err
			}
			closed = append(closed, more...)
		}
		summary = ms.ShippedSummary(is.Body, closed) + "\n" + marker.Line("shipped")
	}
	n := is.Key
	label := msStatusPrefix + status
	var stale []string
	for _, l := range is.Labels {
		_, statusLabel := tracker.LabelsFor(b.Tracker).CutPrefix(l, msStatusPrefix)
		if statusLabel && !tracker.HasLabel(b.Tracker, []string{l}, label) {
			stale = append(stale, l)
		}
	}
	if !tracker.HasLabel(b.Tracker, is.Labels, label) {
		if err := mt.AddLabels(b.ctx(), n, []string{label}, b.AutoCreate()); err != nil {
			return changed, err
		}
		changed = true
	}
	if len(stale) > 0 {
		if err := mt.RemoveLabels(b.ctx(), n, stale); err != nil {
			return changed, err
		}
		changed = true
	}
	wrote, err := b.editBody(n, is.Body, func(d *BodyDoc) (bool, error) {
		newText, _ := frontmatter.UpdateField(d.Text, "status", status)
		if newText == d.Text {
			return false, nil
		}
		d.Text = newText
		return true, nil
	})
	if err != nil {
		return changed, err
	}
	changed = changed || wrote
	want := nativeStateOf(status)
	wantClosed := want == "closed"
	reason := tracker.CloseCompleted
	if status == "archived" {
		reason = tracker.CloseNotPlanned
	}
	if is.State == "closed" && (!wantClosed || is.StateReason != reason) {
		if err := mt.Reopen(b.ctx(), n); err != nil {
			return changed, err
		}
		is.State = "open"
		changed = true
	}
	if wantClosed && is.State == "open" {
		if err := mt.Close(b.ctx(), n, reason, summary); err != nil {
			return changed, err
		}
		changed = true
	}
	nm, err := b.nativeMilestone(mt, mid, is)
	if err != nil {
		return changed, err
	}
	if nm != nil && nm.State != want {
		if err := mt.EditMilestone(b.ctx(), nm.Number, tracker.MilestoneEdit{State: &want}); err != nil {
			return changed, err
		}
		changed = true
	}
	return changed, nil
}

// closedIn is the closed items of the native milestone called title, by issue
// number; none when title is empty.
func (b *Issues) closedIn(title string) ([]Issue, error) {
	if title == "" {
		return nil, nil
	}
	found, err := b.Tracker.List(b.ctx(), tracker.ListFilter{State: "closed", Milestone: title})
	if err != nil {
		return nil, err
	}
	out := slices.DeleteFunc(b.itemsOf(found), func(is Issue) bool { return is.Milestone != title || is.State != "closed" })
	sortByKey(out)
	return out, nil
}

// nativeMilestone is the native milestone of mid: the issue's own, else the
// one whose title starts with mid, open ones first.
func (b *Issues) nativeMilestone(mt MilestoneTracker, mid string, is Issue) (*tracker.Milestone, error) {
	found, err := mt.Milestones(b.ctx(), "all")
	if err != nil {
		return nil, err
	}
	return selectNativeMilestone(found, mid, is.Milestone), nil
}

// MilestonePut replaces the milestone plan text of the tracking issue. The
// text must carry frontmatter with `id: <mid>` (else ErrMilestoneText);
// `status` follows the label and `depends`, when present, updates the
// Depends field. It reports whether the plan text (as MilestoneShow reads
// it) changed.
func (b *Issues) MilestonePut(mid, text string) (bool, error) {
	return b.writePlan(mid, func(string) (string, bool, error) { return text, true, nil })
}

// MilestoneUpdate re-reads the tracking issue and applies fn to its plan text
// (as MilestoneShow reads it) inside the body edit, then writes like
// MilestonePut. Nothing is written when fn returns the text it was given. The
// tracker has no lock, so an edit landing between the read and the write is
// still lost.
func (b *Issues) MilestoneUpdate(mid string, fn func(old string) (string, error)) (bool, error) {
	return b.writePlan(mid, func(body string) (string, bool, error) {
		old := milestonePlanText(body)
		next, err := fn(old)
		if err != nil || next == old {
			return "", false, err
		}
		return next, true, nil
	})
}

// writePlan reads mid's tracking issue and, in one body edit, replaces its plan
// text with what plan returns for the body read; ok false leaves it alone.
func (b *Issues) writePlan(mid string, plan func(body string) (text string, ok bool, err error)) (bool, error) {
	if err := ms.CheckID(mid); err != nil {
		return false, err
	}
	is, err := b.TrackerIssue(mid)
	if err != nil {
		return false, err
	}
	if _, err := b.milestoneTracker(); err != nil {
		return false, err
	}
	newBody := is.Body
	_, err = b.editBody(is.Key, is.Body, func(d *BodyDoc) (bool, error) {
		text, ok, err := plan(is.Body)
		if err != nil || !ok {
			return false, err
		}
		text, err = ms.PrepareText(mid, text, b.msStatusOf(is))
		if err != nil {
			return false, errf(ErrMilestoneText, "%s", err)
		}
		fm, _ := frontmatter.Parse(text)
		_, children, _ := ms.SplitChildren(d.Text)
		if _, has := fm["depends"]; has {
			if _, ok := d.Fields["Depends"]; !ok {
				d.Order = append(d.Order, "Depends")
			}
			d.Fields["Depends"] = strings.Join(ms.DependsOf(fm), ", ")
		}
		d.Text = ms.JoinChildren(text, children)
		newBody = RenderFieldsBlock(d.Text, d.Order, d.Fields)
		return true, nil
	})
	if err != nil {
		return false, err
	}
	return ms.NormalizeText(milestonePlanText(is.Body)) != ms.NormalizeText(milestonePlanText(newBody)), nil
}

// ChildSync is the outcome of SyncMilestoneChildren: whether the tracking
// issue's child list changed, and the refs it gained and lost.
type ChildSync struct {
	Changed        bool
	Count          int // issues in the list
	Added, Removed []string
}

// SyncMilestoneChildren regenerates the child list on milestone mid's tracking
// issue from the issues in its native milestone, open and closed, and leaves
// the plan text alone. The list is rewritten only when it differs; Added and
// Removed are the drift it found against the native milestone.
func (b *Issues) SyncMilestoneChildren(mid string) (ChildSync, error) {
	tr, err := b.tracker()
	if err != nil {
		return ChildSync{}, err
	}
	is, err := b.TrackerIssue(mid)
	if err != nil {
		return ChildSync{}, err
	}
	if is.Milestone == "" {
		return ChildSync{}, nil
	}
	list, err := tr.List(b.ctx(), tracker.ListFilter{State: "all", Milestone: is.Milestone})
	if err != nil {
		return ChildSync{}, err
	}
	label := config.Label(b.Cfg, "milestoneTracker")
	var kids []tracker.Issue
	for _, c := range list {
		if c.Milestone == is.Milestone && !tracker.HasLabel(b.Tracker, c.Labels, label) {
			kids = append(kids, c)
		}
	}
	sort.SliceStable(kids, func(i, j int) bool { return tracker.CompareKeys(kids[i].Key, kids[j].Key) < 0 })
	refs := make([]ms.ChildRef, len(kids))
	for i, c := range kids {
		refs[i] = ms.ChildRef{Ref: c.Key.Ref(), Title: c.Title}
	}
	plan, old, _ := ms.SplitChildren(textOf(is.Body))
	section := ms.RenderChildren(refs)
	r := ChildSync{Count: len(refs)}
	was := ms.ChildRefs(old)
	for _, c := range refs {
		if !slices.Contains(was, c.Ref) {
			r.Added = append(r.Added, c.Ref)
		}
	}
	for _, w := range was {
		if !slices.ContainsFunc(refs, func(c ms.ChildRef) bool { return c.Ref == w }) {
			r.Removed = append(r.Removed, w)
		}
	}
	if section == old {
		return r, nil
	}
	r.Changed = true
	_, err = b.editBody(is.Key, is.Body, func(d *BodyDoc) (bool, error) {
		d.Text = ms.JoinChildren(plan, section)
		return true, nil
	})
	return r, err
}

// syncChildrenOf refreshes the child lists of the milestones named by the
// native titles. The item write has already landed, so a failure here is a
// warning, not an error: `rota milestone check` regenerates the list.
func (b *Issues) syncChildrenOf(titles ...string) {
	if b.NoChildSync {
		return
	}
	seen := map[string]bool{}
	for _, t := range titles {
		mid, _, ok := ms.ParseTitle(t)
		if !ok || seen[mid] {
			continue
		}
		seen[mid] = true
		if _, err := b.SyncMilestoneChildren(mid); err != nil && !errors.Is(err, ErrNotFound) {
			b.warn(fmt.Sprintf("could not refresh the child list of %s: %v", mid, err))
		}
	}
}

// ---- slice plans: plan:S<NN> notes on the tracking issue ---------------------

// SlicePlan is one slice plan note.
type SlicePlan struct{ Milestone, Unit, Text string }

func (b *Issues) trackingNumber(mid string) (string, error) {
	is, err := b.TrackerIssue(mid)
	return is.Key.String(), err
}

type slicePart struct {
	idx  int
	id   string
	rest string
}

// slicePartsOf groups the slice-plan comments of issue n by unit.
func (b *Issues) slicePartsOf(n tracker.IssueKey) (map[string][]slicePart, error) {
	tr, err := b.tracker()
	if err != nil {
		return nil, err
	}
	comments, err := tr.Comments(b.ctx(), n)
	if err != nil {
		return nil, err
	}
	parts := map[string][]slicePart{}
	for _, c := range comments {
		nt, ok := marker.ParseNote(c.Body)
		if !ok {
			continue
		}
		sm := sliceUnitRe.FindStringSubmatch(nt.Kind)
		if sm == nil {
			continue
		}
		idx := 1
		if nt.Part != "" {
			if idx, err = itemid.Atoi(nt.Part); err != nil {
				return nil, err
			}
		}
		parts[sm[1]] = append(parts[sm[1]], slicePart{idx, c.ID, nt.Rest})
	}
	return parts, nil
}

func unitLess(a, b string) bool {
	x, ea := itemid.Atoi(a[1:])
	y, eb := itemid.Atoi(b[1:])
	if ea == nil && eb == nil && x != y {
		return x < y
	}
	return a < b
}

func sortedSliceUnits(parts map[string][]slicePart) []string {
	units := make([]string, 0, len(parts))
	for u := range parts {
		units = append(units, u)
	}
	sort.Slice(units, func(i, j int) bool { return unitLess(units[i], units[j]) })
	return units
}

// SliceUnits is the sorted SNN units that have a plan note on the tracking
// issue of mid.
func (b *Issues) SliceUnits(mid string) ([]string, error) {
	is, err := b.TrackerIssue(mid)
	if err != nil {
		return nil, err
	}
	parts, err := b.slicePartsOf(is.Key)
	if err != nil {
		return nil, err
	}
	return sortedSliceUnits(parts), nil
}

// SlicePlans is every slice plan note, ordered by milestone then unit. mid ""
// lists every milestone; a milestone with no tracking issue is skipped.
func (b *Issues) SlicePlans(mid string) ([]SlicePlan, error) {
	all, err := b.trackingIssues()
	if err != nil {
		return nil, err
	}
	var ms []string
	if mid == "" {
		for id := range all {
			ms = append(ms, id)
		}
		sort.Strings(ms)
	} else {
		ms = []string{mid}
	}
	out := []SlicePlan{}
	for _, m := range ms {
		is, ok := all[m]
		if !ok {
			continue
		}
		parts, err := b.slicePartsOf(is.Key)
		if err != nil {
			return nil, err
		}
		units := sortedSliceUnits(parts)
		for _, u := range units {
			ps := parts[u]
			sort.SliceStable(ps, func(i, j int) bool {
				if ps[i].idx != ps[j].idx {
					return ps[i].idx < ps[j].idx
				}
				return idLess(ps[i].id, ps[j].id)
			})
			var text strings.Builder
			for _, p := range ps {
				text.WriteString(p.rest)
			}
			out = append(out, SlicePlan{m, u, marker.Norm(text.String())})
		}
	}
	return out, nil
}

// SliceGet is the slice plan text; ok is false when there is none.
func (b *Issues) SliceGet(mid, unit string) (string, bool, error) {
	n, err := b.trackingNumber(mid)
	if err != nil {
		return "", false, err
	}
	return b.NoteGet(n, "plan:"+unit)
}

// SlicePut writes the slice plan note; false when it already read as text.
func (b *Issues) SlicePut(mid, unit, text string) (bool, error) {
	n, err := b.trackingNumber(mid)
	if err != nil {
		return false, err
	}
	return b.NotePut(n, "plan:"+unit, text)
}

// SliceRm deletes the slice plan note; false when there was none.
func (b *Issues) SliceRm(mid, unit string) (bool, error) {
	n, err := b.trackingNumber(mid)
	if err != nil {
		return false, err
	}
	return b.NoteRm(n, "plan:"+unit)
}
