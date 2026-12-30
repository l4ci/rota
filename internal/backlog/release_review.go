package backlog

import (
	"context"
	"errors"
	"slices"
	"strconv"

	"github.com/l4ci/rota/internal/config"
	"github.com/l4ci/rota/internal/exitcode"
	"github.com/l4ci/rota/internal/labels"
	"github.com/l4ci/rota/internal/marker"
	ms "github.com/l4ci/rota/internal/milestone"
	"github.com/l4ci/rota/internal/pystr"
	"github.com/l4ci/rota/internal/strutil"
	"github.com/l4ci/rota/internal/tracker"
)

// PRForge is the part of tracker.Forge the review queue and the PR merge need
// beside the issue Tracker: the open PRs and the merge.
type PRForge interface {
	OpenPRs(ctx context.Context) ([]tracker.PR, error)
	PRView(ctx context.Context, pr int) (tracker.PRInfo, error)
	PRMerge(ctx context.Context, pr int, o tracker.MergeOpts) (string, error)
	PRFiles(ctx context.Context, pr int) ([]string, error)
}

// MergeApprover is the gate MergePRGated runs once the PR and its items
// resolve, before the proof check: pr is the selected open PR and head is its
// pinned commit for the verdict check (B3), and files lists the
// PR's changed paths on demand, for merge approval (B1). A non-nil error stops
// the merge with nothing changed; a refusal does the same and comes back in
// MergeResult.Refusal.
type MergeApprover func(pr tracker.PR, head string, files func() ([]string, error)) (*exitcode.Refusal, error)

// Lander puts PR pr on the base branch pinned to head, the commit the gates
// judged, and returns the merge commit sha. The landing adapter lives outside
// the item backend, so the caller injects it. A merge the forge refused is the
// lander's to report; MergePRGated passes its error through.
type Lander func(ctx context.Context, f PRForge, pr int, head string) (string, error)

// ReleaseTracker is the part of tracker.Adapter the release calls need: the
// native milestones and the issues in one.
type ReleaseTracker interface {
	MilestoneTracker
	IssuesInMilestone(ctx context.Context, title, state string) ([]tracker.Issue, error)
}

// prForge is where the PRs of this backlog are. own says the forge is also the
// issue tracker (GitHub, GitLab), so a merge there closes the issues it links;
// Jira, Linear and It's a Plan have no PRs, and theirs are on NewForge.
func (b *Issues) prForge() (f PRForge, own bool, err error) {
	tr, err := b.tracker()
	if err != nil {
		return nil, false, err
	}
	if f, ok := tr.(PRForge); ok {
		return f, true, nil
	}
	if b.NewForge == nil {
		return nil, false, errors.New(noPRSupport)
	}
	f, err = b.NewForge()
	return f, false, err
}

// closedBy is the issues of this tracker pr closes, by the tracker's own rule.
func (b *Issues) closedBy(pr tracker.PR) []tracker.IssueKey {
	return b.Tracker.ClosedKeys(tracker.ClosingSource{Body: pr.Body, Title: pr.Title, Branch: pr.Branch})
}

// ---- review queue ----------------------------------------------------------

// QueueEntry is one issue waiting for review and the open PRs that close it.
type QueueEntry struct {
	ID, Type string // the issue number ("<repo>:<number>" in an umbrella) and its type letter
	Number   int
	Title    string
	Repo     string // the sub-repo in an umbrella, else ""
	PRs      []tracker.PR
}

// ReviewQueue lists the open issues labelled needs-review with the open PRs
// that close them, lowest number first (IssueBackend.review_queue). It
// makes one issue list and one PR list and matches in memory.
func (b *Issues) ReviewQueue() ([]QueueEntry, error) {
	forge, _, err := b.prForge()
	if err != nil {
		return nil, err
	}
	label := config.Label(b.Cfg, "needsReview")
	list, err := b.Tracker.List(b.ctx(), tracker.ListFilter{State: "open", Labels: []string{label}})
	if err != nil {
		return nil, err
	}
	issues := b.itemsOf(list)
	prs, err := forge.OpenPRs(b.ctx())
	if err != nil {
		return nil, err
	}
	sortByKey(issues)
	out := make([]QueueEntry, 0, len(issues))
	for _, is := range issues {
		linked := []tracker.PR{}
		for _, pr := range prs {
			if slices.Contains(b.closedBy(pr), is.Key) {
				linked = append(linked, pr)
			}
		}
		out = append(out, QueueEntry{ID: is.Key.String(), Type: b.Letter(is), Number: is.Num(), Title: displayTitle(is.Title), PRs: linked})
	}
	return out, nil
}

// ---- PR merge --------------------------------------------------------------

// MergeResult is what MergePR did. SHA is empty and Unproven set when the
// proof gate stopped the merge.
type MergeResult struct {
	SHA      string
	Closed   []ItemRef
	Unproven []ItemRef
	// Failed lists the linked items whose close failed after the merge landed.
	Failed []ItemFailure
	// LeftOpen lists the partial slices a milestone merge did not close.
	LeftOpen []ItemRef
	// ToClose lists the linked items still open because their tracker is not
	// the forge: closing them is the caller's step.
	ToClose []ItemRef
	// Refusal is the approver's refusal: nothing merged.
	Refusal *exitcode.Refusal
}

// ItemFailure is a linked item the post-merge close could not finish.
type ItemFailure struct {
	ID  string
	Err error
	// Label must be on the item before it closes; empty off a milestone branch.
	Label string
}

// ItemRef is an item as an issue ID plus its type letter; a tracker key
// (PROJ-123) has no letter.
type ItemRef struct{ ID, Type string }

// Ref is the old "F12" spelling.
func (r ItemRef) Ref() string { return r.Type + r.ID }

// MergePRGated merges PR pr and makes sure the items it links end up closed
// (IssueBackend.merge_pr). Linked is items when non-nil, else every issue the
// PR closes by the issue tracker's rule. Proof is checked before merging,
// because a merge into the default branch lets the host close the issue and
// skip the gate: any open linked item without proof stops the merge, flips to changes-requested with a
// feedback comment, and the result lists it as Unproven. Otherwise the PR
// merges, the linked items the host left open close as done with the merge
// sha, and the merged branch's claim on each closed item ends. On a milestone branch each item is labelled before it closes, and an
// open partial slice stays open, as in the worker gate. An open item of a
// tracker that is not the forge stays open too (ToClose). An unknown PR (items
// nil only) or item wraps ErrNotFound; a merge the lander refuses comes back
// as its own error. approve is the B1 and B3 merge gates (nil: none).
func (b *Issues) MergePRGated(pr int, items []string, approve MergeApprover, lander Lander) (MergeResult, error) {
	forge, own, err := b.prForge()
	if err != nil {
		return MergeResult{}, err
	}
	explicit := items != nil
	prs, err := forge.OpenPRs(b.ctx())
	if err != nil {
		return MergeResult{}, err
	}
	var found *tracker.PR
	for i := range prs {
		if prs[i].Number == pr {
			found = &prs[i]
			break
		}
	}
	if !explicit {
		if found == nil {
			return MergeResult{}, errf(ErrNotFound, "PR %d is not open", pr)
		}
		for _, key := range b.closedBy(*found) {
			items = append(items, key.Ref())
		}
	}
	var linked []string
	for _, ref := range items { // resolve before merging so a bad ref fails with nothing merged
		if explicit {
			_, id, err := b.require(ref)
			if err != nil {
				return MergeResult{}, err
			}
			linked = append(linked, id)
			continue
		}
		is, ok, err := b.lookup(ref) // a tracker issue is not an item
		if err != nil {
			return MergeResult{}, err
		}
		if ok {
			linked = append(linked, refTag(b.Letter(is), is))
		}
	}
	// The contract makes a PR that is not open exit 3 with --items too. The
	// Python checked it only without them and let the forge refuse the merge;
	// checking here, after the items resolve, keeps its call order.
	if found == nil {
		return MergeResult{}, errf(ErrNotFound, "PR %d is not open", pr)
	}
	// Pin the merge to the head the gates below judge: a push after this read
	// is refused by the forge instead of landing unreviewed.
	info, err := forge.PRView(b.ctx(), pr)
	if err != nil {
		return MergeResult{}, err
	}
	if approve != nil {
		ref, err := approve(*found, info.HeadSHA, func() ([]string, error) { return forge.PRFiles(b.ctx(), pr) })
		if ref != nil {
			return MergeResult{Refusal: ref}, nil
		}
		if err != nil {
			return MergeResult{}, err
		}
	}
	var unproven []string
	ignoredBy := map[string][]string{}
	proven := map[tracker.IssueKey]bool{}
	for _, ref := range linked {
		is, id, err := b.require(ref)
		if err != nil {
			return MergeResult{}, err
		}
		if is.State != "open" || proven[is.Key] {
			continue
		}
		notes := b.noteSnapshot(is)
		if _, err := b.completionAcceptance(is, id, CompleteInput{Reason: "done"}, notes); err != nil {
			return MergeResult{}, err
		}
		n, ignored, err := notes.proofCount(b.CountProof)
		if err != nil {
			return MergeResult{}, err
		}
		if n <= 0 {
			unproven = append(unproven, id)
			ignoredBy[id] = ignored
		} else {
			proven[is.Key] = true
		}
	}
	if len(unproven) > 0 {
		for _, id := range unproven {
			if _, err := b.SetState(id, "changes-requested"); err != nil {
				return MergeResult{}, err
			}
			msg := "PR " + strconv.Itoa(pr) + " not merged: no proof recorded for " + id + ignoredNoteSuffix(ignoredBy[id]) + ". " +
				"Add proof with rota proof add, then run the review again."
			if _, err := b.AddComment(id, "feedback", msg); err != nil {
				return MergeResult{}, err
			}
		}
		return MergeResult{Unproven: itemRefs(unproven)}, nil
	}
	sha, err := lander(b.ctx(), forge, pr, info.HeadSHA)
	if err != nil {
		return MergeResult{}, err
	}
	// The PR is merged: from here an error must not hide the SHA. Try every
	// item and report which closed and which did not.
	var closed, leftOpen, toClose []string
	var failed []ItemFailure
	label := ms.LandedLabel(info.Base)
	for _, ref := range linked {
		is, id, err := b.require(ref)
		if err != nil {
			failed = append(failed, ItemFailure{ID: itemRef(ref).ID, Err: err, Label: label}) // the spelling Closed has: ref is "F12", linked by refTag
			continue
		}
		if label != "" {
			if is.State == "open" && tracker.HasLabel(b.Tracker, is.Labels, labels.PartialSlice) {
				leftOpen = append(leftOpen, id)
				continue
			}
			// Label first: a closed item without it reads as work on main.
			if !tracker.HasLabel(b.Tracker, is.Labels, label) {
				if err := b.Tracker.AddLabels(b.ctx(), is.Key, []string{label}, true); err != nil {
					failed = append(failed, ItemFailure{ID: itemRef(id).ID, Err: err, Label: label})
					continue
				}
			}
		}
		if is.State == "open" && !own {
			toClose = append(toClose, id)
			continue
		}
		if is.State == "open" {
			in := CompleteInput{Commit: strutil.ShortSHA(sha), Reason: "done"}
			if proven[is.Key] {
				_, err = b.closeIssue(is, in, "")
			} else {
				// An item closed before the gate may have been reopened
				// during landing. It has not passed a gate yet.
				_, err = b.Complete(id, in)
			}
		} else {
			_, err = b.applyState(is, "") // the host closed it on merge; it leaves the state label behind
		}
		if err != nil {
			failed = append(failed, ItemFailure{ID: itemRef(id).ID, Err: err, Label: label})
			continue
		}
		closed = append(closed, id)
		// The merged branch's own claim (`work start` claims as the branch) is
		// finished, so a reopened item is free. Any other claim may be a live
		// worker's and stays; a fork can reuse the branch name.
		if found.SameRepository {
			if _, err := b.Release(id, info.Head); err != nil {
				b.warn("release claim " + info.Head + " on " + itemRef(id).ID + ": " + err.Error())
			}
		}
	}
	return MergeResult{SHA: sha, Closed: itemRefs(closed), Failed: failed, LeftOpen: itemRefs(leftOpen), ToClose: itemRefs(toClose)}, nil
}

// itemRef splits a refTag spelling into ID and type.
func itemRef(tag string) ItemRef {
	if tracker.IssueKey(tag).Project() != "" {
		return ItemRef{ID: tag}
	}
	return ItemRef{ID: tag[1:], Type: tag[:1]}
}

func itemRefs(ids []string) []ItemRef {
	out := make([]ItemRef, 0, len(ids))
	for _, id := range ids {
		out = append(out, itemRef(id))
	}
	return out
}

// ---- release ---------------------------------------------------------------

// releaseIssuesOpt is the issues of milestone mid's native milestone, tracking
// issue excluded, by number (_release_issues); with optional (an umbrella
// sub-repo other than home) the tracking issue may be absent.
func (b *Issues) releaseIssuesOpt(mid string, optional bool) ([]Issue, error) {
	rt, err := capability[ReleaseTracker](b, noMilestoneSupport)
	if err != nil {
		return nil, err
	}
	var tracking Issue
	if optional {
		all, err := b.trackingIssues()
		if err != nil {
			return nil, err
		}
		tracking = all[mid]
	} else if tracking, err = b.TrackerIssue(mid); err != nil {
		return nil, err
	}
	ms, err := b.nativeMilestone(rt, mid, tracking)
	if err != nil {
		return nil, err
	}
	if ms == nil {
		return nil, errf(ErrNotFound, "milestone %s has no native milestone on the issue tracker", mid)
	}
	all, err := rt.IssuesInMilestone(b.ctx(), ms.Title, "all")
	if err != nil {
		return nil, err
	}
	out := slices.DeleteFunc(b.itemsOf(all), func(is Issue) bool { return is.Key == tracking.Key })
	sortByKey(out)
	return out, nil
}

// Blocker is an open issue that holds a release back, with the state label
// that does it.
type Blocker struct {
	Issue Issue
	Label string
}

// ReleaseFeatures is the body of every feature of milestone mid, open or
// closed, except those closed as not planned.
func (b *Issues) ReleaseFeatures(mid string) ([]string, error) { return b.releaseFeatures(mid, false) }

func (b *Issues) releaseFeatures(mid string, optional bool) ([]string, error) {
	issues, err := b.releaseIssuesOpt(mid, optional)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, is := range issues {
		if b.Letter(is) == "F" && !(is.State == "closed" && is.StateReason == tracker.CloseNotPlanned) {
			out = append(out, is.Body)
		}
	}
	return out, nil
}

// ReleaseGate lists the open issues of milestone mid: those carrying an
// in-progress, needs-review or changes-requested label block the release,
// every other open one is a warning (IssueBackend.release_gate).
func (b *Issues) ReleaseGate(mid string) (blocked []Blocker, warn []Issue, err error) {
	return b.releaseGate(mid, false)
}

func (b *Issues) releaseGate(mid string, optional bool) (blocked []Blocker, warn []Issue, err error) {
	issues, err := b.releaseIssuesOpt(mid, optional)
	if err != nil {
		return nil, nil, err
	}
	for _, is := range issues {
		if is.State != "open" {
			continue
		}
		if held := b.heldStateLabels(is, "inProgress", "needsReview", "changesRequested"); len(held) > 0 {
			blocked = append(blocked, Blocker{is, held[0]})
		} else {
			warn = append(warn, is)
		}
	}
	return blocked, warn, nil
}

// NoteRow is one release-notes line: an issue title and number.
type NoteRow struct {
	Title  string
	Number int    // 0 for a key issue
	Ref    string // the issue as users read it: #12, PROJ-123
}

// NoteSection is one release-notes heading and its rows.
type NoteSection struct {
	Name string
	Rows []NoteRow
}

// ReleaseNotes groups the issues of milestone mid that closed as completed:
// features under New, bugs under Fixed, the rest under Changed, always in that
// order (IssueBackend.release_notes).
func (b *Issues) ReleaseNotes(mid string) ([]NoteSection, error) { return b.releaseNotes(mid, false) }

func (b *Issues) releaseNotes(mid string, optional bool) ([]NoteSection, error) {
	issues, err := b.releaseIssuesOpt(mid, optional)
	if err != nil {
		return nil, err
	}
	out := []NoteSection{{Name: "New"}, {Name: "Fixed"}, {Name: "Changed"}}
	for _, is := range issues {
		if is.State != "closed" || is.StateReason != tracker.CloseCompleted {
			continue
		}
		i := 2
		switch b.Letter(is) {
		case "F":
			i = 0
		case "B":
			i = 1
		}
		out[i].Rows = append(out[i].Rows, NoteRow{oneLine(is.Title), is.Num(), is.Key.Ref()})
	}
	return out, nil
}

// ReleaseClose labels `released` and comments `Released in <tag>` on each
// completed issue of milestone mid (skipping what is there), then closes the
// native milestone and marks it shipped (IssueBackend.release_close). It
// returns the number of completed issues, and whether it wrote anything: a
// second run on a closed-out milestone writes nothing. On an error, changed
// says whether a write landed before it.
func (b *Issues) ReleaseClose(mid, tag string) (issues int, changed bool, err error) {
	if issues, changed, err = b.labelReleased(mid, tag, false); err != nil {
		return issues, changed, err
	}
	shipped, err := b.MilestoneStatus(mid, "shipped")
	return issues, changed || shipped, err
}

// labelReleased labels and comments the completed issues of mid
// (_label_released) and returns how many there are and whether it wrote.
func (b *Issues) labelReleased(mid, tag string, optional bool) (issues int, changed bool, err error) {
	all, err := b.releaseIssuesOpt(mid, optional)
	if err != nil {
		return 0, false, err
	}
	label := config.Label(b.Cfg, "released")
	// The marker keeps the comment from reading as a human's answer to an
	// escalation; a comment posted before markers existed still counts as seen.
	text := "Released in " + tag
	body := text + "\n\n" + marker.Line("released")
	for _, is := range all {
		if is.State != "closed" || is.StateReason != tracker.CloseCompleted {
			continue
		}
		issues++
		if !tracker.HasLabel(b.Tracker, is.Labels, label) {
			if err := b.Tracker.AddLabels(b.ctx(), is.Key, []string{label}, b.AutoCreate()); err != nil {
				return issues, changed, err
			}
			changed = true
		}
		comments, err := b.Tracker.Comments(b.ctx(), is.Key)
		if err != nil {
			return issues, changed, err
		}
		seen := false
		for _, c := range comments {
			got := pystr.Strip(c.Body)
			seen = seen || got == text || got == pystr.Strip(body)
		}
		if !seen {
			if _, err := b.Tracker.AddComment(b.ctx(), is.Key, body); err != nil {
				return issues, changed, err
			}
			changed = true
		}
	}
	return issues, changed, nil
}

// ---- umbrella --------------------------------------------------------------

// perRepo is the sub-repo a per-repo umbrella verb acts on: Scope (--repo),
// else the one the working directory is in (contract: scope S). At the
// umbrella root it needs --repo (UmbrellaBackend._sub).
func (u *Umbrella) perRepo() (string, *Issues, error) {
	name := u.readScope()
	if name == "" {
		return "", nil, errf(ErrInvalid, "umbrella issue mode needs --repo <name> (registered: %s)", u.names())
	}
	s, err := u.sub(name)
	return name, s, err
}

// ReviewQueue is the review queue of every sub-repo in scope, in registry
// order, with IDs as "<repo>:<number>".
func (u *Umbrella) ReviewQueue() ([]QueueEntry, error) {
	out := []QueueEntry{}
	err := u.eachScoped(func(name string, s *Issues) error {
		q, err := s.ReviewQueue()
		for _, e := range q {
			e.ID, e.Repo = qualifyID(name, e.ID), name
			out = append(out, e)
		}
		return err
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// MergePR merges PR pr of the --repo sub-repo. An --items reference qualified
// with another sub-repo is an error; the IDs it reports (closed, failed and
// unproven) are qualified.
func (u *Umbrella) MergePRGated(pr int, items []string, approve MergeApprover, lander Lander) (MergeResult, error) {
	name, s, err := u.perRepo()
	if err != nil {
		return MergeResult{}, err
	}
	var plain []string
	for _, ref := range items {
		owner, p, err := u.pick(ref)
		if err != nil {
			return MergeResult{}, err
		}
		if owner != nil && owner.Repo != name {
			return MergeResult{}, errf(ErrInvalid, "item %s belongs to %s, not %s", ref, owner.Repo, name)
		}
		plain = append(plain, p)
	}
	if items == nil {
		plain = nil
	}
	res, err := s.MergePRGated(pr, plain, approve, lander)
	for i := range res.Closed {
		res.Closed[i].ID = qualifyID(name, res.Closed[i].ID)
	}
	for i := range res.Unproven {
		res.Unproven[i].ID = qualifyID(name, res.Unproven[i].ID)
	}
	for i := range res.LeftOpen {
		res.LeftOpen[i].ID = qualifyID(name, res.LeftOpen[i].ID)
	}
	for i := range res.ToClose {
		res.ToClose[i].ID = qualifyID(name, res.ToClose[i].ID)
	}
	for i := range res.Failed {
		res.Failed[i].ID = qualifyID(name, res.Failed[i].ID)
	}
	return res, err
}

// ReleaseGate is the release gate of mid in the --repo sub-repo, whose
// tracking issue may live in the home sub-repo.
func (u *Umbrella) ReleaseGate(mid string) ([]Blocker, []Issue, error) {
	type gate struct {
		blocked []Blocker
		warn    []Issue
	}
	g, err := viaRepo(u, func(_ string, s *Issues) (gate, error) {
		blocked, warn, err := s.releaseGate(mid, true)
		return gate{blocked, warn}, err
	})
	return g.blocked, g.warn, err
}

// ReleaseFeatures covers every sub-repo, whatever --repo says: the
// milestone's criteria are shared, so a feature in any of them may serve one.
// A sub-repo without the milestone adds nothing.
func (u *Umbrella) ReleaseFeatures(mid string) ([]string, error) {
	var out []string
	for _, r := range u.Repos {
		s, err := u.sub(r.Name)
		if err != nil {
			return nil, err
		}
		bodies, err := s.releaseFeatures(mid, true)
		if errors.Is(err, ErrNotFound) {
			continue
		}
		if err != nil {
			return nil, err
		}
		out = append(out, bodies...)
	}
	return out, nil
}

// ReleaseNotes are the release notes of mid in the --repo sub-repo.
func (u *Umbrella) ReleaseNotes(mid string) ([]NoteSection, error) {
	return viaRepo(u, func(_ string, s *Issues) ([]NoteSection, error) { return s.releaseNotes(mid, true) })
}

// ReleaseClose closes out mid in the --repo sub-repo: it labels and comments
// the completed issues and closes that sub-repo's native milestone. The
// tracking issue ships (with every other native milestone closed) only once
// every sub-repo's native milestone is closed.
func (u *Umbrella) ReleaseClose(mid, tag string) (issues int, changed bool, err error) {
	name, s, err := u.perRepo()
	if err != nil {
		return 0, false, err
	}
	mt, err := s.milestoneTracker()
	if err != nil {
		return 0, false, err
	}
	if issues, changed, err = s.labelReleased(mid, tag, true); err != nil {
		return issues, changed, err
	}
	// fetchNatives reads every sub-repo, so one whose forge fails stops the
	// close after the labels and comments went out. That is safe: they are
	// skipped when present, so a re-run picks up where this one stopped.
	set, err := u.fetchNatives()
	if err != nil {
		return issues, changed, err
	}
	nat := set.of(mid)
	if ms, ok := nat[name]; ok && ms.State != "closed" {
		closed := "closed"
		if err := mt.EditMilestone(u.ctx(), ms.Number, tracker.MilestoneEdit{State: &closed}); err != nil {
			return issues, changed, err
		}
		changed = true
		ms.State = "closed"
		nat[name] = ms
	}
	for _, ms := range nat {
		if ms.State != "closed" {
			return issues, changed, nil
		}
	}
	shipped, err := u.milestoneShipped(mid)
	return issues, changed || shipped, err
}

// milestoneShipped marks mid shipped on the home tracking issue
// (UmbrellaBackend.milestone_status with "shipped", called once every native
// milestone is closed, so no other sub-repo's milestone is left to close). It
// reports whether it wrote anything.
func (u *Umbrella) milestoneShipped(mid string) (bool, error) {
	return viaHome(u, func(home *Issues) (bool, error) { return home.MilestoneStatus(mid, "shipped") })
}
