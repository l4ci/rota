package round

import (
	"context"
	"errors"
	"fmt"
	"github.com/l4ci/rota/internal/config"
	"github.com/l4ci/rota/internal/exitcode"
	"github.com/l4ci/rota/internal/git"
	"github.com/l4ci/rota/internal/gittest"
	"github.com/l4ci/rota/internal/itembody"
	"github.com/l4ci/rota/internal/ledger"
	"github.com/l4ci/rota/internal/overlap"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/l4ci/rota/internal/backlog"
	"github.com/l4ci/rota/internal/cfgdir"
	"github.com/l4ci/rota/internal/roundcfg"
	"github.com/l4ci/rota/internal/roundlease"
	"github.com/l4ci/rota/internal/worker"
)

func milestoneDoc(t *testing.T, root, id, status string, depends ...string) {
	t.Helper()
	dir := filepath.Join(root, ".rota", "milestones")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	dep := "[]"
	if len(depends) > 0 {
		dep = "[" + strings.Join(depends, ", ") + "]"
	}
	doc := fmt.Sprintf("---\nid: %s\ntitle: \"%s\"\nstatus: %s\ndepends: %s\n---\n\n# %s\n", id, id, status, dep, id)
	if err := os.WriteFile(filepath.Join(dir, id+".md"), []byte(doc), 0o644); err != nil {
		t.Fatal(err)
	}
}

func ids(cs []Candidate) []string {
	out := []string{}
	for _, c := range cs {
		out = append(out, c.ID)
	}
	return out
}

func TestDependencies(t *testing.T) {
	body := "## Goal\nx\n\n## Depends on\n\n- #57 (C1)\n- #58\n- owner/repo#9\n- https://example.com/x/1\n- B07\n\n## Acceptance\n- #99 is not a dependency\n"
	refs, bad := dependencies(body, "")
	if !reflect.DeepEqual(refs, []string{"57", "58", "B07"}) {
		t.Errorf("refs %v", refs)
	}
	if !reflect.DeepEqual(bad, []string{"owner/repo#9", "https://example.com/x/1"}) {
		t.Errorf("unverifiable %v", bad)
	}
	if r, b := dependencies("no section here #5", ""); r != nil || b != nil {
		t.Errorf("no section means no dependencies: %v %v", r, b)
	}
}

var tracked = []string{"internal/cli/tree.go", "internal/cli/round.go", "internal/worker/pool.go", "docs/contributing/contract/README.md", "README.md"}

func TestFootprint(t *testing.T) {
	text := "Touches `internal/cli/round.go` and internal/worker/. Also docs/ (too coarse), README.md and made/up/path.go."
	got := footprint(text, "", tracked, nil)
	want := []string{"README.md", "internal/cli/round.go", "internal/worker/"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("inferred %v want %v", got, want)
	}
	// An explicit ## Files section wins over inference, and shared paths drop out.
	explicit := "mentions internal/cli/tree.go in prose\n\n## Files\n- `internal/worker/pool.go`\n- docs/contributing/contract/README.md\n- internal/new/*.go\n"
	got = footprint(explicit, "", tracked, []string{"docs/contributing/contract/README.md"})
	if !reflect.DeepEqual(got, []string{"internal/new/*.go", "internal/worker/pool.go"}) {
		t.Errorf("explicit %v", got)
	}
}

// TestFootprintStripsDotSlash: a `./` entry in ## Files must come out in the
// same shape as an inferred one, or it misses a real clash in overlap.Paths.
func TestFootprintStripsDotSlash(t *testing.T) {
	got := footprint("## Files\n- `./internal/cli/round.go`\n- ././internal/worker/\n- ./\n", "", tracked, nil)
	want := []string{"internal/cli/round.go", "internal/worker/"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %v want %v", got, want)
	}
	if hit := overlap.Paths(got, []string{"internal/cli/round.go"}); len(hit) != 1 {
		t.Errorf("./ entry must clash with the open PR file: %v", hit)
	}
}

func TestAssessChecks(t *testing.T) {
	be := &fakeRemote{ready: map[string][]string{"3": {"no acceptance criteria in the issue body", "no design or plan note"}}}
	be.add("1", "done dep", "", true, "")
	be.add("2", "open dep", "", false, "")
	be.add("3", "no criteria", "", false, "")
	be.add("4", "ok", "", false, "## Depends on\n- #1\n")
	be.add("5", "open dependency", "", false, "## Depends on\n- #2\n")
	be.add("6", "foreign dependency", "", false, "## Depends on\n- o/r#3\n- #404\n")
	be.add("7", "edits the pool", "", false, "changes internal/worker/pool.go")
	be.add("8", "also edits the pool", "", false, "changes internal/worker/pool.go")

	if r, err := AssessScoped(be, "4", tracked, nil, nil, false, "", false); err != nil || !r.Ready() {
		t.Fatalf("4 must be ready: %v %+v", err, r)
	}
	r, _ := AssessScoped(be, "3", tracked, nil, nil, false, "", false)
	if r.Ready() || r.Checks[0].Name != CheckCriteria || r.Checks[0].OK || len(r.Checks[0].Detail) != 2 {
		t.Errorf("3 lacks criteria: %+v", r)
	}
	r, _ = AssessScoped(be, "5", tracked, nil, nil, false, "", false)
	if r.Ready() || !strings.Contains(strings.Join(r.Checks[1].Detail, ";"), "2 is not done") {
		t.Errorf("5 has an open dependency: %+v", r)
	}
	r, _ = AssessScoped(be, "6", tracked, nil, nil, false, "", false)
	d := strings.Join(r.Checks[1].Detail, ";")
	if r.Ready() || !strings.Contains(d, "cannot verify o/r#3") || !strings.Contains(d, "cannot verify 404") || !strings.Contains(d, "edit the issue") {
		t.Errorf("6 must fail closed and say how to fix it: %q", d)
	}

	flight := []InFlight{{Slot: "ben", Issue: "7", Paths: []string{"internal/worker/pool.go"}}}
	r, _ = AssessScoped(be, "8", tracked, nil, flight, false, "", false)
	if r.Ready() || len(r.Overlaps) != 1 || r.Overlaps[0].With != "7" || r.Overlaps[0].Slot != "ben" {
		t.Errorf("8 overlaps 7: %+v", r)
	}
	dirFlight := []InFlight{{Slot: "dana", Issue: "9", Paths: []string{"internal/worker/"}}}
	r, _ = AssessScoped(be, "8", tracked, nil, dirFlight, false, "", false)
	if !r.Ready() || len(r.Overlaps) != 1 || !reflect.DeepEqual(r.Overlaps[0].Dirs, []string{"internal/worker/"}) ||
		!strings.Contains(strings.Join(r.Checks[2].Detail, ";"), "from directory internal/worker/") {
		t.Errorf("directory-only clash must warn, naming the directory, not refuse: %+v", r)
	}
	dirFlight2 := []InFlight{{Slot: "dana", Issue: "9", Paths: []string{"internal/worker/", "internal/worker/pool.go"}}}
	if r, _ = AssessScoped(be, "8", tracked, nil, dirFlight2, false, "", false); r.Ready() {
		t.Errorf("an exact file clash still refuses beside a directory pointer: %+v", r)
	}
	// A refusal names only the exact files and carries no directory hint.
	be.add("10", "dir and file", "", false, "## Files\n- internal/worker/\n- internal/worker/pool.go\n- internal/worker/other.go\n")
	dirFlight3 := []InFlight{{Slot: "dana", Issue: "9", Paths: []string{"internal/worker/", "internal/worker/pool.go", "internal/worker/x.go"}}}
	r, _ = AssessScoped(be, "10", tracked, nil, dirFlight3, false, "", false)
	d2 := strings.Join(r.Checks[2].Detail, ";")
	if r.Ready() || !strings.Contains(d2, "internal/worker/pool.go") || strings.Contains(d2, "x.go") || strings.Contains(d2, "other.go") || strings.Contains(d2, "from directory") {
		t.Errorf("refusal must name only exact files, no directory hint: %q", d2)
	}
	// Identical directories warn, naming the directory.
	be.add("11", "same dir", "", false, "## Files\n- internal/worker/\n")
	dirFlight4 := []InFlight{{Slot: "dana", Issue: "9", Paths: []string{"internal/worker/"}}}
	r, _ = AssessScoped(be, "11", tracked, nil, dirFlight4, false, "", false)
	if !r.Ready() || !strings.Contains(strings.Join(r.Checks[2].Detail, ";"), "from directory internal/worker/") {
		t.Errorf("identical directories must warn naming the directory: %+v", r)
	}
	if r, _ = AssessScoped(be, "8", tracked, nil, flight, false, "", false); len(r.Overlaps[0].Dirs) != 0 {
		t.Errorf("a file clash is not a directory clash: %+v", r.Overlaps)
	}
	r, _ = AssessScoped(be, "8", tracked, nil, flight, true, "", false)
	if !r.Ready() || len(r.Overlaps) != 1 {
		t.Errorf("accepted overlap stays listed but does not fail: %+v", r)
	}
	r, _ = AssessScoped(be, "8", tracked, []string{"internal/worker/*.go"}, flight, false, "", false)
	if !r.Ready() {
		t.Errorf("shared paths are ignored: %+v", r)
	}
	if _, err := AssessScoped(be, "99", tracked, nil, nil, false, "", false); !errors.Is(err, backlog.ErrNotFound) {
		t.Errorf("unknown item: %v", err)
	}
}

func TestCandidatesPerScope(t *testing.T) {
	root := newRepo(t, nil)
	milestoneDoc(t, root, "M01", "active")
	milestoneDoc(t, root, "M02", "planned", "M01")
	milestoneDoc(t, root, "M03", "planned", "M09")
	be := &fakeRemote{msRoot: root}
	be.add("10", "in M01", "M01", false, "")
	be.add("11", "in M01, held", "M01", false, "")
	be.add("12", "in M02", "M02", false, "")
	be.add("13", "in M03", "M03", false, "")
	be.add("14", "untagged", "", false, "")
	be.add("15", "closed in M01", "M01", true, "")
	writeRegistry(t, root, slot(root, "ben", "ben/11-held", nil))
	e := (Env{Git: git.Exec, Base: "main"}).WithWorkerEnv(worker.Env{Config: worker.NoConfig})
	get := func(o CandidateOpts) []string {
		t.Helper()
		cs, err := e.Candidates(bg, root, be, o)
		if err != nil {
			t.Fatal(err)
		}
		return ids(cs)
	}

	if got := get(CandidateOpts{Scope: roundcfg.ScopeSlate, Slate: []string{"#14", "12", "11", "15"}}); !reflect.DeepEqual(got, []string{"12", "14"}) {
		t.Errorf("slate is the slate minus held and closed: %v", got)
	}
	if got := get(CandidateOpts{Scope: roundcfg.ScopeMilestone}); !reflect.DeepEqual(got, []string{"10"}) {
		t.Errorf("milestone is the active milestone's open, unheld items: %v", got)
	}
	if got := get(CandidateOpts{Scope: roundcfg.ScopeNext}); !reflect.DeepEqual(got, []string{"10"}) {
		t.Errorf("next stays in the active milestone while it has work: %v", got)
	}
	be.items["10"].Closed = true
	if got := get(CandidateOpts{Scope: roundcfg.ScopeMilestone}); len(got) != 0 {
		t.Errorf("milestone with nothing left is empty: %v", got)
	}
	// M02 depends on M01, which is active, not shipped, so it is not ready;
	// M03 depends on an unknown milestone. Ship M01 and M02 becomes next.
	if got := get(CandidateOpts{Scope: roundcfg.ScopeNext}); len(got) != 0 {
		t.Errorf("next must not roll into a milestone whose dependencies are unshipped: %v", got)
	}
	milestoneDoc(t, root, "M01", "shipped")
	if got := get(CandidateOpts{Scope: roundcfg.ScopeNext}); !reflect.DeepEqual(got, []string{"12"}) {
		t.Errorf("next rolls into the first ready planned milestone: %v", got)
	}
	if got := get(CandidateOpts{Scope: roundcfg.ScopeMilestone}); len(got) != 0 {
		t.Errorf("milestone never rolls over: %v", got)
	}
	if got := get(CandidateOpts{Scope: roundcfg.ScopeOpen}); !reflect.DeepEqual(got, []string{"12", "13", "14"}) {
		t.Errorf("open is every open item no slot holds: %v", got)
	}
	if _, err := e.Candidates(bg, root, be, CandidateOpts{Scope: "all"}); err == nil {
		t.Error("an unknown scope must fail")
	}
}

func TestCandidatesReadOverlapAgainstSlotChanges(t *testing.T) {
	root := newRepo(t, map[string]string{"ben": "ben/7-pool"})
	wt := filepath.Join(root, ".worktrees", "ben")
	write := func(name, content string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(filepath.Join(wt, name)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(wt, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	// Each unusual name occurs in both the committed diff and dirty status.
	for _, name := range []string{"space name.txt", "café.txt", "quote\"name.txt"} {
		write(name, "committed")
	}
	gittest.Run(t, wt, "add", ".")
	gittest.Run(t, wt, "commit", "-qm", "unusual names")
	for _, name := range []string{"space name.txt", "café.txt", "quote\"name.txt", "seed.txt", "n/x"} {
		write(name, "dirty")
	}
	be := &fakeRemote{msRoot: root}
	be.add("7", "ben's issue", "", false, "")
	be.add("8", "wants the new file", "", false, "## Files\n- n/x\n")
	be.add("9", "wants the tracked file", "", false, "edits seed.txt")
	writeRegistry(t, root, slot(root, "ben", "ben/7-pool", nil))
	e := (Env{Git: git.Exec, Base: "main"}).WithWorkerEnv(worker.Env{Config: worker.NoConfig}).ReadOnly()
	tracked := e.trackedFiles(bg, root)
	flight := e.InFlightItems(bg, root, be, tracked, nil)
	if len(flight) != 1 {
		t.Fatalf("slot footprint: %+v", flight)
	}
	paths := flight[0].Paths
	for _, name := range []string{"space name.txt", "café.txt", "quote\"name.txt"} {
		raw, quoted := 0, 0
		for _, p := range paths {
			if p == name {
				raw++
			}
			if strings.HasPrefix(p, "\"") {
				quoted++
			}
		}
		t.Logf("%s: raw=%d quoted entries=%d footprint=%q", name, raw, quoted, paths)
		if raw != 1 || quoted != 0 {
			t.Errorf("want one raw %q and no quoted duplicates", name)
		}
	}
	if !slices.Contains(paths, "n/x") {
		t.Errorf("untracked file missing from footprint: %q", paths)
	}
	filtered := e.InFlightItems(bg, root, be, tracked, []string{"space name.txt", "café.txt", "quote\"name.txt"})
	if !reflect.DeepEqual(filtered[0].Paths, []string{"n/x", "seed.txt"}) {
		t.Errorf("shared paths not filtered: %q", filtered[0].Paths)
	}
	cs, err := e.Candidates(bg, root, be, CandidateOpts{Scope: roundcfg.ScopeOpen})
	if err != nil {
		t.Fatal(err)
	}
	if len(cs) != 2 || cs[0].ID != "8" || cs[0].Ready() || len(cs[0].Overlaps) != 1 || !slices.Contains(cs[0].Overlaps[0].Paths, "n/x") {
		t.Fatalf("8 must collide with ben's untracked file: %+v", cs)
	}
	if cs[1].ID != "9" || cs[1].Ready() || len(cs[1].Overlaps) != 1 || !slices.Contains(cs[1].Overlaps[0].Paths, "seed.txt") {
		t.Fatalf("9 must collide with ben's tracked changes: %+v", cs[1])
	}
}

func fakeLease(host string, alive ...int) roundlease.Env {
	live := map[int]bool{}
	for _, p := range alive {
		live[p] = true
	}
	return roundlease.Env{
		Host:      host,
		Alive:     func(p int) bool { return live[p] },
		StartTime: func(p int) (uint64, bool) { return uint64(p) * 10, live[p] },
		Now:       func() time.Time { return time.Date(2026, 10, 3, 0, 0, 0, 0, time.UTC) },
	}
}

func startOpts(scope string, items ...string) StartOpts {
	set, _ := roundcfg.FromConfig(config.Load(cfgdir.OSEnv(), os.TempDir())) // defaults: no config there
	// Dispatch tmux: these tests drive tab mode through a fake host.
	return StartOpts{Scope: scope, Items: items, Settings: set, DefaultNum: 2, Dispatch: "tmux"}
}

func TestStartProvisionsRosterAndTakesLease(t *testing.T) {
	root := newRepo(t, nil)
	e := (Env{Git: git.Exec, Base: "main", Lease: fakeLease("h", 100, 200)}).WithWorkerEnv(worker.Env{Getenv: noEnv, Config: diskConfig})
	st, err := e.holder(100).Start(bg, root, startOpts(roundcfg.ScopeMilestone))
	if err != nil {
		t.Fatal(err)
	}
	if st.Round != 1 || st.Outcome != roundlease.Taken || !st.Changed {
		t.Fatalf("%+v", st)
	}
	var names []string
	for _, s := range st.Slots {
		sl := worker.AsSlot(s)
		names = append(names, sl.Name())
		wt := filepath.Join(root, ".worktrees", sl.Name())
		if sl.Worktree() != wt || sl.Branch() != "park/"+sl.Name() {
			t.Errorf("slot %v must be .worktrees/<agent> on park/<agent>", s)
		}
		if _, err := os.Stat(wt); err != nil {
			t.Errorf("worktree missing: %v", err)
		}
	}
	if !reflect.DeepEqual(names, []string{"ben", "dana"}) {
		t.Fatalf("first two roster names: %v", names)
	}

	// The same holder again renews: same round, nothing re-provisioned.
	again, err := e.holder(100).Start(bg, root, startOpts(roundcfg.ScopeMilestone))
	if err != nil || again.Round != 1 || again.Outcome != roundlease.Renewed || again.Changed {
		t.Fatalf("restart must be idempotent: %v %+v", err, again)
	}
	// A second orchestrator, even from another worktree of the repo, is refused.
	wt := filepath.Join(root, ".worktrees", "ben")
	_, err = e.holder(200).Start(bg, wt, startOpts(roundcfg.ScopeMilestone))
	var we *exitcode.Error
	if !errors.As(err, &we) || we.Exit != exitcode.ExitRefused {
		t.Fatalf("second holder must be refused: %v", err)
	}
	if held, ok := we.Data.(*roundlease.HeldError); !ok || held.Lease.PID != 100 {
		t.Fatalf("refusal must name the holder: %+v", we.Data)
	}
	// Growing the pool keeps the round.
	o := startOpts(roundcfg.ScopeMilestone)
	o.Slots = 3
	grown, err := e.holder(100).Start(bg, root, o)
	if err != nil || len(grown.Slots) != 3 || grown.Round != 1 {
		t.Fatalf("grow: %v %+v", err, grown)
	}
}

func TestStartReclaimsStaleLeaseAndBumpsRound(t *testing.T) {
	root := newRepo(t, nil)
	first := (Env{Git: git.Exec, Base: "main", Lease: fakeLease("h", 100)}).WithWorkerEnv(worker.Env{Getenv: noEnv, Config: diskConfig})
	if _, err := first.holder(100).Start(bg, root, startOpts(roundcfg.ScopeMilestone)); err != nil {
		t.Fatal(err)
	}
	if err := worker.Update(root, func(d *worker.Doc) { d.SetLayout("split"); d.SetCLIPane("pc") }); err != nil {
		t.Fatal(err)
	}
	second := (Env{Git: git.Exec, Base: "main", Lease: fakeLease("h", 300)}).WithWorkerEnv(worker.Env{Getenv: noEnv, Config: diskConfig}) // pid 100 is gone
	_, st, _ := second.ReadLease(bg, root)
	if st != roundlease.Stale {
		t.Fatalf("holder gone must read stale: %v", st)
	}
	rep, err := second.Status(bg, root)
	if err != nil {
		t.Fatal(err)
	}
	var found bool
	for _, f := range rep.Findings {
		if f.Kind == LeaseStale && f.Repair == "" && strings.Contains(f.Detail, "pid 100") {
			found = true
		}
	}
	if !found {
		t.Fatalf("status must report lease-stale without a repair: %+v", rep.Findings)
	}
	if out, _ := second.Reconcile(bg, root, true); len(out.Repaired) != 0 {
		t.Errorf("reconcile --apply must not clear the lease: %+v", out.Repaired)
	}

	got, err := second.holder(300).Start(bg, root, startOpts(roundcfg.ScopeMilestone))
	if err != nil || got.Outcome != roundlease.Reclaimed || got.Round != 2 || got.Reclaimed.PID != 100 || len(got.Warnings) == 0 {
		t.Fatalf("reclaim: %v %+v", err, got)
	}
	if l := worker.LoadRegistryTolerant(root).Layout(); l != "" {
		t.Errorf("a new round starts in tabs, layout = %q (#205)", l)
	}
	if p := worker.LoadRegistryTolerant(root).CLIPane(); p != "pc" {
		t.Errorf("round start must keep the pane rota orchestrate recorded, cliPane = %q (#223)", p)
	}
}

func TestClearStaleLeaseLeavesLiveOnes(t *testing.T) {
	root := newRepo(t, nil)
	e := (Env{Git: git.Exec, Base: "main", Lease: fakeLease("h", 100)}).WithWorkerEnv(worker.Env{Getenv: noEnv, Config: diskConfig})
	if _, err := e.holder(100).Start(bg, root, startOpts(roundcfg.ScopeMilestone)); err != nil {
		t.Fatal(err)
	}
	if _, cleared, _ := e.ClearStaleLease(bg, root); cleared {
		t.Fatal("a live lease must stay")
	}
	dead := (Env{Git: git.Exec, Base: "main", Lease: fakeLease("h")}).WithWorkerEnv(worker.Env{Getenv: noEnv, Config: diskConfig})
	l, cleared, err := dead.ClearStaleLease(bg, root)
	if err != nil || !cleared || l.PID != 100 {
		t.Fatalf("a stale lease is cleared: %v %v %+v", err, cleared, l)
	}
}

func TestStartRecordsSlateAndValidatesFlags(t *testing.T) {
	root := newRepo(t, nil)
	e := (Env{Git: git.Exec, Base: "main", Lease: fakeLease("h", 100)}).WithWorkerEnv(worker.Env{Getenv: noEnv, Config: diskConfig})
	for name, o := range map[string]StartOpts{
		"slate without items":    startOpts(roundcfg.ScopeSlate),
		"items without slate":    startOpts(roundcfg.ScopeMilestone, "12"),
		"more slots than roster": func() StartOpts { o := startOpts(roundcfg.ScopeMilestone); o.Slots = 9; return o }(),
	} {
		_, err := e.holder(100).Start(bg, root, o)
		var we *exitcode.Error
		if !errors.As(err, &we) || we.Exit != exitcode.ExitUsage {
			t.Errorf("%s: want a usage error, got %v", name, err)
		}
	}
	if _, st, _ := e.ReadLease(bg, root); st != roundlease.None {
		t.Errorf("a refused start must not take the lease: %v", st)
	}
	st, err := e.holder(100).Start(bg, root, startOpts(roundcfg.ScopeSlate, "#12", "13", "12"))
	if err != nil || !reflect.DeepEqual(st.Slate, []string{"12", "13"}) {
		t.Fatalf("%v %+v", err, st)
	}
	scope, slate := SlateOf(root)
	if scope != "slate" || !reflect.DeepEqual(slate, []string{"12", "13"}) {
		t.Errorf("recorded %q %v", scope, slate)
	}
	if _, err := e.holder(100).Start(bg, root, startOpts(roundcfg.ScopeMilestone)); err != nil {
		t.Fatal(err)
	}
	if scope, slate := SlateOf(root); scope != "milestone" || slate != nil {
		t.Errorf("a milestone round drops the slate: %q %v", scope, slate)
	}
}

func TestStartRenewKeepsRecordedScope(t *testing.T) {
	root := newRepo(t, nil)
	e := (Env{Git: git.Exec, Base: "main", Lease: fakeLease("h", 100)}).WithWorkerEnv(worker.Env{Getenv: noEnv, Config: diskConfig})
	// --items without --scope is a slate.
	st, err := e.holder(100).Start(bg, root, startOpts("", "12", "13"))
	if err != nil || st.Scope != roundcfg.ScopeSlate || !reflect.DeepEqual(st.Slate, []string{"12", "13"}) {
		t.Fatalf("items alone make a slate: %v %+v", err, st)
	}
	// A new round without --scope or --items takes the round.scope default.
	fresh := newRepo(t, nil)
	opts := startOpts("")
	opts.Settings.Scope = roundcfg.ScopeOpen
	if st, err := e.holder(100).Start(bg, fresh, opts); err != nil || st.Scope != roundcfg.ScopeOpen {
		t.Fatalf("config default: %v %+v", err, st)
	}
	// A renewal with nothing recorded takes the round.scope default.
	renew := newRepo(t, nil)
	if _, err := e.holder(100).Start(bg, renew, startOpts(roundcfg.ScopeMilestone)); err != nil {
		t.Fatal(err)
	}
	if err := worker.Update(renew, func(doc *worker.Doc) { doc.SetScope("") }); err != nil {
		t.Fatal(err)
	}
	opts = startOpts("")
	opts.Settings.Scope = roundcfg.ScopeOpen
	if st, err := e.holder(100).Start(bg, renew, opts); err != nil || st.Scope != roundcfg.ScopeOpen {
		t.Fatalf("renew plus default: %v %+v", err, st)
	}
	// A renewal without --scope keeps scope and slate.
	st, err = e.holder(100).Start(bg, root, startOpts(""))
	if err != nil || st.Scope != roundcfg.ScopeSlate || !reflect.DeepEqual(st.Slate, []string{"12", "13"}) {
		t.Fatalf("renew must keep the slate: %v %+v", err, st)
	}
	if scope, slate := SlateOf(root); scope != "slate" || !reflect.DeepEqual(slate, []string{"12", "13"}) {
		t.Errorf("recorded %q %v", scope, slate)
	}
	// --scope slate --items replaces the slate while holding the lease.
	if st, err = e.holder(100).Start(bg, root, startOpts(roundcfg.ScopeSlate, "14")); err != nil || !reflect.DeepEqual(st.Slate, []string{"14"}) {
		t.Fatalf("new slate: %v %+v", err, st)
	}
	// An explicit --scope changes it.
	if st, err = e.holder(100).Start(bg, root, startOpts(roundcfg.ScopeOpen)); err != nil || st.Scope != roundcfg.ScopeOpen {
		t.Fatalf("explicit scope: %v %+v", err, st)
	}
	if scope, slate := SlateOf(root); scope != "open" || slate != nil {
		t.Errorf("recorded %q %v", scope, slate)
	}
	// A renewal now keeps open.
	if st, err = e.holder(100).Start(bg, root, startOpts("")); err != nil || st.Scope != roundcfg.ScopeOpen {
		t.Fatalf("renew keeps open: %v %+v", err, st)
	}
}

// TestStartRenewKeepsRecordedSlotCount: a renewed start changes the round's slot
// count only when --slots is given (#5977).
func TestStartRenewKeepsRecordedSlotCount(t *testing.T) {
	for _, tc := range []struct {
		name                           string
		first, again, recorded, second int // --slots of both starts, a count forced between them, the count wanted
		pid                            int // the second start's holder
		outcome                        roundlease.Outcome
	}{
		{name: "higher than round.slots", first: 3, second: 3, pid: 100, outcome: roundlease.Renewed},
		{name: "lower than round.slots", first: 1, second: 1, pid: 100, outcome: roundlease.Renewed},
		{name: "explicit --slots grows", first: 1, again: 3, second: 3, pid: 100, outcome: roundlease.Renewed},
		{name: "explicit --slots shrinks", first: 3, again: 1, second: 1, pid: 100, outcome: roundlease.Renewed},
		{name: "nothing recorded", first: 3, recorded: -1, second: 2, pid: 100, outcome: roundlease.Renewed},
		{name: "recorded past the roster", first: 3, recorded: 9, second: 3, pid: 100, outcome: roundlease.Renewed},
		{name: "new round", first: 3, second: 2, pid: 300, outcome: roundlease.Reclaimed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := newRepo(t, nil)
			env := func(pid int) Env {
				return (Env{Git: git.Exec, Base: "main", Lease: fakeLease("h", pid)}).WithWorkerEnv(worker.Env{Getenv: noEnv, Config: diskConfig}).holder(pid)
			}
			o := startOpts(roundcfg.ScopeMilestone)
			o.Settings.Roster = []string{"ben", "dana", "nia"} // round.slots is 2
			o.Slots = tc.first
			if _, err := env(100).Start(bg, root, o); err != nil {
				t.Fatal(err)
			}
			if tc.recorded != 0 {
				if err := worker.Update(root, func(d *worker.Doc) { d.SetSlotCount(max(tc.recorded, 0)) }); err != nil {
					t.Fatal(err)
				}
			}
			o.Slots = tc.again
			st, err := env(tc.pid).Start(bg, root, o)
			if err != nil || st.Outcome != tc.outcome {
				t.Fatalf("second start: %v %+v", err, st)
			}
			if got := worker.LoadRegistryTolerant(root).SlotCount(); got != tc.second || len(st.Slots) != tc.second {
				t.Errorf("slot count %d with %d slots, want %d", got, len(st.Slots), tc.second)
			}
			if warned := strings.Contains(strings.Join(st.Warnings, "\n"), "round.roster"); warned != (tc.recorded > 3) {
				t.Errorf("roster warning %v: %q", warned, st.Warnings)
			}
		})
	}
}

// TestStartRenewIgnoresRoundSlotsAboveRoster: round.slots larger than the roster
// refuses a new round before it takes the lease, never a renewed one (#5977).
func TestStartRenewIgnoresRoundSlotsAboveRoster(t *testing.T) {
	root := newRepo(t, nil)
	env := func(pid int) Env {
		return (Env{Git: git.Exec, Base: "main", Lease: fakeLease("h", pid)}).WithWorkerEnv(worker.Env{Getenv: noEnv, Config: diskConfig}).holder(pid)
	}
	o := startOpts(roundcfg.ScopeMilestone)
	o.Settings.Roster, o.DefaultNum = []string{"ben", "dana"}, 3
	o.Slots = 2
	if _, err := env(100).Start(bg, root, o); err != nil {
		t.Fatal(err)
	}
	o.Slots = 0
	st, err := env(100).Start(bg, root, o)
	if err != nil || st.Outcome != roundlease.Renewed || len(st.Slots) != 2 {
		t.Fatalf("a bare restart must keep the two recorded slots: %v %+v", err, st)
	}
	o.Settings.Roster = []string{"ben"}
	st, err = env(100).Start(bg, root, o)
	if err != nil || len(st.Slots) != 1 || !strings.Contains(strings.Join(st.Warnings, "\n"), "round.roster") {
		t.Fatalf("a shorter roster must cap the count and warn: %v %+v", err, st)
	}
	o.Settings.Roster = []string{"ben", "dana"}
	_, err = env(300).Start(bg, root, o) // pid 100 is gone: a new round
	var we *exitcode.Error
	if !errors.As(err, &we) || we.Exit != exitcode.ExitUsage {
		t.Fatalf("a new round must refuse round.slots above the roster: %v", err)
	}
	if l, state, _ := env(300).ReadLease(bg, root); l.PID != 100 || state != roundlease.Stale {
		t.Errorf("a refused start must not touch the lease: %+v %v", l, state)
	}
}

// A new round whose first start fails after it took the lease is still that
// round on the retry: nothing of the round before it comes back.
func TestStartRetryDoesNotInheritThePreviousRound(t *testing.T) {
	for name, tc := range map[string]struct {
		failScope string // round.scope of the failing start
		envExit   int    // exit code of round.envSetup in it
		wantLease roundlease.State
	}{
		"red envSetup":  {roundcfg.ScopeMilestone, 1, roundlease.Live},
		"refused scope": {roundcfg.ScopeSlate, 0, roundlease.None},
	} {
		t.Run(name, func(t *testing.T) {
			root := newRepo(t, nil)
			writeFile(t, filepath.Join(root, ".rota", "config.json"), `{"round":{"envSetup":"npm ci"}}`)
			exit := 0
			e := (Env{Git: git.Exec, Base: "main", Lease: fakeLease("h", 100)}).WithWorkerEnv(worker.Env{
				Getenv: noEnv,
				Config: diskConfig,
				Shell:  func(context.Context, string, string) (string, int) { return "", exit },
			}).holder(100)
			first := startOpts(roundcfg.ScopeSlate, "12", "13")
			first.Slots = 1
			if _, err := e.Start(bg, root, first); err != nil {
				t.Fatal(err)
			}
			if err := worker.Update(root, func(d *worker.Doc) { d.SetLayout("split") }); err != nil {
				t.Fatal(err)
			}
			cd, err := e.commonDir(bg, root)
			if err != nil {
				t.Fatal(err)
			}
			if ok, err := e.Lease.Release(cd, e.Lease.Discover(100, noEnv)); err != nil || !ok {
				t.Fatalf("release: %v %v", ok, err)
			}

			o := startOpts("") // round.slots is 2
			o.Settings.Scope = tc.failScope
			exit = tc.envExit
			if _, err := e.Start(bg, root, o); err == nil {
				t.Fatal("the second start must fail")
			}
			if _, st, _ := e.ReadLease(bg, root); st != tc.wantLease {
				t.Errorf("lease after the failed start: %v, want %v", st, tc.wantLease)
			}

			exit = 0
			o.Settings.Scope = roundcfg.ScopeMilestone
			st, err := e.Start(bg, root, o)
			if err != nil {
				t.Fatal(err)
			}
			reg := worker.LoadRegistryTolerant(root)
			if st.Scope != roundcfg.ScopeMilestone || st.Slate != nil || reg.Slate() != nil {
				t.Errorf("the retry took the old scope: %q %v, recorded %v", st.Scope, st.Slate, reg.Slate())
			}
			if len(st.Slots) != 2 || reg.SlotCount() != 2 {
				t.Errorf("the retry took the old slot count: %d slots, recorded %d", len(st.Slots), reg.SlotCount())
			}
			if r, _ := reg.Round(); st.Round != 2 || r != 2 {
				t.Errorf("round %d, registry %v, want 2", st.Round, r)
			}
			if l := reg.Layout(); l != "" {
				t.Errorf("the retry kept the old layout %q", l)
			}
		})
	}
}

// A live round keeps its slot count when provisioning a larger one fails: work
// must not reach a slot whose setup is red.
func TestStartFailedResizeKeepsTheLiveRound(t *testing.T) {
	root := newRepo(t, nil)
	writeFile(t, filepath.Join(root, ".rota", "config.json"), `{"round":{"envSetup":"npm ci"}}`)
	exit := 0
	e := (Env{Git: git.Exec, Base: "main", Lease: fakeLease("h", 100)}).WithWorkerEnv(worker.Env{
		Getenv: noEnv, Config: diskConfig,
		Shell: func(context.Context, string, string) (string, int) { return "", exit },
	}).holder(100)
	o := startOpts(roundcfg.ScopeMilestone)
	o.Slots = 1
	if _, err := e.Start(bg, root, o); err != nil {
		t.Fatal(err)
	}
	exit, o.Slots = 1, 2
	if _, err := e.Start(bg, root, o); err == nil {
		t.Fatal("the resize must fail")
	}
	if got := worker.LoadRegistryTolerant(root).SlotCount(); got != 1 {
		t.Errorf("a failed resize recorded %d slots, want 1", got)
	}
}

// A restarted orchestrator must not move a slot off its issue's milestone
// branch, nor forget the tag base drift is judged by.
func TestStartRenewKeepsASlotsRoute(t *testing.T) {
	for name, route := range map[string]struct{ base, tag, wantHome string }{
		"milestone issue": {"milestone/M01", "M01", "main"},
		"untagged issue":  {"", "", ""},
	} {
		t.Run(name, func(t *testing.T) {
			f := newAssignFixture(t)
			if _, err := f.assign("12", "ben", nil); err != nil {
				t.Fatal(err)
			}
			if err := editSlot(f.root, "ben", func(s *worker.Slot) error { s.RouteBase(route.base); s.SetRoutedTag(route.tag); return nil }); err != nil {
				t.Fatal(err)
			}
			want := worker.LoadRegistryTolerant(f.root).Slot("ben").Base()
			if _, err := f.env.Start(bg, f.root, startOpts("")); err != nil {
				t.Fatal(err)
			}
			s := worker.LoadRegistryTolerant(f.root).Slot("ben")
			if tag, ok := s.RoutedTag(); s.Base() != want || s.HomeBase() != route.wantHome || !ok || tag != route.tag {
				t.Errorf("base %q, home %q, tag %q %v; want %q, %q, %q", s.Base(), s.HomeBase(), tag, ok, want, route.wantHome, route.tag)
			}
		})
	}
}

// --base belongs to the round: a renewed start keeps it, a new round does not.
func TestStartRenewKeepsRecordedBase(t *testing.T) {
	for _, tc := range []struct {
		name, again, want string
		pid               int
		baseErr           string // git.baseBranch does not resolve at the second start
	}{
		{name: "renewed", want: "dev", pid: 100},
		{name: "renewed past a bad git.baseBranch", want: "dev", pid: 100, baseErr: "git.baseBranch gone"},
		{name: "explicit --base replaces it", again: "main", want: "main", pid: 100},
		{name: "new round", want: "main", pid: 300},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := newRepo(t, nil)
			gittest.Run(t, root, "branch", "dev")
			env := func(pid int) Env {
				return (Env{Git: git.Exec, Base: "main", Lease: fakeLease("h", pid)}).WithWorkerEnv(worker.Env{Getenv: noEnv, Config: diskConfig}).holder(pid)
			}
			o := startOpts(roundcfg.ScopeMilestone)
			o.Base = "dev"
			if _, err := env(100).Start(bg, root, o); err != nil {
				t.Fatal(err)
			}
			e := env(tc.pid)
			e.BaseErr = tc.baseErr
			o.Base = tc.again
			// The third start reads what the second one recorded.
			for range 2 {
				st, err := e.Start(bg, root, o)
				if err != nil {
					t.Fatal(err)
				}
				if st.Base != tc.want {
					t.Errorf("round base %q, want %q", st.Base, tc.want)
				}
				for _, s := range st.Slots {
					if got := worker.AsSlot(s).Base(); got != tc.want {
						t.Errorf("slot %s base %q, want %q", worker.AsSlot(s).Name(), got, tc.want)
					}
				}
				o.Base = ""
			}
		})
	}
}

// A live lease can outlast the registry's round: the file was removed, or the
// write after the lease was taken failed. The base an old round left there is
// not this round's, and the base the retry gives must be kept.
func TestStartRenewRepairsTheRegistryRound(t *testing.T) {
	for name, lose := range map[string]func(t *testing.T, root string){
		"registry removed": func(t *testing.T, root string) {
			if err := os.Remove(worker.RegistryPath(root)); err != nil {
				t.Fatal(err)
			}
		},
		"round never written": func(t *testing.T, root string) {
			if err := worker.Update(root, func(d *worker.Doc) { d.SetRound(7); d.SetBase("old") }); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			root := newRepo(t, nil)
			gittest.Run(t, root, "branch", "dev")
			gittest.Run(t, root, "branch", "old")
			e := (Env{Git: git.Exec, Base: "main", Lease: fakeLease("h", 100)}).WithWorkerEnv(worker.Env{Getenv: noEnv, Config: diskConfig}).holder(100)
			start := func(base, want string) {
				t.Helper()
				o := startOpts(roundcfg.ScopeMilestone)
				o.Base = base
				st, err := e.Start(bg, root, o)
				if err != nil {
					t.Fatal(err)
				}
				if r, _ := worker.LoadRegistryTolerant(root).Round(); st.Base != want || st.Round != 1 || r != 1 {
					t.Errorf("start --base %q: base %q, round %d, registry round %d; want %q, 1, 1", base, st.Base, st.Round, r, want)
				}
			}
			start("", "main")
			lose(t, root)
			start("", "main")
			lose(t, root)
			start("dev", "dev")
			start("", "dev")
		})
	}
}

func TestStartFreshWithoutScopeUsesConfig(t *testing.T) {
	root := newRepo(t, nil)
	e := (Env{Git: git.Exec, Base: "main", Lease: fakeLease("h", 100)}).WithWorkerEnv(worker.Env{Getenv: noEnv, Config: diskConfig})
	o := startOpts("")
	o.Settings.Scope = roundcfg.ScopeNext
	st, err := e.holder(100).Start(bg, root, o)
	if err != nil || st.Scope != roundcfg.ScopeNext {
		t.Fatalf("fresh round uses round.scope: %v %+v", err, st)
	}
	// round.scope slate without items is refused, before the lease is taken.
	root = newRepo(t, nil)
	o.Settings.Scope = roundcfg.ScopeSlate
	var we *exitcode.Error
	if _, err := e.holder(100).Start(bg, root, o); !errors.As(err, &we) || we.Exit != exitcode.ExitUsage {
		t.Fatalf("want usage error: %v", err)
	}
}

func TestStartNumbersALeaseTakenUnnumberedByTheSameHolder(t *testing.T) {
	root := newRepo(t, nil)
	le := fakeLease("h", 100, 200)
	// The keepalive supervisor (pid 100) took the lease without a number.
	cd, err := (Env{Git: git.Exec}).commonDir(bg, root)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := le.Acquire(cd, root, le.Discover(100, func(string) string { return "" }), 0); err != nil {
		t.Fatal(err)
	}
	e := (Env{Git: git.Exec, Base: "main", Lease: le}).WithWorkerEnv(worker.Env{Getenv: noEnv, Config: diskConfig})
	// Its child runs `round start` with ROTA_ROUND_HOLDER_PID, no --holder-pid.
	o := startOpts(roundcfg.ScopeMilestone)
	withGetenv(&e, func(k string) string {
		if k == roundlease.HolderPIDEnv {
			return "100"
		}
		return ""
	})
	st, err := e.Start(bg, root, o)
	if err != nil || st.Outcome != roundlease.Numbered || st.Round != 1 || !st.Changed {
		t.Fatalf("first start under the supervisor must number the lease: %v %+v", err, st)
	}
	if l, _, _ := e.ReadLease(bg, root); l.Round != 1 {
		t.Fatalf("lease must carry the number: %+v", l)
	}
	if r, _ := worker.LoadRegistryTolerant(root).Round(); r != 1 {
		t.Fatalf("registry round: %v", r)
	}
	// A restart of the orchestrator renews: the number survives.
	again, err := e.Start(bg, root, o)
	if err != nil || again.Outcome != roundlease.Renewed || again.Round != 1 || again.Changed {
		t.Fatalf("renewal under the supervisor must keep the round: %v %+v", err, again)
	}
	// A hand-run start from another process is refused.
	_, err = e.holder(200).Start(bg, root, startOpts(roundcfg.ScopeMilestone))
	var we *exitcode.Error
	if !errors.As(err, &we) || we.Exit != exitcode.ExitRefused {
		t.Fatalf("a non-descendant must be refused: %v", err)
	}
}

// TestItemBodyRoundTrip pins the grammar the writer (itembody) and the
// readiness reader share: what rota item create writes, round reads back.
func TestItemBodyRoundTrip(t *testing.T) {
	body := []byte("## Goal\nx\n\n### Depends on is not a dependency here\n")
	body = itembody.AppendDependsOn(body, []string{"#57", "B07"})
	body = append(body, "\n## Files\n\n- internal/cli/item.go\n- internal/new/*.go\n"...)
	refs, bad := dependencies(string(body), "")
	if !reflect.DeepEqual(refs, []string{"57", "B07"}) || bad != nil {
		t.Errorf("depends read back %v %v", refs, bad)
	}
	if !itembody.HasDependsOn(body) {
		t.Error("HasDependsOn misses the written heading")
	}
	got := footprint(string(body), "", tracked, nil)
	if !reflect.DeepEqual(got, []string{"internal/cli/item.go", "internal/new/*.go"}) {
		t.Errorf("files read back %v", got)
	}
}

// TestFootprintIgnoresComments: a claim comment must not become part of the
// body's last ## Files section, and only bullets count as paths.
func TestFootprintIgnoresComments(t *testing.T) {
	be := &fakeRemote{comments: map[string][]string{}}
	files := "## Goal\nx\n\n## Files\n\n- internal/worker/pool.go\n"
	be.add("20", "claimed", "", false, files)
	be.add("21", "claimed too", "", false, files+"\nnot a bullet: README.md\n")
	be.add("22", "other file", "", false, "## Files\n- internal/cli/round.go\n")
	be.add("23", "no files section", "", false, "prose only")
	for _, id := range []string{"20", "21", "22"} {
		be.comments[id] = []string{"In progress: agent **dana** on branch `dana/x`."}
	}
	be.comments["23"] = []string{"touches internal/cli/tree.go"}

	if got := footprintOf(be, "20", tracked, nil); !reflect.DeepEqual(got, []string{"internal/worker/pool.go"}) {
		t.Errorf("comment leaked into ## Files: %v", got)
	}
	if got := footprintOf(be, "21", tracked, nil); !reflect.DeepEqual(got, []string{"internal/worker/pool.go"}) {
		t.Errorf("non-bullet line counted: %v", got)
	}
	if got := footprintOf(be, "23", tracked, nil); !reflect.DeepEqual(got, []string{"internal/cli/tree.go"}) {
		t.Errorf("comments must feed the fallback: %v", got)
	}

	flight := []InFlight{{Slot: "ben", Issue: "22", Paths: footprintOf(be, "22", tracked, nil)}}
	r, _ := AssessScoped(be, "20", tracked, nil, flight, false, "", false)
	if len(r.Overlaps) != 0 {
		t.Errorf("false overlap from claim comments: %+v", r.Overlaps)
	}
	flight = []InFlight{{Slot: "ben", Issue: "21", Paths: footprintOf(be, "21", tracked, nil)}}
	r, _ = AssessScoped(be, "20", tracked, nil, flight, false, "", false)
	if len(r.Overlaps) != 1 || r.Overlaps[0].Paths[0] != "internal/worker/pool.go" {
		t.Errorf("real shared file must overlap: %+v", r.Overlaps)
	}
}

// A new round trims the ledger to round.ledgerKeep rounds; 0 keeps it all.
func TestStartTrimsTheLedgerToLedgerKeep(t *testing.T) {
	root := newRepo(t, nil)
	for r := 1; r <= 3; r++ {
		if err := ledger.Append(root, ledger.Entry{TS: time.Now(), Kind: ledger.KindAssign, Round: r, Issue: "12"}); err != nil {
			t.Fatal(err)
		}
	}
	o := startOpts(roundcfg.ScopeMilestone)
	o.Settings.LedgerKeep = 2
	e := (Env{Git: git.Exec, Base: "main", Lease: fakeLease("h", 100)}).WithWorkerEnv(worker.Env{Getenv: noEnv, Config: diskConfig})
	if _, err := e.holder(100).Start(bg, root, o); err != nil { // takes round 1 of the registry: nothing is old yet
		t.Fatal(err)
	}
	es, _ := ledger.Load(root)
	if len(es) != 3 {
		t.Fatalf("round 1 start trimmed %d entries", 3-len(es))
	}
	if err := worker.Update(root, func(d *worker.Doc) { d.SetRound(3) }); err != nil {
		t.Fatal(err)
	}
	e = (Env{Git: git.Exec, Base: "main", Lease: fakeLease("h", 300)}).WithWorkerEnv(worker.Env{Getenv: noEnv, Config: diskConfig}) // pid 100 is gone: round 4
	if st, err := e.holder(100).Start(bg, root, o); err != nil || st.Round != 4 {
		t.Fatalf("%v %+v", err, st)
	}
	es, _ = ledger.Load(root)
	if len(es) != 1 || es[0].Round != 3 {
		t.Fatalf("entries %+v, want only round 3 kept: the last 2 rounds are 3 and 4", es)
	}
}

// TestStartWarnsWhenAncestryUnreadable pins #1167: with no readable process
// table and no named holder, start binds the parent and says how to name one.
func TestStartWarnsWhenAncestryUnreadable(t *testing.T) {
	root := newRepo(t, nil)
	le := fakeLease("h", 300)
	le.Parent = func() int { return 300 }
	le.Proc = func(int) (int, string, bool) { return 0, "", false }
	e := (Env{Git: git.Exec, Base: "main", Lease: le}).WithWorkerEnv(worker.Env{Getenv: noEnv, Config: diskConfig})
	st, err := e.holder(0).Start(bg, root, startOpts(roundcfg.ScopeMilestone))
	if err != nil {
		t.Fatal(err)
	}
	var found bool
	for _, w := range st.Warnings {
		found = found || (strings.Contains(w, roundlease.HolderPIDEnv) && strings.Contains(w, "--holder-pid"))
	}
	if !found {
		t.Fatalf("want the holder warning: %v", st.Warnings)
	}
}

// A Git set on Env.Worker owns the pool init start runs, not a fresh env.
func TestStartPoolInitUsesConfiguredWorkerEnv(t *testing.T) {
	root := newRepo(t, nil)
	var calls int
	spy := func(ctx context.Context, dir string, args ...string) (git.Result, error) {
		calls++
		return git.Exec(ctx, dir, args...)
	}
	e := (Env{Git: git.Exec, Base: "main", Lease: fakeLease("h", 100)}).WithWorkerEnv(worker.Env{Config: diskConfig, Git: spy, Getenv: noEnv})
	if _, err := e.holder(100).Start(bg, root, startOpts(roundcfg.ScopeMilestone)); err != nil {
		t.Fatal(err)
	}
	if calls == 0 {
		t.Fatal("start's PoolInit ignored the Git configured on Env.Worker")
	}
}

func TestResolveScope(t *testing.T) {
	for _, c := range []struct{ name, override, recorded, def, want string }{
		{"override wins", "open", "slate", "milestone", "open"},
		{"recorded wins", "", "slate", "milestone", "slate"},
		{"default", "", "", "milestone", "milestone"},
		{"all empty", "", "", "", ""},
	} {
		if got := resolveScope(c.override, c.recorded, c.def); got != c.want {
			t.Errorf("%s: got %q, want %q", c.name, got, c.want)
		}
	}
}

// holder is the env with its lease holder pid set: the one place a verb reads it.
func (e Env) holder(pid int) Env { e.HolderPID = pid; return e }

// TestFootprintKeepsDotPaths: an inferred token keeps its leading dot, so a
// tracked dot-path (.github/...) is not mangled into a path that matches nothing.
func TestFootprintKeepsDotPaths(t *testing.T) {
	tr := append([]string{".github/workflows/ci.yml", ".rota/KNOWLEDGE.md"}, tracked...)
	got := footprint("Edit .github/workflows/ci.yml, ./internal/cli/round.go and (see .rota/KNOWLEDGE.md).", "", tr, nil)
	want := []string{".github/workflows/ci.yml", ".rota/KNOWLEDGE.md", "internal/cli/round.go"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %v want %v", got, want)
	}
}

// footprintOf is an item's footprint as readiness computes it.
func footprintOf(be backlog.Backend, id string, tracked, shared []string) []string {
	paths, _, _ := itemFacts(be, id, tracked, shared)
	return paths
}
