package backlog

import (
	"errors"
	"slices"
	"sort"
	"strings"

	"github.com/l4ci/rota/internal/acceptance"
	"github.com/l4ci/rota/internal/marker"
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
		n.parts, n.ignored, n.err = trustedNoteParts(n.parts, s.noteTrust)
	}
	// The same completeness rule as noteGet's trusted read: a torn note is an
	// error here, so no caller counts marks or proof rows from a partial note.
	if n.err == nil && len(n.parts) > 0 {
		n.err = checkNoteComplete(s.ref, kind, n.parts)
	}
	if s.notes == nil {
		s.notes = map[string]snapshotNote{}
	}
	s.notes[kind] = n
	return n
}

// joinedNoteText is the normalization rule for both standalone and gate reads.
func joinedNoteText(parts []notePart) string {
	var text strings.Builder
	for _, p := range parts {
		text.WriteString(p.rest)
	}
	return marker.Norm(text.String())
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
	return unmetAcceptance(body, joinedNoteText(acc.parts), joinedNoteText(proof.parts), decisions, lookup), slices.Compact(ignored), nil
}

func (s *noteSnapshot) proofCount(count func(string) int) (int, []string, error) {
	if count == nil {
		return 0, nil, errors.New("backlog: no proof counter injected")
	}
	n := s.read("proof")
	if n.err != nil || len(n.parts) == 0 {
		return 0, n.ignored, n.err
	}
	return count(joinedNoteText(n.parts)), n.ignored, nil
}
