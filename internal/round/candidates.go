package round

import (
	"context"
	"fmt"
	"github.com/l4ci/rota/internal/blockedby"

	"github.com/l4ci/rota/internal/backlog"
	"github.com/l4ci/rota/internal/exitcode"
	"github.com/l4ci/rota/internal/fsio"
	"github.com/l4ci/rota/internal/jsonx"
	"github.com/l4ci/rota/internal/milestone"
	"github.com/l4ci/rota/internal/rotatree"
	"github.com/l4ci/rota/internal/roundcfg"
	"github.com/l4ci/rota/internal/stamp"
	"github.com/l4ci/rota/internal/tracker"
	"github.com/l4ci/rota/internal/worker"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// Candidate is an item a round could assign, with its readiness.
type Candidate struct {
	ID, Title, Milestone string
	StaleHolder          string
	LastActivity         time.Time
	// OpenPR is the open PR that already resolves the item, 0 for none: the
	// item is not ready while one is open.
	OpenPR int
	// DependsOnPR is the open PR a deferred finding was filed from (the item's
	// Related PR), 0 for none: its fix builds on code only that PR adds, so the
	// item is not ready until the PR merges.
	DependsOnPR int
	// Pick is the harness and model the item asks for; PickErr why its labels
	// are refused ("" when fine). assign refuses the same way.
	Pick    Pick
	PickErr string
	// Decision is the item's decision type ("" for an ordinary item); BlockedBy
	// names why a ready-looking item is still not assignable.
	Decision, BlockedBy string
	// CrossMilestone names each dependency on another active milestone, one
	// line each; the maintainer decides, so it blocks until assign overrides it.
	CrossMilestone []string
	// Warnings are upgrade actions the candidate-listing verbs must surface.
	Warnings []string
	// AutoHold is why the autopilot skips the item although it may be ready
	// (an epic, or a Major item with no design or plan note); a person can
	// still assign it by hand. "" when the autopilot may assign it.
	AutoHold string
	// ScopeSource is where the item's scope came from: touches, subsystem,
	// inferred or none. A none candidate wants a scout before it is assigned.
	ScopeSource string
	// Tag is the item's size label ("Minor", "Major"), "" when it has none.
	Tag string
	// Scopes are the item's scope entries from any source; Declared only the
	// `## Touches` ones. DependsOn are the items its `## Depends on` names.
	Scopes, Declared, DependsOn []string
	// BestOf is true for a best-of:2 item, which never joins a bundle.
	BestOf bool
	// BundleWith lists the other ready, unheld, non-Major candidates whose scope
	// overlaps this one's: the orchestrator may hand them to one worker.
	BundleWith []string
	Readiness
}

// Ready is true when every readiness check holds and no open PR resolves the item.
func (c Candidate) Ready() bool {
	return c.OpenPR == 0 && c.DependsOnPR == 0 && c.PickErr == "" && c.BlockedBy == "" && c.Readiness.Ready()
}

// OnlyOffBase is true when nothing but CheckOnBase holds the item: it is ready
// work that waits for a commit, which only a person makes.
func (c Candidate) OnlyOffBase() bool {
	off := false
	c.Checks = slices.DeleteFunc(slices.Clone(c.Checks), func(k Check) bool {
		here := k.Name == CheckOnBase && !k.OK
		off = off || here
		return here
	})
	return off && c.Ready()
}

// CandidateOpts selects the set.
type CandidateOpts struct {
	Scope string   // slate, milestone or next
	Slate []string // the approved items, for slate
	// Shared are the round.sharedPaths globs the overlap check ignores.
	Shared []string
	// BlockScopeOverlap is round.scopeOverlap == block: true fails the overlap check on a scope clash.
	BlockScopeOverlap bool
	// Support and Role are round.support and round.role: with Support set,
	// pins on other machines remain visible but blocked (offSite).
	Support, Role string
	// LegacySupportLabel is the retired key's value, defaulting to site:support.
	LegacySupportLabel string
}

// ScopeOf is the scope and slate the round's candidates are drawn from: an
// explicit override, else the scope the registry recorded, else round.scope.
// The slate is the recorded one whatever the scope came from. This is the only
// place the fallback is spelled; round start reaches it through resolveScope.
func ScopeOf(root string, set roundcfg.Settings, override string) (scope string, slate []string) {
	recorded, slate := SlateOf(root)
	return resolveScope(override, recorded, set.Scope), slate
}

// resolveScope is the one spelling of the fallback: the override, else the
// recorded scope, else the round.scope default. A caller with no recorded
// scope to honour passes "".
func resolveScope(override, recorded, def string) string {
	switch {
	case override != "":
		return override
	case recorded != "":
		return recorded
	}
	return def
}

// RoundCandidates is Candidates for the round as configured: the scope from
// ScopeOf, the shared paths and overlap mode from set. Callers pass only an
// explicit scope override ("" for none).
func (e Env) RoundCandidates(ctx context.Context, root string, be backlog.Backend, set roundcfg.Settings, override string) ([]Candidate, error) {
	e.Round = set
	scope, slate := ScopeOf(root, set, override)
	return e.Candidates(ctx, root, be, CandidateOpts{Scope: scope, Slate: slate, Shared: set.SharedPaths, BlockScopeOverlap: set.BlockScopeOverlap, Support: set.Support, Role: set.Role, LegacySupportLabel: set.LegacySupportLabel})
}

// Candidates lists the open items the scope allows that no slot holds, in
// backlog order, each with its readiness. Scope slate is the slate and
// nothing else. Milestone is the items of the active milestones. Next is the
// same, and when none is left to assign, the items of the first planned
// milestone whose dependencies are all shipped.
func (e Env) Candidates(ctx context.Context, root string, be backlog.Backend, o CandidateOpts) ([]Candidate, error) {
	items, err := be.List(false)
	if err != nil {
		return nil, err
	}
	chosen, err := scopeSet(root, be, items, heldIDs(root), o.Scope, o.Slate)
	if err != nil {
		return nil, err
	}

	// Prefer support's pins, preserving backlog order within each group. Scope
	// selection happens first: a pin never widens the configured round scope.
	if o.Support != "" && o.Role == roundcfg.RoleSupport {
		slices.SortStableFunc(chosen, func(a, b backlog.Item) int {
			pinned := func(it backlog.Item) int {
				if it.HasLabel(roundcfg.MachineLabel(o.Support)) {
					return 0
				}
				return 1
			}
			return pinned(a) - pinned(b)
		})
	}

	held, err := e.readHolds(ctx, be)
	if err != nil {
		return nil, err
	}
	var taken func(backlog.Item) bool
	if o.Scope == roundcfg.ScopeOpen || o.Support != "" {
		if taken, err = e.takenOutside(ctx, be); err != nil {
			return nil, err
		}
	}
	prs, err := e.listOpenPRs(ctx, be)
	if err != nil {
		return nil, err
	}
	openNums := openNumbers(prs)
	// Read ahead what the checks below read one item at a time: the in-flight
	// items, the claims checked for staleness and each item assessed. A hidden
	// or visibly taken item is not assessed, so it is not read.
	claimed := e.claimedItems(chosen)
	reads := append(inFlightIDs(worker.LoadRegistryTolerant(root)), e.staleClaimIDs(root, be, claimed)...)
	for _, it := range chosen {
		if slices.ContainsFunc(held.of(be, it, openNums), func(h hold) bool { return h.hides }) ||
			taken != nil && (e.hasClaimSignal(it) || it.HasLabel(e.Label)) {
			continue
		}
		reads = append(reads, it.ID)
	}
	warmComments(be, reads)
	stale := map[string]StaleClaim{}
	var staleWarnings []string
	claims, warnings := e.staleClaims(ctx, root, be, claimed, prs)
	staleWarnings = warnings
	for _, c := range claims {
		if _, exists := stale[c.Issue]; !exists {
			stale[c.Issue] = c
		}
	}
	openPR := e.issuesOfPRs(prs, "")
	tracked := e.trackedFiles(ctx, root)
	inFlight := e.InFlightItems(ctx, root, be, tracked, o.Shared)
	// Reuse the board snapshot and read milestones only for relevant tags or labels.
	cross := crossMilestones{be: be, open: items, openRead: true}
	offBase, err := e.offBase(ctx, root, be, chosen)
	if err != nil {
		return nil, err
	}
	var out []Candidate
	for _, it := range chosen {
		kept := held.of(be, it, openNums)
		if slices.ContainsFunc(kept, func(h hold) bool { return h.hides }) {
			continue
		}
		if taken != nil && stale[it.ID].Holder == "" && taken(it) {
			continue
		}
		r, err := AssessScoped(be, it.ID, tracked, o.Shared, inFlight, false, "", o.BlockScopeOverlap)
		if err != nil {
			// One unreadable item must not blank the slate: it reads not ready,
			// naming the error. Assign and adopt still refuse on the error.
			r.Checks = append(r.Checks, Check{Name: CheckRead, OK: false, Detail: []string{err.Error()}})
		}
		if off, ok := offBase[it.ID]; ok {
			r.Checks = append(r.Checks, off)
		}
		ms := milestone.IDs(it.Fields.Get("milestone"))
		scopes, src := ItemScopeSource(be, it.ID)
		c := Candidate{ID: it.ID, Title: it.Title, OpenPR: openPR[it.IssueKey()].Number, ScopeSource: src, Tag: it.Tag, Scopes: scopes, Readiness: r, Warnings: append([]string{}, staleWarnings...)}
		if src == SourceTouches {
			c.Declared = scopes
		}
		if body, _, err := be.Detail(it.ID); err == nil {
			c.DependsOn, _ = dependencies(body, it.IssueKey().Project())
		}
		c.AutoHold = autoHold(be, it)
		if st := stale[it.ID]; st.Holder != "" {
			c.BlockedBy = StaleClaimKind
			c.StaleHolder = st.Holder
			c.LastActivity = st.Last
			c.Checks = append(c.Checks, Check{Name: StaleClaimKind, Detail: []string{fmt.Sprintf("claim %s has had no branch or PR activity since %s", st.Holder, stamp.Format(st.Last))}})
		}
		if p, err := PickOf(be.Capabilities(), it); err != nil {
			c.PickErr = err.Error()
		} else {
			c.Pick = p
		}
		if d, err := DecisionOf(be.Capabilities(), it); err != nil {
			c.PickErr = err.Error()
		} else if c.Decision = d; d == DecisionGrilling {
			c.BlockedBy = blockedby.HumanDecision
		}
		if bestOf, err := BestOfOf(be.Capabilities(), it); err != nil && c.PickErr == "" {
			c.PickErr = err.Error()
		} else {
			c.BestOf = bestOf
		}
		if warning := legacySupportWarning(o.Support, o.LegacySupportLabel, it); warning != "" {
			c.Warnings = append(c.Warnings, warning)
		}
		if why := e.offSite(o.Support, o.Role, o.LegacySupportLabel, it); why != "" {
			if c.BlockedBy == "" {
				c.BlockedBy = blockedby.Site
			}
			c.Checks = append(c.Checks, Check{Name: blockedby.Site, Detail: []string{why}})
		}
		for _, h := range kept {
			// The deferred-PR hold is its own field, not a check.
			if h.pr != 0 {
				c.DependsOnPR = h.pr
			} else {
				c.Checks = append(c.Checks, h.Check)
			}
		}
		if len(ms) > 0 {
			c.Milestone = strings.Join(ms, ",")
		}
		if c.CrossMilestone, err = cross.check(it); err != nil {
			return nil, err
		}
		if len(c.CrossMilestone) > 0 {
			if c.BlockedBy == "" {
				c.BlockedBy = blockedby.CrossMilestone
			}
			c.Checks = append(c.Checks, Check{Name: blockedby.CrossMilestone, Detail: c.CrossMilestone})
		}
		out = append(out, c)
	}
	markBundleHints(out)
	return out, nil
}

func (e Env) trackedFiles(ctx context.Context, root string) []string {
	res, err := e.Git(ctx, root, "ls-files")
	out, code := res.Stdout, res.ExitCode
	if err != nil || code != 0 {
		return nil
	}
	var files []string
	for _, l := range strings.Split(out, "\n") {
		if l = strings.TrimSpace(l); l != "" {
			files = append(files, l)
		}
	}
	return files
}

// heldIDs are the items the registry's slots hold, and those a queued PR holds,
// bundle members with their lead.
// An ID a mid-round `migrate issues` left in file spelling (`B31`) also holds
// the issue the map gives it.
func heldIDs(root string) map[string]bool {
	held := map[string]bool{}
	imap, _ := fsio.LoadJSON(rotatree.IssueMap(root), nil).(*jsonx.Object)
	hold := func(id string) {
		if id == "" {
			return
		}
		held[worker.NormID(id)] = true
		if imap == nil {
			return
		}
		if e, ok := imap.Get(id); ok {
			if eo, ok := e.(*jsonx.Object); ok {
				if n, ok := eo.Get("number"); ok && n != nil {
					held[worker.NormID(fmt.Sprint(n))] = true
				}
			}
		}
	}
	for _, id := range registryHeld(worker.LoadRegistryTolerant(root)) { // no error return; assign and adopt read the registry strictly before they claim
		hold(id)
	}
	return held
}

// scopeSet is the open items of the scope that held does not name.
func scopeSet(root string, be backlog.Backend, items []backlog.Item, held map[string]bool, scope string, slate []string) ([]backlog.Item, error) {
	reviews := MintedReviews(root)
	pick := func(in func(backlog.Item) bool) []backlog.Item {
		var out []backlog.Item
		for _, it := range items {
			// A review item is the round's own work: every scope offers it.
			if !it.Closed && !held[worker.NormID(it.ID)] && (in(it) || reviews[worker.NormID(it.ID)] && IsReviewTitle(it.Title)) {
				out = append(out, it)
			}
		}
		return out
	}
	inMilestones := func(ids []string) func(backlog.Item) bool {
		want := map[string]bool{}
		for _, id := range ids {
			want[id] = true
		}
		return func(it backlog.Item) bool {
			for _, m := range milestone.IDs(it.Fields.Get("milestone")) {
				if want[m] {
					return true
				}
			}
			return false
		}
	}
	var chosen []backlog.Item
	switch scope {
	case roundcfg.ScopeSlate:
		in := map[string]bool{}
		for _, id := range slate {
			in[worker.NormID(id)] = true
		}
		chosen = pick(func(it backlog.Item) bool { return in[worker.NormID(it.ID)] })
	case roundcfg.ScopeMilestone, roundcfg.ScopeNext:
		active, planned, fellBack, err := milestoneScope(be, scope)
		if err != nil {
			return nil, err
		}
		chosen = pick(inMilestones(active))
		if len(chosen) == 0 && len(planned) > 0 {
			chosen = pick(inMilestones(planned))
		}
		if fellBack {
			chosen = pick(func(backlog.Item) bool { return true })
		}
	case roundcfg.ScopeOpen:
		chosen = pick(func(backlog.Item) bool { return true })
	default:
		return nil, &exitcode.Error{Exit: exitcode.ExitUsage, Message: "scope must be slate, milestone, next or open"}
	}
	return chosen, nil
}

// milestoneScope is where scope milestone or next draws from: the active
// milestones and, for next, the first ready planned one. fellBack is true when
// the project has no unfinished milestone at all (none written, or all shipped
// or archived): the round then offers every open item, as scope open does,
// instead of an empty list. A project that still has a planned milestone keeps
// the strict scope, so milestone never rolls over. It reads milestone state
// alone, so candidates and assign agree. It reads be's milestone store, so
// issue mode sees tracker milestones and file mode the milestone files.
func milestoneScope(be backlog.Backend, scope string) (active, planned []string, fellBack bool, err error) {
	all, err := milestoneList(be)
	if err != nil {
		return nil, nil, false, err
	}
	active = milestone.ActiveIDs(all)
	pending := len(active) > 0
	for _, m := range all {
		if m.Status == "planned" || m.Status == "active" {
			pending = true
		}
		if scope == roundcfg.ScopeNext && planned == nil && m.Status == "planned" && m.Ready {
			planned = []string{m.ID}
		}
	}
	return active, planned, !pending, nil
}

// FellBack reports whether scope milestone or next has no unfinished
// milestone to draw from, so the round offers every open item.
func FellBack(be backlog.Backend, scope string) bool {
	if scope != roundcfg.ScopeMilestone && scope != roundcfg.ScopeNext {
		return false
	}
	_, _, fb, err := milestoneScope(be, scope)
	return err == nil && fb
}

// Empty says why a scope offers nothing and what to run next.
type Empty struct {
	Reason, Next string
}

// hasConcept finds the first concept document, returning its repo-relative path.
// README needs ten non-empty lines; the document directories need only a file.
func hasConcept(root string) (bool, string) {
	entries, _ := os.ReadDir(root)
	for _, entry := range entries {
		name := entry.Name()
		if !entry.Type().IsRegular() || !(strings.EqualFold(name, "README") || strings.EqualFold(name, "README.md") || strings.EqualFold(name, "README.rst")) {
			continue
		}
		text, err := os.ReadFile(filepath.Join(root, name))
		if err != nil {
			continue
		}
		lines := 0
		for _, line := range strings.Split(string(text), "\n") {
			if strings.TrimSpace(line) != "" {
				lines++
			}
		}
		if lines >= 10 {
			return true, name
		}
	}
	for _, dir := range []string{"docs", rotatree.Rel(rotatree.DesignsDir), rotatree.Rel(rotatree.PlansDir), rotatree.Rel(rotatree.SpikesDir)} {
		var evidence string
		_ = filepath.WalkDir(filepath.Join(root, dir), func(path string, entry fs.DirEntry, err error) error {
			if err == nil && entry.Type().IsRegular() && (dir != "docs" || filepath.Ext(path) == ".md") {
				evidence, _ = filepath.Rel(root, path)
				return fs.SkipAll
			}
			return nil
		})
		if evidence != "" {
			return true, filepath.ToSlash(evidence)
		}
	}
	return false, ""
}

// WhyEmpty explains an empty candidate list: the backlog has no open items,
// the scope selects none, or everything the scope selects is held, in review,
// taken or handed to a human. Next is the command that moves the round on.
func (e Env) WhyEmpty(ctx context.Context, root string, be backlog.Backend, scope string, slate []string) (Empty, error) {
	items, err := be.List(false)
	if err != nil {
		return Empty{}, err
	}
	open := 0
	for _, it := range items {
		if !it.Closed {
			open++
		}
	}
	if open == 0 {
		if ok, evidence := hasConcept(root); ok {
			milestones, err := milestoneList(be)
			if err != nil {
				return Empty{}, err
			}
			if len(milestones) == 0 {
				return Empty{"the backlog has no open items", fmt.Sprintf("the backlog is empty and %s holds a concept: run /rota-vision to split it into milestones, then capture issues", evidence)}, nil
			}
		}
		return Empty{"the backlog has no open items", "capture work with /rota-capture, then run rota round candidates"}, nil
	}
	inScope, err := scopeSet(root, be, items, nil, scope, slate)
	if err != nil {
		return Empty{}, err
	}
	if len(inScope) == 0 {
		switch scope {
		case roundcfg.ScopeSlate:
			return Empty{"none of the slate items is open", "rota round start --scope slate --items <ID>[,<ID>…], or --scope open"}, nil
		default:
			return Empty{fmt.Sprintf("scope %s has no open items (%d open in the backlog)", scope, open), "rota round start --scope open"}, nil
		}
	}
	return Empty{fmt.Sprintf("all %d open items in scope %s are held by a slot, in review, taken or handed to a human", len(inScope), scope), "rota round status"}, nil
}

// InScope reports whether the scope allows assigning id: it is a candidate
// now, or belongs to the scope's current set whether or not a slot holds it.
func InScope(root string, be backlog.Backend, scope string, slate []string, id string) (bool, error) {
	items, err := be.List(false)
	if err != nil {
		return false, err
	}
	for _, held := range []map[string]bool{heldIDs(root), nil} {
		set, err := scopeSet(root, be, items, held, scope, slate)
		if err != nil {
			return false, err
		}
		for _, it := range set {
			if worker.NormID(it.ID) == worker.NormID(id) {
				return true, nil
			}
		}
	}
	return false, nil
}

// takenOutside says whether an item someone outside the round has taken: it
// carries the in-progress or claimed label, or an open comment claim, while
// no slot or PR in review holds it (scopeSet already dropped those). Every
// scope in a support split excludes externally held issues; without support,
// only open scope does. Keep the comment-claim fallback for
// legacy or drifted labels. File mode has neither labels nor claims.
func (e Env) takenOutside(ctx context.Context, be backlog.Backend) (func(backlog.Item) bool, error) {
	if !e.forgeOn(be) {
		return nil, nil
	}
	issues, err := e.Forge.List(ctx, tracker.ListFilter{State: "open", Labels: []string{e.Label}})
	if err != nil {
		return nil, err
	}
	labelled := map[tracker.IssueKey]bool{}
	for _, is := range issues {
		labelled[is.Key] = true
	}
	wf, _ := backlog.ItemTrackerFor(be)
	return func(it backlog.Item) bool {
		if labelled[it.IssueKey()] || e.hasClaimSignal(it) {
			return true
		}
		if wf == nil {
			return false
		}
		st, err := wf.Status(it.ID)
		return err == nil && st != nil && st.Claim != ""
	}, nil
}

// handedToHuman is the open issues carrying the needs-human label (C10): the
// human holds them, so a round does not offer them. File mode has no labels.
func (e Env) handedToHuman(ctx context.Context, be backlog.Backend) (map[tracker.IssueKey]bool, error) {
	return e.labelled(ctx, be, e.NeedsHuman)
}

// labelled is the open issues carrying label; nil without an issue tracker.
func (e Env) labelled(ctx context.Context, be backlog.Backend, label string) (map[tracker.IssueKey]bool, error) {
	if label == "" || !e.forgeOn(be) {
		return nil, nil
	}
	issues, err := e.Forge.List(ctx, tracker.ListFilter{State: "open", Labels: []string{label}})
	if err != nil {
		return nil, err
	}
	out := map[tracker.IssueKey]bool{}
	for _, is := range issues {
		out[is.Key] = true
	}
	return out, nil
}

// NotReady is why the candidate cannot be assigned yet, in one order: the
// open PR, the PR it depends on, the file overlap with an in-flight item,
// each failed check (with its detail), a refused pick, then BlockedBy. Empty
// for a ready candidate.
func (c Candidate) NotReady() []string {
	if c.Ready() {
		return nil
	}
	var why []string
	if c.OpenPR != 0 {
		why = append(why, fmt.Sprintf("waiting on open PR #%d", c.OpenPR))
	}
	if c.DependsOnPR != 0 {
		why = append(why, dependsOnPRText(c.DependsOnPR))
	}
	for _, o := range c.Overlaps {
		why = append(why, o.String())
	}
	for _, ch := range c.Checks {
		if ch.OK {
			continue
		}
		why = append(why, ch.String())
	}
	if c.PickErr != "" {
		why = append(why, c.PickErr)
	}
	if c.BlockedBy != "" {
		why = append(why, c.BlockedBy)
	}
	return why
}
