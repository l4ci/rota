package verdict

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/l4ci/rota/internal/marker"
	"github.com/l4ci/rota/internal/stamp"
	"github.com/l4ci/rota/internal/tracker"
)

// ParseReport reads the report format emitted by RenderReport. Gate reports,
// malformed markers and invalid bodies are not verdict records. A combined
// report returns its spec record with Joint set; RecoverPR restores its quality
// partner only after validating the author and reviewed head.
func ParseReport(text string) (Record, bool) {
	line, _, _ := strings.Cut(text, "\n")
	kind, sha, markerHarness, ok := marker.ParseReport(line)
	if !ok || (!slices.Contains(BranchKinds, kind) && kind != ReviewCombined) {
		return Record{}, false
	}
	at := strings.LastIndex(text, reportBodyHeading)
	if at < 0 {
		return Record{}, false
	}
	block := text[at+len(reportBodyHeading):]
	opening, raw, ok := strings.Cut(block, "\n")
	fence := strings.TrimSuffix(opening, "json")
	if !ok || opening == fence || len(fence) < 3 || strings.Trim(fence, "`") != "" {
		return Record{}, false
	}
	raw, ok = strings.CutSuffix(strings.TrimSpace(raw), "\n"+fence)
	if !ok {
		return Record{}, false
	}
	body, err := ParseBody(raw)
	checkKind := kind
	if kind == ReviewCombined {
		checkKind = ReviewSpec
	}
	accepted, _ := Takes(checkKind, body.Verdict)
	if err != nil || body.Verdict == "" || !accepted {
		return Record{}, false
	}
	header := reportHeader(kind, body.Verdict, sha, markerHarness)
	if !strings.HasPrefix(text, header) {
		return Record{}, false
	}
	r := Record{Kind: kind, Verdict: body.Verdict, Sha: sha, Harness: reportHarness(text, header), Summary: body.Summary, Findings: body.Findings, Items: body.Items, Declined: body.Declined}
	rest := strings.TrimPrefix(text, header)
	if r.Harness != "" {
		rest = strings.TrimPrefix(rest, reportHarnessLine(r.Harness))
	}
	r.FromWorker = strings.HasPrefix(rest, workerRecorderLine)
	if kind == ReviewCombined {
		r.Kind = ReviewSpec
		r.Joint = jointIdentity(r)
	}
	return r, true
}

// ReportSource is the forge surface RecoverPR needs to recover a verdict: the PR
// notes and the authenticated user, whose own reports are always trusted. A
// source that also implements AuthorTrust extends trust to other authors.
type ReportSource interface {
	MRNotes(context.Context, int) ([]tracker.Comment, error)
	AuthenticatedUser(context.Context) (string, error)
}

// AuthorTrust is the optional capability that says whether a report author holds
// write access. GitHub implements it; GitLab does not, so there only the
// authenticated user's reports are trusted. A lookup error leaves that author
// untrusted without discarding other authors' reports.
type AuthorTrust = tracker.PushTrust

// RecoverPR reads trusted PR reports only when no local record exists at head.
// Local verdicts are authoritative for the whole branch, not just their kind.
// Recovered records refresh from the newest trusted reports at the same SHA.
func RecoverPR(ctx context.Context, root, key, head string, pr int, source ReportSource) error {
	if head == "" || hasLocalAtHead(Load(root).Branches[key], head) {
		return nil
	}
	notes, err := source.MRNotes(ctx, pr)
	if err != nil {
		return err
	}
	// Cross reports from different harnesses coexist, as latestPerHarness reads
	// them, so candidates key on the harness for that kind.
	candidates := map[string]Record{}
	candidateKey := func(r Record) string {
		if r.Kind == ReviewCross {
			return r.Kind + "\x00" + r.Harness
		}
		return r.Kind
	}
	// In-place edits keep a note in its original thread position. Compare
	// the forge timestamps per axis before expanding a combined verdict.
	latest := map[string]time.Time{}
	consider := func(r Record, at time.Time) {
		key := candidateKey(r)
		if prior, ok := candidates[key]; ok {
			if at.Before(latest[key]) {
				return
			}
			// A forge with second resolution can tie an edit and a new note.
			// Never drop a blocking result on an ambiguous mixed-axis tie.
			if at.Equal(latest[key]) && (prior.Joint != "") != (r.Joint != "") {
				// CONCERNS can also block through a finding or failed item.
				priorBlocks, incomingBlocks := prior.Failing(), r.Failing()
				if priorBlocks && !incomingBlocks {
					return
				}
				if priorBlocks == incomingBlocks && Worst(prior.Verdict, r.Verdict) != r.Verdict {
					return
				}
			}
		}
		candidates[key], latest[key] = r, at
	}
	trusted := map[string]bool{}
	var self string
	// Notes come from a PR forge (GitHub, GitLab), where Author is the login.
	for _, note := range notes {
		r, ok := ParseReport(note.Body)
		if !ok || !AtHead(r, head) {
			continue
		}
		if note.Author == "" {
			continue
		}
		allowed, known := trusted[note.Author]
		if !known {
			if self == "" {
				self, err = source.AuthenticatedUser(ctx)
				if err != nil {
					return err
				}
				if self == "" {
					return errors.New("tracker returned an empty authenticated report author")
				}
			}
			allowed = note.Author == self
			if !allowed {
				if access, ok := source.(AuthorTrust); ok {
					canPush, permissionErr := access.CanPush(ctx, note.Author)
					// An unverifiable author is untrusted, not a reason to
					// discard another author's already verified FAIL.
					allowed = permissionErr == nil && canPush
				}
			}
			trusted[note.Author] = allowed
		}
		if !allowed {
			continue
		}
		r.FromReport = true
		at := note.CreatedAt
		if note.UpdatedAt.After(at) {
			at = note.UpdatedAt
		}
		r.RecordedAt = stamp.Format(at)
		consider(r, at)
		if r.Joint != "" {
			r.Kind = ReviewQuality
			consider(r, at)
		}
	}
	if len(candidates) == 0 {
		return nil
	}
	return update(root, func(s *Store) {
		list := s.Branches[key]
		// A local verdict may have arrived while the forge read was in flight.
		if hasLocalAtHead(list, head) {
			return
		}
		// Preserve the newest cached kind when this response has no replacement.
		// Refresh the head's cache as a set so spec/quality ordering and Combined
		// cannot retain an older result after an upsert at the same SHA.
		for i := len(list) - 1; i >= 0; i-- {
			r := list[i]
			if r.FromReport && AtHead(r, head) {
				if _, ok := candidates[candidateKey(r)]; !ok {
					candidates[candidateKey(r)] = r
				}
			}
		}
		list = slices.DeleteFunc(list, func(r Record) bool { return r.FromReport && AtHead(r, head) })
		// Stable kind order keeps spec before quality for the effective verdict.
		for _, kind := range BranchKinds {
			var ofKind []Record
			for _, r := range candidates {
				if r.Kind == kind {
					ofKind = append(ofKind, r)
				}
			}
			// Oldest first, so the newest of a kind ends up last.
			slices.SortFunc(ofKind, func(a, b Record) int {
				return strings.Compare(a.RecordedAt+"\x00"+a.Harness, b.RecordedAt+"\x00"+b.Harness)
			})
			for _, r := range ofKind {
				list = appendCapped(list, combine(list, r))
			}
		}
		s.Branches[key] = list
	})
}

// ForHead keeps all local verdicts. Recovered reports count only at head,
// and only when the branch has no locally recorded verdict there.
// Local stale FAILs retain their existing policy; a cached PR report cannot
// acquire that authority merely because another clone downloaded it.
func ForHead(list []Record, head string) []Record {
	local := hasLocalAtHead(list, head)
	out := make([]Record, 0, len(list))
	for _, r := range list {
		if !r.FromReport || (!local && AtHead(r, head)) {
			out = append(out, r)
		}
	}
	return out
}

func hasLocalAtHead(list []Record, head string) bool {
	return slices.ContainsFunc(list, func(r Record) bool { return !r.FromReport && AtHead(r, head) })
}
