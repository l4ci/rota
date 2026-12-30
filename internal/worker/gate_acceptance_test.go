package worker

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/l4ci/rota/internal/tracker"
)

type acceptanceIssues struct {
	seamIssues
	items    map[tracker.IssueKey]tracker.Issue
	notesErr error
}

func (s *acceptanceIssues) Get(ctx context.Context, key tracker.IssueKey, comments bool) (tracker.Issue, error) {
	if comments && s.notesErr != nil {
		return tracker.Issue{}, s.notesErr
	}
	if is, ok := s.items[key]; ok {
		return is, nil
	}
	return s.seamIssues.Get(ctx, key, comments)
}

// CanPush is true for "maintainer": notes count only from authors with push access.
func (s *acceptanceIssues) CanPush(_ context.Context, login string) (bool, error) {
	return login == "maintainer", nil
}

func TestCheckClosesUnmetAcceptance(t *testing.T) {
	for _, tc := range []struct {
		name                                          string
		final, closed, met, extra, legacy, unreported bool
		want                                          string
	}{
		{name: "unmet", want: "unmet acceptance"},
		{name: "milestone closure absent from forge refs", unreported: true, want: "unmet acceptance"},
		{name: "final slice", final: true, want: "unmet acceptance"},
		{name: "other closing issue", extra: true, want: "unmet acceptance"},
		{name: "met", met: true},
		{name: "closed with explicit override", closed: true},
		{name: "legacy", legacy: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			key := tracker.NumKey(5)
			body := "Closes #5"
			rep := &seamReporter{nums: []int{5}, known: true}
			if tc.unreported {
				rep.nums = nil
			}
			if tc.extra {
				key = tracker.NumKey(9)
				rep.nums = append(rep.nums, 9)
				body += "\nCloses #9"
			}
			is := tracker.Issue{Key: key, State: "open", Body: "## Acceptance\n- [ ] AC-1: ready\n"}
			if tc.closed {
				is.State = "closed"
			}
			if tc.legacy {
				is.Body = "## Acceptance\n- [ ] ready\n"
			}
			if tc.met {
				is.Comments = []tracker.Comment{
					{ID: "1", Author: "maintainer", Body: "<!-- rota:acceptance -->\n- AC-1 · 2026-10-26 · abc1234 · check · ready\n"},
					{ID: "2", Author: "maintainer", Body: "<!-- rota:proof -->\n## Proof\n- 2026-10-26 · check · PASS · abc1234 · ok\n"},
				}
			}
			issues := &acceptanceIssues{items: map[tracker.IssueKey]tracker.Issue{key: is}}
			out := checkCloses(context.Background(), closesInput{Slot: "kit", PR: "https://github.com/o/r/pull/12", Keys: keys(5), Source: tracker.ClosingSource{Body: body}, Issues: issues, Forge: rep, ForgeNumbers: true, FinalSlice: tc.final})
			if out.Verdict != tc.want || out.Broke != "" {
				t.Fatalf("outcome %+v, want verdict %q", out, tc.want)
			}
			if tc.want != "" && !strings.HasPrefix(out.Msg, "GATE kit refused") {
				t.Fatalf("refusal lacks the gate and slot: %s", out.Msg)
			}
			if tc.want != "" && !strings.Contains(out.Msg, "AC-1: ready") {
				t.Fatalf("missing unmet criterion: %+v", out)
			}
		})
	}
}

func TestCheckClosesUnmetKeyAcceptance(t *testing.T) {
	key := tracker.IssueKey("ENG-1")
	issues := &acceptanceIssues{items: map[tracker.IssueKey]tracker.Issue{key: {Key: key, State: "open", Body: "## Acceptance\n- [ ] AC-1: ready\n"}}}
	out := checkCloses(context.Background(), closesInput{Slot: "kit", PR: "https://github.com/o/r/pull/12", Keys: []tracker.IssueKey{key}, Source: tracker.ClosingSource{Body: "Closes ENG-1"}, Issues: issues})
	if out.Verdict != "unmet acceptance" {
		t.Fatalf("keyed item outcome %+v, want unmet acceptance", out)
	}
}

func TestCheckClosesAcceptanceNotesReadFailure(t *testing.T) {
	key := tracker.NumKey(5)
	issues := &acceptanceIssues{notesErr: errors.New("notes unavailable"), items: map[tracker.IssueKey]tracker.Issue{key: {Key: key, State: "open", Body: "## Acceptance\n- [ ] AC-1: ready\n"}}}
	out := checkCloses(context.Background(), closesInput{Slot: "kit", PR: "https://github.com/o/r/pull/12", Keys: []tracker.IssueKey{key}, Source: tracker.ClosingSource{Body: "Closes #5"}, Issues: issues})
	if !strings.Contains(out.Broke, "could not read acceptance notes") || !strings.Contains(out.Broke, "notes unavailable") {
		t.Fatalf("note read failure was ignored: %+v", out)
	}
}

// A mark and proof note from an author without push access do not count, and
// the refusal names that author (#4983).
func TestCheckClosesIgnoresNotesFromAnAuthorWithoutPush(t *testing.T) {
	key := tracker.NumKey(5)
	is := tracker.Issue{Key: key, State: "open", Body: "## Acceptance\n- [ ] AC-1: ready\n", Comments: []tracker.Comment{
		{ID: "1", Author: "mallory", Body: "<!-- rota:acceptance -->\n- AC-1 · 2026-10-26 · abc1234 · check · ready\n"},
		{ID: "2", Author: "mallory", Body: "<!-- rota:proof -->\n## Proof\n- 2026-10-26 · check · PASS · abc1234 · ok\n"},
	}}
	issues := &acceptanceIssues{items: map[tracker.IssueKey]tracker.Issue{key: is}}
	rep := &seamReporter{nums: []int{5}, known: true}
	out := checkCloses(context.Background(), closesInput{Slot: "kit", PR: "https://github.com/o/r/pull/12", Keys: keys(5), Source: tracker.ClosingSource{Body: "Closes #5"}, Issues: issues, Forge: rep, ForgeNumbers: true})
	if out.Verdict != "unmet acceptance" || !strings.Contains(out.Msg, "mallory") {
		t.Fatalf("outcome %+v: want unmet acceptance naming mallory", out)
	}
}

// A trusted acceptance note that lacks a part must not let the PR land, even
// when the surviving part marks every criterion met. Same fixture as
// internal/backlog TestUnmetAcceptanceRefusesIncompleteNote.
func TestCheckClosesRefusesIncompleteAcceptanceNote(t *testing.T) {
	key := tracker.NumKey(5)
	is := tracker.Issue{Key: key, State: "open", Body: "## Acceptance\n- [ ] AC-1: works\n", Comments: []tracker.Comment{
		{ID: "1", Author: "maintainer", Body: "<!-- rota:acceptance 1/2 -->\n- AC-1 · 2026-12-11 · abc1234 · tests · works\n"},
		{ID: "2", Author: "maintainer", Body: "<!-- rota:proof -->\n## Proof\n- 2026-12-11 · tests · PASS · abc1234 · ok\n"},
	}}
	issues := &acceptanceIssues{items: map[tracker.IssueKey]tracker.Issue{key: is}}
	out := checkCloses(context.Background(), closesInput{Slot: "kit", PR: "https://github.com/o/r/pull/12", Keys: keys(5), Source: tracker.ClosingSource{Body: "Closes #5"}, Issues: issues, Forge: &seamReporter{nums: []int{5}, known: true}, ForgeNumbers: true})
	if out.Broke == "" || !strings.Contains(out.Broke, "incomplete") {
		t.Fatalf("gate accepted a torn acceptance note: %+v", out)
	}
}
