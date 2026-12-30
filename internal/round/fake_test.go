package round

import (
	"context"
	"fmt"
	"github.com/l4ci/rota/internal/milestone"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/l4ci/rota/internal/backlog"
	"github.com/l4ci/rota/internal/backlog/trackertest"
	"github.com/l4ci/rota/internal/tracker"
)

// fakeRemote is the one in-memory remote of the round tests: PRs, PR state,
// issue labels (the Forge side, via asForge) and the backlog's items, claims,
// states and comments (the Board side, the value itself) over one table. A test
// wires Env.Forge = r.asForge() and Env.Board = r, so both sides agree on what
// exists; a file-mode case wires only the Forge.
type fakeRemote struct {
	claimStarts map[string]int // comment offset of each uninterrupted claim

	// msRoot is the project root whose milestone files the fake's store reads.
	msRoot string

	// Backend methods a test never reaches panic on the nil embed.
	backlog.Backend

	// Forge side.
	prs            []tracker.PR
	mergedPRs      map[string][]tracker.PR // head branch -> merged PRs
	mergedErr      error
	prViewErr      error                  // PRView's failure for a number prViews lacks, instead of not-found
	prViews        map[int]tracker.PRInfo // PRView answers; a missing number is not found
	states         map[int]string         // PR number -> state
	labelled       []int                  // issues List returns whatever the filter
	labels         map[int][]string
	closed         map[int]bool // issues Get reports closed
	closedLabelled []int        // closed issues still carrying the label
	closedIssues   []tracker.Issue
	prsErr         error
	detailErr      error            // Detail fails with it
	commentsErr    error            // Comments fails with it
	commentsErrFor map[string]error // Comments fails for these refs only
	commentsCalls  int              // Comments calls, counted before the failure
	stateErrs      map[int]error    // PR number -> PRState failure
	addErr         error
	commentErr     error // AddComment fails with it
	removeErr      error
	added          []int // AddLabels targets, in call order
	removed        []int // RemoveLabels targets, in call order
	openPRCalls    int
	prNotes        map[int][]tracker.Comment // MRNotes answers by PR number
	closedLists    int                       // List calls that asked for closed issues
	retargeted     map[int]string            // PR number -> the base PRSetBase moved it onto
	onReady        func(ref string)          // runs inside Ready, i.e. between an assign's slot read and its marks

	// Board side.
	items        map[string]*backlog.Item
	order        []string
	details      map[string]string
	comments     map[string][]string
	kinds        map[string][]string
	authors      map[string][]string // comment authors by ref, parallel to comments; absent is ""
	ready        map[string][]string // reasons; absent means ready
	claimTimes   map[string]map[string]time.Time
	claims       map[string]string   // id -> earliest claim holder
	more         map[string][]string // id -> later claims of a shared (best-of) item
	handReleased map[string][]string // id -> claims released on purpose
	claimedBy    string              // when set, Claim loses to this holder
	bstates      map[string]string
	notes        []string        // "<ref>: <text>" per AddComment
	gone         map[string]bool // issues the tracker answers 404 for
	failState    error           // fails the next SetState once
	made         []backlog.CreateInput
}

var (
	_ Forge = remoteForge{}
	_ Board = (*fakeRemote)(nil)
)

// add seeds one backlog item.
func (f *fakeRemote) add(id, title, milestone string, closed bool, detail string) {
	it := &backlog.Item{ID: id, Title: title, Closed: closed}
	it.Fields.Milestone = milestone
	if n, err := strconv.Atoi(strings.TrimPrefix(id, "#")); err == nil {
		it.Number = n
	}
	if f.items == nil {
		f.items, f.details = map[string]*backlog.Item{}, map[string]string{}
	}
	f.items[id] = it
	f.order = append(f.order, id)
	f.details[id] = detail
}

// --- Forge ---

// remoteForge is the Forge view of a fakeRemote. Forge.Get and Forge.List
// share names with Backend.Get and Backend.List under other signatures, so one
// type cannot be both ports: the two views read and write the same table.
type remoteForge struct{ *fakeRemote }

// asForge is the Forge side, for Env.Forge.
func (f *fakeRemote) asForge() Forge { return remoteForge{f} }

// ListLabels reports the labels in use on the fake's items.
func (f remoteForge) ListLabels(context.Context) ([]tracker.Label, error) {
	var out []tracker.Label
	for _, id := range f.order {
		for _, name := range f.items[id].Labels {
			if !slices.ContainsFunc(out, func(l tracker.Label) bool { return l.Name == name }) {
				out = append(out, tracker.Label{Name: name})
			}
		}
	}
	return out, nil
}

func (f remoteForge) LabelMatcher() tracker.LabelMatcher {
	return (tracker.IssueActor{Source: "github"}).LabelMatcher()
}

func (f remoteForge) OpenPRs(context.Context) ([]tracker.PR, error) {
	f.openPRCalls++
	return f.prs, f.prsErr
}

func (f remoteForge) MRNotes(_ context.Context, n int) ([]tracker.Comment, error) {
	return f.prNotes[n], nil
}

func (f remoteForge) Reviews(context.Context, int) ([]tracker.Review, error) { return nil, nil }

// CanPush is true for every login but "mallory", a stranger.
func (f remoteForge) CanPush(_ context.Context, login string) (bool, error) {
	return login != "mallory", nil
}

func (f remoteForge) MergedPRs(_ context.Context, branch string) ([]tracker.PR, error) {
	return f.mergedPRs[branch], f.mergedErr
}

func (f remoteForge) PRSetBase(_ context.Context, n int, base string) error {
	if f.retargeted == nil {
		f.retargeted = map[int]string{}
	}
	f.retargeted[n] = base
	return nil
}

func (f remoteForge) PRView(_ context.Context, n int) (tracker.PRInfo, error) {
	if info, ok := f.prViews[n]; ok {
		return info, nil
	}
	if f.prViewErr != nil {
		return tracker.PRInfo{}, f.prViewErr
	}
	return tracker.PRInfo{}, &tracker.Error{Kind: tracker.KindNotFound, Message: fmt.Sprintf("no PR %d", n)}
}

func (f remoteForge) ClosedKeys(c tracker.ClosingSource) []tracker.IssueKey {
	return trackertest.GitHubClosedKeys(c)
}

func (f remoteForge) PRState(_ context.Context, n int) (string, error) {
	if err := f.stateErrs[n]; err != nil {
		return "", err
	}
	return f.states[n], nil
}

func (f remoteForge) List(_ context.Context, fl tracker.ListFilter) ([]tracker.Issue, error) {
	if fl.State == "closed" {
		f.closedLists++
		out := append([]tracker.Issue(nil), f.closedIssues...)
		for _, n := range f.closedLabelled {
			out = append(out, tracker.Issue{Key: tracker.NumKey(n), State: "closed", Labels: []string{"in-progress"}})
		}
		return out, nil
	}
	var out []tracker.Issue
	seen := map[int]bool{}
	for _, n := range f.labelled {
		seen[n] = true
		out = append(out, tracker.Issue{Key: tracker.NumKey(n)})
	}
	for n, ls := range f.labels {
		for _, l := range ls {
			for _, want := range fl.Labels {
				if l == want && !seen[n] {
					seen[n] = true
					out = append(out, tracker.Issue{Key: tracker.NumKey(n)})
				}
			}
		}
	}
	return out, nil
}

func (f remoteForge) Get(_ context.Context, key tracker.IssueKey, _ bool) (tracker.Issue, error) {
	n, _ := key.Number()
	labels := f.labels[n]
	if slices.Contains(f.closedLabelled, n) && !slices.Contains(labels, "in-progress") {
		labels = append(slices.Clone(labels), "in-progress")
	}
	if it := f.items[strconv.Itoa(n)]; f.closed[n] || slices.Contains(f.closedLabelled, n) || (it != nil && it.Closed) {
		return tracker.Issue{Key: tracker.NumKey(n), State: "closed", Labels: labels}, nil
	}
	return tracker.Issue{Key: tracker.NumKey(n), State: "open", Labels: labels}, nil
}

func (f remoteForge) AddLabels(_ context.Context, key tracker.IssueKey, labels []string, _ bool) error {
	n, _ := key.Number()
	f.added = append(f.added, n)
	if f.addErr != nil {
		return f.addErr
	}
	if f.labels == nil {
		f.labels = map[int][]string{}
	}
	f.labels[n] = append(f.labels[n], labels...)
	if it := f.items[strconv.Itoa(n)]; it != nil {
		it.Labels = append(it.Labels, labels...)
	}
	return nil
}

func (f remoteForge) RemoveLabels(_ context.Context, key tracker.IssueKey, labels []string) error {
	n, _ := key.Number()
	f.removed = append(f.removed, n)
	if f.removeErr != nil {
		return f.removeErr
	}
	if it := f.items[strconv.Itoa(n)]; it != nil {
		it.Labels = slices.DeleteFunc(it.Labels, func(l string) bool { return slices.Contains(labels, l) })
	}
	if ls, ok := f.labels[n]; ok {
		f.labels[n] = slices.DeleteFunc(ls, func(l string) bool { return slices.Contains(labels, l) })
	}
	return nil
}

// --- Board: backlog.Backend ---

func (f *fakeRemote) Name() string { return "issues" }
func (f *fakeRemote) Capabilities() backlog.Capabilities {
	return backlog.Capabilities{IssueIDs: true, ClaimWrites: true, Forge: true}
}

func (f *fakeRemote) Get(ref string) (*backlog.Item, error) {
	if it, ok := f.items[strings.ToUpper(strings.TrimPrefix(ref, "#"))]; ok {
		return it, nil
	}
	return nil, fmt.Errorf("%w: %s", backlog.ErrNotFound, ref)
}

func (f *fakeRemote) List(closed bool) ([]backlog.Item, error) {
	var out []backlog.Item
	for _, id := range f.order {
		if it := f.items[id]; closed || !it.Closed {
			out = append(out, *it)
		}
	}
	return out, nil
}

func (f *fakeRemote) Detail(ref string) (string, bool, error) {
	if f.detailErr != nil {
		return "", false, f.detailErr
	}
	return f.details[ref], true, nil
}
func (f *fakeRemote) Ready(ref string) ([]string, error) {
	if f.onReady != nil {
		f.onReady(ref)
	}
	return f.ready[ref], nil
}

func (f *fakeRemote) Create(in backlog.CreateInput) (backlog.CreateResult, error) {
	f.made = append(f.made, in)
	n := 100 + len(f.made)
	f.add(strconv.Itoa(n), in.Title, "", false, "")
	return backlog.CreateResult{ID: strconv.Itoa(n), Type: "T"}, nil
}

// Complete closes the item and keeps the note, the way a tracker's close comment does.
func (f *fakeRemote) Complete(ref string, in backlog.CompleteInput) (bool, error) {
	it, err := f.Get(ref)
	if err != nil || it.Closed {
		return false, err
	}
	it.Closed = true
	f.comments[ref] = append(f.comments[ref], "closed: "+in.Note)
	return true, nil
}

// --- Board: backlog.Workflow ---

func (f *fakeRemote) notFound(ref string) error {
	if f.gone[ref] {
		return &tracker.Error{Kind: tracker.KindNotFound, Message: "gh: Not Found (HTTP 404)"}
	}
	return nil
}

func (f *fakeRemote) Claim(ref, claimID string) (bool, string, error) {
	return f.ClaimShared(ref, claimID, 1)
}

// held is every open claim on ref, earliest first.
func (f *fakeRemote) held(ref string) []string {
	var out []string
	if c := f.claims[ref]; c != "" {
		out = append(out, c)
	}
	return append(out, f.more[ref]...)
}

func (f *fakeRemote) ClaimShared(ref, claimID string, holders int) (bool, string, error) {
	if f.claimedBy != "" {
		return false, f.claimedBy, nil
	}
	held := f.held(ref)
	for i, c := range held {
		if c == claimID {
			return i < max(holders, 1), held[0], nil
		}
	}
	if len(held) >= max(holders, 1) {
		return false, held[0], nil
	}
	if f.claims == nil {
		f.claims = map[string]string{}
	}
	if len(held) == 0 {
		f.claims[ref] = claimID
	} else {
		if f.more == nil {
			f.more = map[string][]string{}
		}
		f.more[ref] = append(f.more[ref], claimID)
	}
	if f.claimStarts == nil {
		f.claimStarts = map[string]int{}
	}
	f.claimStarts[ref] = len(f.comments[ref])
	if f.comments == nil {
		f.comments = map[string][]string{}
	}
	if f.kinds == nil {
		f.kinds = map[string][]string{}
	}
	return true, claimID, nil
}

func (f *fakeRemote) Release(ref, claimID string) (bool, error) {
	if err := f.notFound(ref); err != nil {
		return false, err
	}
	held := f.held(ref)
	for i, c := range held {
		if c != claimID {
			continue
		}
		held = append(held[:i:i], held[i+1:]...)
		delete(f.claims, ref)
		delete(f.more, ref)
		if len(held) > 0 {
			f.claims[ref] = held[0]
		}
		if len(held) > 1 {
			f.more[ref] = held[1:]
		}
		return true, nil
	}
	return false, nil
}

func (f *fakeRemote) SetState(ref, state string) (bool, error) {
	if err := f.notFound(ref); err != nil {
		return false, err
	}
	if err := f.failState; err != nil {
		f.failState = nil
		return false, err
	}
	if f.bstates == nil {
		f.bstates = map[string]string{}
	}
	if state == "none" {
		delete(f.bstates, ref)
	} else {
		f.bstates[ref] = state
	}
	return true, nil
}

func (f *fakeRemote) Status(ref string) (*backlog.Status, error) {
	if err := f.notFound(ref); err != nil {
		return nil, err
	}
	return &backlog.Status{ID: ref, Claim: f.claims[ref], Claims: f.held(ref), ClaimedAt: f.claimTimes[ref], State: f.bstates[ref], HandReleased: f.handReleased[ref]}, nil
}

func (f *fakeRemote) AddComment(ref, kind, text string) (string, error) {
	if f.commentErr != nil {
		return "", f.commentErr
	}
	if err := f.notFound(ref); err != nil {
		return "", err
	}
	if f.comments == nil {
		f.comments = map[string][]string{}
	}
	f.comments[ref] = append(f.comments[ref], text)
	if f.kinds == nil {
		f.kinds = map[string][]string{}
	}
	f.kinds[ref] = append(f.kinds[ref], kind)
	f.notes = append(f.notes, ref+": "+text)
	return strconv.Itoa(len(f.comments[ref])), nil
}

func (f *fakeRemote) Comments(ref, kind string) ([]backlog.Comment, error) {
	f.commentsCalls++
	if err := f.commentsErrFor[ref]; err != nil {
		return nil, err
	}
	if f.commentsErr != nil {
		return nil, f.commentsErr
	}
	var out []backlog.Comment
	for i, t := range f.comments[ref] {
		k := "feedback"
		if i < len(f.kinds[ref]) {
			k = f.kinds[ref][i]
		}
		if kind == "" || kind == k {
			who := ""
			if i < len(f.authors[ref]) {
				who = f.authors[ref][i]
			}
			out = append(out, backlog.Comment{Who: who, Kind: k, Text: t})
		}
	}
	return out, nil
}

// TrustedComments leaves out the stranger CanPush refuses.
func (f *fakeRemote) TrustedComments(ref, kind string) ([]backlog.Comment, error) {
	cs, err := f.Comments(ref, kind)
	return slices.DeleteFunc(cs, func(c backlog.Comment) bool { return c.Who == "mallory" }), err
}

func (f *fakeRemote) NoteGet(string, string) (string, bool, error) { return "", false, nil }
func (f *fakeRemote) NotePut(string, string, string) (bool, error) { return false, nil }
func (f *fakeRemote) NoteRm(string, string) (bool, error)          { return false, nil }

// MilestoneStore is the fake's milestone store: the project files under msRoot.
func (f *fakeRemote) MilestoneStore() milestone.Store { return milestone.FileStore{Root: f.msRoot} }

// FindingSinceClaim models the comment boundary without adding visible feedback.
func (f *fakeRemote) FindingSinceClaim(ref, claimID string) (bool, error) {
	cs, err := f.Comments(ref, "")
	if err != nil {
		return false, err
	}
	if claimID == "" || f.claims[ref] != claimID {
		return false, nil
	}
	for i, c := range cs {
		if i >= f.claimStarts[ref] && c.Kind == "finding" {
			return true, nil
		}
	}
	return false, nil
}
