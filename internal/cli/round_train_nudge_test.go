package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/l4ci/rota/internal/proc"
	"github.com/l4ci/rota/internal/tracker"
	"github.com/l4ci/rota/internal/worker"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/l4ci/rota/internal/gittest"
	"github.com/l4ci/rota/internal/jsonx"
	"github.com/l4ci/rota/internal/rotastatetest"
	"github.com/l4ci/rota/internal/roundtick"
	"github.com/l4ci/rota/internal/roundwatch"
	"github.com/l4ci/rota/internal/verdict"
)

func TestTrainNudgeNamesTwoReviewedPRsOnOneBase(t *testing.T) {
	ns := trainNudges([]waitingPR{
		{PR: "https://example.test/o/r/pull/12", Base: "main", Reviewed: true},
		{PR: "#9", Base: "main", Reviewed: true},
		{PR: "#30", Base: "main", Reviewed: false},
		{PR: "#31", Base: "cycle", Reviewed: true},
	})
	if len(ns) != 1 {
		t.Fatalf("nudges = %+v, want one (main)", ns)
	}
	if got, want := ns[0].Command(), "rota worker train 9 12 --base main"; got != want {
		t.Errorf("command = %q, want %q", got, want)
	}
	if txt := ns[0].Text(); !strings.Contains(txt, "#9 #12") || !strings.Contains(txt, "rota worker train") {
		t.Errorf("text names neither PRs nor command: %q", txt)
	}
}

func TestTrainNudgeAbsentWithOneReviewedPR(t *testing.T) {
	for name, w := range map[string][]waitingPR{
		"one waiting":            {{PR: "#9", Base: "main", Reviewed: true}},
		"second unreviewed":      {{PR: "#9", Base: "main", Reviewed: true}, {PR: "#10", Base: "main"}},
		"two on different bases": {{PR: "#9", Base: "main", Reviewed: true}, {PR: "#10", Base: "cycle", Reviewed: true}},
		"none":                   nil,
	} {
		if ns := trainNudges(w); len(ns) != 0 {
			t.Errorf("%s: nudges = %+v, want none", name, ns)
		}
	}
}

func TestTrainNudgePartialReadyCountUsesSingularVerb(t *testing.T) {
	n := trainNudge{PRs: []string{"9"}, ReadyCount: 3, Base: "main", Reason: "fill deadline expired"}
	want := "nudge\ttrain\t1 of 3 ready PRs waits on main (#9); fill deadline expired\trota worker gate 9 --base main"
	if got := n.trainLine(); got != want {
		t.Fatalf("trainLine = %q, want %q", got, want)
	}
}

// nudgeRepo is a repo with n done slots, each on its own branch at HEAD with a
// review-spec verdict recorded there, so every PR counts as reviewed.
func nudgeRepo(t *testing.T, n int) string {
	t.Helper()
	root := gitRepo(t)
	sha := gittest.Run(t, root, "rev-parse", "HEAD")
	var slots []string
	for i := 1; i <= n; i++ {
		branch := fmt.Sprintf("w%d/%d-x", i, i)
		gittest.Run(t, root, "branch", branch)
		rec := verdict.NewRecord(verdict.ReviewSpec, verdict.Pass, sha, verdict.Body{}, time.Now())
		if _, err := verdict.AddBranch(root, verdict.BranchKey("", branch), rec); err != nil {
			t.Fatal(err)
		}
		slots = append(slots, fmt.Sprintf(`{"name":"w%d","branch":%q,"state":"done","base":"feat/x","pr":"https://github.com/o/r/pull/%d"}`, i, branch, 10+i))
	}
	write(t, filepath.Join(root, ".rota", "workers.json"), `{"slots":[`+strings.Join(slots, ",")+`]}`)
	return root
}

// TestWatchResultNudgesAfterATickWithoutMergeItems: an autopilot tick that
// left no merge item still shows the train nudge when two reviewed PRs wait on
// one base, and shows none with one.
func TestWatchResultNudgesAfterATickWithoutMergeItems(t *testing.T) {
	for _, tc := range []struct {
		waiting int
		want    bool
	}{{2, true}, {1, false}} {
		root := nudgeRepo(t, tc.waiting)
		c := &Ctx{Deps: testDeps(), ctx: context.Background()}
		cd, err := rotastatetest.CommonDir(root)
		if err != nil {
			t.Fatal(err)
		}
		tick := roundtick.Result{}
		res := watchResult(c, root, cd, "", c.deps().LeaseEnv(), roundwatch.Result{Reason: roundwatch.ReasonChange}, &tick, "")
		got := strings.Contains(res.Text, "nudge\ttrain\t2 reviewed PRs wait on feat/x (#11 #12)\trota worker train 11 12 --base feat/x")
		if got != tc.want {
			t.Errorf("%d waiting: nudge present = %v, want %v\n%s", tc.waiting, got, tc.want, res.Text)
		}
		if _, has := res.Data.(*jsonx.Object).Get("trainNudge"); has != tc.want {
			t.Errorf("%d waiting: trainNudge key present = %v, want %v", tc.waiting, has, tc.want)
		}
	}
}

func TestTrainNudgeGroupsEmptyBaseWithDefault(t *testing.T) {
	w := landingBases([]waitingPR{
		{PR: "#9", Base: "", Reviewed: true},
		{PR: "#10", Base: "main", Reviewed: true},
	}, "", "main")
	ns := trainNudges(w)
	if len(ns) != 1 || ns[0].Base != "main" || len(ns[0].PRs) != 2 {
		t.Fatalf("nudges = %+v, want one train of two on main", ns)
	}
}

// nudgeProject is a worker project on main with a branch per name, each at the
// current head. A branch in reviewed carries a PASS review verdict at that head.
func nudgeProject(t *testing.T, branches, reviewed []string) string {
	t.Helper()
	dir := workerProject(t, `{}`)
	var sha string
	for _, b := range branches {
		gittest.Run(t, dir, "branch", b)
	}
	sha = gittest.Run(t, dir, "rev-parse", "HEAD")
	for _, b := range reviewed {
		rec := verdict.NewRecord(verdict.ReviewQuality, "PASS", sha, verdict.Body{}, nudgeReviewedAt)
		if _, err := verdict.AddBranch(dir, verdict.BranchKey("", b), rec); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

var nudgeReviewedAt = time.Date(2026, 10, 27, 8, 0, 0, 0, time.UTC)

// addRegistryRows merges rows into .rota/workers.json, creating it when absent.
func addRegistryRows(t *testing.T, dir string, rows map[string][]map[string]any) {
	t.Helper()
	path := filepath.Join(dir, ".rota", "workers.json")
	reg := map[string]any{}
	if b, err := os.ReadFile(path); err == nil {
		if err := json.Unmarshal(b, &reg); err != nil {
			t.Fatal(err)
		}
	}
	for key, list := range rows {
		cur, _ := reg[key].([]any)
		for _, r := range list {
			cur = append(cur, r)
		}
		reg[key] = cur
	}
	b, _ := json.Marshal(reg)
	if err := os.WriteFile(path, b, 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestWaitingPRsReadsDoneSlotsAndQueue(t *testing.T) {
	dir := nudgeProject(t, []string{"a/1-x", "b/2-y", "c/3-z", "d/4-w", "e/5-v"}, []string{"a/1-x", "b/2-y", "d/4-w"})
	addRegistryRows(t, dir, map[string][]map[string]any{
		"slots": {
			{"name": "a", "state": "done", "branch": "a/1-x", "pr": "https://example.test/o/r/pull/11"},
			{"name": "c", "state": "done", "branch": "c/3-z", "pr": "#13"},
			{"name": "d", "state": "busy", "branch": "d/4-w", "pr": "#14"},
			{"name": "e", "state": "done", "branch": "e/5-v"},
		},
		"prs": {
			{"branch": "b/2-y", "pr": "#12", "base": "cycle"},
			{"branch": "gone/9-q", "pr": "#19", "base": "main"},
			{"branch": "x/8-p"},
		},
	})
	got := waitingPRs(&Ctx{Deps: testDeps(), ctx: context.Background()}, dir, "")
	want := []waitingPR{
		{PR: "https://example.test/o/r/pull/11", Slot: "a", Branch: "a/1-x", Base: "main", Reviewed: true, ReadySince: nudgeReviewedAt},
		{PR: "#13", Slot: "c", Branch: "c/3-z", Base: "main", Reviewed: false},
		{PR: "#12", Branch: "b/2-y", Base: "cycle", Reviewed: true, ReadySince: nudgeReviewedAt},
		{PR: "#19", Branch: "gone/9-q", Base: "main", Reviewed: false},
	}
	if len(got) != len(want) {
		t.Fatalf("waiting = %+v, want %+v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("waiting[%d] = %+v, want %+v", i, got[i], want[i])
		}
	}
}

// TestWaitingPRsFillsEmptyBaseFromConfiguredBase: the wiring from
// git.baseBranch through resolveBase to the filled base, with a non-main base.
// A done slot (no base) and a queued PR (explicit base) on it group into one train.
func TestWaitingPRsFillsEmptyBaseFromConfiguredBase(t *testing.T) {
	dir := nudgeProject(t, []string{"feat/x", "a/1-x", "b/2-y"}, []string{"a/1-x", "b/2-y"})
	os.WriteFile(filepath.Join(dir, ".rota", "config.json"), []byte(`{"git":{"baseBranch":"feat/x"}}`), 0o644)
	addRegistryRows(t, dir, map[string][]map[string]any{
		"slots": {{"name": "a", "state": "done", "branch": "a/1-x", "pr": "#11"}},
		"prs":   {{"branch": "b/2-y", "pr": "#12", "base": "feat/x"}},
	})
	got := waitingPRs(&Ctx{Deps: testDeps(), ctx: context.Background()}, dir, "")
	want := []waitingPR{
		{PR: "#11", Slot: "a", Branch: "a/1-x", Base: "feat/x", Reviewed: true, ReadySince: nudgeReviewedAt},
		{PR: "#12", Branch: "b/2-y", Base: "feat/x", Reviewed: true, ReadySince: nudgeReviewedAt},
	}
	if len(got) != len(want) || got[0] != want[0] || got[1] != want[1] {
		t.Fatalf("waiting = %+v, want %+v", got, want)
	}
	if ns := trainNudges(got); len(ns) != 1 || ns[0].Base != "feat/x" || len(ns[0].PRs) != 2 {
		t.Fatalf("nudges = %+v, want one train of two on feat/x", ns)
	}
}

func TestWaitingPRsEmptyWithoutRegistry(t *testing.T) {
	dir := nudgeProject(t, nil, nil)
	if got := waitingPRs(&Ctx{Deps: testDeps(), ctx: context.Background()}, dir, ""); len(got) != 0 {
		t.Fatalf("waiting = %+v, want none", got)
	}
}

// TestRoundWaitCarriesTheTrainNudge: wait prints the nudge line and sets
// trainNudge in its data only when two reviewed PRs share a base.
func TestRoundWaitCarriesTheTrainNudge(t *testing.T) {
	setup := func(reviewed []string) (*Deps, string) {
		deps := testDeps()
		dir := nudgeProject(t, []string{"a/1-x", "b/2-y"}, reviewed)
		rotaInWith(t, deps, dir, "worker", "pool", "init", "--slots", "1", "--base", "main")
		useHost(deps, &cliHost{inSession: true})
		brief := filepath.Join(t.TempDir(), "b.md")
		os.WriteFile(brief, []byte("hello\n"), 0o644)
		if code, _, _ := rotaInWith(t, deps, dir, "worker", "dispatch", "w1", "--body-file", brief); code != 0 {
			t.Fatalf("dispatch: %d", code)
		}
		addRegistryRows(t, dir, map[string][]map[string]any{"prs": {
			{"branch": "a/1-x", "pr": "#21", "base": "main"},
			{"branch": "b/2-y", "pr": "#22", "base": "main"},
		}})
		return deps, dir
	}

	deps, dir := setup([]string{"a/1-x", "b/2-y"})
	code, out, _ := rotaInWith(t, deps, dir, "round", "wait", "--settle", "0", "--json")
	d := data(t, out)
	rows, _ := d["trainNudge"].([]any)
	if code != 0 || len(rows) != 1 {
		t.Fatalf("wait: %d %v, want one trainNudge row", code, d)
	}
	if cmd := rows[0].(map[string]any)["command"]; cmd != "rota worker train 21 22 --base main" {
		t.Errorf("command = %v", cmd)
	}
	deps, dir = setup([]string{"a/1-x", "b/2-y"})
	_, text, _ := rotaInWith(t, deps, dir, "round", "wait", "--settle", "0")
	if !strings.Contains(text, "nudge\ttrain\t2 reviewed PRs wait on main (#21 #22)") {
		t.Errorf("text lacks the nudge line:\n%s", text)
	}

	deps, dir = setup([]string{"a/1-x"})
	code, out, _ = rotaInWith(t, deps, dir, "round", "wait", "--settle", "0", "--json")
	d = data(t, out)
	if _, ok := d["trainNudge"]; code != 0 || ok {
		t.Fatalf("one unreviewed PR: %d %v, want no trainNudge", code, d)
	}
}

// openPRForge is a forge whose open PR list is fixed.
type openPRForge struct {
	worker.Forge
	open  []int
	bases map[int]string
	err   error
}

func (f openPRForge) OpenPRs(context.Context) ([]tracker.PR, error) {
	var out []tracker.PR
	for _, n := range f.open {
		out = append(out, tracker.PR{Number: n, Base: f.bases[n]})
	}
	return out, f.err
}

// TestWaitingPRsDropsMergedPRs: a PR the forge no longer lists as open (merged
// by gate or train) leaves the waiting list, so the nudge never names it. A
// forge that cannot answer filters nothing: the nudge is advice.
func TestWaitingPRsDropsMergedPRs(t *testing.T) {
	for name, tc := range map[string]struct {
		forge openPRForge
		want  []string
	}{
		"merged PR drops":       {openPRForge{open: []int{12}}, []string{"#12"}},
		"forge error keeps all": {openPRForge{err: errors.New("offline")}, []string{"#11", "#12"}},
	} {
		dir := nudgeProject(t, []string{"a/1-x", "b/2-y"}, []string{"a/1-x", "b/2-y"})
		gittest.Run(t, dir, "remote", "add", "origin", "https://github.com/o/r.git")
		addRegistryRows(t, dir, map[string][]map[string]any{
			"slots": {{"name": "a", "state": "done", "branch": "a/1-x", "pr": "#11"}},
			"prs":   {{"branch": "b/2-y", "pr": "#12", "base": "main"}},
		})
		deps := testDeps()
		deps.WorkerEnv = func() worker.Env {
			return worker.Env{Forge: func(string, string, tracker.Settings) (worker.Forge, error) { return tc.forge, nil }}
		}
		var got []string
		for _, w := range waitingPRs(&Ctx{Deps: deps, ctx: context.Background()}, dir, "") {
			got = append(got, w.PR)
		}
		if !slices.Equal(got, tc.want) {
			t.Errorf("%s: waiting = %v, want %v", name, got, tc.want)
		}
	}
}

// waitingPRs reads each PR's base from the forge's open listing and flags one
// whose base differs from the recorded (or default) base.
func TestWaitingPRsFlagsMovedBase(t *testing.T) {
	dir := nudgeProject(t, []string{"a/1-x", "b/2-y"}, []string{"a/1-x", "b/2-y"})
	gittest.Run(t, dir, "remote", "add", "origin", "https://github.com/o/r.git")
	addRegistryRows(t, dir, map[string][]map[string]any{
		"slots": {{"name": "a", "state": "done", "branch": "a/1-x", "pr": "#11", "base": "main"}},
		"prs":   {{"branch": "b/2-y", "pr": "#12", "base": "main"}},
	})
	deps := testDeps()
	deps.WorkerEnv = func() worker.Env {
		return worker.Env{Forge: func(string, string, tracker.Settings) (worker.Forge, error) {
			return openPRForge{open: []int{11, 12}, bases: map[int]string{11: "main", 12: "release"}}, nil
		}}
	}
	moved := map[string]bool{}
	for _, w := range waitingPRs(&Ctx{Deps: deps, ctx: context.Background()}, dir, "") {
		moved[w.PR] = w.BaseMoved
	}
	if moved["#11"] || !moved["#12"] {
		t.Errorf("BaseMoved = %v, want only #12", moved)
	}
}

// TestWaitingPRsLeavesOutABouncedPR: a PR the gate sent back at its current head
// is not reviewed, though its verdict is on record; a push (new head) clears it.
func TestWaitingPRsLeavesOutABouncedPR(t *testing.T) {
	dir := nudgeProject(t, []string{"a/1-x", "b/2-y"}, []string{"a/1-x", "b/2-y"})
	head := gittest.Run(t, dir, "rev-parse", "HEAD")
	addRegistryRows(t, dir, map[string][]map[string]any{
		"slots": {{"name": "a", "state": "done", "task": "1", "branch": "a/1-x", "pr": "#11"}},
		"prs":   {{"issue": "2", "branch": "b/2-y", "pr": "#12", "base": "main"}},
	})
	for _, issue := range []string{"1", "2"} {
		if _, err := recordBounceVia(worker.Env{Config: worker.NoConfig}, dir, issue, "", head); err != nil {
			t.Fatal(err)
		}
	}
	got := waitingPRs(&Ctx{Deps: testDeps(), ctx: context.Background()}, dir, "")
	for _, w := range got {
		if w.Reviewed {
			t.Errorf("%s reviewed = true, want false (bounced at head)", w.PR)
		}
	}
	if len(got) != 2 {
		t.Fatalf("waiting = %+v, want two PRs", got)
	}
}

// TestWaitingPRsReviewedByHead: a bounce recorded at an older head no longer
// holds the PR back once it is pushed to, and a blocking verdict recorded at an
// older head leaves the PR unreviewed, not blocked-and-reviewed.
func TestWaitingPRsReviewedByHead(t *testing.T) {
	const oldSha = "0123456789abcdef0123456789abcdef01234567"
	for name, tc := range map[string]struct {
		reviewed []string
		setup    func(t *testing.T, dir string)
		want     bool
	}{
		"push clears the bounce": {
			reviewed: []string{"a/1-x"},
			setup: func(t *testing.T, dir string) {
				if _, err := recordBounceVia(worker.Env{Config: worker.NoConfig}, dir, "1", "", oldSha); err != nil {
					t.Fatal(err)
				}
			},
			want: true,
		},
		"blocking verdict at an older head": {
			setup: func(t *testing.T, dir string) {
				rec := verdict.NewRecord(verdict.ReviewQuality, verdict.Concerns, oldSha,
					verdict.Body{Findings: []verdict.Finding{{Severity: "major", Title: "x"}}}, time.Now())
				if _, err := verdict.AddBranch(dir, verdict.BranchKey("", "a/1-x"), rec); err != nil {
					t.Fatal(err)
				}
			},
			want: false,
		},
	} {
		dir := nudgeProject(t, []string{"a/1-x"}, tc.reviewed)
		addRegistryRows(t, dir, map[string][]map[string]any{
			"slots": {{"name": "a", "state": "done", "task": "1", "branch": "a/1-x", "pr": "#11"}},
		})
		tc.setup(t, dir)
		got := waitingPRs(&Ctx{Deps: testDeps(), ctx: context.Background()}, dir, "")
		if len(got) != 1 {
			t.Fatalf("%s: waiting = %+v, want one PR", name, got)
		}
		if got[0].Reviewed != tc.want {
			t.Errorf("%s: reviewed = %v, want %v", name, got[0].Reviewed, tc.want)
		}
	}
}

// The nudge and tick use the gate's branch depth, including docs-only changes
// under a full project policy. Failed depth reads cannot waive review.
func TestNudgeAndTickAgreeOnReadiness(t *testing.T) {
	for _, tc := range []struct {
		name, path, base, policy   string
		reviewed, ready, immediate bool
		door                       bool
		depth                      string
	}{
		{name: "one-way door, default none", path: "feature.go", policy: `{"default":"none"}`, door: true, depth: "full"},
		{name: "no door, default none", path: "feature.go", policy: `{"default":"none"}`, ready: true, depth: "none"},
		{name: "head review", path: "feature.go", reviewed: true, ready: true, depth: "full"},
		{name: "review off with recorded verdict", path: "feature.go", policy: "false", reviewed: true, ready: true, depth: "none"},
		{name: "unreviewed code", path: "feature.go", depth: "full"},
		{name: "docs on done clock", path: "docs/guide.md", ready: true, depth: "none"},
		{name: "docs without done time", path: "docs/guide.md", ready: true, immediate: true, depth: "none"},
		{name: "unresolved depth", path: "docs/guide.md", base: "missing-base"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := nudgeProject(t, nil, nil)
			policy := tc.policy
			if policy == "" {
				policy = `{"default":"full"}`
			}
			write(t, filepath.Join(dir, ".rota", "config.json"), `{"forge":{"provider":"github"},"ship":{"review":`+policy+`},"change":{"docsPaths":["docs/**"],"smallBelow":0},"round":{"trainMax":2}}`)
			gittest.Run(t, dir, "checkout", "-qb", "a/1-x")
			write(t, filepath.Join(dir, tc.path), "new content\n")
			gittest.Run(t, dir, "add", tc.path)
			gittest.Run(t, dir, "commit", "-qm", "change")
			head := gittest.Run(t, dir, "rev-parse", "HEAD")
			if tc.reviewed {
				if _, err := verdict.AddBranch(dir, verdict.BranchKey("", "a/1-x"), verdict.NewRecord(verdict.ReviewQuality, verdict.Pass, head, verdict.Body{}, nudgeReviewedAt)); err != nil {
					t.Fatal(err)
				}
			}
			done := nudgeReviewedAt.Add(time.Hour)
			row := map[string]any{"name": "a", "state": "done", "branch": "a/1-x", "pr": "#11", "base": tc.base}
			if !tc.immediate {
				row["activeAt"] = nudgeReviewedAt.Add(-time.Hour).Format(time.RFC3339)
				row["event"] = map[string]any{"kind": "done", "ts": done.Format(time.RFC3339)}
			}
			addRegistryRows(t, dir, map[string][]map[string]any{"slots": {row}})
			deps := testDeps()
			deps.Getwd = func() (string, error) { return dir, nil }
			body := "no door line"
			if tc.door {
				body = "Door: one-way. Blast radius: x."
			}
			deps.TrackerOptions = []tracker.Option{tracker.WithExec(func(_ context.Context, cmd proc.Cmd) (proc.Result, error) {
				if len(cmd.Args) > 1 && cmd.Args[0] == "pr" && cmd.Args[1] == "view" {
					return proc.Result{Stdout: `{"headRefName":"a/1-x","baseRefName":"main","state":"OPEN","body":` + strconv.Quote(body) + `}`}, nil
				}
				if len(cmd.Args) > 1 && cmd.Args[0] == "pr" && cmd.Args[1] == "list" {
					return proc.Result{Stdout: `[{"number":11,"isCrossRepository":false,"headRefName":"a/1-x","baseRefName":"main","body":` + strconv.Quote(body) + `}]`}, nil
				}
				return proc.Result{Stdout: "[]"}, nil
			}, func(n string) (string, error) { return "/fake/" + n, nil })}
			// The review preview uses the same depth owner as the gate.
			args := []string{"review", "depth", "a/1-x", "--json"}
			if tc.base != "" {
				args = append(args, "--base", tc.base)
			}
			code, out, errs := rotaInWith(t, deps, dir, args...)
			if tc.depth != "" {
				if code != 0 || data(t, out)["depth"] != tc.depth {
					t.Fatalf("depth: %d %s %s", code, out, errs)
				}
			} else if code == 0 {
				t.Fatal("missing base must fail depth resolution")
			}
			c := &Ctx{Deps: deps, ctx: context.Background(), Stderr: io.Discard}
			nudge := waitingPRs(c, dir, "")
			tick := (&tickWorld{c: c, root: dir}).Waiting()
			if len(nudge) != 1 || len(tick) != 1 {
				t.Fatalf("nudge %+v tick %+v", nudge, tick)
			}
			if tc.depth == "" && !strings.Contains(tick[0].ReadErr, "review depth") {
				t.Fatalf("unresolved depth must be reported as a read error, got %q", tick[0].ReadErr)
			}
			var since time.Time
			if tc.reviewed && tc.depth != "none" {
				since = nudgeReviewedAt
			} else if tc.ready && !tc.immediate {
				since = done
			}
			want := roundtick.ReadyPR{PR: "#11", Reviewed: tc.ready, ReadySince: since, Immediate: tc.immediate, ReadErr: tick[0].ReadErr}
			if tick[0] != want || nudge[0].Reviewed != want.Reviewed || nudge[0].ReadySince != want.ReadySince || nudge[0].Immediate != want.Immediate {
				t.Errorf("nudge %+v tick %+v; want %+v", nudge[0], tick[0], want)
			}
		})
	}
}

// A review-cross FAIL at an older commit keeps a PR out of the train unless its
// issue says review:none, the rule the gate applies (#3458): otherwise the
// train breaks on that PR every tick and holds the others (#3479).
func TestWaitingPRsStaleCrossFailFollowsTheGate(t *testing.T) {
	dir := nudgeProject(t, []string{"a/1-x", "b/2-y", "c/3-z"}, []string{"a/1-x", "b/2-y", "c/3-z"})
	os.WriteFile(filepath.Join(dir, ".rota", "config.json"),
		[]byte(`{"forge":{"provider":"github"},"issues":{"source":"github"},"round":{"harnesses":["claude","codex"]}}`), 0o644)
	for _, b := range []string{"a/1-x", "b/2-y"} {
		rec := verdict.NewRecord(verdict.ReviewCross, "FAIL", "aaaaaaa", verdict.Body{}, nudgeReviewedAt)
		if _, err := verdict.AddBranch(dir, verdict.BranchKey("", b), rec); err != nil {
			t.Fatal(err)
		}
	}
	addRegistryRows(t, dir, map[string][]map[string]any{"slots": {
		{"name": "a", "state": "done", "branch": "a/1-x", "pr": "#11"},
		{"name": "b", "state": "done", "branch": "b/2-y", "pr": "#12"},
		{"name": "c", "state": "done", "branch": "c/3-z", "pr": "#13"},
	}})
	labels := map[string]string{"1": `{"name":"size:Major"},{"name":"review:none"}`, "2": `{"name":"size:Major"}`, "3": `{"name":"size:Major"}`}
	deps := testDeps()
	deps.TrackerOptions = []tracker.Option{tracker.WithExec(func(_ context.Context, cmd proc.Cmd) (proc.Result, error) {
		if len(cmd.Args) > 2 && cmd.Args[0] == "issue" && cmd.Args[1] == "view" {
			return proc.Result{Stdout: `{"number":` + cmd.Args[2] + `,"title":"t","state":"OPEN","labels":[` + labels[cmd.Args[2]] + `]}`}, nil
		}
		return proc.Result{Stdout: "[]"}, nil
	}, func(n string) (string, error) { return "/fake/" + n, nil })}
	got := waitingPRs(&Ctx{Deps: deps, ctx: context.Background()}, dir, "")
	ready := map[string]bool{}
	for _, w := range got {
		ready[w.PR] = w.Reviewed
	}
	want := map[string]bool{"#11": true, "#12": false, "#13": true}
	for pr, w := range want {
		if ready[pr] != w {
			t.Errorf("%s reviewed = %v, want %v (%+v)", pr, ready[pr], w, got)
		}
	}
	ns := trainNudges(got)
	if len(ns) != 1 || len(ns[0].PRs) != 2 || ns[0].PRs[0] != "11" || ns[0].PRs[1] != "13" {
		t.Fatalf("nudges = %+v, want one train of #11 and #13 without the refused #12", ns)
	}
}

// A PR body the forge cannot return leaves the PR not ready without failing the
// pass, and a pass reads each waiting PR's body at most once (even when the PR
// is both a slot and a queued row).
func TestWaitingPRsBodyReadOnceAndFailsClosed(t *testing.T) {
	for _, tc := range []struct {
		name  string
		fail  bool
		ready bool
	}{{"readable", false, true}, {"unreadable", true, false}} {
		t.Run(tc.name, func(t *testing.T) {
			dir := nudgeProject(t, []string{"a/1-x"}, nil)
			write(t, filepath.Join(dir, ".rota", "config.json"), `{"forge":{"provider":"github"},"ship":{"review":{"default":"none"}},"round":{"trainMax":2}}`)
			addRegistryRows(t, dir, map[string][]map[string]any{
				"slots": {{"name": "a", "state": "done", "branch": "a/1-x", "pr": "#11"}},
				"prs":   {{"pr": "#11", "branch": "a/1-x", "from": "a", "issue": "1"}},
			})
			views := 0
			deps := testDeps()
			deps.TrackerOptions = []tracker.Option{tracker.WithExec(func(_ context.Context, cmd proc.Cmd) (proc.Result, error) {
				if len(cmd.Args) > 1 && cmd.Args[0] == "pr" && cmd.Args[1] == "view" {
					views++
					if tc.fail {
						return proc.Result{ExitCode: 1, Stderr: "boom"}, nil
					}
					return proc.Result{Stdout: `{"headRefName":"a/1-x","baseRefName":"main","state":"OPEN","body":"no door"}`}, nil
				}
				return proc.Result{Stdout: "[]"}, nil
			}, func(n string) (string, error) { return "/fake/" + n, nil })}
			got := waitingPRs(&Ctx{Deps: deps, ctx: context.Background(), Stderr: io.Discard}, dir, "")
			if views > 1 {
				t.Errorf("PR body read %d times, want at most 1", views)
			}
			for _, w := range got {
				if w.Reviewed != tc.ready {
					t.Errorf("%+v: reviewed = %v, want %v", w, w.Reviewed, tc.ready)
				}
			}
		})
	}
}

// #5369 AC-1: a nudge whose PRs a running gate or train all holds is dropped;
// one with a PR outside the gate stays, and a holder that names no slot hides
// nothing.
func TestGatedNudgesDroppedOnlyWhenEveryPRIsInsideTheGate(t *testing.T) {
	waiting := []waitingPR{{PR: "11", Slot: "ben"}, {PR: "12", Slot: "dana"}, {PR: "13", Slot: "kit"}}
	nudge := func(prs ...string) []trainNudge { return []trainNudge{{Base: "main", PRs: prs}} }
	for name, tc := range map[string]struct {
		gate worker.LandGate
		prs  []string
		want int
	}{
		"free lock":           {worker.LandGate{}, []string{"11", "12"}, 1},
		"all inside":          {worker.LandGate{Held: true, Slots: map[string]bool{"ben": true, "dana": true}}, []string{"11", "12"}, 0},
		"one outside":         {worker.LandGate{Held: true, Slots: map[string]bool{"ben": true}}, []string{"11", "12"}, 1},
		"holder names no one": {worker.LandGate{Held: true, All: true, Slots: map[string]bool{}}, []string{"11", "12"}, 1},
	} {
		if got := len(gatedNudgesDropped(nudge(tc.prs...), waiting, tc.gate)); got != tc.want {
			t.Errorf("%s: %d nudges, want %d", name, got, tc.want)
		}
	}
}

// #5369 AC-2: a re-armed watch reports a nudge once for one waiting set and
// gate state; a changed set or a cleared queue reports it again.
func TestWatchReportsARepeatedTrainNudgeOnce(t *testing.T) {
	root := nudgeRepo(t, 2)
	c := &Ctx{Deps: testDeps(), ctx: context.Background()}
	cd, err := rotastatetest.CommonDir(root)
	if err != nil {
		t.Fatal(err)
	}
	watch := func() Result {
		return watchResult(c, root, cd, "", c.deps().LeaseEnv(), roundwatch.Result{Reason: roundwatch.ReasonChange}, &roundtick.Result{}, "")
	}
	const line = "nudge\ttrain\t2 reviewed PRs wait on feat/x (#11 #12)"
	if res := watch(); !strings.Contains(res.Text, line) {
		t.Fatalf("first watch must nudge:\n%s", res.Text)
	}
	res := watch()
	if strings.Contains(res.Text, "nudge\ttrain") {
		t.Errorf("same set, same gate: repeated nudge\n%s", res.Text)
	}
	if _, has := res.Data.(*jsonx.Object).Get("trainNudge"); has {
		t.Error("same set, same gate: repeated trainNudge key")
	}
	if got := nudgeSignature([]trainNudge{{Base: "feat/x", PRs: []string{"11", "12"}}}, worker.LandGate{Held: true, Holder: "#11"}); got == nudgeSignature([]trainNudge{{Base: "feat/x", PRs: []string{"11", "12"}}}, worker.LandGate{}) {
		t.Error("a gate state change must change the signature")
	}
}

// A policy, fill or store that fails to read holds the PR and reports the
// error, instead of falling back to a default that could let it merge (#5444).
func TestWaitingPRsWithStateHoldsOnFailedRead(t *testing.T) {
	for name, cfg := range map[string]string{
		"policy": `{"ship":{"review":"bogus"}}`,
		"fill":   `{"round":{"trainMax":"many"}}`,
		"store":  `{"round":{"support":"nowhere"}}`,
	} {
		t.Run(name, func(t *testing.T) {
			dir := nudgeProject(t, []string{"a/1-x"}, []string{"a/1-x"})
			os.WriteFile(filepath.Join(dir, ".rota", "config.json"), []byte(cfg), 0o644)
			addRegistryRows(t, dir, map[string][]map[string]any{
				"slots": {{"name": "a", "state": "done", "branch": "a/1-x", "pr": "#11"}},
			})
			got, err := waitingPRsWithState(&Ctx{Deps: testDeps(), ctx: context.Background()}, dir, roundtick.State{}, "")
			if err == nil {
				t.Fatalf("no error reported for a failed %s read", name)
			}
			if len(got) != 1 || got[0].Reviewed {
				t.Errorf("waiting = %+v, want the PR listed and held", got)
			}
		})
	}
}

func TestTrainNudgeSkipsUnusedBaseAndLandLock(t *testing.T) {
	dir := nudgeProject(t, []string{"a/1-x"}, []string{"a/1-x"})
	addRegistryRows(t, dir, map[string][]map[string]any{
		"slots": {{"name": "a", "state": "done", "branch": "a/1-x", "base": "cycle", "pr": "#11"}},
	})
	d := testDeps()
	run := d.Git
	var bases, common int
	d.Git = func(ctx context.Context, dir string, args ...string) (proc.Result, error) {
		if slices.Equal(args, []string{"rev-parse", "--git-common-dir"}) {
			common++
		}
		if slices.Equal(args, []string{"rev-parse", "--verify", "-q", "main"}) {
			bases++
		}
		return run(ctx, dir, args...)
	}
	c := &Ctx{Deps: d, ctx: context.Background()}
	waiting := waitingPRs(c, dir, "")
	if len(waiting) != 1 || waiting[0].Base != "cycle" || !waiting[0].Reviewed {
		t.Fatalf("waiting = %+v", waiting)
	}
	// A single reviewed PR below the train threshold needs no gate lookup.
	waitReads := common
	common = 0
	if got := readyTrainNudges(c, dir, ""); len(got) != 0 || common != waitReads || bases != 0 {
		t.Fatalf("nudges = %+v, common dir lookups = %d (waiting alone %d), default base lookups = %d", got, common, waitReads, bases)
	}
}

// The tick's readiness resolves the depth over the gate's span: a risky file
// that came in with origin/main asks for no review of this PR.
func TestWaitingPRsStaleLocalBase(t *testing.T) {
	repo, _ := reviewStaleBase(t)
	write(t, filepath.Join(repo, ".rota", "config.json"),
		`{"forge": {"provider": "github"}, "ship": {"review": {"default": "none"}}, "change": {"riskyPaths": ["basefile.txt"]}, "round": {"trainMax": 2}}`)
	addRegistryRows(t, repo, map[string][]map[string]any{
		"slots": {{"name": "a", "state": "done", "branch": "feat/r", "pr": "#9"}},
	})
	deps := testDeps()
	deps.TrackerOptions = []tracker.Option{tracker.WithExec(func(_ context.Context, cmd proc.Cmd) (proc.Result, error) {
		if len(cmd.Args) > 1 && cmd.Args[0] == "pr" && cmd.Args[1] == "view" {
			return proc.Result{Stdout: `{"headRefName":"feat/r","baseRefName":"main","state":"OPEN","body":""}`}, nil
		}
		return proc.Result{Stdout: stalePR}, nil
	}, func(n string) (string, error) { return "/fake/" + n, nil })}
	got := waitingPRs(&Ctx{Deps: deps, ctx: context.Background(), Stderr: io.Discard}, repo, "")
	if len(got) != 1 || !got[0].Reviewed || got[0].Base != "main" {
		t.Errorf("waiting = %+v, want #9 ready on main", got)
	}
}
