package round

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/l4ci/rota/internal/fsio"
	"github.com/l4ci/rota/internal/labels"
	"github.com/l4ci/rota/internal/stamp"
	"github.com/l4ci/rota/internal/strutil"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/l4ci/rota/internal/backlog"
	"github.com/l4ci/rota/internal/mapqa"
	"github.com/l4ci/rota/internal/marker"
	"github.com/l4ci/rota/internal/roundcfg"
	"github.com/l4ci/rota/internal/tracker"
	"github.com/l4ci/rota/internal/worker"
)

// The automatic architecture review (#53). A round counts the items closed
// since the last review that were not themselves refactoring, and when that
// reaches round.architectureEvery, or a slot is idle with nothing assignable,
// it mints one review item per area. Each item is one `/rota-refactor <area>`
// (findings only) run by whichever worker takes it.

// RefactorLabel marks refactor findings and review items; they do not count
// toward the next review.
const RefactorLabel = labels.Refactor

// ReviewPrefix opens the title of a review item or a refactor finding
// (`arch(<area>): …`). ReviewSuffix ends a review item's title only.
const (
	ReviewPrefix = "arch("
	ReviewSuffix = "): architecture review"
)

// Review triggers.
const (
	TriggerThreshold  = "threshold"
	TriggerQueueEmpty = "queue-empty"
)

// WholeRepo is the one area of a review when no area is configured and the
// repo has no subsystem map.
const WholeRepo = "repo"

// IsReviewTitle reports whether title names a review item.
func IsReviewTitle(title string) bool {
	return strings.HasPrefix(title, ReviewPrefix) && strings.HasSuffix(title, ReviewSuffix)
}

// isRefactorTitle reports a refactor-shaped title: a review or a finding.
func isRefactorTitle(title string) bool { return strings.HasPrefix(title, ReviewPrefix) }

// ReviewTitle is the title of the review item for area.
func ReviewTitle(area string) string { return ReviewPrefix + area + ReviewSuffix }

// Architecture is where a round stands against its next review.
type Architecture struct {
	Every int    // round.architectureEvery; 0 is off
	Count int    // closed non-refactor items since the last review; -1 when unknown
	Since string // when the last review was recorded, "" for none
	// Until is how many more closed items reach the threshold, 0 when due
	// or off.
	Until   int
	Idle    int      // roster slots holding nothing
	Pending []string // open review items: a review is in flight
	Areas   []string // what a review would be split into
	// IdleMinItems is round.architectureIdleMinItems: the closed items the
	// queue-empty trigger needs. Cooling is set while the last review is
	// younger than round.architectureIdleMinHours; Slate when the round's
	// scope is a slate. Either keeps queue-empty from firing.
	IdleMinItems int
	Cooling      bool
	Slate        bool
	Due          bool
	Trigger      string // TriggerThreshold or TriggerQueueEmpty when Due
	// Unavailable says why Count could not be read.
	Unavailable string
	// SkipAt and SkipNote record the last skipped review.
	SkipAt, SkipNote string
}

// SkipLine describes the last skipped review, empty when none was skipped.
func (a Architecture) SkipLine() string {
	if a.SkipAt == "" {
		return ""
	}
	return fmt.Sprintf("last architecture review skip: %s (%s)", a.SkipAt, a.SkipNote)
}

// SkipReview records a maintainer's decision to skip the review: the counter
// restarts as after a review, and the time and note are kept for display.
// It runs under the review-mint lock so it cannot interleave with a mint.
func (e Env) SkipReview(ctx context.Context, root string, be backlog.Backend, note string) error {
	return fsio.Locked(filepath.Join(filepath.Dir(worker.RegistryPath(root)), "review-mint"), mintLockTimeout, func() error {
		if _, err := e.RestartRefactorPressure(ctx, root, be); err != nil {
			return err
		}
		at := stamp.Format(e.now())
		return worker.Update(root, func(d *worker.Doc) { RecordSkip(d, at, note) })
	})
}

// Line is the one-line status, empty when the review is off.
func (a Architecture) Line() string {
	switch {
	case a.Every == 0:
		return ""
	case len(a.Pending) > 0:
		return fmt.Sprintf("architecture review in progress (%s)", strings.Join(a.Pending, ", "))
	case a.Count < 0:
		return "architecture review: closed-item count unavailable (" + a.Unavailable + ")"
	case a.Due:
		return fmt.Sprintf("architecture review due (%s)", a.Trigger)
	}
	return fmt.Sprintf("architecture review in %d issues", a.Until)
}

// Architecture reads the counter and decides whether a review is due. cands
// are the round's current candidates: with none ready and a slot idle, the
// queue is dry.
func (e Env) Architecture(ctx context.Context, root string, be backlog.Backend, set roundcfg.Settings, cands []Candidate) (Architecture, error) {
	a, ready, err := e.ArchitectureFacts(ctx, root, be, set, cands)
	if err != nil {
		return a, err
	}
	return DecideReview(a, ready), nil
}

// ArchitectureFacts reads what the review decision rests on and decides
// nothing: the counter, the pending items, the idle slots, and whether any
// candidate is ready. DecideReview turns them into Due.
func (e Env) ArchitectureFacts(ctx context.Context, root string, be backlog.Backend, set roundcfg.Settings, cands []Candidate) (a Architecture, ready bool, err error) {
	return e.architectureFacts(ctx, root, be, set, cands, true)
}

// InspectArchitectureFacts reads the same review inputs without seeding the
// review timestamp or updating the closed-item cache in the registry.
func (e Env) InspectArchitectureFacts(ctx context.Context, root string, be backlog.Backend, set roundcfg.Settings, cands []Candidate) (Architecture, bool, error) {
	return e.architectureFacts(ctx, root, be, set, cands, false)
}

func (e Env) architectureFacts(ctx context.Context, root string, be backlog.Backend, set roundcfg.Settings, cands []Candidate, persist bool) (a Architecture, ready bool, err error) {
	rv := ReviewOf(worker.LoadRegistryTolerant(root))
	a = Architecture{Every: set.ArchitectureEvery, Since: rv.At, IdleMinItems: set.ArchitectureIdleMinItems, SkipAt: rv.SkipAt, SkipNote: rv.SkipNote}
	if a.Every == 0 {
		return a, false, nil
	}
	scope, _ := ScopeOf(root, set, "")
	a.Slate = scope == roundcfg.ScopeSlate
	items, err := be.List(false)
	if err != nil {
		return a, false, err
	}
	a.Pending = pendingReviews(root, items)
	reg, err := worker.LoadRegistry(root)
	if err != nil {
		return a, false, err
	}
	active, _ := Members(reg, set)
	a.Idle = CountIdle(reg, active)
	a.Areas, err = reviewAreas(root, set)
	if err != nil {
		return a, false, err
	}

	a.Count, a.Unavailable = e.closedSinceReview(ctx, root, be, &a.Since, persist)
	if at, err := stamp.Parse(a.Since); err == nil && set.ArchitectureIdleMinHours > 0 {
		a.Cooling = e.now().Sub(at) < time.Duration(set.ArchitectureIdleMinHours)*time.Hour
	}
	for _, c := range cands {
		if c.Ready() {
			ready = true
			break
		}
	}
	return a, ready, nil
}

// pendingReviews are the open review items this round minted.
func pendingReviews(root string, items []backlog.Item) []string {
	var out []string
	minted := MintedReviews(root)
	for _, it := range items {
		if IsReviewTitle(it.Title) && minted[worker.NormID(it.ID)] {
			out = append(out, it.ID)
		}
	}
	return out
}

// PendingReviews lists the open review items this round minted, nil when the
// backlog cannot be read.
func PendingReviews(root string, be backlog.Backend) []string {
	items, err := be.List(false)
	if err != nil {
		return nil
	}
	return pendingReviews(root, items)
}

// DecideReview is the one rule for when a review is due, shared by the tick,
// `round architecture` and `round status`. It sets Until, Due and Trigger on
// the facts and is pure. ready says some candidate can be assigned.
func DecideReview(a Architecture, ready bool) Architecture {
	if a.Every == 0 || a.Count < 0 || len(a.Pending) > 0 {
		return a
	}
	if a.Count < a.Every {
		a.Until = a.Every - a.Count
	}
	switch {
	case a.Count >= a.Every:
		a.Due, a.Trigger = true, TriggerThreshold
	case a.Idle > 0 && !ready && a.Count > 0 && a.Count >= a.IdleMinItems && !a.Cooling && !a.Slate:
		// Enough closed since a review that is not recent, a slot is free and
		// nothing can be given to it: spend the slot on a review. A slate
		// round states its own need, so an idle slot there is not a dry queue.
		a.Due, a.Trigger = true, TriggerQueueEmpty
	}
	return a
}

// closedSinceReview counts the closed non-refactor items since the last
// review: from the tracker in issue mode, from counters.json in file mode.
// It returns -1 and why when the source cannot be read.
//
// With no review recorded, the first sight of the tracker seeds the timestamp
// (unratified: nobody chose that moment) and counts from there, so a repo with
// a long closed history does not trigger a review at once. The forge listing
// is cached in the registry for closedCacheTTL: status, candidates and start
// would otherwise each fetch every closed issue.
func (e Env) closedSinceReview(ctx context.Context, root string, be backlog.Backend, since *string, persist bool) (int, string) {
	if rc, ok := backlog.RefactorOf(be); ok {
		feats, bugs, err := rc.RefactorAge()
		if err != nil {
			return -1, err.Error()
		}
		return numOf(feats) + numOf(bugs), ""
	}
	if e.Forge == nil {
		return -1, strutil.FirstNonEmpty(e.ForgeErr, "no forge")
	}
	if *since == "" {
		at := stamp.Format(e.now())
		if persist {
			if err := worker.Update(root, func(d *worker.Doc) { SeedReview(d, at) }); err != nil {
				return -1, err.Error()
			}
		}
		*since = at
		return 0, ""
	}
	if n, ok := e.cachedClosed(root, *since); ok {
		return n, ""
	}
	floor, _ := stamp.Parse(*since)
	closed, err := e.Forge.List(ctx, tracker.ListFilter{State: "closed"})
	if err != nil {
		return -1, err.Error()
	}
	n := 0
	for _, is := range closed {
		if is.StateReason == tracker.CloseNotPlanned || isRefactorTitle(is.Title) || tracker.HasLabel(e.Forge, is.Labels, RefactorLabel) {
			continue
		}
		if !floor.IsZero() {
			at, err := stamp.ParseRFC3339(is.ClosedAt)
			if err != nil || !at.After(floor) {
				continue
			}
		}
		n++
	}
	checked := stamp.Format(e.now())
	// A failed cache write only costs the next call a refetch.
	if persist {
		_ = worker.Update(root, func(d *worker.Doc) { CacheClosedCount(d, checked, *since, n) })
	}
	return n, ""
}

// RefactorPressure is the refactor pressure counter of the backend: the count
// Architecture reports, read without writing the registry. It is what
// `rota refactor age` prints.
func (e Env) RefactorPressure(ctx context.Context, root string, be backlog.Backend) (int, error) {
	since := ReviewSince(root)
	n, why := e.closedSinceReview(ctx, root, be, &since, false)
	if n < 0 {
		return 0, errors.New(why)
	}
	return n, nil
}

// RestartRefactorPressure restarts the counter as a manual refactor ends: the
// file backend zeroes counters.json, the issue backend stamps now as the review
// time, so the issues closed so far no longer count. changed is whether the
// counter was non-zero (always true when the count cannot be read).
func (e Env) RestartRefactorPressure(ctx context.Context, root string, be backlog.Backend) (changed bool, err error) {
	if rc, ok := backlog.RefactorOf(be); ok {
		return rc.RefactorReset()
	}
	n, err := e.RefactorPressure(ctx, root, be)
	changed = err != nil || n > 0
	at := stamp.Format(e.now())
	return changed, worker.Update(root, func(d *worker.Doc) { StampReview(d, at) })
}

// closedCacheTTL is how long a closed-item count is reused.
const closedCacheTTL = 5 * time.Minute

// cachedClosed is the saved closed-item count for the review recorded at since,
// when it is younger than closedCacheTTL.
func (e Env) cachedClosed(root, since string) (int, bool) {
	c := ReviewOf(worker.LoadRegistryTolerant(root)).Closed // a cache read: a corrupt registry is a miss
	if c == nil || c.Since != since {
		return 0, false
	}
	at, err := stamp.Parse(c.Checked)
	if err != nil || e.now().Sub(at) >= closedCacheTTL || e.now().Before(at) {
		return 0, false
	}
	return c.Count, true
}

func numOf(v any) int {
	switch t := v.(type) {
	case json.Number:
		f, _ := t.Float64()
		return int(f)
	case float64:
		return int(t)
	case int:
		return t
	}
	return 0
}

// reviewAreas is round.architectureAreas, else the names of the subsystem
// map, else the whole repo as one area.
func reviewAreas(root string, set roundcfg.Settings) ([]string, error) {
	if len(set.ArchitectureAreas) > 0 {
		return set.ArchitectureAreas, nil
	}
	// Names only: mapqa.Stats also walks history for each entry's staleness.
	subs, err := mapqa.Entries(root)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, s := range subs {
		out = append(out, s.Name)
	}
	if len(out) == 0 {
		out = []string{WholeRepo}
	}
	return out, nil
}

// MintedReviews are the review items this round minted, from the registry.
// Only these bypass the scope: a title alone is not trusted, since anyone who
// can file an issue could name one.
func MintedReviews(root string) map[string]bool {
	out := map[string]bool{}
	// Read-only: the verbs that mint or assign read the registry strictly.
	for _, id := range ReviewOf(worker.LoadRegistryTolerant(root)).Items {
		out[worker.NormID(id)] = true
	}
	return out
}

// mintedReview says whether a round minted review item it: the registry
// records it (main), or the item carries main's review-minted comment from an
// author with write access (a support machine, whose registry never saw it).
// The title alone is never trusted. A failed trust lookup is an error, not a
// refusal.
func (e Env) mintedReview(ctx context.Context, root string, be Board, it *backlog.Item) (bool, error) {
	if MintedReviews(root)[worker.NormID(it.ID)] {
		return true, nil
	}
	cs, err := be.Comments(it.ID, "")
	if err != nil {
		return false, wrap(err)
	}
	trust := worker.NewMarkerTrust(ctx, e.Forge)
	for _, c := range cs {
		if !marker.IsReviewMinted(c.Text) {
			continue
		}
		ok, err := trust.Writer(c.Who)
		if err != nil {
			return false, err
		}
		if ok {
			return true, nil
		}
	}
	return false, nil
}

// Deliverable is what an assigned item must end with.
type Deliverable int

const (
	DeliverPR      Deliverable = iota // a PR: the ordinary item
	DeliverFinding                    // a finding comment: a decision:research item
	DeliverReview                     // filed review issues, no PR: a review the round minted
)

// Deliverable answers what item it must deliver. The brief, the accept hint
// and `worker done` all ask it, so a worker is never told to skip a PR that
// accept then refuses. A research item keeps its finding. A review-shaped
// title delivers a review only when mintedReview accepts it; any other title
// starts no tracker read. A failed trust lookup is an error, not a PR.
func (e Env) Deliverable(ctx context.Context, root string, be Board, it *backlog.Item) (Deliverable, error) {
	if d, err := DecisionOf(be.Capabilities(), *it); err == nil && d == DecisionResearch {
		return DeliverFinding, nil
	}
	if !IsReviewTitle(it.Title) {
		return DeliverPR, nil
	}
	minted, err := e.mintedReview(ctx, root, be, it)
	if err != nil || !minted {
		return DeliverPR, err
	}
	return DeliverReview, nil
}

// ReviewSince is the time the last review was minted, "" when none was.
func ReviewSince(root string) string {
	return ReviewOf(worker.LoadRegistryTolerant(root)).At // display; Architecture reads the registry strictly right after
}

// MintReview creates one review item per area, labels them refactor in issue
// mode, and records the review so the counter restarts. It returns the new
// item IDs in area order. Call it only when Architecture says Due.
//
// The facts a caller decided on were read before this call, so a concurrent
// caller (a `round architecture` run beside the autopilot tick) may have
// minted in between. MintReview serialises callers on a review-mint lock and
// re-checks under it: when the review time moved or a review item is already
// open, the facts are stale and it mints nothing, returning no ids and no
// error (#2747).
func (e Env) MintReview(ctx context.Context, root string, be backlog.Backend, a Architecture, round int) ([]string, error) {
	var ids []string
	err := fsio.Locked(filepath.Join(filepath.Dir(worker.RegistryPath(root)), "review-mint"), mintLockTimeout, func() error {
		stale, err := e.reviewStale(root, be, a)
		if err != nil || stale {
			return err
		}
		ids, err = e.mintReview(ctx, root, be, a, round)
		return err
	})
	return ids, err
}

// mintLockTimeout bounds the wait for another caller's mint, which creates
// one tracker item per area.
const mintLockTimeout = 5 * time.Minute

// reviewStale says whether a review was minted since the caller read a: the
// recorded review time moved, or a review item is open.
func (e Env) reviewStale(root string, be backlog.Backend, a Architecture) (bool, error) {
	reg, err := worker.LoadRegistry(root)
	if err != nil {
		return false, err
	}
	if ReviewOf(reg).At != a.Since {
		return true, nil
	}
	items, err := be.List(false)
	if err != nil {
		return false, err
	}
	return len(pendingReviews(root, items)) > 0, nil
}

func (e Env) mintReview(ctx context.Context, root string, be backlog.Backend, a Architecture, round int) ([]string, error) {
	var ids []string
	// Created items are recorded even when a later step fails: they are then
	// recognised and show as a review in flight, so the next run neither
	// re-creates them nor counts them.
	fail := func(err error) ([]string, error) {
		if len(ids) > 0 {
			if uerr := worker.Update(root, func(d *worker.Doc) { RecordReviewItems(d, ids) }); uerr != nil {
				err = fmt.Errorf("%w (and recording %s: %v)", err, strings.Join(ids, ", "), uerr)
			}
		}
		return ids, err
	}
	for _, area := range a.Areas {
		res, err := be.Create(backlog.CreateInput{
			Kind:    "tasks",
			Title:   ReviewTitle(area),
			Desc:    fmt.Sprintf("Run %s (findings only) and file each finding as a refactor issue.", refactorCmd(area)),
			Body:    []byte(reviewBody(area, a)),
			HasBody: true,
		})
		if err != nil {
			return fail(err)
		}
		ids = append(ids, res.ID)
		// The registry is main's alone: this comment is how a support machine
		// learns the title is not a lookalike.
		if _, err := be.AddComment(res.ID, "feedback", marker.ReviewMintedLine(round)+"\nMinted by main in round "+strconv.Itoa(round)+": architecture review of "+area+"."); err != nil {
			// Nothing re-posts it, and a support machine refuses an item
			// without it for good: name the manual recovery.
			return fail(fmt.Errorf("%w (review %s exists without its review-minted comment, so a support machine will refuse it: post a comment on it starting with %s)", err, res.ID, marker.ReviewMintedLine(round)))
		}
		if n := issueNumber(be, res.ID); n != "" && e.Forge != nil {
			if err := e.Forge.AddLabels(ctx, n, []string{RefactorLabel}, true); err != nil {
				return fail(err)
			}
		}
	}
	if rc, ok := backlog.RefactorOf(be); ok {
		if _, err := rc.RefactorReset(); err != nil {
			return fail(err)
		}
	}
	at := stamp.Format(e.now())
	// Cumulative: a review item still open from an earlier review stays recognised.
	err := worker.Update(root, func(d *worker.Doc) { StartReview(d, at, round, a.Trigger, ids) })
	return ids, err
}

func issueNumber(be backlog.Backend, id string) tracker.IssueKey {
	it, err := be.Get(id)
	if err != nil || it == nil {
		return ""
	}
	return it.IssueKey()
}

func reviewBody(area string, a Architecture) string {
	return fmt.Sprintf(`Automatic architecture review of **%s**, triggered by %s (%d items closed since the last review).

Run %s and nothing else: the review changes no code. File each finding as an issue labelled `+"`refactor`"+`; the label keeps findings out of the count for the next review.

## Acceptance

- [ ] %s ran in findings-only mode
- [ ] every finding is filed as a refactor issue, or the report says none was found
`, area, a.Trigger, a.Count, "`"+refactorCmd(area)+"`", refactorCmd(area))
}

// refactorCmd is the review command for an area; the whole repo takes none.
func refactorCmd(area string) string {
	if area == WholeRepo {
		return "/rota-refactor"
	}
	return "/rota-refactor " + area
}

// CurrentRound is the round number worker.CurrentRound names for root, 0 before a start.
func (e Env) CurrentRound(ctx context.Context, root string) int {
	return e.currentRound(ctx, root)
}
