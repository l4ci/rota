package backlog

import (
	"context"
	"fmt"
	gitx "github.com/l4ci/rota/internal/git"
	"github.com/l4ci/rota/internal/itemid"
	"sort"
	"strings"
	"time"

	"github.com/l4ci/rota/internal/config"
	ms "github.com/l4ci/rota/internal/milestone"
	"github.com/l4ci/rota/internal/pystr"
	"github.com/l4ci/rota/internal/repos"
	"github.com/l4ci/rota/internal/tracker"
)

// Umbrella is the issue backlog of an umbrella project: every registered
// sub-repo keeps its items on its own tracker (UmbrellaIssueBackend in
// the retired Python backend). Reads merge the sub-repos' renderings, each bullet
// carrying `Repos: <name>`; an item's ID is "<repo>:<number>" (contract rule
// 11); writes go to the tracker of the sub-repo that owns the item.
//
// References: `<repo>#<n>` and `<repo>:<ID>` always resolve; a bare `F42`,
// `#42` or `42` resolves when exactly one sub-repo has it, and several is an
// ErrInvalid error that lists the qualified candidates.
type Umbrella struct {
	Cfg   any
	Repos []repos.Repo // registry order
	// NewTracker builds the tracker of one sub-repo, run in dir (that
	// sub-repo's checkout). It is called at most once per sub-repo, on first
	// use, so a sub-repo whose forge is down fails only the verbs that reach it.
	NewTracker func(dir string) (Tracker, error)
	Ctx        context.Context // for every tracker call; nil is context.Background()
	// Today is the day clock of milestone created dates; nil is time.Now.
	Today func() time.Time
	// Scope narrows reads and bare-reference resolution to one sub-repo (the
	// global --repo). Qualified references still resolve anywhere, and IDs
	// keep their "<repo>:" spelling.
	Scope string
	// CwdRepo names the sub-repo the caller works in; "" when none. With no
	// Scope it narrows reads like Scope does (contract: scope S) and is the
	// default target of Create.
	CwdRepo string
	// CountProof is handed to every sub-repo backend; see Issues.CountProof.
	CountProof func(text string) int
	// LookupProof reads the latest result for a mark; injected to avoid a proof/backlog cycle.
	LookupProof func(text, sha, check string) (string, bool)
	// NoteLimit is handed to every sub-repo backend; see Issues.NoteLimit.
	NoteLimit string

	// Warn is handed to every sub-repo backend; see Issues.Warn.
	Warn func(string)

	subs map[string]*Issues
}

// NewUmbrella opens the umbrella backend over the sub-repos registered under root.
func NewUmbrella(root string, cfg any, newTracker func(dir string) (Tracker, error)) *Umbrella {
	return &Umbrella{Cfg: cfg, Repos: repos.Load(root), NewTracker: newTracker}
}

// SubRepo is the sub-repo items resolve in: Scope, else CwdRepo.
func (u *Umbrella) SubRepo() string { return u.readScope() }

func (u *Umbrella) ctx() context.Context {
	if u.Ctx != nil {
		return u.Ctx
	}
	return context.Background()
}

func (u *Umbrella) names() string {
	names := make([]string, len(u.Repos))
	for i, r := range u.Repos {
		names[i] = r.Name
	}
	return strings.Join(names, ", ")
}

func (u *Umbrella) registered(name string) (repos.Repo, bool) {
	for _, r := range u.Repos {
		if r.Name == name {
			return r, true
		}
	}
	return repos.Repo{}, false
}

// sub is the issue backend of one registered sub-repo, built on first use.
func (u *Umbrella) sub(name string) (*Issues, error) {
	if s, ok := u.subs[name]; ok {
		return s, nil
	}
	r, ok := u.registered(name)
	if !ok {
		return nil, errf(ErrNotFound, "unknown sub-repo '%s' (registered: %s)", name, u.names())
	}
	tr, err := u.NewTracker(r.Path)
	if err != nil {
		return nil, err
	}
	s := &Issues{Cfg: u.Cfg, Tracker: tr, Ctx: u.Ctx, Repo: name, CountProof: u.CountProof, LookupProof: u.LookupProof, NoteLimit: u.NoteLimit, Warn: u.Warn}
	// The clock is read through the umbrella at use time, so a sub-repo built
	// before a Today assignment still sees it.
	s.Today = func() time.Time {
		if u.Today != nil {
			return u.Today()
		}
		return time.Now()
	}
	s.OnMissingMilestone = func(mid string) (string, bool, error) { return u.createSubMilestone(s, mid) }
	if u.subs == nil {
		u.subs = map[string]*Issues{}
	}
	u.subs[name] = s
	return s, nil
}

// readScope is the sub-repo reads cover: --repo, else the working
// directory's sub-repo; "" (all of them) at the umbrella root.
func (u *Umbrella) readScope() string {
	if u.Scope != "" {
		return u.Scope
	}
	return u.CwdRepo
}

// scoped lists the sub-repos reads cover: all of them, or just readScope.
func (u *Umbrella) scoped() []string {
	scope := u.readScope()
	var out []string
	for _, r := range u.Repos {
		if scope == "" || r.Name == scope {
			out = append(out, r.Name)
		}
	}
	return out
}

// Name is "issues".
func (u *Umbrella) Name() string { return "issues" }

// Capabilities: tracker issues across sub-repos.
func (u *Umbrella) Capabilities() Capabilities {
	return capabilitiesFor(kindUmbrella)
}

// Rows lists the open issues of every sub-repo, each naming its owner.
func (u *Umbrella) Rows() ([]Row, error) { return issueRows(u, true, config.Label(u.Cfg, "onHold")) }

// ---- reads -----------------------------------------------------------------

type closedEntry struct {
	closedAt string
	key      tracker.IssueKey
	item     Item
	line     string
}

// closed is the closed items of the scoped sub-repos, newest first: sorted on
// (closed_at, number) descending, ties keeping registry order.
func (u *Umbrella) closed() ([]closedEntry, error) {
	var out []closedEntry
	err := u.eachScoped(func(name string, s *Issues) error {
		closed, err := s.closedIssues()
		if err != nil {
			return err
		}
		for _, is := range closed {
			it := s.item(is)
			out = append(out, closedEntry{is.ClosedAt, is.Key, u.qualify(name, *it), it.Line})
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].closedAt != out[j].closedAt {
			return out[i].closedAt > out[j].closedAt
		}
		return tracker.CompareKeys(out[i].key, out[j].key) > 0
	})
	return out, nil
}

func (u *Umbrella) qualify(name string, it Item) Item {
	it.ID = qualifyID(name, it.ID)
	return it
}

// Markdown renders the merged backlog: the open bullets of every sub-repo by
// type (registry order, then number), then the newest closedLimit Done lines
// across all of them (all when negative, none when 0).
func (u *Umbrella) Markdown(closedLimit int) (string, error) {
	sections := map[string][]string{}
	err := u.eachScoped(func(_ string, s *Issues) error {
		open, err := s.openByLetter()
		if err != nil {
			return err
		}
		for _, l := range itemid.ItemLetters {
			sections[string(l)] = append(sections[string(l)], open[string(l)]...)
		}
		return nil
	})
	if err != nil {
		return "", err
	}
	var done []string
	if closedLimit != 0 {
		entries, err := u.closed()
		if err != nil {
			return "", err
		}
		for _, e := range entries {
			done = append(done, e.line)
		}
		if closedLimit > 0 && len(done) > closedLimit {
			done = done[:closedLimit]
		}
	}
	return renderBacklog(sections, done), nil
}

// List returns the open items by type (each type: sub-repo in registry order,
// then issue number), then, with includeClosed, the closed ones newest first.
// IDs are "<repo>:<number>".
func (u *Umbrella) List(includeClosed bool) ([]Item, error) {
	perRepo := map[string][]Item{}
	err := u.eachScoped(func(name string, s *Issues) error {
		items, err := s.List(false)
		perRepo[name] = items
		return err
	})
	if err != nil {
		return nil, err
	}
	var out []Item
	for _, l := range itemid.ItemLetters {
		for _, name := range u.scoped() {
			for _, it := range perRepo[name] {
				if it.Type == string(l) {
					out = append(out, u.qualify(name, it))
				}
			}
		}
	}
	if includeClosed {
		entries, err := u.closed()
		if err != nil {
			return nil, err
		}
		for _, e := range entries {
			out = append(out, e.item)
		}
	}
	return out, nil
}

// ---- references ------------------------------------------------------------

// pick finds the sub-repo that owns ref and the reference as that sub-repo
// spells it. A nil sub means no sub-repo has it. A bare reference that several
// sub-repos hold is an ErrInvalid error naming the qualified candidates.
func (u *Umbrella) pick(ref string) (*Issues, string, error) {
	ref = pystr.Strip(ref)
	if m := qualHashRe.FindStringSubmatch(ref); m != nil {
		if _, ok := u.registered(m[1]); ok {
			s, err := u.sub(m[1])
			return s, "#" + m[2], err
		}
	}
	if m := qualColonRe.FindStringSubmatch(ref); m != nil {
		if _, ok := u.registered(m[1]); ok {
			s, err := u.sub(m[1])
			return s, m[2], err
		}
	}
	if _, _, err := itemid.ResolveItemRef(ref); err != nil {
		return nil, ref, nil
	}
	var hits []*Issues
	var cands []string
	for _, name := range u.scoped() {
		s, err := u.sub(name)
		if err != nil {
			return nil, ref, err
		}
		is, ok, err := s.lookup(ref)
		if err != nil {
			return nil, ref, err
		}
		if ok {
			hits = append(hits, s)
			cands = append(cands, name+":"+is.Key.String())
		}
	}
	if len(hits) > 1 {
		return nil, ref, errf(ErrInvalid, "[%s] is ambiguous across sub-repos — qualify it: %s", ref, strings.Join(cands, ", "))
	}
	if len(hits) == 1 {
		return hits[0], ref, nil
	}
	return nil, ref, nil
}

// owner is pick, with an unknown reference as ErrNotFound.
func (u *Umbrella) owner(ref string) (*Issues, string, error) {
	s, plain, err := u.pick(ref)
	if err != nil {
		return nil, "", err
	}
	if s == nil {
		return nil, "", errf(ErrNotFound, "[%s] not found in the issue tracker", ref)
	}
	return s, plain, nil
}

// Get returns the item behind ref with its ID as "<repo>:<number>".
func (u *Umbrella) Get(ref string) (*Item, error) {
	return viaOwner(u, ref, func(s *Issues, plain string) (*Item, error) {
		it, err := s.Get(plain)
		if err != nil {
			return nil, err
		}
		q := u.qualify(s.Repo, *it)
		return &q, nil
	})
}

// Detail is the issue body without its fields block; ok is false when the
// reference is unknown or the body blank.
func (u *Umbrella) Detail(ref string) (string, bool, error) {
	s, plain, err := u.pick(ref)
	if err != nil || s == nil {
		return "", false, err
	}
	return s.Detail(plain)
}

// ---- writes ----------------------------------------------------------------

// CwdSubRepo is _cwd_repo: the registered sub-repo that cwd is inside (a
// Layout B worktree counts, through git's common dir), "" when none.
func CwdSubRepo(run gitx.Runner, cwd string, list []repos.Repo) string {
	if r, err := repos.Lookup(run, cwd, list); err == nil {
		return r.Name
	}
	return ""
}

// createTarget resolves the one sub-repo a create files to, and the fields left
// once the Repos field is taken out.
func (u *Umbrella) createTarget(in CreateInput) (name string, rest []Field, err error) {
	var names []string
	for _, f := range in.Fields {
		if f.Name != "Repos" {
			rest = append(rest, f)
			continue
		}
		names = nil // a name given twice keeps its last value
		for _, n := range strings.Split(f.Value, ",") {
			if n = pystr.Strip(n); n != "" {
				names = append(names, n)
			}
		}
	}
	if len(names) > 1 {
		return "", nil, errf(ErrNotFound, "an item lives in exactly one sub-repo in issue mode — capture one item "+
			"per repo and link them with Related:")
	}
	switch {
	case len(names) == 1:
		name = names[0]
		if u.Scope != "" && u.Scope != name {
			return "", nil, errf(ErrInvalid, "--repo %s and the Repos field %s name different sub-repos", u.Scope, name)
		}
	case u.Scope != "":
		name = u.Scope
	default:
		name = u.CwdRepo
	}
	if name == "" {
		return "", nil, errf(ErrNotFound, "umbrella issue mode needs a target sub-repo — pass --repo <name> or --repos <name> "+
			"(registered: %s) or run from inside one", u.names())
	}
	if _, ok := u.registered(name); !ok {
		return "", nil, errf(ErrNotFound, "unknown sub-repo '%s' (registered: %s)", name, u.names())
	}
	return name, rest, nil
}

// CreateTarget names the sub-repo in would be filed to, "" when it does not
// resolve (the create itself then fails with the reason).
func (u *Umbrella) CreateTarget(in CreateInput) string {
	name, _, err := u.createTarget(in)
	if err != nil {
		return ""
	}
	return name
}

// Create captures one item in one sub-repo: the Repos field, else Scope, else
// the sub-repo the caller works in. The ID is "<repo>:<number>".
func (u *Umbrella) Create(in CreateInput) (CreateResult, error) {
	name, rest, err := u.createTarget(in)
	if err != nil {
		return CreateResult{}, err
	}
	s, err := u.sub(name)
	if err != nil {
		return CreateResult{}, err
	}
	in.Fields = rest
	res, err := s.Create(in)
	if res.ID != "" {
		// Created, then a later step failed: keep the qualified id with the error.
		res.ID = qualifyID(name, res.ID)
	}
	return res, err
}

// SetField sets a field of an open item on its sub-repo's tracker. The Repos
// field is the owner and cannot change.
func (u *Umbrella) SetField(ref, field, value string) (bool, error) {
	if strings.ToLower(field) == "repos" {
		return false, errf(ErrInvalid, "repos is the owning sub-repo; an issue cannot move between trackers")
	}
	return viaOwner(u, ref, func(s *Issues, plain string) (bool, error) { return s.SetField(plain, field, value) })
}

// Complete closes the item on its sub-repo's tracker.
func (u *Umbrella) Complete(ref string, in CompleteInput) (bool, error) {
	return viaOwner(u, ref, func(s *Issues, plain string) (bool, error) { return s.Complete(plain, in) })
}

// Reopen reopens the item on its sub-repo's tracker.
func (u *Umbrella) Reopen(ref string) (bool, error) {
	return viaOwner(u, ref, func(s *Issues, plain string) (bool, error) { return s.Reopen(plain) })
}

// Ready lists what the item lacks to be startable.
func (u *Umbrella) Ready(ref string) ([]string, error) {
	return viaOwner(u, ref, func(s *Issues, plain string) ([]string, error) { return s.Ready(plain) })
}

// Comments lists the item's comments, oldest first.
func (u *Umbrella) Comments(ref, kind string) ([]Comment, error) {
	return viaOwner(u, ref, func(s *Issues, plain string) ([]Comment, error) { return s.Comments(plain, kind) })
}

// DecisionIDs is the item's decision comments by authors with write access,
// judged by the owning sub-repo's tracker.
func (u *Umbrella) DecisionIDs(ref string) (ids []string, unchecked error, err error) {
	ids, err = viaOwner(u, ref, func(s *Issues, plain string) ([]string, error) {
		i, un, err := s.DecisionIDs(plain)
		unchecked = un
		return i, err
	})
	return ids, unchecked, err
}

// PlanDecisions uses the owning sub-repo's decision trust source.
func (u *Umbrella) PlanDecisions(ref string) ([]Comment, []string, error) {
	return viaOwner2(u, ref, func(s *Issues, plain string) ([]Comment, []string, error) { return s.PlanDecisions(plain) })
}

// AddComment appends a comment on the item's tracker.
func (u *Umbrella) AddComment(ref, kind, text string) (string, error) {
	return viaOwner(u, ref, func(s *Issues, plain string) (string, error) { return s.AddComment(plain, kind, text) })
}

// Claim takes the item for claimID.
func (u *Umbrella) Claim(ref, claimID string) (won bool, holder string, err error) {
	return viaOwner2(u, ref, func(s *Issues, plain string) (bool, string, error) { return s.Claim(plain, claimID) })
}

// ClaimShared takes the item for claimID among the first holders claims.
func (u *Umbrella) ClaimShared(ref, claimID string, holders int) (won bool, holder string, err error) {
	return viaOwner2(u, ref, func(s *Issues, plain string) (bool, string, error) { return s.ClaimShared(plain, claimID, holders) })
}

// Release gives the item back.
func (u *Umbrella) Release(ref, claimID string) (bool, error) {
	return viaOwner(u, ref, func(s *Issues, plain string) (bool, error) { return s.Release(plain, claimID) })
}

// ReleaseByHand gives the item back as a person's deliberate release.
func (u *Umbrella) ReleaseByHand(ref, claimID string) (bool, error) {
	return viaOwner(u, ref, func(s *Issues, plain string) (bool, error) { return s.ReleaseByHand(plain, claimID) })
}

// ClaimEvents lists the owning tracker's claim history on the item.
func (u *Umbrella) ClaimEvents(key tracker.IssueKey) (events []tracker.ClaimEvent, ok bool, err error) {
	return viaOwner2(u, key.Ref(), func(s *Issues, _ string) ([]tracker.ClaimEvent, bool, error) { return s.ClaimEvents(key) })
}

// ClaimLabelDrift reads the owning tracker's derived claim labels.
func (u *Umbrella) ClaimLabelDrift(ref string) (add, remove []string, err error) {
	return viaOwner2(u, ref, func(s *Issues, plain string) ([]string, []string, error) { return s.ClaimLabelDrift(plain) })
}

// SyncClaimLabels repairs only the owning tracker's visible claim labels.
func (u *Umbrella) SyncClaimLabels(ref string) (bool, error) {
	return viaOwner(u, ref, func(s *Issues, plain string) (bool, error) { return s.SyncClaimLabels(plain) })
}

// SetState sets the item's state label.
func (u *Umbrella) SetState(ref, state string) (bool, error) {
	return viaOwner(u, ref, func(s *Issues, plain string) (bool, error) { return s.SetState(plain, state) })
}

// Status is the read-back of the item, its ID "<repo>:<number>".
func (u *Umbrella) Status(ref string) (*Status, error) {
	return viaOwner(u, ref, func(s *Issues, plain string) (*Status, error) {
		st, err := s.Status(plain)
		if err != nil {
			return nil, err
		}
		st.ID = qualifyID(s.Repo, st.ID)
		return st, nil
	})
}

// NoteGet returns the item's durable note of a kind.
func (u *Umbrella) NoteGet(ref, kind string) (text string, ok bool, err error) {
	return viaOwner2(u, ref, func(s *Issues, plain string) (string, bool, error) { return s.NoteGet(plain, kind) })
}

// NoteGetTrusted is NoteGet over the parts whose author counts (Issues.NoteGetTrusted).
func (u *Umbrella) NoteGetTrusted(ref, kind string) (text string, ok bool, ignored []string, err error) {
	var t struct {
		text    string
		ok      bool
		ignored []string
	}
	_, _, err = viaOwner2(u, ref, func(s *Issues, plain string) (int, int, error) {
		t.text, t.ok, t.ignored, err = s.NoteGetTrusted(plain, kind)
		return 0, 0, err
	})
	return t.text, t.ok, t.ignored, err
}

// NotePut writes the item's durable note.
func (u *Umbrella) NotePut(ref, kind, text string) (bool, error) {
	return viaOwner(u, ref, func(s *Issues, plain string) (bool, error) { return s.NotePut(plain, kind, text) })
}

// SetSection writes one body section on the item's sub-repo tracker.
func (u *Umbrella) SetSection(ref, name, content string) (bool, error) {
	return viaOwner(u, ref, func(s *Issues, plain string) (bool, error) { return s.SetSection(plain, name, content) })
}

// SetBody replaces the item's body.
func (u *Umbrella) SetBody(ref, body string) (bool, error) {
	return viaOwner(u, ref, func(s *Issues, plain string) (bool, error) { return s.SetBody(plain, body) })
}

var _ BodyEditor = (*Umbrella)(nil)
var _ SectionEditor = (*Umbrella)(nil)

// NoteRm deletes the item's durable note.
func (u *Umbrella) NoteRm(ref, kind string) (bool, error) {
	return viaOwner(u, ref, func(s *Issues, plain string) (bool, error) { return s.NoteRm(plain, kind) })
}

// ---- milestones ------------------------------------------------------------

// homeSub is the sub-repo that holds the milestone tracking issues:
// issues.homeRepo, else the first registered one.
func (u *Umbrella) homeSub() (*Issues, error) {
	name := ""
	if v, ok := config.Lookup(u.Cfg, "issues.homeRepo"); ok && v != nil {
		name = fmt.Sprint(v)
	}
	if name == "" && len(u.Repos) > 0 {
		name = u.Repos[0].Name
	}
	if _, ok := u.registered(name); !ok {
		return nil, errf(ErrNotFound, "issues.homeRepo '%s' is not a registered sub-repo (registered: %s)", name, u.names())
	}
	return u.sub(name)
}

// trackerBefore orders tracking issues of one milestone: open before closed,
// then the lower number.
func trackerBefore(a, b Issue) bool {
	if (a.State == "open") != (b.State == "open") {
		return a.State == "open"
	}
	return tracker.CompareKeys(a.Key, b.Key) < 0
}

// createSubMilestone is _create_sub_milestone: the first use of mid in sub
// creates its native milestone "MNN — <title>", titled after the home
// tracking issue. ok is false when the milestone has no tracking issue.
func (u *Umbrella) createSubMilestone(sub *Issues, mid string) (string, bool, error) {
	home, err := u.homeSub()
	if err != nil {
		return "", false, err
	}
	tr, err := home.tracker()
	if err != nil {
		return "", false, err
	}
	all, err := tr.List(u.ctx(), tracker.ListFilter{State: "all", Labels: []string{config.Label(u.Cfg, "milestoneTracker")}})
	if err != nil {
		return "", false, err
	}
	var best *Issue
	for i := range all {
		is := all[i]
		id, _, ok := ms.ParseTitle(is.Title)
		if !tracker.HasLabel(tr, is.Labels, config.Label(u.Cfg, "milestoneTracker")) || !ok || id != mid {
			continue
		}
		// Lowest open number wins; the lowest closed one when none is open.
		if best == nil || trackerBefore(is, *best) {
			best = &all[i]
		}
	}
	if best == nil {
		return "", false, nil
	}
	native := pystr.Strip(best.Title)
	mk, err := capability[MilestoneCreator](sub, fmt.Sprintf("the tracker of %s cannot create milestones", sub.Repo))
	if err != nil {
		return "", false, err
	}
	if _, err := mk.CreateMilestone(u.ctx(), native, ""); err != nil {
		return "", false, err
	}
	return native, true, nil
}

var (
	_ Backend     = (*Umbrella)(nil)
	_ Workflow    = (*Umbrella)(nil)
	_ ItemTracker = (*Umbrella)(nil)
)

// UpdateDetail rewrites the item's body on its sub-repo's tracker.
func (u *Umbrella) UpdateDetail(ref string, fn func(old string) (string, error)) error {
	_, err := viaOwner(u, ref, func(s *Issues, plain string) (struct{}, error) { return struct{}{}, s.UpdateDetail(plain, fn) })
	return err
}
