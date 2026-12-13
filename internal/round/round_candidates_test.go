package round

import (
	"reflect"
	"strings"
	"testing"

	"github.com/l4ci/rota/internal/git"
	"github.com/l4ci/rota/internal/roundcfg"
	"github.com/l4ci/rota/internal/tracker"
	"github.com/l4ci/rota/internal/worker"
)

// RoundCandidates owns the scope fallback: an explicit override, else the
// scope the registry recorded, else round.scope.
func TestRoundCandidatesScopeFallback(t *testing.T) {
	root := newRepo(t, nil)
	milestoneDoc(t, root, "M01", "active")
	be := &fakeRemote{msRoot: root}
	be.add("10", "in M01", "M01", false, "")
	be.add("12", "untagged a", "", false, "")
	be.add("13", "untagged b", "", false, "")
	e := (Env{Git: git.Exec, Base: "main", Lease: fakeLease("h", 100)}).WithWorkerEnv(worker.Env{Getenv: noEnv, Config: diskConfig})
	get := func(set roundcfg.Settings, override string) []string {
		t.Helper()
		cs, err := e.RoundCandidates(bg, root, be, set, override)
		if err != nil {
			t.Fatal(err)
		}
		return ids(cs)
	}

	// Nothing recorded: round.scope decides.
	if got := get(roundcfg.Settings{Scope: roundcfg.ScopeMilestone}, ""); !reflect.DeepEqual(got, []string{"10"}) {
		t.Errorf("config fallback: %v", got)
	}
	if got := get(roundcfg.Settings{Scope: roundcfg.ScopeOpen}, ""); !reflect.DeepEqual(got, []string{"10", "12", "13"}) {
		t.Errorf("config fallback, open: %v", got)
	}

	if scope, slate := ScopeOf(root, roundcfg.Settings{Scope: roundcfg.ScopeMilestone}, ""); scope != roundcfg.ScopeMilestone || slate != nil {
		t.Errorf("ScopeOf config default: %q %v", scope, slate)
	}

	// A recorded slate beats the config scope.
	if _, err := e.Start(bg, root, startOpts(roundcfg.ScopeSlate, "12")); err != nil {
		t.Fatal(err)
	}
	set := roundcfg.Settings{Scope: roundcfg.ScopeMilestone}
	if got := get(set, ""); !reflect.DeepEqual(got, []string{"12"}) {
		t.Errorf("recorded scope: %v", got)
	}
	if scope, slate := ScopeOf(root, set, ""); scope != roundcfg.ScopeSlate || !reflect.DeepEqual(slate, []string{"12"}) {
		t.Errorf("ScopeOf recorded: %q %v", scope, slate)
	}

	// An explicit override beats both.
	if got := get(set, roundcfg.ScopeMilestone); !reflect.DeepEqual(got, []string{"10"}) {
		t.Errorf("override: %v", got)
	}
	if scope, _ := ScopeOf(root, set, roundcfg.ScopeOpen); scope != roundcfg.ScopeOpen {
		t.Errorf("ScopeOf override: %q", scope)
	}
}

// A candidate says where its scope came from, so the orchestrator knows which
// ones to scout.
func TestCandidateScopeSource(t *testing.T) {
	root := newRepo(t, nil)
	be := &fakeRemote{msRoot: root}
	be.add("1", "declared", "", false, "## Touches\n- a\n")
	be.add("2", "bare", "", false, "prose")
	be.add("3", "scouted", "", false, "prose")
	if _, err := RecordInferred(be, "3", []string{"x"}); err != nil {
		t.Fatal(err)
	}
	e := (Env{Git: git.Exec, Base: "main", Lease: fakeLease("h", 100)}).WithWorkerEnv(worker.Env{Getenv: noEnv, Config: diskConfig})
	cs, err := e.RoundCandidates(bg, root, be, roundcfg.Settings{Scope: roundcfg.ScopeOpen}, "")
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, c := range cs {
		got[c.ID] = c.ScopeSource
	}
	want := map[string]string{"1": SourceTouches, "2": SourceNone, "3": SourceInferred}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("sources = %v want %v", got, want)
	}
}

// #1525 AC-1: an item filed by --file-deferred from a PR that is still open
// waits on that PR; once it is no longer open the item is ready again.
func TestCandidateDeferredFromOpenPRWaits(t *testing.T) {
	root := newRepo(t, nil)
	be := &fakeRemote{msRoot: root}
	deferred := "## Problem\n\nx\n\nDeferred minor finding from the review-quality PASS verdict on #77.\n\n## Acceptance\n\n- [ ] AC-1: fixed\n"
	be.add("20", "deferred from #77", "", false, deferred)
	be.items["20"].Fields.Related = "#77"
	be.add("21", "plain, relates to #77", "", false, "## Acceptance\n\n- [ ] AC-1: fixed\n")
	be.items["21"].Fields.Related = "#77"
	e := (Env{Git: git.Exec, Base: "main", Forge: be.asForge(), Lease: fakeLease("h", 100)}).WithWorkerEnv(worker.Env{Getenv: noEnv, Config: diskConfig})
	get := func() map[string]Candidate {
		t.Helper()
		cs, err := e.RoundCandidates(bg, root, be, roundcfg.Settings{Scope: roundcfg.ScopeOpen}, "")
		if err != nil {
			t.Fatal(err)
		}
		out := map[string]Candidate{}
		for _, c := range cs {
			out[c.ID] = c
		}
		return out
	}
	be.prs = []tracker.PR{{Number: 77, Branch: "ben/9-other"}}
	got := get()
	if c := got["20"]; c.DependsOnPR != 77 || c.Ready() {
		t.Errorf("deferred item with PR #77 open: DependsOnPR=%d ready=%v", c.DependsOnPR, c.Ready())
	}
	if c := got["21"]; c.DependsOnPR != 0 || !c.Ready() {
		t.Errorf("an item that merely relates to #77 stays ready: %+v", c)
	}
	be.prs = nil
	if c := get()["20"]; c.DependsOnPR != 0 || !c.Ready() {
		t.Errorf("PR #77 merged: item is ready again: DependsOnPR=%d ready=%v", c.DependsOnPR, c.Ready())
	}
}

// #4256 AC-1/AC-2: a `## Depends on` entry naming an open PR keeps the
// candidate not ready with that number as the reason (the tracker answers for a
// PR number like an issue); once the PR is merged the candidate is ready again
// with no edit. No open-PR matching is involved, so an issue and an MR that
// share a number on GitLab are not confused.
func TestCandidateDependsOnOpenPR(t *testing.T) {
	root := newRepo(t, nil)
	be := &fakeRemote{msRoot: root}
	body := "## Problem\n\nx\n\n## Acceptance\n\n- [ ] AC-1: fixed\n\n## Depends on\n\n- #77\n"
	be.add("20", "held on a PR", "", false, body)
	be.add("77", "the PR, as the tracker lists it", "", false, "")
	e := (Env{Git: git.Exec, Base: "main", Forge: be.asForge(), Lease: fakeLease("h", 100)}).WithWorkerEnv(worker.Env{Getenv: noEnv, Config: diskConfig})
	get := func() Candidate {
		t.Helper()
		cs, err := e.RoundCandidates(bg, root, be, roundcfg.Settings{Scope: roundcfg.ScopeOpen}, "")
		if err != nil {
			t.Fatal(err)
		}
		for _, c := range cs {
			if c.ID == "20" {
				return c
			}
		}
		t.Fatal("candidate 20 missing")
		return Candidate{}
	}
	be.prs = []tracker.PR{{Number: 77, Branch: "ben/9-other"}}
	c := get()
	if c.Ready() || !strings.Contains(strings.Join(c.NotReady(), ";"), "77") {
		t.Errorf("Depends on open PR #77: ready=%v why=%q", c.Ready(), c.NotReady())
	}
	be.prs = nil
	be.items["77"].Closed = true // merged: the tracker reports it closed
	if c := get(); !c.Ready() {
		t.Errorf("PR #77 merged: still not ready: %q", c.NotReady())
	}
}

// #1545 AC-1: a source PR closed without merging leaves the open set, which
// releases the deferred item on purpose: no code will arrive to wait for.
func TestCandidateDeferredReleasedWhenSourcePRClosedUnmerged(t *testing.T) {
	root := newRepo(t, nil)
	be := &fakeRemote{msRoot: root}
	deferred := "## Problem\n\nx\n\nDeferred minor finding from the review-spec FAIL verdict on #77.\n\n## Acceptance\n\n- [ ] AC-1: fixed\n"
	be.add("20", "deferred from #77", "", false, deferred)
	be.items["20"].Fields.Related = "#77"
	e := (Env{Git: git.Exec, Base: "main", Forge: be.asForge(), Lease: fakeLease("h", 100)}).WithWorkerEnv(worker.Env{Getenv: noEnv, Config: diskConfig})
	be.prs = []tracker.PR{{Number: 88, Branch: "ben/9-other"}} // #77 was closed, not merged
	cs, err := e.RoundCandidates(bg, root, be, roundcfg.Settings{Scope: roundcfg.ScopeOpen}, "")
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range cs {
		if c.ID == "20" && (c.DependsOnPR != 0 || !c.Ready()) {
			t.Errorf("closed-unmerged source PR: DependsOnPR=%d ready=%v, want released", c.DependsOnPR, c.Ready())
		}
	}
}

// TestCandidateDeferredRelatedForms: --file-deferred stores --pr verbatim, so
// Related is usually a bare number, sometimes #N or a PR URL.
func TestCandidateDeferredRelatedForms(t *testing.T) {
	body := "## Problem\n\nx\n\nDeferred minor finding from the review-spec PASS verdict on 1541.\n\n## Acceptance\n\n- [ ] AC-1: fixed\n"
	for _, tc := range []struct {
		name, related string
		want          int
	}{
		{"bare", "1541", 1541},
		{"hash", "#1541", 1541},
		{"github url", "https://github.com/l4ci/rota/pull/1541", 1541},
		{"gitlab url", "https://gitlab.com/g/p/-/merge_requests/1541", 1541},
		{"list, first open wins", "1500, 1541", 1541},
		{"closed ref only", "1500", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := newRepo(t, nil)
			be := &fakeRemote{msRoot: root}
			be.add("20", "deferred", "", false, body)
			be.items["20"].Fields.Related = tc.related
			be.prs = []tracker.PR{{Number: 1541, Branch: "ben/9-other"}}
			e := (Env{Git: git.Exec, Base: "main", Forge: be.asForge(), Lease: fakeLease("h", 100)}).WithWorkerEnv(worker.Env{Getenv: noEnv, Config: diskConfig})
			cs, err := e.RoundCandidates(bg, root, be, roundcfg.Settings{Scope: roundcfg.ScopeOpen}, "")
			if err != nil {
				t.Fatal(err)
			}
			for _, c := range cs {
				if c.ID == "20" && c.DependsOnPR != tc.want {
					t.Errorf("Related %q: DependsOnPR=%d, want %d", tc.related, c.DependsOnPR, tc.want)
				}
			}
		})
	}
}

// Cross-machine claims exclude work from every scope, including comment-only
// claims whose derived label could not be written.
func TestMainCandidatesSkipSupportClaimedAnyScope(t *testing.T) {
	for _, scope := range []string{roundcfg.ScopeOpen, roundcfg.ScopeMilestone, roundcfg.ScopeNext, roundcfg.ScopeSlate} {
		for _, signal := range []string{"label", "comment"} {
			t.Run(scope+"/"+signal, func(t *testing.T) {
				root := newRepo(t, nil)
				milestoneDoc(t, root, "M01", "active")
				be := &fakeRemote{msRoot: root}
				be.add("12", "support holds this", "M01", false, "")
				be.add("13", "free", "M01", false, "")
				if signal == "label" {
					be.items["12"].Labels = []string{"claimed:ben@mac"}
				} else {
					be.claims = map[string]string{"12": "mac-ben@1"}
				}
				e := (Env{Git: git.Exec, Forge: be.asForge(), Label: "in-progress"}).WithWorkerEnv(worker.Env{Getenv: noEnv, Config: diskConfig})
				cs, err := e.Candidates(bg, root, be, CandidateOpts{Scope: scope, Slate: []string{"12", "13"}, Support: "mac", Role: roundcfg.RoleMain})
				if err != nil {
					t.Fatal(err)
				}
				if !reflect.DeepEqual(ids(cs), []string{"13"}) {
					t.Fatalf("candidates %v want [13]", ids(cs))
				}
			})
		}
	}
}
