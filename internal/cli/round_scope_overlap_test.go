package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/l4ci/rota/internal/config"
	"github.com/l4ci/rota/internal/git"
	"github.com/l4ci/rota/internal/gittest"
	"github.com/l4ci/rota/internal/host"
	"github.com/l4ci/rota/internal/proc"
	"github.com/l4ci/rota/internal/rotastatetest"
	"github.com/l4ci/rota/internal/roundlease"
	"github.com/l4ci/rota/internal/tracker"
)

// scopeFx is an issues-backed repo where #1 is held by slot ben and #2 clashes
// with it on a declared scope only (`## Touches` names the same route, no file).
type scopeFx struct {
	root   string
	issues map[string]string
	deps   *Deps
	git    []string // git calls, in order
	prs    string   // the open PRs `gh pr list` answers, "" for none
}

// autopilotOn sets autonomy.level auto, which turns the round tick on.
func autopilotOn(t *testing.T, root string) {
	t.Helper()
	if _, err := config.Set(root, "autonomy.level", "auto"); err != nil {
		t.Fatal(err)
	}
}

func newScopeFx(t *testing.T, overlap string, extraCfg string) *scopeFx {
	t.Helper()
	root := gitRepo(t)
	write(t, filepath.Join(root, ".rota", "config.json"),
		`{"forge": {"provider": "github"}, "issues": {"source": "github"},"round":{"scope":"open","scopeOverlap":"`+overlap+`"`+extraCfg+`}}`)
	// The worker contract the brief points at lives in the fixture, so assign
	// never falls back to the skills installed under the developer's HOME.
	write(t, filepath.Join(root, "skills", "references", "worker-contract.md"), "contract")
	// dana is idle on her parked worktree; ben holds #1.
	wt := filepath.Join(t.TempDir(), "dana")
	gittest.Run(t, root, "worktree", "add", "-q", "-b", "park/dana", wt)
	write(t, filepath.Join(root, ".rota", "workers.json"),
		`{"architectureReview":{"at":"2020-01-01T00:00:00Z"},"slots":[{"name":"ben","task":"1","branch":"ben/1-holder"},{"name":"dana","branch":"park/dana","base":"feat/x","worktree":"`+wt+`"}]}`)
	body := "## Acceptance\\n- [ ] x\\n\\n## Touches\\n- POST /items\\n"
	issue := func(n int, title string) string {
		return fmt.Sprintf(`{"number":%d,"title":%q,"body":"%s","labels":[],"state":"OPEN"}`, n, title, body)
	}
	// 3..5 answer `issue view` only (round assign --bundle members); the list stays 1 and 2.
	issues := map[string]string{"1": issue(1, "Holder"), "2": issue(2, "Candidate"), "3": issue(3, "Member three"), "4": issue(4, "Member four"), "5": issue(5, "Member five")}
	comments := map[int][]string{}
	labels := map[int][]string{}
	assignees := map[int][]string{}
	fx := &scopeFx{root: root, issues: issues}
	deps := testDeps()
	deps.TrackerOptions = []tracker.Option{tracker.WithExec(func(_ context.Context, cmd proc.Cmd) (proc.Result, error) {
		joined := strings.Join(cmd.Args, " ")
		switch {
		case len(cmd.Args) > 1 && cmd.Args[0] == "api" && cmd.Args[1] == "user":
			return proc.Result{Stdout: `{"login":"fake-user"}`}, nil
		case len(cmd.Args) > 3 && cmd.Args[0] == "api" && cmd.Args[1] == "-X" && cmd.Args[2] == "POST" && strings.HasSuffix(cmd.Args[3], "/assignees"):
			var n int
			fmt.Sscanf(cmd.Args[3], "repos/{owner}/{repo}/issues/%d/assignees", &n)
			var in struct{ Assignees []string }
			_ = json.Unmarshal(cmd.Stdin, &in)
			for _, name := range in.Assignees {
				if !slices.Contains(assignees[n], name) {
					assignees[n] = append(assignees[n], name)
				}
			}
			return proc.Result{Stdout: "{}"}, nil
		case len(cmd.Args) > 3 && cmd.Args[0] == "api" && cmd.Args[1] == "-X" && (cmd.Args[2] == "POST" || cmd.Args[2] == "DELETE") && strings.Contains(cmd.Args[3], "/labels"):
			// Labels change one by one, and the read-back sees them.
			var n int
			fmt.Sscanf(cmd.Args[3], "repos/{owner}/{repo}/issues/%d/labels", &n)
			if cmd.Args[2] == "DELETE" {
				drop := cmd.Args[3][strings.LastIndex(cmd.Args[3], "/")+1:]
				labels[n] = slices.DeleteFunc(labels[n], func(l string) bool { return l == drop })
			} else {
				var in struct{ Labels []string }
				_ = json.Unmarshal(cmd.Stdin, &in)
				labels[n] = append(labels[n], in.Labels...)
			}
			return proc.Result{Stdout: "[]"}, nil
		case len(cmd.Args) == 3 && cmd.Args[0] == "api" && strings.HasPrefix(cmd.Args[1], "repos/{owner}/{repo}/issues/") && !strings.Contains(cmd.Args[1][len("repos/{owner}/{repo}/issues/"):], "/"):
			var n int
			fmt.Sscanf(cmd.Args[1], "repos/{owner}/{repo}/issues/%d", &n)
			ls := []string{}
			for _, l := range labels[n] {
				ls = append(ls, fmt.Sprintf(`{"name":%q}`, l))
			}
			as := []string{}
			for _, name := range assignees[n] {
				as = append(as, fmt.Sprintf(`{"login":%q}`, name))
			}
			return proc.Result{Stdout: fmt.Sprintf(`{"number":%d,"title":"t","body":"","labels":[%s],"assignees":[%s],"state":"open"}`, n, strings.Join(ls, ","), strings.Join(as, ","))}, nil
		case len(cmd.Args) > 2 && cmd.Args[0] == "api" && cmd.Args[1] == "-X" && cmd.Args[2] == "POST":
			// A posted comment is visible to the next read, as on a real forge.
			var n int
			fmt.Sscanf(cmd.Args[3], "repos/{owner}/{repo}/issues/%d/comments", &n)
			id := len(comments[n]) + 100
			cm, _ := json.Marshal(map[string]any{"id": id, "body": strings.TrimPrefix(cmd.Args[5], "body="), "created_at": "2026-01-01T00:00:00Z"})
			comments[n] = append(comments[n], string(cm))
			return proc.Result{Stdout: fmt.Sprintf(`{"id":%d}`, id)}, nil
		case len(cmd.Args) > 1 && cmd.Args[0] == "api" && strings.HasSuffix(cmd.Args[1], "/comments") || len(cmd.Args) > 2 && cmd.Args[0] == "api" && strings.HasSuffix(cmd.Args[len(cmd.Args)-2], "/comments"):
			var n int
			for _, a := range cmd.Args {
				fmt.Sscanf(a, "repos/{owner}/{repo}/issues/%d/comments", &n)
			}
			return proc.Result{Stdout: "[" + strings.Join(comments[n], ",") + "]"}, nil
		case len(cmd.Args) > 1 && cmd.Args[0] == "issue" && cmd.Args[1] == "list" && strings.Contains(joined, "--state closed"):
			return proc.Result{Stdout: `[{"number":9,"title":"done","state":"CLOSED","labels":[],"closedAt":"2999-01-01T00:00:00Z"}]`}, nil
		case len(cmd.Args) > 1 && cmd.Args[0] == "issue" && cmd.Args[1] == "list":
			return proc.Result{Stdout: "[" + issues["1"] + "," + issues["2"] + "]"}, nil
		case len(cmd.Args) > 2 && cmd.Args[0] == "issue" && cmd.Args[1] == "view":
			return proc.Result{Stdout: issues[cmd.Args[2]]}, nil
		case strings.HasPrefix(joined, "pr list --state open") && fx.prs != "":
			return proc.Result{Stdout: fx.prs}, nil
		}
		return proc.Result{Stdout: "[]"}, nil
	}, func(n string) (string, error) { return "/fake/" + n, nil })}
	// The test process is the orchestrator: a fake process table holds the lease.
	le := roundlease.DefaultEnv()
	le.Alive = func(p int) bool { return p == scopePID }
	le.StartTime = func(p int) (uint64, bool) { return 99, p == scopePID }
	cd, err := rotastatetest.CommonDir(root)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := le.Acquire(cd, root, roundlease.Holder{PID: scopePID, Start: 99}, 1); err != nil {
		t.Fatal(err)
	}
	realGit := deps.Git
	deps.Git = func(ctx context.Context, dir string, args ...string) (git.Result, error) {
		fx.git = append(fx.git, strings.Join(args, " "))
		return realGit(ctx, dir, args...)
	}
	h := &cliHost{inSession: true}
	deps.Host = func(host.Kind) host.Host { return h }
	useHost(deps, h)
	deps.LeaseEnv = func() roundlease.Env { return le }
	fx.deps = deps
	return fx
}

const scopePID = 4242

// ready2 is whether `round candidates` reports #2 as ready.
func (f *scopeFx) ready2(t *testing.T) bool {
	t.Helper()
	code, out, errOut := rotaInWith(t, f.deps, f.root, "--json", "round", "candidates")
	if code != 0 {
		t.Fatalf("candidates exit %d: %s %s", code, out, errOut)
	}
	cs, _ := data(t, out)["candidates"].([]any)
	for _, c := range cs {
		m := c.(map[string]any)
		if m["id"] == "2" {
			return m["ready"] == true
		}
	}
	t.Fatalf("#2 is not a candidate: %s", out)
	return false
}

func TestScopeOverlapReachesRoundCandidates(t *testing.T) {
	if !newScopeFx(t, "warn", "").ready2(t) {
		t.Error("warn: a scope-only clash leaves #2 ready")
	}
	if newScopeFx(t, "block", "").ready2(t) {
		t.Error("block: a scope-only clash must make #2 not ready")
	}
}

// The architecture counter reads the candidates it is given: with an idle slot,
// a closed item since the last review and no ready candidate, a review is due.
func TestScopeOverlapReachesRoundArchitecture(t *testing.T) {
	trigger := func(overlap string) any {
		f := newScopeFx(t, overlap, `,"architectureIdleMinItems":0`)
		code, out, errOut := rotaInWith(t, f.deps, f.root, "--json", "round", "architecture", "--check")
		if code != 0 {
			t.Fatalf("architecture exit %d: %s %s", code, out, errOut)
		}
		return data(t, out)["trigger"]
	}
	if got := trigger("warn"); got != nil {
		t.Errorf("warn: #2 is ready, so no queue-empty review: trigger %v", got)
	}
	if got := trigger("block"); got != "queue-empty" {
		t.Errorf("block: #2 is not ready, so the idle slot gets a review: trigger %v", got)
	}
}

// Under warn a scope-only clash does not stop `round assign`, but it must be
// said on stderr, naming the holder and the shared scope.
func TestRoundAssignWarnsEachScopeOverlap(t *testing.T) {
	f := newScopeFx(t, "warn", "")
	code, out, errOut := rotaInWith(t, f.deps, f.root, "--json", "round", "assign", "2", "--agent", "dana", "--check-only", "--holder-pid", "4242")
	if code != 0 {
		t.Fatalf("assign --check-only exit %d: %s %s", code, out, errOut)
	}
	for _, want := range []string{"overlaps #1", "scopes post /items"} {
		if !strings.Contains(errOut, want) {
			t.Errorf("stderr lacks %q:\n%s", want, errOut)
		}
	}
}

// An autopilot assign under warn goes ahead despite a scope clash, and says
// which item it overlaps; under block the tick leaves #2 unassigned.
func TestRoundTickWarnsEachScopeOverlap(t *testing.T) {
	f := newScopeFx(t, "warn", "")
	autopilotOn(t, f.root)
	code, out, errOut := rotaInWith(t, f.deps, f.root, "--json", "round", "tick", "--holder-pid", "4242")
	if code != 0 || !strings.Contains(out, `"action": "assign", "target": "2"`) {
		t.Fatalf("tick should assign #2 under warn: %d %s %s", code, out, errOut)
	}
	for _, want := range []string{"#2 overlaps #1", "scopes post /items"} {
		if !strings.Contains(errOut, want) {
			t.Errorf("stderr lacks %q:\n%s", want, errOut)
		}
	}
}

// Under block the tick's candidate list already shows #2 as not ready, so no
// assign is attempted at all. Assign refuses the same clash on its own, so the
// outcome alone cannot tell the two apart; an attempt shows as the lease
// check Assign opens with (`git rev-parse --git-common-dir` through Deps.Git).
// Forge calls and workers.json are identical with and without the tick's
// BlockScopeOverlap wiring (Assign refuses block and the tick swallows it), so the
// lease check is the one signal that separates them; dropping the wiring at
// round_tick.go fails this test.
func TestRoundTickBlocksScopeOverlap(t *testing.T) {
	attempts := func(overlap string) int {
		f := newScopeFx(t, overlap, "")
		autopilotOn(t, f.root)
		code, out, errOut := rotaInWith(t, f.deps, f.root, "--json", "round", "tick", "--holder-pid", "4242")
		if code != 0 {
			t.Fatalf("tick exit %d: %s %s", code, out, errOut)
		}
		n := 0
		for _, g := range f.git {
			if g == "rev-parse --git-common-dir" {
				n++
			}
		}
		return n
	}
	warn, block := attempts("warn"), attempts("block")
	if block >= warn {
		t.Errorf("block: #2 is not ready, so the tick must make fewer assign attempts than under warn (block %d, warn %d)", block, warn)
	}
}

// `round start` lists the candidates it leaves behind with the round's overlap mode.
func TestScopeOverlapReachesRoundStart(t *testing.T) {
	ready := func(overlap string) bool {
		f := newScopeFx(t, overlap, "")
		code, out, errOut := rotaInWith(t, f.deps, f.root, "--json", "round", "start", "--holder-pid", "4242", "--slots", "2", "--base", "feat/x")
		if code != 0 {
			t.Fatalf("start exit %d: %s %s", code, out, errOut)
		}
		code, text, errOut := rotaInWith(t, f.deps, f.root, "round", "start", "--holder-pid", "4242", "--slots", "2", "--base", "feat/x")
		if code != 0 {
			t.Fatalf("start text exit %d: %s %s", code, text, errOut)
		}
		// NotReady already includes the overlap; only a ready row needs it appended.
		warning := "overlaps #1 (ben): scopes post /items"
		wantReadyWarning := overlap == "warn"
		if strings.Count(text, warning) != 1 || strings.Contains(text, "; "+warning+"\tCandidate") != wantReadyWarning {
			t.Errorf("%s: overlap warning must appear once, appended only when ready:\n%s", overlap, text)
		}
		cs, _ := data(t, out)["candidates"].([]any)
		for _, c := range cs {
			if m := c.(map[string]any); m["id"] == "2" {
				return m["ready"] == true
			}
		}
		t.Fatalf("#2 is not a candidate: %s", out)
		return false
	}
	if !ready("warn") {
		t.Error("warn: #2 stays ready")
	}
	if ready("block") {
		t.Error("block: #2 must not be ready")
	}
}
