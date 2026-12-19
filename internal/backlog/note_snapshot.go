package backlog

import (
	"errors"
	"slices"
	"sort"
	"strings"

	"github.com/l4ci/rota/internal/acceptance"
	"github.com/l4ci/rota/internal/marker"
	"github.com/l4ci/rota/internal/section"
	"github.com/l4ci/rota/internal/tracker"
)

// noteSnapshot belongs to one item's gate. It loads comments lazily so closes
// that need neither acceptance nor proof retain their no-read behavior.
type noteSnapshot struct {
	ref       string
	load      func() ([]tracker.Comment, error)
	comments  []tracker.Comment
	err       error
	trust     DecisionTrust
	noteTrust NoteTrust
	notes     map[string]snapshotNote
}

type snapshotNote struct {
	text    string
	parts   []notePart
	ignored []string
	err     error
}

func (b *Issues) noteSnapshot(is Issue) *noteSnapshot {
	trust := TrustOf(b.ctx(), b.Tracker)
	return &noteSnapshot{
		ref:       is.Key.Ref(),
		load:      func() ([]tracker.Comment, error) { return b.Tracker.Comments(b.ctx(), is.Key) },
		trust:     trust,
		noteTrust: noteTrustWithPush(b.ctx(), b.Tracker, trust),
	}
}

func (s *noteSnapshot) read(kind string) snapshotNote {
	if s.load != nil {
		s.comments, s.err = s.load()
		s.load = nil
	}
	if s.err != nil {
		return snapshotNote{err: s.err}
	}
	if n, ok := s.notes[kind]; ok {
		return n
	}
	n := snapshotNote{}
	n.parts, n.err = noteParts(s.comments, kind)
	if n.err == nil {
		n = selectNote(s.ref, kind, n.parts, s.noteTrust)
	}
	if s.notes == nil {
		s.notes = map[string]snapshotNote{}
	}
	s.notes[kind] = n
	return n
}

// selectNote gives standalone reads, rewrites and the completion gate the
// same view of the trusted comments. Numbering restarts for each author of
// a counted note. Other notes form one sequence across all authors.
func selectNote(ref, kind string, parts []notePart, trust NoteTrust) snapshotNote {
	var n snapshotNote
	n.parts, n.ignored, n.err = trustedNoteParts(parts, trust)
	if n.err != nil || len(n.parts) == 0 {
		return n
	}
	groups := [][]notePart{n.parts}
	if countedNoteKind(kind) {
		groups = noteAuthorGroups(n.parts)
	}
	for _, group := range groups {
		if err := checkPartsComplete(ref, kind, group); err != nil {
			return snapshotNote{ignored: n.ignored, err: err}
		}
		n.text = joinAuthorText(kind, n.text, joinedNoteText(group))
	}
	return n
}

func joinedNoteText(parts []notePart) string {
	var text strings.Builder
	for _, part := range parts {
		text.WriteString(part.rest)
	}
	return marker.Norm(text.String())
}

// Proof readers select the first Proof section. Place each subsequent
// author's rows in that section without joining two rows on the same line.
func joinAuthorText(kind, joined, next string) string {
	if joined == "" || next == "" {
		return joined + next
	}
	if kind == "proof" {
		_, _, haveProof := section.Find(joined, "Proof")
		heading, start, end, hasProof := section.Locate(next, "Proof")
		if haveProof && hasProof {
			body := strings.TrimLeft(next[start:end], "\n")
			joined = marker.Norm(section.Append(joined, "Proof", body+"\n"))
			next = marker.Norm(next[:heading] + next[end:])
		}
	}
	if next == "" {
		return joined
	}
	return joined + "\n" + next
}

func (s *noteSnapshot) unmetAcceptance(body string, lookup func(text, sha, check string) (string, bool)) ([]acceptance.Status, []string, error) {
	acc := s.read("acceptance")
	if acc.err != nil {
		return nil, nil, acc.err
	}
	proof := s.read("proof")
	if proof.err != nil {
		return nil, nil, proof.err
	}
	decisions, _, err := TrustedDecisionIDs(s.comments, s.trust)
	if err != nil {
		return nil, nil, err
	}
	ignored := append(slices.Clone(acc.ignored), proof.ignored...)
	sort.Strings(ignored)
	return unmetAcceptance(body, acc.text, proof.text, decisions, lookup), slices.Compact(ignored), nil
}

func (s *noteSnapshot) proofCount(count func(string) int) (int, []string, error) {
	if count == nil {
		return 0, nil, errors.New("backlog: no proof counter injected")
	}
	n := s.read("proof")
	if n.err != nil || len(n.parts) == 0 {
		return 0, n.ignored, n.err
	}
	return count(n.text), n.ignored, nil
}
