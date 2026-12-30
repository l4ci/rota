package worker

import (
	"context"
	"errors"
	"fmt"
	"github.com/l4ci/rota/internal/gittest"
	"github.com/l4ci/rota/internal/landing"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/l4ci/rota/internal/exitcode"
	"github.com/l4ci/rota/internal/tracker"
)

// forge.provider local: the gate merges directly and never builds a forge, so
// it never looks for a PR (#797).
func TestGateLocalForgeMergesDirectlyAndNeverLooksForAPR(t *testing.T) {
	w := newWorld(t, "")
	w.setConfig(`{"forge":{"provider":"local"},"test":{"full":["true"]}}`)
	gittest.Run(t, w.dir, "fetch", "-q", "origin", "w1:w1")
	e := w.env(false)
	e.Forge = func(provider, dir string, _ tracker.Settings) (Forge, error) {
		t.Errorf("the gate asked for a %s forge; a local forge has none", provider)
		return nil, nil
	}
	res, err := e.Gate(bg, w.dir, GateOpts{Slot: "w1", Base: "main"})
	if err != nil || res.Verdict != landing.GatePass || !res.Changed || !w.onMain("work.txt") {
		t.Fatalf("%+v %v", res, err)
	}
	if res.PR != "" {
		t.Errorf("a PR was found or recorded: %q", res.PR)
	}
}

// With no origin remote, auto is local too.
func TestGateAutoForgeWithNoRemoteIsLocal(t *testing.T) {
	w := newWorld(t, "")
	gittest.Run(t, w.dir, "fetch", "-q", "origin", "w1:w1")
	gittest.Run(t, w.dir, "remote", "remove", "origin")
	e := w.env(false)
	e.Forge = func(provider, dir string, _ tracker.Settings) (Forge, error) {
		t.Errorf("the gate asked for a %s forge with no remote", provider)
		return nil, nil
	}
	res, err := e.Gate(bg, w.dir, GateOpts{Slot: "w1", Base: "main"})
	if err != nil || res.Verdict != landing.GatePass || !w.onMain("work.txt") {
		t.Fatalf("%+v %v", res, err)
	}
}

// A slot that records a PR cannot be gated against a local forge: merging it
// locally would bypass the PR.
func TestGateLocalForgeRefusesARecordedPR(t *testing.T) {
	w := newWorld(t, "7")
	w.setConfig(`{"forge":{"provider":"local"},"test":{"full":["true"]}}`)
	res, err := w.gate(false, GateOpts{})
	if err != nil || res.Verdict != landing.GateCheckBroke || !strings.Contains(res.Err, "the forge is local") || w.onMain("work.txt") {
		t.Fatalf("%+v %v", res, err)
	}
}

// A file backlog with forge.provider set still opens and gates PRs: the forge
// comes from forge.provider, not from issues.source or the origin host.
func TestGateFileSourceStillGatesPRsOnTheConfiguredForge(t *testing.T) {
	for _, c := range []struct{ name, cfg, want string }{
		{"explicit gitlab, origin names no forge", `{"issues":{"source":"file"},"forge":{"provider":"gitlab"},"test":{"full":["true"]}}`, "gitlab"},
		{"explicit github", `{"issues":{"source":"file"},"forge":{"provider":"github"},"test":{"full":["true"]}}`, "github"},
	} {
		t.Run(c.name, func(t *testing.T) {
			w := newWorld(t, "7")
			w.setConfig(c.cfg)
			var got string
			e := w.env(false)
			inner := e.Forge
			e.Forge = func(provider, dir string, s tracker.Settings) (Forge, error) {
				got = provider
				return inner(provider, dir, s)
			}
			res, err := e.Gate(bg, w.dir, GateOpts{Slot: "w1", Base: "main"})
			if err != nil || res.Verdict != landing.GatePass || !w.onMain("work.txt") {
				t.Fatalf("%+v %v", res, err)
			}
			if got != c.want {
				t.Errorf("forge provider = %q, want %q", got, c.want)
			}
		})
	}
}

// An origin naming no forge, with forge.provider auto, is the actor refusal:
// exit 4, blockedBy forge, nothing landed and no forge built.
func TestGateUnknownOriginRefusesBlockedByForge(t *testing.T) {
	w := newWorld(t, "7")
	w.setConfig(`{"issues":{"source":"file"},"test":{"full":["true"]}}`)
	const odd = "https://git.example.com/o/r.git"
	gittest.Run(t, w.dir, "remote", "set-url", "origin", odd)
	e := w.env(false)
	e.Forge = func(provider, dir string, _ tracker.Settings) (Forge, error) {
		t.Errorf("the gate built a %s forge for an origin naming none", provider)
		return nil, nil
	}
	res, err := e.Gate(bg, w.dir, GateOpts{Slot: "w1", Base: "main"})
	if err != nil || res.Verdict != landing.GateForge || !res.Refused(err) || landing.ClassifyVerdict(res.Verdict).BlockedBy != "forge" ||
		!strings.Contains(res.Err, "cannot determine the forge from origin "+odd) || w.onMain("work.txt") {
		t.Fatalf("%+v %v", res, err)
	}
}

// A corrupt forge.provider stops the gate with exit 70 instead of reading as auto.
func TestGateInvalidForgeProviderIsACorruptConfig(t *testing.T) {
	w := newWorld(t, "7")
	w.setConfig(`{"forge":{"provider":"bitbucket"},"test":{"full":["true"]}}`)
	_, err := w.gate(false, GateOpts{})
	var ee *exitcode.Error
	if !errors.As(err, &ee) || ee.Exit != exitcode.ExitInternal || !strings.Contains(err.Error(), "invalid forge.provider") {
		t.Fatalf("%v", err)
	}
}

// issueStub is an issue tracker that is not the forge: it answers Get with the
// labels it was given and records what it was asked.
type issueStub struct {
	labels []string
	gets   []tracker.IssueKey
	keyed  bool             // closes by key in the branch or title (Jira, Linear), not by keyword
	only   tracker.IssueKey // the one issue it holds; empty answers for any key
	writes []string         // labels added and closes, as "label 5" and "close 5"
}

func (s *issueStub) LabelMatcher() tracker.LabelMatcher { return tracker.LabelMatcher{} }

func (s *issueStub) Get(_ context.Context, n tracker.IssueKey, _ bool) (tracker.Issue, error) {
	s.gets = append(s.gets, n)
	if s.only != "" && n != s.only {
		return tracker.Issue{}, fmt.Errorf("issue %s not found", n)
	}
	return tracker.Issue{Key: n, State: "open", Labels: s.labels}, nil
}
func (s *issueStub) AddLabels(_ context.Context, k tracker.IssueKey, _ []string, _ bool) error {
	s.writes = append(s.writes, "label "+k.String())
	return nil
}
func (s *issueStub) Close(_ context.Context, k tracker.IssueKey, _, _ string) error {
	s.writes = append(s.writes, "close "+k.String())
	return nil
}
func (s *issueStub) RemoveLabels(context.Context, tracker.IssueKey, []string) error { return nil }
func (s *issueStub) ClosesIssue(k tracker.IssueKey, c tracker.ClosingSource) bool {
	if s.keyed {
		return tracker.ClosesByKey(k, c)
	}
	return slices.Contains(strings.Split(c.Body, "\n"), "Closes #"+k.String())
}

// The closing check reads the issue source, not the forge: with issues on a
// tracker other than the forge's own, the PR body "Refs #5" passes only
// because that tracker says #5 carries the partial-slice label.
func TestGateClosingCheckReadsTheIssueSource(t *testing.T) {
	for _, c := range []struct {
		name    string
		labels  []string
		verdict string
	}{
		{"partial slice on the tracker", []string{PartialSliceLabel}, landing.GatePass},
		{"no partial slice on the tracker", nil, landing.GateNotClosing},
	} {
		t.Run(c.name, func(t *testing.T) {
			w := newWorld(t, ghURL)
			w.setConfig(`{"issues":{"source":"gitlab"},"test":{"full":["true"]}}`) // a github forge, issues elsewhere
			os.WriteFile(filepath.Join(w.dir, ".rota", "workers.json"),
				[]byte(fmt.Sprintf(`{"slots":[{"name":"w1","branch":"w1","task":"#5","pr":%q}]}`, ghURL)), 0o644)
			w.setPRBody("Refs #5\n")
			w.forge("issueErr", "the forge must not be asked for the issue") // the forge's own Get fails
			stub := &issueStub{labels: c.labels}
			var gotSource string
			e := w.env(false)
			e.Issues = func(_ string, s tracker.Settings) (Issues, error) {
				gotSource = s.Source
				return stub, nil
			}
			res, err := e.Gate(bg, w.dir, GateOpts{Slot: "w1", Base: "main"})
			if err != nil || res.Verdict != c.verdict {
				t.Fatalf("verdict = %q (%v), want %q: %+v", res.Verdict, err, c.verdict, res)
			}
			if gotSource != "gitlab" || len(stub.gets) == 0 || stub.gets[0] != tracker.NumKey(5) {
				t.Errorf("tracker built for %q, asked %v", gotSource, stub.gets)
			}
		})
	}
}

// The forge's issue numbers are not keys of an issue source beside it: the gate
// neither judges, adopts, releases nor closes an issue by them.
func TestGateKeepsForgeNumbersOutOfASeparateIssueSource(t *testing.T) {
	for _, c := range []struct {
		name, source, slot, task, title, body, refs string
		issue                                       tracker.IssueKey
		milestone                                   bool
	}{
		{name: "key tracker", source: "jira", slot: "w1", task: "PROJ-7", title: "PROJ-7 widen", body: "Closes #12\n", refs: "12", issue: "PROJ-7"},
		{name: "another forge's numbers", source: "gitlab", slot: "w1", task: "#5", title: "widen", body: "Closes #5\nCloses #12\n", refs: "5,12", issue: "5"},
		{name: "claim release", source: "jira", slot: "w1", task: "PROJ-7", title: "PROJ-7 widen", body: "Closes #12\n", issue: "PROJ-7"},
		{name: "external PR", source: "jira", slot: "7", title: "widen", body: "Closes #12\n", refs: "12"},
		{name: "milestone close", source: "gitlab", slot: "w1", task: "#5", title: "widen", body: "Closes #5\nCloses #12\n", issue: "5", milestone: true},
	} {
		t.Run(c.name, func(t *testing.T) {
			w := newWorld(t, ghURL)
			w.setConfig(fmt.Sprintf(`{"issues":{"source":%q},"test":{"full":["true"]}}`, c.source))
			slots := `{"slots":[]}`
			if c.task != "" {
				slots = fmt.Sprintf(`{"slots":[{"name":"w1","branch":"w1","task":%q,"pr":%q}]}`, c.task, ghURL)
			}
			if err := os.WriteFile(filepath.Join(w.dir, ".rota", "workers.json"), []byte(slots), 0o644); err != nil {
				t.Fatal(err)
			}
			w.setPRBody(c.body)
			w.forge("title", c.title)
			w.forge("head", "w1")
			w.forge("closingRefs", c.refs)
			stub := &issueStub{keyed: c.source == "jira", only: "PROJ-7"}
			if c.issue != "" {
				stub.only = c.issue
			}
			base, writes := "main", []string(nil)
			if c.milestone {
				base, writes = "milestone/M01", []string{"label 5", "close 5"}
				stub.only = "" // #12 exists there too, as an unrelated issue
				w.forge("base", base)
				gittest.Run(t, w.dir, "push", "-q", "origin", "main:refs/heads/"+base)
				gittest.Run(t, w.dir, "checkout", "-q", "-b", base)
			}
			e := w.env(false)
			e.Issues = func(string, tracker.Settings) (Issues, error) { return stub, nil }
			res, err := e.Gate(bg, w.dir, GateOpts{Slot: c.slot, Base: base})
			if err != nil || res.Verdict != landing.GatePass || res.Issue != string(c.issue) {
				t.Errorf("verdict %q issue %q (%v), want pass on %q: %+v", res.Verdict, res.Issue, err, c.issue, res)
			}
			if slices.Contains(stub.gets, tracker.NumKey(12)) || hasNote(res, "LABEL-KEPT") {
				t.Errorf("forge #12 reached the issue source: read %v, notes %q", stub.gets, res.Notes)
			}
			if !slices.Equal(stub.writes, writes) {
				t.Errorf("writes = %v, want %v", stub.writes, writes)
			}
		})
	}
}

// AC-2/AC-3: the gate works with a key-based tracker (PROJ-123): the closing
// check accepts the key in the PR title or branch, not a `Closes #N` keyword.
func TestGateClosesByKeyOnAKeyBasedTracker(t *testing.T) {
	for _, c := range []struct {
		name, title, head, body string
		labels                  []string
		verdict                 string
	}{
		{name: "key in the title", title: "PROJ-123 widen the seam", head: "w1", verdict: landing.GatePass},
		{name: "keyword alone does not close a key", title: "widen the seam", head: "w1", body: "Closes #123\n", verdict: landing.GateNotClosing},
		{name: "a longer key is another issue", title: "PROJ-1234 widen", head: "w1", verdict: landing.GateNotClosing},
		{name: "partial slice", title: "widen", head: "w1", labels: []string{PartialSliceLabel}, verdict: landing.GatePass},
	} {
		t.Run(c.name, func(t *testing.T) {
			w := newWorld(t, ghURL)
			w.setConfig(`{"issues":{"source":"jira"},"test":{"full":["true"]}}`)
			os.WriteFile(filepath.Join(w.dir, ".rota", "workers.json"),
				[]byte(fmt.Sprintf(`{"slots":[{"name":"w1","branch":"w1","task":"PROJ-123","pr":%q}]}`, ghURL)), 0o644)
			w.setPRBody(c.body)
			w.forge("title", c.title)
			w.forge("head", c.head)
			stub := &issueStub{labels: c.labels, keyed: true}
			e := w.env(false)
			e.Issues = func(string, tracker.Settings) (Issues, error) { return stub, nil }
			res, err := e.Gate(bg, w.dir, GateOpts{Slot: "w1", Base: "main"})
			if err != nil || res.Verdict != c.verdict {
				t.Fatalf("verdict = %q (%v), want %q: %+v", res.Verdict, err, c.verdict, res)
			}
			if res.Issue != "PROJ-123" {
				t.Errorf("issue = %q", res.Issue)
			}
			if c.verdict == landing.GateNotClosing && !strings.Contains(res.Hint, "PROJ-123") {
				t.Errorf("hint names the key: %q", res.Hint)
			}
		})
	}
}
