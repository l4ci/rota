package backlog

import (
	"errors"
	"github.com/l4ci/rota/internal/tracker"
	"slices"
	"testing"
)

// Hand-written expectations per backend, deliberately not derived from
// the production literals so a wrong flag there fails a test.
var (
	literalFile   = Capabilities{}
	literalIssues = Capabilities{
		IssueIDs: true, ClaimWrites: true, Forge: true,
	}
	literalUmbrella = func() Capabilities { c := literalIssues; c.Umbrella = true; return c }()
)

// TestBackendBehavior runs Get, Claim, Complete and title handling against
// both backends through the Backend and Workflow interfaces alone, so what a
// capability promises is checked without the cli in the way.
func TestBackendBehavior(t *testing.T) {
	wantFile, wantIssues := literalFile, literalIssues
	file := func(t *testing.T) (Backend, string) {
		f, _ := proj(t, rotaFiles(nil))
		return f, "B01"
	}
	issues := func(t *testing.T) (Backend, string) {
		b, _ := newIssues(t, `{}`, Issue{Key: tracker.NumKey(1), Title: "First", State: "open", Labels: []string{"type:bug"}})
		return b, "1"
	}
	for _, c := range []struct {
		name  string
		open  func(*testing.T) (Backend, string)
		caps  Capabilities
		title string
	}{
		{"file", file, wantFile, "First"},
		{"issues", issues, wantIssues, "First"},
	} {
		t.Run(c.name, func(t *testing.T) {
			be, id := c.open(t)
			if got := be.Capabilities(); got != c.caps {
				t.Fatalf("Capabilities = %+v, want %+v", got, c.caps)
			}

			it, err := be.Get(id)
			if err != nil {
				t.Fatal(err)
			}
			if it.ID != id || it.Title != c.title || it.Closed {
				t.Errorf("Get = %+v", it)
			}
			// IssueIDs is the mode test: a number exactly when IDs are issue numbers.
			if (it.Number != 0) != c.caps.IssueIDs {
				t.Errorf("Number = %d with IssueIDs %v", it.Number, c.caps.IssueIDs)
			}
			if _, err := be.Get("B99"); !errors.Is(err, ErrNotFound) {
				t.Errorf("Get unknown: %v", err)
			}

			won, holder, err := be.Claim(id, "ben@1")
			if err != nil || !won || holder != "ben@1" {
				t.Fatalf("Claim = %v, %q, %v", won, holder, err)
			}

			changed, err := be.Complete(id, CompleteInput{Commit: "abc", Date: "2026-10-06", Reason: "dropped", Note: "n"})
			if err != nil || !changed {
				t.Fatalf("Complete = %v, %v", changed, err)
			}
			if again, err := be.Complete(id, CompleteInput{Commit: "abc", Date: "2026-10-06", Reason: "dropped"}); err != nil || again {
				t.Errorf("Complete twice = %v, %v; want a no-op", again, err)
			}
			closed, err := be.Get(id)
			if err != nil || !closed.Closed || closed.Reason != "dropped" {
				t.Errorf("Get after Complete = %+v, %v", closed, err)
			}
		})
	}
}

// TestBlockedCompletion pins what Complete(reason=blocked) does on each
// backend, through the Backend interface alone. The two differ on purpose and
// the contract (docs/contributing/contract/backlog.md, item complete) says so:
// the file backend refuses it (it never closes an item as blocked) and leaves
// the bullet open; the issues backend leaves the issue open, adds the blocked
// label and a blocked comment. Neither runs the proof gate; repeating it on
// issues is a no-op.
func TestBlockedCompletion(t *testing.T) {
	in := CompleteInput{Commit: "abc", Date: "2026-10-06", Reason: "blocked", Note: "waiting"}
	t.Run("file refuses", func(t *testing.T) {
		f, _ := proj(t, rotaFiles(nil))
		var be Backend = f
		before := read(t, f, ".rota/BACKLOG.md")
		if changed, err := be.Complete("B01", in); !errors.Is(err, ErrInvalid) || changed {
			t.Fatalf("Complete = %v, %v; want ErrInvalid", changed, err)
		}
		if it, err := be.Get("B01"); err != nil || it.Closed {
			t.Errorf("Get = %+v, %v; want still open", it, err)
		}
		if read(t, f, ".rota/BACKLOG.md") != before {
			t.Error("BACKLOG.md changed on a refused blocked completion")
		}
	})
	t.Run("issues keeps the issue open", func(t *testing.T) {
		b, _ := newIssues(t, `{}`, open(6))
		var be Backend = b
		if changed, err := be.Complete("6", in); err != nil || !changed {
			t.Fatalf("Complete = %v, %v", changed, err)
		}
		it, err := be.Get("6")
		if err != nil || it.Closed || !slices.Contains(it.Labels, "blocked") {
			t.Errorf("Get = %+v, %v; want open with the blocked label", it, err)
		}
		if again, err := be.Complete("6", in); err != nil || again {
			t.Errorf("Complete twice = %v, %v; want a no-op", again, err)
		}
	})
}

// TestOptionalInterfaces pins the optional surface callers resolve on each backend.
func TestOptionalInterfaces(t *testing.T) {
	probes := []struct {
		name    string
		resolve func(Backend) bool
	}{
		{"ItemStatus", func(b Backend) bool { _, ok := ItemTrackerFor(b); return ok }},
		{"SharedClaims", func(b Backend) bool { _, ok := b.(SharedClaimer); return ok }},
		{"ClaimHistory", func(b Backend) bool { _, ok := b.(ClaimHistorian); return ok }},
		{"ClaimLabels", func(b Backend) bool { _, ok := b.(ClaimLabelSyncer); return ok }},
		{"BodyEdit", func(b Backend) bool { _, ok := b.(BodyEditor); return ok }},
		{"SectionEdit", func(b Backend) bool { _, ok := b.(SectionEditor); return ok }},
	}
	for _, c := range []struct {
		name string
		be   Backend
		want bool
	}{
		{"nil", nil, false},
		{"file", &File{}, false},
		{"issues", &Issues{}, true},
		{"umbrella", &Umbrella{}, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			resolved := 0
			for _, p := range probes {
				got := p.resolve(c.be)
				if got {
					resolved++
				}
				if got != c.want {
					t.Errorf("%s resolved = %v, want %v", p.name, got, c.want)
				}
			}
			t.Logf("resolved optional interfaces: %d/6", resolved)
		})
	}
}

// TestCapabilitiesFor: the config-only answer matches the opened backend's,
// so callers refuse a mode without opening one.
func TestCapabilitiesFor(t *testing.T) {
	for _, c := range []struct {
		source string
		want   Capabilities
	}{
		{"file", literalFile},
		{"github", literalIssues},
	} {
		got, err := CapabilitiesFor(mustDecode(t, `{"issues":{"source":"`+c.source+`"}}`))
		if err != nil || got != c.want {
			t.Errorf("CapabilitiesFor(%s) = %+v, %v; want %+v", c.source, got, err, c.want)
		}
	}
}

// TestBackendLiterals pins each backend's declared capabilities.
func TestBackendLiterals(t *testing.T) {
	for _, c := range []struct {
		name string
		be   Backend
		want Capabilities
	}{
		{"file", &File{}, literalFile},
		{"issues", &Issues{}, literalIssues},
		{"umbrella", &Umbrella{}, literalUmbrella},
	} {
		if got := c.be.Capabilities(); got != c.want {
			t.Errorf("%s Capabilities = %+v, want %+v", c.name, got, c.want)
		}
	}
}

// Interface implementations declare availability, even with no mode capabilities.
type optionalOnlyIssues struct{ *Issues }

func (*optionalOnlyIssues) Capabilities() Capabilities { return Capabilities{} }

func TestOptional(t *testing.T) {
	var be Backend = &optionalOnlyIssues{Issues: &Issues{}}
	if _, ok := be.(SharedClaimer); !ok {
		t.Error("implemented interface did not resolve without a flag")
	}
	if _, ok := ItemTrackerFor(be); !ok {
		t.Error("implemented ItemTracker did not resolve without a flag")
	}
}

func TestCapabilitiesForSource(t *testing.T) {
	for src, issue := range map[string]bool{"": false, "file": false, "github": true, "jira": true} {
		if got := CapabilitiesForSource(src).IssueIDs; got != issue {
			t.Errorf("CapabilitiesForSource(%q).IssueIDs = %v, want %v", src, got, issue)
		}
	}
}

// TestCompleteReasonMatrix runs every closure reason through both backends via
// the Backend interface: an unknown or empty reason is refused with ErrInvalid
// before anything is written, and Get returns the reason and note a closed
// item was completed with where the backend stores them.
func TestCompleteReasonMatrix(t *testing.T) {
	file := func(t *testing.T) (Backend, string) {
		f, _ := proj(t, rotaFiles(nil))
		return f, "B01"
	}
	issues := func(t *testing.T) (Backend, string) {
		b, _ := newIssues(t, `{}`, open(6))
		return b, "6"
	}
	for _, c := range []struct {
		name string
		open func(*testing.T) (Backend, string)
	}{{"file", file}, {"issues", issues}} {
		t.Run(c.name, func(t *testing.T) {
			for _, bad := range []string{"bogus", "", "Done"} {
				be, id := c.open(t)
				changed, err := be.Complete(id, CompleteInput{Commit: "abc", Date: "2026-10-06", Reason: bad, NoProof: true})
				if !errors.Is(err, ErrInvalid) || changed {
					t.Errorf("Complete(%q) = %v, %v; want ErrInvalid", bad, changed, err)
				}
				if it, err := be.Get(id); err != nil || it.Closed {
					t.Errorf("Complete(%q) left Get = %+v, %v; want open", bad, it, err)
				}
			}
			for _, reason := range []string{"handed-off", "dropped"} {
				be, id := c.open(t)
				if changed, err := be.Complete(id, CompleteInput{Commit: "abc", Date: "2026-10-06", Reason: reason, Note: "why not"}); err != nil || !changed {
					t.Fatalf("Complete(%s) = %v, %v", reason, changed, err)
				}
				it, err := be.Get(id)
				if err != nil || !it.Closed || it.Reason != reason || it.Note != "why not" {
					t.Errorf("Get after %s = %+v, %v; want closed, reason %s, note %q", reason, it, err, reason, "why not")
				}
			}
			be, id := c.open(t)
			if changed, err := be.Complete(id, CompleteInput{Commit: "abc", Date: "2026-10-06", Reason: "done", NoProof: true, UnmetReason: "test"}); err != nil || !changed {
				t.Fatalf("Complete(done) = %v, %v", changed, err)
			}
			if it, err := be.Get(id); err != nil || !it.Closed || it.Reason != "done" {
				t.Errorf("Get after done = %+v, %v", it, err)
			}
		})
	}
}

// TestIssuesGetClosedCommentsError pins that a failed comments read on a
// closed not-planned issue surfaces from Get instead of guessing a reason.
func TestIssuesGetClosedCommentsError(t *testing.T) {
	b, tr := newIssues(t, `{}`, Issue{Key: tracker.NumKey(3), State: "closed", StateReason: tracker.CloseNotPlanned})
	boom := &tracker.Error{Kind: tracker.KindRateLimited, Code: 4, Message: "secondary rate limit"}
	tr.Fail = map[string]error{"comments": boom}
	if it, err := b.Get("3"); !tracker.IsKind(err, tracker.KindRateLimited) || it != nil {
		t.Errorf("Get = %+v, %v; want the comments error", it, err)
	}
}
