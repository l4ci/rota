package backlog

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"

	"github.com/l4ci/rota/internal/acceptance"
	"github.com/l4ci/rota/internal/blockedby"
	"github.com/l4ci/rota/internal/marker"
	"github.com/l4ci/rota/internal/tracker"
)

// DecisionTrust says whether a comment author has write (or higher) access to
// the repository. Nil means the tracker cannot say: no decision counts.
type DecisionTrust func(author string) (bool, error)

// TrustOf takes the author check from src when it implements tracker.PushTrust
// (GitHub), else nil: the key-based trackers, whose Comment.Author is a shared
// display name, trust no decision (#4845). Answers, failures included, are cached per login for the
// life of the check.
func TrustOf(ctx context.Context, src any) DecisionTrust {
	pt, ok := src.(tracker.PushTrust)
	if !ok {
		return nil
	}
	type answer struct {
		ok  bool
		err error
	}
	seen := map[string]answer{}
	return func(author string) (bool, error) {
		if a, ok := seen[author]; ok {
			return a.ok, a.err
		}
		v, err := pt.CanPush(ctx, author)
		a := answer{v && err == nil, err}
		if ctx.Err() == nil { // a cancelled check is not a fact about the login
			seen[author] = a
		}
		return a.ok, a.err
	}
}

// TrustedDecisionIDs are the ids of the comments carrying the decision marker
// whose author trust vouches for. A nil trust vouches for none. A lookup that
// fails (a deleted account, a forge error) leaves that one comment untrusted and
// is reported in unchecked, so a refusal can say the access could not be
// checked; a cancelled context is err and aborts.
func TrustedDecisionIDs(comments []tracker.Comment, trust DecisionTrust) (ids []string, unchecked error, err error) {
	for _, c := range comments {
		if k, _, ok := marker.ParseComment(c.Body); !ok || k != "decision" || trust == nil {
			continue
		}
		ok, lerr := trust(c.Author)
		switch {
		case errors.Is(lerr, context.Canceled) || errors.Is(lerr, context.DeadlineExceeded):
			return nil, nil, lerr
		case lerr != nil:
			unchecked = errors.Join(unchecked, fmt.Errorf("comment %s by %q: %w", c.ID, c.Author, lerr))
		case ok:
			ids = append(ids, c.ID)
		}
	}
	return ids, unchecked, nil
}

// ErrNoDecisionTrust: the backend cannot say who has write access, so no
// decision comment on it counts.
var ErrNoDecisionTrust = errors.New("this backend cannot report who has write access, so a decision comment cannot settle a criterion")

// DecisionIDs is the item's trusted decision comments, for `plan pass --decision`;
// unchecked reports the authors whose access could not be looked up. A tracker
// with no trust source is ErrNoDecisionTrust.
func (b *Issues) DecisionIDs(ref string) (ids []string, unchecked error, err error) {
	is, _, err := b.require(ref)
	if err != nil {
		return nil, nil, err
	}
	comments, err := b.Tracker.Comments(b.ctx(), is.Key)
	if err != nil {
		return nil, nil, err
	}
	trust := TrustOf(b.ctx(), b.Tracker)
	if trust == nil {
		return nil, nil, ErrNoDecisionTrust
	}
	return TrustedDecisionIDs(comments, trust)
}

// PlanDecisions lists decision comments in tracker order for plan check. It
// uses the acceptance trust rule where available; without a trust source it
// preserves the plan's legacy numbering. Either way a warning says what the
// trust rule could not vouch for: a missing trust source, or a decision author
// whose access lookup failed (that comment is left out, so it is named).
func (b *Issues) PlanDecisions(ref string) (rows []Comment, warnings []string, err error) {
	is, _, err := b.require(ref)
	if err != nil {
		return nil, nil, err
	}
	comments, err := b.Tracker.Comments(b.ctx(), is.Key)
	if err != nil {
		return nil, nil, err
	}
	trust := TrustOf(b.ctx(), b.Tracker)
	if trust == nil {
		return commentRows(comments, "decision"), []string{"decision trust check skipped: this tracker cannot report who has write access"}, nil
	}
	ids, unchecked, err := TrustedDecisionIDs(comments, trust)
	if err != nil {
		return nil, nil, err
	}
	if unchecked != nil {
		warnings = append(warnings, "decision author access could not be checked, so these decisions are left out: "+strings.ReplaceAll(unchecked.Error(), "\n", "; "))
	}
	for _, row := range commentRows(comments, "decision") {
		if slices.Contains(ids, row.ID) {
			rows = append(rows, row)
		}
	}
	return rows, warnings, nil
}

// HasAcceptanceIDs reports whether the item explicitly names AC-n criteria.
// Legacy unnumbered criteria keep their completion behavior.
func HasAcceptanceIDs(body string) bool {
	crits, _ := acceptance.Parse(body)
	for _, c := range crits {
		if c.ID != "" {
			return true
		}
	}
	return false
}

// UnmetAcceptance reads the same multipart notes and proof lookup as plan pass.
// Only explicit ids still in the body can block completion; removed marks and
// legacy unnumbered criteria do not acquire a new completion requirement.
// A decision mark counts only when its comment carries the decision marker and
// trust says the comment's author has write access; a nil trust counts none.
// The acceptance and proof notes count only the parts noteTrust vouches for (a
// nil noteTrust vouches for all); ignored names the authors of the rest.
func UnmetAcceptance(body string, comments []tracker.Comment, lookup func(text, sha, check string) (string, bool), trust DecisionTrust, noteTrust NoteTrust) (unmet []acceptance.Status, ignored []string, err error) {
	notes := map[string]string{}
	for _, kind := range []string{"acceptance", "proof"} {
		parts, err := noteParts(comments, kind)
		if err != nil {
			return nil, nil, err
		}
		parts, dropped, err := trustedNoteParts(parts, noteTrust)
		if err != nil {
			return nil, nil, err
		}
		ignored = append(ignored, dropped...)
		var text strings.Builder
		for _, p := range parts {
			text.WriteString(p.rest)
		}
		notes[kind] = text.String()
	}
	decisions, _, err := TrustedDecisionIDs(comments, trust)
	if err != nil {
		return nil, nil, err
	}
	sort.Strings(ignored)
	ignored = slices.Compact(ignored)
	return unmetAcceptance(body, notes["acceptance"], notes["proof"], decisions, lookup), ignored, nil
}

func unmetAcceptance(body, note, proof string, decisions []string, lookup func(text, sha, check string) (string, bool)) []acceptance.Status {
	crits, _ := acceptance.Parse(body)
	explicit := map[string]bool{}
	for _, c := range crits {
		if c.ID != "" {
			explicit[c.ID] = true
		}
	}
	var unmet []acceptance.Status
	for _, st := range acceptance.Coverage(body, acceptance.ParseMarks(note), acceptance.WithDecisions(func(sha, check string) (string, bool) {
		if lookup == nil {
			return "", false
		}
		return lookup(proof, sha, check)
	}, decisions)) {
		if explicit[st.ID] && !st.Met && st.Flag != "missing" {
			unmet = append(unmet, st)
		}
	}
	return unmet
}

// itemUnmetAcceptance reads notes only for items with explicit criteria.
func (b *Issues) itemUnmetAcceptance(is Issue) ([]acceptance.Status, []string, error) {
	if !HasAcceptanceIDs(is.Body) {
		return nil, nil, nil
	}
	comments, err := b.Tracker.Comments(b.ctx(), is.Key)
	if err != nil {
		return nil, nil, err
	}
	return UnmetAcceptance(is.Body, comments, b.LookupProof, TrustOf(b.ctx(), b.Tracker), NoteTrustOf(b.ctx(), b.Tracker))
}

// AcceptanceRefusal is shared by item completion and the pre-merge gate.
func AcceptanceRefusal(id string, unmet []acceptance.Status) *RefusedError {
	return AcceptanceRefusalIgnoring(id, unmet, nil)
}

// AcceptanceRefusalIgnoring is AcceptanceRefusal naming the authors whose proof
// or acceptance notes were left out of the count (NoteTrust).
func AcceptanceRefusalIgnoring(id string, unmet []acceptance.Status, ignored []string) *RefusedError {
	var lines []string
	for _, st := range unmet {
		lines = append(lines, st.ID+": "+st.Text)
	}
	return &RefusedError{BlockedBy: blockedby.UnmetAcceptance,
		Msg:  "[" + id + "] unmet acceptance criteria: " + strings.Join(lines, "; ") + ignoredNoteSuffix(ignored),
		Hint: "mark criteria with `rota plan pass`, or pass --unmet-reason <text> to item complete"}
}

// AcceptanceRecord is the durable disclosure attached to an overridden close.
func AcceptanceRecord(unmet []acceptance.Status, reason string) string {
	var b strings.Builder
	b.WriteString("Unmet acceptance criteria:\n\n")
	for _, st := range unmet {
		b.WriteString("- " + st.ID + ": " + st.Text + "\n")
	}
	b.WriteString("\nReason: " + oneLine(reason))
	return b.String()
}
