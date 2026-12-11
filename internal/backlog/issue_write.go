package backlog

import (
	"errors"
	"fmt"
	"github.com/l4ci/rota/internal/itemid"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/l4ci/rota/internal/acceptance"
	"github.com/l4ci/rota/internal/artifact"
	"github.com/l4ci/rota/internal/blockedby"
	"github.com/l4ci/rota/internal/config"
	"github.com/l4ci/rota/internal/itembody"
	"github.com/l4ci/rota/internal/marker"
	ms "github.com/l4ci/rota/internal/milestone"
	"github.com/l4ci/rota/internal/pystr"
	"github.com/l4ci/rota/internal/tracker"
)

// The issue backend's lifecycle side: IssueBackend.create, set_field,
// complete, uncomplete, claim/release/set_state, notes, comments, status and
// ready_reasons of the retired Python backend. The tracker calls happen in the order
// the Python makes them.

// stateRoles are the label roles status reports (_STATE_ROLES).
var stateRoles = []string{"inProgress", "needsReview", "changesRequested", "blocked"}

// StateRoleFor maps an `item state` word to its label role; "none" is "".
var StateRoleFor = map[string]string{
	"in-progress": "inProgress", "needs-review": "needsReview",
	"changes-requested": "changesRequested", "none": "",
}

// States are the words `item state --to` takes, in the order the old helper
// listed them.
var States = []string{"in-progress", "needs-review", "changes-requested", "none"}

// NoteKinds are the kinds of durable note (NOTE_KINDS).
var NoteKinds = []string{"proof", "design", "plan", "acceptance"}

// ReservedNoteKinds are note kinds only a rota verb writes: `rota plan pass`
// owns "acceptance", so `item note add|rm` refuse it.
var ReservedNoteKinds = []string{"acceptance"}

// noteLimitDefault is the characters per marker comment (GitHub caps a
// comment at 65,536).
const noteLimitDefault = 60000

var (
	sliceKindRe = regexp.MustCompile(`\Aplan:S\p{Nd}+\z`)
)

func (b *Issues) tracker() (Tracker, error) {
	if b.Tracker == nil {
		return nil, errors.New("issues backend has no tracker")
	}
	return b.Tracker, nil
}

// AutoCreate reports issues.autoCreateLabel. A stored value that is not a
// boolean reads as off here; `rota issues label` refuses it (exit 5).
func (b *Issues) AutoCreate() bool {
	on, err := config.Bool(b.Cfg, "issues.autoCreateLabel")
	return err == nil && on
}

func (b *Issues) stateLabels(roles ...string) []string {
	if len(roles) == 0 {
		roles = stateRoles
	}
	out := make([]string, len(roles))
	for i, r := range roles {
		out[i] = config.Label(b.Cfg, r)
	}
	return out
}

// heldStateLabels is the state labels among roles (every state role when none
// is given) the issue carries, in role order.
func (b *Issues) heldStateLabels(is Issue, roles ...string) []string {
	var held []string
	for _, l := range b.stateLabels(roles...) {
		if tracker.HasLabel(b.Tracker, is.Labels, l) {
			held = append(held, l)
		}
	}
	return held
}

// require is the issue behind ref and its "F12" spelling (_require).
func (b *Issues) require(ref string) (Issue, string, error) {
	is, ok, err := b.lookup(ref)
	if err != nil {
		return Issue{}, "", err
	}
	if !ok {
		return Issue{}, "", errf(ErrNotFound, "[%s] not found in the issue tracker", ref)
	}
	return is, refTag(b.Letter(is), is), nil
}

// number is the issue number a ref spells, without asking the tracker (_number).
func (b *Issues) number(ref string) (tracker.IssueKey, error) {
	n, _, err := itemid.ResolveKey(ref)
	if err != nil {
		return "", errf(ErrNotFound, "%s", err.Error())
	}
	return n, nil
}

// ---- create ----------------------------------------------------------------

// milestoneTitle is the native milestone title for rota ID value ("M07")
// (_milestone_title). An ID the tracker does not know wraps ErrNotFound.
func (b *Issues) milestoneTitle(value string) (string, error) {
	value = pystr.Strip(value)
	if !(ms.LeadingID(value) == value && value != "") {
		return "", errf(ErrInvalid, "issue mode takes one milestone ID like M07, got '%s'", value)
	}
	title, ok, err := b.Tracker.FindMilestone(b.ctx(), value)
	if err != nil {
		return "", err
	}
	if !ok && b.OnMissingMilestone != nil {
		if title, ok, err = b.OnMissingMilestone(value); err != nil {
			return "", err
		}
	}
	if !ok {
		return "", errf(ErrNotFound, "milestone %s not found on the tracker; list milestones with: rota milestone list, or create it with /rota-vision (M07-S05)", value)
	}
	return title, nil
}

// Create captures one item as an issue (IssueBackend.create). The result's ID
// is the issue number; the "{ID}" placeholder in the body becomes "F42" (the
// type letter and the number), the spelling commits and PR bodies carry.
func (b *Issues) Create(in CreateInput) (CreateResult, error) {
	title, fields, err := checkCreate(in)
	if err != nil {
		return CreateResult{}, err
	}
	tr, err := b.tracker()
	if err != nil {
		return CreateResult{}, err
	}
	typ, _ := TypeByKind(in.Kind) // checkCreate validated the kind
	letter, role := typ.Letter, typ.Role
	labels := []string{config.Label(b.Cfg, role)}
	if in.Tag != "" && letter == "B" {
		labels = append(labels, config.Label(b.Cfg, "priorityPrefix")+in.Tag[1:])
	} else if in.Tag != "" {
		labels = append(labels, config.Label(b.Cfg, "sizePrefix")+in.Tag)
	}
	msTitle := ""
	var names []string
	values := map[string]string{}
	for _, f := range fields {
		if f.Name == "Milestone" {
			if msTitle, err = b.milestoneTitle(f.Value); err != nil {
				return CreateResult{}, err
			}
			continue
		}
		names = append(names, f.Name)
		values[f.Name] = f.Value
	}
	if pystr.Strip(in.Since) != "" {
		if _, seen := values["Since"]; !seen {
			names = append(names, "Since")
		}
		values["Since"] = oneLine(in.Since)
	}
	var parts []string
	if d := pystr.Strip(in.Desc); d != "" {
		parts = append(parts, d)
	}
	if in.HasBody {
		if body := strings.Trim(string([]rune(string(in.Body))), "\n"); body != "" {
			body, _ = acceptance.Number(body)
			parts = append(parts, body)
		}
	}
	full := RenderFieldsBlock(strings.Join(parts, "\n\n"), names, values)
	if err := tr.EnsureLabels(b.ctx(), labels, b.AutoCreate()); err != nil {
		return CreateResult{}, err
	}
	n, err := tr.Create(b.ctx(), title, full, labels, msTitle)
	if err != nil {
		return CreateResult{}, err
	}
	if strings.Contains(full, "{ID}") {
		if _, err := b.editBody(tr, n, full, func(d *BodyDoc) (bool, error) {
			d.SetRaw(strings.ReplaceAll(full, "{ID}", KeyTag(letter, n)))
			return true, nil
		}); err != nil {
			// The issue exists: keep its id so the caller can report it and a retry adopts it.
			return CreateResult{ID: n.String(), Type: letter}, fmt.Errorf("created issue %s, but setting its body failed: %w", KeyTag(letter, n), err)
		}
	}
	b.syncChildrenOf(msTitle)
	return CreateResult{ID: n.String(), Type: letter}, nil
}

// ---- set_field -------------------------------------------------------------

// SetField sets, replaces or clears a field of an open issue
// (IssueBackend.set_field): milestone is the native milestone, the others live
// in the body's fields block. A closed issue is a RefusedError wrapping
// ErrClosed, an unknown one ErrNotFound.
func (b *Issues) SetField(ref, field, value string) (bool, error) {
	field = strings.ToLower(field)
	ok := false
	for _, f := range SettableFields {
		ok = ok || (f == field && f != "detail")
	}
	if !ok {
		return false, errf(ErrInvalid, "%s is not a settable field; pick one of milestone/related/repos/subsystem", field)
	}
	tr, err := b.tracker()
	if err != nil {
		return false, err
	}
	is, found, err := b.lookup(ref)
	if err != nil {
		return false, err
	}
	if !found {
		return false, errf(ErrNotFound, "[%s] is not an open item on the issue tracker (unknown)", ref)
	}
	if is.State != "open" {
		return false, refused(blockedby.ClosedItem, ErrClosed, "[%s] is closed on the issue tracker", ref)
	}
	value = pystr.Strip(value)
	n := is.Key
	if field == "milestone" {
		if value == "" {
			if is.Milestone == "" {
				return false, nil
			}
			if err := tr.Edit(b.ctx(), n, tracker.IssueEdit{RemoveMilestone: true}); err != nil {
				return true, err
			}
			b.syncChildrenOf(is.Milestone)
			return true, nil
		}
		title, err := b.milestoneTitle(value)
		if err != nil {
			return false, err
		}
		if is.Milestone == title {
			return false, nil
		}
		if err := tr.Edit(b.ctx(), n, tracker.IssueEdit{Milestone: title}); err != nil {
			return true, err
		}
		b.syncChildrenOf(is.Milestone, title)
		return true, nil
	}
	name := strings.ToUpper(field[:1]) + field[1:]
	value = oneLine(value)
	return b.editBody(tr, n, is.Body, func(d *BodyDoc) (bool, error) {
		if d.Fields[name] == value {
			return false, nil
		}
		values := map[string]string{}
		var names []string
		for _, k := range d.Order {
			if k == name && value == "" {
				continue
			}
			names = append(names, k)
			values[k] = d.Fields[k]
		}
		if value != "" {
			if _, had := values[name]; !had {
				names = append(names, name)
			}
			values[name] = value
		}
		d.Order, d.Fields = names, values
		return true, nil
	})
}

// ---- complete / reopen -----------------------------------------------------

// Complete closes the issue with the reason's tracker state
// (IssueBackend.complete): done closes as completed with a "Done in `<hash>`"
// comment; dropped and handed-off close as not planned with "Closed: <reason>";
// blocked leaves it open with the blocked label and a "Blocked" comment. Each
// comment ends with a rota marker line (blocked, done, closed).
// Closing clears the workflow-state labels of labels.ClosedDrop and every claim
// label, as the merge gate does. changed is false for an already closed (or
// already blocked) issue. A `done` close without a proof row is a RefusedError
// wrapping ErrProofMissing.
func (b *Issues) Complete(ref string, in CompleteInput) (bool, error) {
	tr, err := b.tracker()
	if err != nil {
		return false, err
	}
	is, itemID, err := b.require(ref)
	if err != nil {
		return false, err
	}
	if is.State == "closed" {
		return false, nil
	}
	n := is.Key
	suffix := ""
	if note := oneLine(in.Note); note != "" {
		suffix = " — " + note
	}
	if in.Reason == "blocked" {
		label := config.Label(b.Cfg, "blocked")
		if tracker.HasLabel(b.Tracker, is.Labels, label) {
			// A label without the comment is a close whose comment failed: post it now.
			comments, err := tr.Comments(b.ctx(), n)
			if err != nil {
				return false, err
			}
			for _, c := range comments {
				if strings.Contains(c.Body, marker.Line("blocked")) {
					return false, nil
				}
			}
		} else if err := tr.AddLabels(b.ctx(), n, []string{label}, b.AutoCreate()); err != nil {
			return false, err
		}
		_, err := tr.AddComment(b.ctx(), n, "Blocked"+suffix+"\n\n"+marker.Line("blocked"))
		return err == nil, err
	}
	notes := b.noteSnapshot(is)
	acceptanceRecord, err := completionPreflight(itemID, in,
		func() (string, error) { return b.completionAcceptance(is, itemID, in, notes) },
		func() (int, []string, error) { return notes.proofCount(itemID, b.CountProof) })
	if err != nil {
		return false, err
	}
	return b.closeIssue(is, in, acceptanceRecord)
}

// closeIssue writes a close whose completion gate has already passed. The
// merge path uses the pre-merge gate rather than re-reading mutable notes
// after the PR has landed. It still uses the item's current state and labels.
func (b *Issues) closeIssue(is Issue, in CompleteInput, acceptanceRecord string) (bool, error) {
	tr := b.Tracker
	n := is.Key
	suffix := ""
	if note := oneLine(in.Note); note != "" {
		suffix = " — " + note
	}
	if acceptanceRecord != "" {
		acceptanceRecord = "\n\n" + acceptanceRecord
	}
	stale := closeDropLabels(is, config.ClosedIssueLabels(b.Cfg), tracker.LabelsFor(b.Tracker))
	if len(stale) > 0 {
		if err := tr.RemoveLabels(b.ctx(), n, stale); err != nil {
			return false, err
		}
	}
	if in.Reason == "done" {
		return true, tr.Close(b.ctx(), n, tracker.CloseCompleted, "Done in `"+in.Commit+"`"+suffix+acceptanceRecord+"\n\n"+marker.Line("done"))
	}
	return true, tr.Close(b.ctx(), n, tracker.CloseNotPlanned, "Closed: "+in.Reason+suffix+"\n\n"+marker.Line("closed"))
}

// Reopen reopens a closed issue (clearing not-planned and blocked) or unblocks
// an open one (IssueBackend.uncomplete); anything else is a no-op (false).
func (b *Issues) Reopen(ref string) (bool, error) {
	tr, err := b.tracker()
	if err != nil {
		return false, err
	}
	is, _, err := b.require(ref)
	if err != nil {
		return false, err
	}
	stale := b.heldStateLabels(is, "notPlanned", "blocked")
	if is.State == "closed" {
		if err := tr.Reopen(b.ctx(), is.Key); err != nil {
			return false, err
		}
	} else if !slices.Contains(stale, config.Label(b.Cfg, "blocked")) {
		return false, nil
	}
	if len(stale) > 0 {
		if err := tr.RemoveLabels(b.ctx(), is.Key, stale); err != nil {
			return false, err
		}
	}
	return true, nil
}

// ---- ready -----------------------------------------------------------------

// Ready lists what the issue lacks to be startable (IssueBackend.ready_reasons):
// acceptance criteria in the body, or a design or plan note.
func (b *Issues) Ready(ref string) ([]string, error) {
	is, _, err := b.require(ref)
	if err != nil {
		return nil, err
	}
	text, _, _ := ParseFieldsBlock(is.Body)
	note, err := trackerHasNote(b, ref)
	if err != nil {
		return nil, err
	}
	return readyReasons(HasCriteria(text), note), nil
}

// ---- notes -----------------------------------------------------------------

// noteLimit is the note part size from the ROTA_NOTE_LIMIT value raw; an unset
// or unparsable value is the default, and a size under 80 is raised to 80.
func noteLimit(raw string) int {
	n, err := strconv.Atoi(pystr.Strip(raw))
	if err != nil {
		return noteLimitDefault
	}
	return max(80, n)
}

type notePart struct {
	idx   int
	total int // the n of an `i/n` header, 0 for a note in one comment
	c     tracker.Comment
	rest  string
}

// noteComments is the `kind` note's comments in part order, with the text after
// each marker (_note_comments).
func (b *Issues) noteComments(n tracker.IssueKey, kind string) ([]notePart, error) {
	comments, err := b.Tracker.Comments(b.ctx(), n)
	if err != nil {
		return nil, err
	}
	return noteParts(comments, kind)
}

func noteParts(comments []tracker.Comment, kind string) ([]notePart, error) {
	var err error
	var found []notePart
	for _, c := range comments {
		nt, ok := marker.ParseNote(c.Body)
		if !ok || nt.Kind != kind {
			continue
		}
		idx := 1
		if nt.Part != "" {
			if idx, err = itemid.Atoi(nt.Part); err != nil {
				return nil, err
			}
		}
		total := 0
		if nt.Total != "" {
			if total, err = itemid.Atoi(nt.Total); err != nil {
				return nil, err
			}
		}
		found = append(found, notePart{idx, total, c, nt.Rest})
	}
	sort.SliceStable(found, func(i, j int) bool {
		if found[i].idx != found[j].idx {
			return found[i].idx < found[j].idx
		}
		return idLess(found[i].c.ID, found[j].c.ID)
	})
	return found, nil
}

// idLess orders comment ids numerically when both are numbers.
func idLess(a, b string) bool {
	x, ea := strconv.Atoi(a)
	y, eb := strconv.Atoi(b)
	if ea == nil && eb == nil {
		return x < y
	}
	return a < b
}

// checkNoteComplete refuses a note whose header total does not match its
// parts: a part is missing, repeated or counts a different total. Such a note
// would read as a shorter one, and a write would then delete the rest. parts
// are in part order. A note in one comment has no total and always passes.
func checkNoteComplete(ref, kind string, parts []notePart) error {
	if countedNoteKind(kind) {
		// Each author numbers their own parts from 1, so completeness is
		// per author: two complete notes are not one note with four parts.
		var authors []string
		byAuthor := map[string][]notePart{}
		for _, p := range parts {
			if _, seen := byAuthor[p.c.Author]; !seen {
				authors = append(authors, p.c.Author)
			}
			byAuthor[p.c.Author] = append(byAuthor[p.c.Author], p)
		}
		for _, a := range authors {
			if err := checkPartsComplete(ref, kind, byAuthor[a]); err != nil {
				return err
			}
		}
		return nil
	}
	return checkPartsComplete(ref, kind, parts)
}

func checkPartsComplete(ref, kind string, parts []notePart) error {
	total := 0
	for _, p := range parts {
		if p.total == 0 {
			continue
		}
		if total != 0 && p.total != total {
			return tornNote(ref, kind, "its parts disagree on the part total (%d and %d)", total, p.total)
		}
		total = p.total
	}
	if total == 0 {
		return nil
	}
	if len(parts) != total {
		return tornNote(ref, kind, "its parts say %d but %d are present", total, len(parts))
	}
	for i, p := range parts {
		if p.idx != i+1 {
			return tornNote(ref, kind, "part %d of %d is missing", i+1, total)
		}
	}
	return nil
}

func tornNote(ref, kind, format string, a ...any) error {
	return refused(blockedby.Invalid, nil, "%s note of %s is incomplete: %s; a write may be in progress, so retry first; if it is still incomplete after a retry, remove it with `rota item note rm` and write it again",
		kind, ref, fmt.Sprintf(format, a...))
}

func checkNoteKind(kind string) error {
	if slices.Contains(NoteKinds, kind) || sliceKindRe.MatchString(kind) {
		return nil
	}
	return errf(ErrInvalid, "note kind must be one of %s (or plan:S<NN>)", strings.Join(NoteKinds, "/"))
}

// NoteGet is the `kind` note's text without trailing newlines; ok is false when
// the issue has no such note.
func (b *Issues) NoteGet(ref, kind string) (string, bool, error) {
	text, ok, _, err := b.noteGet(ref, kind, nil)
	return text, ok, err
}

// NoteGetTrusted is NoteGet over the parts whose author counts (NoteTrust):
// the read behind every proof and acceptance count. ignored names the authors
// of the parts left out. NoteGet stays whole, so a write that reads, merges and
// puts back never loses another author's part.
func (b *Issues) NoteGetTrusted(ref, kind string) (text string, ok bool, ignored []string, err error) {
	return b.noteGet(ref, kind, NoteTrustOf(b.ctx(), b.Tracker))
}

func (b *Issues) noteGet(ref, kind string, trust NoteTrust) (string, bool, []string, error) {
	if err := checkNoteKind(kind); err != nil {
		return "", false, nil, err
	}
	n, err := b.number(ref)
	if err != nil {
		return "", false, nil, err
	}
	if _, err := b.tracker(); err != nil {
		return "", false, nil, err
	}
	parts, err := b.noteComments(n, kind)
	if err != nil {
		return "", false, nil, err
	}
	parts, ignored, err := trustedNoteParts(parts, trust)
	if err != nil || len(parts) == 0 {
		return "", false, ignored, err
	}
	// A whole read of a counted note spans authors, whose parts number from 1
	// each; only the parts one author's write would rewrite are checked.
	if trust != nil || !artifact.CountedNoteKind(kind) {
		if err := checkNoteComplete(ref, kind, parts); err != nil {
			return "", false, ignored, err
		}
	}
	return joinedNoteText(parts), true, ignored, nil
}

// NotePut upserts the note: edits existing parts in place, adds missing ones,
// deletes surplus ones. It makes no write and returns false when the note
// already reads as text.
func (b *Issues) NotePut(ref, kind, text string) (bool, error) {
	if err := checkNoteKind(kind); err != nil {
		return false, err
	}
	n, err := b.number(ref)
	if err != nil {
		return false, err
	}
	tr, err := b.tracker()
	if err != nil {
		return false, err
	}
	existing, err := b.noteComments(n, kind)
	if err != nil {
		return false, err
	}
	if countedNoteKind(kind) {
		// Rewrite only the parts that count: an untrusted part is neither read
		// into the text nor edited, moved or deleted, so its rows cannot be
		// laundered into a part the current user wrote.
		if existing, _, err = trustedNoteParts(existing, NoteTrustOf(b.ctx(), tr)); err != nil {
			return false, err
		}
	}
	if err := checkNoteComplete(ref, kind, existing); err != nil {
		return false, err
	}
	want := marker.Parts(kind, text, noteLimit(b.NoteLimit))
	changed := false
	for i, body := range want {
		if i < len(existing) {
			cur := strings.ReplaceAll(existing[i].c.Body, "\r\n", "\n")
			if i == len(want)-1 { // the tracker may trim trailing newlines
				cur, body = strings.TrimRight(cur, "\n"), strings.TrimRight(body, "\n")
			}
			if cur != body {
				if err := tr.EditComment(b.ctx(), n, existing[i].c.ID, body); err != nil {
					return changed, err
				}
				changed = true
			}
		} else {
			if _, err := tr.AddComment(b.ctx(), n, body); err != nil {
				return changed, err
			}
			changed = true
		}
	}
	for i := len(want); i < len(existing); i++ {
		if err := tr.DeleteComment(b.ctx(), n, existing[i].c.ID); err != nil {
			return changed, err
		}
		changed = true
	}
	return changed, nil
}

// NoteRm deletes every part of the note; false when there was none.
func (b *Issues) NoteRm(ref, kind string) (bool, error) {
	if err := checkNoteKind(kind); err != nil {
		return false, err
	}
	n, err := b.number(ref)
	if err != nil {
		return false, err
	}
	tr, err := b.tracker()
	if err != nil {
		return false, err
	}
	parts, err := b.noteComments(n, kind)
	if err != nil {
		return false, err
	}
	for _, p := range parts {
		if err := tr.DeleteComment(b.ctx(), n, p.c.ID); err != nil {
			return true, err
		}
	}
	return len(parts) > 0, nil
}

// ---- comments --------------------------------------------------------------

// AddComment appends a `<!-- rota:comment <kind> -->` comment and returns its id.
func (b *Issues) AddComment(ref, kind, text string) (string, error) {
	if !validCommentKind(kind) {
		return "", commentKindErr()
	}
	n, err := b.number(ref)
	if err != nil {
		return "", err
	}
	tr, err := b.tracker()
	if err != nil {
		return "", err
	}
	return tr.AddComment(b.ctx(), n, marker.CommentHeader(kind)+marker.Norm(text))
}

// Comments lists the context comments oldest first, optionally only kind.
func (b *Issues) Comments(ref, kind string) ([]Comment, error) {
	if kind != "" && !validCommentKind(kind) {
		return nil, commentKindErr()
	}
	is, _, err := b.require(ref)
	if err != nil {
		return nil, err
	}
	comments, err := b.Tracker.Comments(b.ctx(), is.Key)
	if err != nil {
		return nil, err
	}
	return commentRows(comments, kind), nil
}

// commentRows keeps Comment.Author as a label only; it decides no trust.
func commentRows(comments []tracker.Comment, kind string) []Comment {
	rows := []Comment{}
	for _, c := range comments {
		k, rest, ok := marker.ParseComment(c.Body)
		if !ok {
			continue
		}
		if kind == "" || kind == k {
			rows = append(rows, Comment{ID: c.ID, Who: c.Author, Kind: k, Text: strings.Trim(rest, "\n")})
		}
	}
	return rows
}

// ---- claim, release, state, status ------------------------------------------

// applyState leaves only the want role's label (role "" for none) of
// in-progress, needs-review and changes-requested, in one edit. It reports
// whether it wrote (_apply_state).
func (b *Issues) applyState(is Issue, want string) (bool, error) {
	keep := ""
	if want != "" {
		keep = config.Label(b.Cfg, want)
	}
	var drop, add []string
	for _, l := range b.heldStateLabels(is, "inProgress", "needsReview", "changesRequested") {
		if l != keep {
			drop = append(drop, l)
		}
	}
	if keep != "" && !tracker.HasLabel(b.Tracker, is.Labels, keep) {
		add = []string{keep}
	}
	if len(drop) == 0 && len(add) == 0 {
		return false, nil
	}
	if len(add) > 0 {
		if err := b.Tracker.EnsureLabels(b.ctx(), add, b.AutoCreate()); err != nil {
			return false, err
		}
	}
	return true, b.Tracker.Edit(b.ctx(), is.Key, tracker.IssueEdit{AddLabels: add, RemoveLabels: drop, NoCreateLabels: !b.AutoCreate()})
}

// Claim takes the item: it posts a claim marker (on a tracker with a claim
// store, its claim record), re-reads the claims, and the earliest open claim wins
// (IssueBackend.claim). A loser posts its release
// marker and changes no labels; the winner gets the in-progress label and the
// assignment plus its derived claimed:<agent>@<machine> label (best effort).
// An unknown or closed item wraps ErrNotFound.
func (b *Issues) Claim(ref, claimID string) (won bool, holder string, err error) {
	return b.ClaimShared(ref, claimID, 1)
}

// ClaimShared is Claim where claimID wins when it is among the first holders
// open claims (holders < 1 counts as 1); a best-of:2 issue passes 2. On a loss
// holder is the earliest open claim.
func (b *Issues) ClaimShared(ref, claimID string, holders int) (won bool, holder string, err error) {
	holders = max(holders, 1)
	tr, err := b.tracker()
	if err != nil {
		return false, "", err
	}
	is, _, err := b.require(ref)
	if err != nil {
		return false, "", err
	}
	if is.State != "open" {
		return false, "", errf(ErrNotFound, "[%s] is closed", ref)
	}
	n := is.Key
	held, err := b.heldClaims(n)
	if err != nil {
		return false, "", err
	}
	posted := false // this call posted the claim, so a later failure gives it back
	if !slices.Contains(held[:min(holders, len(held))], claimID) {
		if err := b.putClaim(n, claimID); err != nil {
			return false, "", err
		}
		posted = true
		if held, err = b.heldClaims(n); err != nil {
			return false, "", err
		}
		if len(held) == 0 {
			return false, "", errors.New("claim not visible after posting")
		}
		if !slices.Contains(held[:min(holders, len(held))], claimID) {
			if err := b.dropClaim(n, claimID, false); err != nil {
				return false, "", err
			}
			return false, held[0], nil
		}
	}
	wrote, err := b.applyState(is, "inProgress")
	if err != nil {
		return false, "", b.undoPostedClaim(ref, claimID, posted, err)
	}
	if wrote || len(is.Assignees) == 0 {
		if err := tr.AssignSelf(b.ctx(), n); err != nil {
			return false, "", b.undoPostedClaim(ref, claimID, posted, err)
		}
	}
	if label, ok := ClaimLabel(b.Cfg, claimID); ok && !tracker.HasLabel(b.Tracker, is.Labels, label) {
		if err := tr.AddLabels(b.ctx(), n, []string{label}, b.AutoCreate()); err != nil {
			b.warn("claim label for " + claimID + ": " + err.Error())
		}
	}
	return true, claimID, nil
}

// undoPostedClaim is the error path of ClaimShared after the claim comment is
// out: it releases the claim (and with it the in-progress and claimed:* labels)
// when this call posted it, so a failed claim leaves nothing for the next
// assign to trip over. A claim that was already open stays. When the release
// fails too, the returned error names what is left and the command that clears it.
func (b *Issues) undoPostedClaim(ref, claimID string, posted bool, cause error) error {
	if !posted {
		return cause
	}
	if _, rerr := b.release(ref, claimID, false); rerr != nil {
		left := "claim " + claimID + " and the " + config.Label(b.Cfg, "inProgress") + " label"
		if label, ok := ClaimLabel(b.Cfg, claimID); ok {
			left += " and " + label
		}
		return fmt.Errorf("%w (rollback failed: %v; left behind: %s; release with `rota item release %s --as %s`)", cause, rerr, left, ref, claimID)
	}
	return cause
}

// heldClaims is the open claims, earliest first, as the tracker keeps them.
func (b *Issues) heldClaims(n tracker.IssueKey) ([]string, error) {
	return tracker.HeldClaims(b.ctx(), b.Tracker, n)
}

func (b *Issues) putClaim(n tracker.IssueKey, claimID string) error {
	return tracker.ClaimsOf(b.Tracker).PutClaim(b.ctx(), n, claimID)
}

func (b *Issues) dropClaim(n tracker.IssueKey, claimID string, byHand bool) error {
	return tracker.ClaimsOf(b.Tracker).DropClaim(b.ctx(), n, claimID, byHand)
}

// Release posts the release marker (on a tracker.ClaimStore, drops its claim
// record), removes its derived claim label when no other claim maps to it
// (best effort) and drops the in-progress label when no
// claim remains. It writes nothing and returns false when claimID holds no open
// claim, so true always means a claim was released (round callers undo it by
// claiming again).
func (b *Issues) Release(ref, claimID string) (bool, error) { return b.release(ref, claimID, false) }

// ReleaseByHand is Release for a person's own release: the comment also
// carries the hand-release marker, which reconcile reads as "leave it gone"
// on both comment-marker and tracker.ClaimStore trackers. When claimID holds
// no open claim but the issue still carries its derived claim label and no
// open claim maps to that label, it removes that orphaned label and returns
// true; a failed removal is the error.
func (b *Issues) ReleaseByHand(ref, claimID string) (bool, error) {
	return b.release(ref, claimID, true)
}

func (b *Issues) release(ref, claimID string, byHand bool) (bool, error) {
	tr, err := b.tracker()
	if err != nil {
		return false, err
	}
	is, _, err := b.require(ref)
	if err != nil {
		return false, err
	}
	held, err := b.heldClaims(is.Key)
	if err != nil {
		return false, err
	}
	label, ok := ClaimLabel(b.Cfg, claimID)
	unshared := ok && tracker.HasLabel(b.Tracker, is.Labels, label) && !slices.ContainsFunc(held, func(other string) bool {
		otherLabel, ok := ClaimLabel(b.Cfg, other)
		return other != claimID && ok && otherLabel == label
	})
	if !slices.Contains(held, claimID) {
		if !byHand || !unshared {
			return false, nil
		}
		// An orphaned label: the claim record is gone but its label stayed.
		if err := tr.RemoveLabels(b.ctx(), is.Key, []string{label}); err != nil {
			return false, err
		}
		return true, nil
	}
	if err := b.dropClaim(is.Key, claimID, byHand); err != nil {
		return false, err
	}
	if unshared {
		if err := tr.RemoveLabels(b.ctx(), is.Key, []string{label}); err != nil {
			b.warn("release claim label for " + claimID + ": " + err.Error())
		}
	}
	if len(held) == 1 {
		if label := config.Label(b.Cfg, "inProgress"); tracker.HasLabel(b.Tracker, is.Labels, label) {
			if err := tr.RemoveLabels(b.ctx(), is.Key, []string{label}); err != nil {
				return true, err
			}
		}
	}
	return true, nil
}

// SetState leaves exactly one state label (in-progress, needs-review or
// changes-requested) or none; true when the tracker changed.
func (b *Issues) SetState(ref, state string) (bool, error) {
	role, ok := StateRoleFor[state]
	if !ok {
		return false, errf(ErrInvalid, "state must be one of %s", strings.Join(States, "/"))
	}
	if _, err := b.tracker(); err != nil {
		return false, err
	}
	is, _, err := b.require(ref)
	if err != nil {
		return false, err
	}
	return b.applyState(is, role)
}

// BodyEditor is a backend that can replace an item's body; `rota plan pass`
// uses it to write acceptance ids into a body captured without them.
type BodyEditor interface {
	// SetBody replaces the body of an open item; false when it already reads so.
	SetBody(ref, body string) (bool, error)
}

var _ BodyEditor = (*Issues)(nil)

// SetBody replaces the issue body.
func (b *Issues) SetBody(ref, body string) (bool, error) {
	tr, err := b.tracker()
	if err != nil {
		return false, err
	}
	is, _, err := b.require(ref)
	if err != nil {
		return false, err
	}
	return b.editBody(tr, is.Key, is.Body, func(d *BodyDoc) (bool, error) {
		d.SetRaw(body)
		return true, nil
	})
}

// SectionEditor is a backend that can replace or add one "## <name>" section
// of an item's body, leaving the rest and the fields block as they are.
type SectionEditor interface {
	// SetSection writes content under the named section; false when the body
	// already reads so. Empty content or a name that is not a single line wraps
	// ErrInvalid.
	SetSection(ref, name, content string) (bool, error)
}

var _ SectionEditor = (*Issues)(nil)

// SetSection replaces or adds one section of the issue body, keeping the
// fields block. The body is read first; a failed read writes nothing. An
// acceptance section gets its criteria numbered, as at capture.
func (b *Issues) SetSection(ref, name, content string) (bool, error) {
	name = strings.TrimSpace(name)
	if name == "" || strings.ContainsAny(name, "\r\n") || strings.HasPrefix(name, "#") {
		return false, errf(ErrInvalid, "section name must be one non-empty line without a leading #")
	}
	if strings.TrimSpace(content) == "" {
		return false, errf(ErrInvalid, "section body is empty")
	}
	tr, err := b.tracker()
	if err != nil {
		return false, err
	}
	is, _, err := b.require(ref)
	if err != nil {
		return false, err
	}
	if is.State != "open" {
		return false, refused(blockedby.ClosedItem, ErrClosed, "[%s] is closed on the issue tracker", ref)
	}
	return b.editBody(tr, is.Key, is.Body, func(d *BodyDoc) (bool, error) {
		d.Text = itembody.SetSection(d.Text, name, strings.ReplaceAll(content, "\r\n", "\n"))
		if strings.EqualFold(name, "acceptance") {
			d.Text, _ = acceptance.Number(d.Text)
		}
		return true, nil
	})
}

// Status is the read-back of one issue and its comments (IssueBackend.status).
type Status struct {
	ID        string // the issue number
	Type      string // B | F | T
	Title     string
	Status    string               // open | closed
	State     string               // state labels, comma-joined; "" when none
	Claim     string               // earliest open claim; "" when none
	ClaimedAt map[string]time.Time `json:",omitempty"` // server time of each open comment claim
	Claims    []string             // every open claim, in claim order; Claim is Claims[0]
	// HandReleased is the claim ids whose latest release was deliberate (a
	// person ran `rota item release`), so a reconcile repair leaves them gone.
	HandReleased []string `json:",omitempty"`
	Assignees    []string
	Milestone    string
	Body         string   // the issue body, fields block included
	Notes        []string // note kinds present, in comment order
	Comments     []Comment
}

// Status reads the issue and its comments. An unknown item wraps ErrNotFound.
func (b *Issues) Status(ref string) (*Status, error) {
	if _, err := b.tracker(); err != nil {
		return nil, err
	}
	is, _, err := b.require(ref)
	if err != nil {
		return nil, err
	}
	comments, err := b.Tracker.Comments(b.ctx(), is.Key)
	if err != nil {
		return nil, err
	}
	_, block, _ := ParseFieldsBlock(is.Body)
	state := b.heldStateLabels(is)
	claims, err := tracker.ReadClaimsIn(b.ctx(), b.Tracker, is.Key, comments)
	if err != nil {
		return nil, err
	}
	held := claims.Held
	notes := []string{}
	for _, c := range comments {
		nt, ok := marker.ParseNote(c.Body)
		if ok && !slices.Contains(notes, nt.Kind) {
			notes = append(notes, nt.Kind)
		}
	}
	title := oneLine(strings.ReplaceAll(is.Title, "*", ""))
	if title == "" {
		title = "(untitled)"
	}

	st := &Status{ClaimedAt: claims.ClaimedAt,
		ID: is.Key.String(), Type: b.Letter(is), Title: title, Status: is.State,
		State: strings.Join(state, ","), Assignees: append([]string{}, is.Assignees...),
		Milestone: milestone(is, block), Body: is.Body, Notes: notes, Comments: commentRows(comments, ""), HandReleased: claims.HandReleased,
	}
	if len(held) > 0 {
		st.Claim = held[0]
		st.Claims = held
	}
	return st, nil
}

// UpdateDetail rewrites the body text of an open issue and keeps its fields
// block. fn runs on the body this call read; the tracker has no lock, so an edit
// landing between that read and the write is still lost.
func (b *Issues) UpdateDetail(ref string, fn func(old string) (string, error)) error {
	tr, err := b.tracker()
	if err != nil {
		return err
	}
	is, found, err := b.lookup(ref)
	if err != nil {
		return err
	}
	if !found {
		return errf(ErrNotFound, "[%s] is not an open item on the issue tracker (unknown)", ref)
	}
	if is.State != "open" {
		return refused(blockedby.ClosedItem, ErrClosed, "[%s] is closed on the issue tracker", ref)
	}
	_, err = b.editBody(tr, is.Key, is.Body, func(d *BodyDoc) (bool, error) {
		text, err := fn(d.Text)
		if err != nil {
			return false, err
		}
		d.Text = strings.Trim(text, "\n")
		return true, nil
	})
	return err
}
