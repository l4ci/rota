package cli

import (
	"context"
	"fmt"
	"github.com/l4ci/rota/internal/tracker"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/l4ci/rota/internal/backlog"
	"github.com/l4ci/rota/internal/backlog/trackertest"
	"github.com/l4ci/rota/internal/gittest"
)

// umbrellaProject is an issue-mode umbrella with git sub-repos web and api and
// one fake tracker each, served by the injected NewTracker (keyed by the
// directory the tracker is built for).
func umbrellaProject(t *testing.T) (root string, deps *Deps, fakes map[string]*trackertest.Fake, built map[string]int) {
	t.Helper()
	root = trackerProject(t, `{"forge": {"provider": "github"}, "issues": {"source": "github", "homeRepo": "web"}}`)
	root, _ = filepath.EvalSymlinks(root)
	fakes = map[string]*trackertest.Fake{
		"web": {Issues: []backlog.Issue{
			{Key: tracker.NumKey(1), Title: "Web feat", Labels: []string{"type:feature"}, State: "open"},
			{Key: tracker.NumKey(2), Title: "Web bug", Labels: []string{"type:bug"}, State: "open"},
			{Key: tracker.NumKey(9), Title: "M07 — Title", Labels: []string{"milestone-tracker"}, State: "open"},
		}, Milestones: []string{"M07 — Title"}},
		"api": {Issues: []backlog.Issue{
			{Key: tracker.NumKey(1), Title: "Api feat", Labels: []string{"type:feature"}, State: "open"},
		}},
	}
	built = map[string]int{}
	var reg []string
	for _, name := range []string{"web", "api"} {
		dir := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Join(dir, "src"), 0o755); err != nil {
			t.Fatal(err)
		}
		gittest.Init(t, dir, "main")
		reg = append(reg, `{"name": "`+name+`", "path": "`+name+`"}`)
	}
	if err := os.WriteFile(filepath.Join(root, ".rota", "repos.json"), []byte(`{"repos": [`+strings.Join(reg, ",")+`]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	deps = testDeps()
	deps.NewTracker = func(_ context.Context, dir string, _ any) (backlog.Tracker, error) {
		name := filepath.Base(dir)
		built[name]++
		return fakes[name], nil
	}
	return root, deps, fakes, built
}

func TestUmbrellaIssueRefs(t *testing.T) {
	root, deps, _, built := umbrellaProject(t)
	code, env, stderr := rotaRunWith(t, deps, "--json", "-C", root, "item", "field", "get", "api:F1", "--name", "title")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, stderr)
	}
	d := issueData(t, env)
	if issueGet(d, "id") != "api:1" || issueGet(d, "type") != "F" || issueGet(d, "value") != "Api feat" {
		t.Errorf("data %v", d)
	}
	if built["web"] != 0 {
		t.Errorf("a qualified ref built web's tracker: %v", built)
	}
	// bare and ambiguous
	code, _, stderr = rotaRunWith(t, deps, "--json", "-C", root, "item", "field", "get", "F1", "--name", "title")
	if code != ExitUsage || !strings.Contains(stderr, "web:1, api:1") {
		t.Errorf("ambiguous: exit %d, %s", code, stderr)
	}
	code, env, _ = rotaRunWith(t, deps, "--json", "-C", root, "item", "field", "get", "B2", "--name", "title")
	if code != 0 || issueGet(issueData(t, env), "id") != "web:2" {
		t.Errorf("unique bare: exit %d %v", code, env)
	}
	for _, ref := range []string{"nope:F1", "api:99", "F99"} {
		if code, _, _ := rotaRunWith(t, deps, "--json", "-C", root, "item", "field", "get", ref, "--name", "title"); code != ExitResolution {
			t.Errorf("%s: exit %d, want 3", ref, code)
		}
	}
}

func TestUmbrellaRepoFlagNarrows(t *testing.T) {
	root, deps, _, _ := umbrellaProject(t)
	code, env, stderr := rotaRunWith(t, deps, "--json", "-C", root, "item", "field", "get", "F1", "--name", "title", "--repo", "web")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, stderr)
	}
	if d := issueData(t, env); issueGet(d, "id") != "web:1" || issueGet(d, "value") != "Web feat" {
		t.Errorf("data %v", d)
	}
	if code, _, _ := rotaRunWith(t, deps, "--json", "-C", root, "item", "field", "get", "B2", "--name", "title", "--repo", "api"); code != ExitResolution {
		t.Errorf("web's B2 outside --repo api: exit %d, want 3", code)
	}
	if code, _, _ := rotaRunWith(t, deps, "--json", "-C", root, "item", "field", "get", "F1", "--name", "title", "--repo", "nope"); code != ExitResolution {
		t.Errorf("unregistered --repo: exit %d, want 3", code)
	}
}

func TestUmbrellaCreateTarget(t *testing.T) {
	root, deps, fakes, built := umbrellaProject(t)
	create := func(root, title string, extra ...string) (int, string, string) {
		args := append([]string{"--json", "-C", root, "item", "create", "--kind", "tasks", "--title", title}, extra...)
		code, env, stderr := rotaRunWith(t, deps, args...)
		id := ""
		if code == 0 {
			id, _ = issueGet(issueData(t, env), "id").(string)
		}
		return code, id, stderr
	}
	for _, c := range []struct {
		name  string
		cwd   string
		extra []string
		want  int
		id    string
	}{
		{"repos field", "", []string{"--repos", "api"}, 0, "api:2"},
		{"repo flag", "", []string{"--repo", "web"}, 0, "web:10"},
		{"cwd", "web", nil, 0, "web:11"},
		{"deep cwd", "api/src", nil, 0, "api:3"},
		{"field wins over cwd", "web", []string{"--repos", "api"}, 0, "api:4"},
		{"no target", "", nil, ExitResolution, ""},
		{"several", "", []string{"--repos", "web,api"}, ExitUsage, ""},
		{"unknown repo", "", []string{"--repos", "nope"}, ExitResolution, ""},
		{"flag and field differ", "", []string{"--repo", "web", "--repos", "api"}, ExitUsage, ""},
		{"unregistered flag", "", []string{"--repo", "nope"}, ExitResolution, ""},
	} {
		dir := filepath.Join(root, c.cwd)
		code, id, stderr := create(dir, "New "+c.name, c.extra...)
		if code != c.want || id != c.id {
			t.Errorf("%s: exit %d id %q (%s), want %d %q", c.name, code, id, strings.TrimSpace(stderr), c.want, c.id)
		}
	}
	if len(fakes["web"].Issues) != 5 || len(fakes["api"].Issues) != 4 {
		t.Errorf("stores: web %d, api %d", len(fakes["web"].Issues), len(fakes["api"].Issues))
	}
	_ = built
}

// The repeat guard keys on (target, title): the same title to two sub-repos is
// two items, the same title to one sub-repo again is a re-run (#2644).
func TestUmbrellaCreateGuardIsPerTarget(t *testing.T) {
	root, deps, fakes, _ := umbrellaProject(t)
	create := func(repo string) (int, string) {
		code, _, stderr := rotaRunWith(t, deps, "--json", "-C", root, "item", "create", "--kind", "tasks",
			"--title", "Shared title here", "--repo", repo)
		return code, stderr
	}
	before := len(fakes["web"].Issues) + len(fakes["api"].Issues)
	if code, e := create("web"); code != 0 {
		t.Fatalf("web: exit %d: %s", code, e)
	}
	if code, e := create("api"); code != 0 {
		t.Fatalf("same title, other target: exit %d: %s", code, e)
	}
	if code, _ := create("api"); code != ExitRefused {
		t.Errorf("same title, same target: exit %d, want %d", code, ExitRefused)
	}
	if n := len(fakes["web"].Issues) + len(fakes["api"].Issues); n != before+2 {
		t.Errorf("filed %d, want 2", n-before)
	}
	// A batch is checked per record's own target too.
	b := guardBatch(t, `[{"kind":"tasks","title":"Fresh other title","repos":"web"},{"kind":"tasks","title":"Shared title here","repos":"web"}]`)
	if code, _, e := rotaRunWith(t, deps, "--json", "-C", root, "item", "create", "--batch-file", b); code != ExitRefused {
		t.Errorf("batch repeat to web: exit %d, want %d: %s", code, ExitRefused, e)
	}
	if n := len(fakes["web"].Issues) + len(fakes["api"].Issues); n != before+2 {
		t.Errorf("refused batch filed something: %d", n-before)
	}
}

func TestUmbrellaFileModeKeepsOneBacklog(t *testing.T) {
	root := trackerProject(t, "")
	os.WriteFile(filepath.Join(root, ".rota", "repos.json"), []byte(`{"repos": [{"name": "web", "path": "web"}]}`), 0o644)
	if code, env, stderr := rotaRun(t, "--json", "-C", root, "item", "create", "--kind", "bugs", "--title", "Umbrella bug", "--repos", "web", "--repo", "web"); code != 0 {
		t.Fatalf("exit %d: %s %v", code, stderr, env)
	}
	b, _ := os.ReadFile(filepath.Join(root, ".rota", "BACKLOG.md"))
	if !strings.Contains(string(b), "Umbrella bug.** Repos: web") {
		t.Errorf("BACKLOG.md:\n%s", b)
	}
	if code, _, _ := rotaRun(t, "--json", "-C", root, "item", "complete", "B01", "--commit", "abc1234", "--no-proof", "--repo", "nope"); code != ExitResolution {
		t.Errorf("unregistered --repo: exit %d, want 3", code)
	}
}

func TestUmbrellaFileOnlyVerbsRefused(t *testing.T) {
	root, deps, _, built := umbrellaProject(t)
	for _, argv := range [][]string{{"id", "next", "--kind", "bugs"}, {"item", "rm", "web:F1"}, {"backlog", "archive"}} {
		if code, env, _ := rotaRunWith(t, deps, append([]string{"--json", "-C", root}, argv...)...); code != ExitRefused || env["ok"] != false {
			t.Errorf("%v: exit %d", argv, code)
		}
	}
	if len(built) != 0 {
		t.Errorf("a refused verb built trackers: %v", built)
	}
}

func TestUmbrellaBacklogListQualifiesIDs(t *testing.T) {
	root, deps, _, _ := umbrellaProject(t)
	code, env, stderr := rotaRunWith(t, deps, "--json", "-C", root, "backlog", "list")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, stderr)
	}
	d := issueData(t, env)
	var ids []string
	for _, k := range []string{"bugs", "features", "tasks"} {
		rows, _ := issueGet(d, k).([]any)
		for _, r := range rows {
			o := r.(interface{ Get(string) (any, bool) })
			v, _ := o.Get("id")
			ids = append(ids, v.(string))
		}
	}
	if got := strings.Join(ids, " "); got != "web:2 web:1 api:1" {
		t.Errorf("ids %q", got)
	}
	code, env, _ = rotaRunWith(t, deps, "--json", "-C", root, "backlog", "list", "--repo", "api")
	if code != 0 || len(issueGet(issueData(t, env), "features").([]any)) != 1 {
		t.Errorf("--repo api: exit %d %v", code, env)
	}
}

// milestoneUmbrella is umbrellaProject on milestone-capable trackers, with M07
// native in both sub-repos and one open M07 item, api#5, outside the home repo.
func milestoneUmbrella(t *testing.T) (root string, deps *Deps, subs map[string]*trackertest.MS) {
	t.Helper()
	root, deps, fakes, _ := umbrellaProject(t)
	fakes["api"].Milestones = []string{"M07 — Title"}
	fakes["api"].Issues = append(fakes["api"].Issues, backlog.Issue{Key: tracker.NumKey(5), Title: "Api M07 feat",
		Labels: []string{"type:feature"}, Milestone: "M07 — Title", State: "open"})
	subs = map[string]*trackertest.MS{}
	for name, f := range fakes {
		subs[name] = &trackertest.MS{Fake: f, Native: []tracker.Milestone{{Number: 1, Title: "M07 — Title", State: "open"}}}
	}
	deps.NewTracker = func(_ context.Context, dir string, _ any) (backlog.Tracker, error) {
		return subs[filepath.Base(dir)], nil
	}
	return root, deps, subs
}

// A milestone spans every sub-repo and its status write closes the native
// milestone in each, so the audit covers them all from any directory.
func TestUmbrellaShipAuditCoversEverySubRepo(t *testing.T) {
	for _, cwd := range []string{"", "web"} {
		root, deps, subs := milestoneUmbrella(t)
		code, env, stderr := rotaRunWith(t, deps, "--json", "-C", filepath.Join(root, cwd), "milestone", "status", "M07", "--to", "shipped")
		if code != ExitRefused {
			t.Fatalf("in %q: exit %d, want %d: %s", cwd, code, ExitRefused, stderr)
		}
		if open, _ := issueGet(issueData(t, env), "open").([]any); len(open) != 1 || open[0] != "api:5" {
			t.Errorf("in %q: open %v, want [api:5]", cwd, open)
		}
		if subs["api"].Native[0].State != "open" {
			t.Errorf("in %q: a refused ship closed api's native milestone", cwd)
		}
	}
}

func TestUmbrellaArchiveUntagsEverySubRepo(t *testing.T) {
	root, deps, subs := milestoneUmbrella(t)
	if code, _, stderr := rotaRunWith(t, deps, "--json", "-C", filepath.Join(root, "web"), "milestone", "status", "M07", "--to", "archived"); code != 0 {
		t.Fatalf("exit %d: %s", code, stderr)
	}
	for _, is := range subs["api"].Issues {
		if is.Milestone != "" {
			t.Errorf("api#%s keeps milestone %q", is.Key, is.Milestone)
		}
	}
}

// The ID item create prints names the item in every plan and design verb too,
// also where the bare number is ambiguous.
func TestUmbrellaPlanAndDesignTakeQualifiedIDs(t *testing.T) {
	const acceptance = "## Acceptance\n\n- [ ] AC-1: export records parse\n- [ ] AC-2: export records print\n"
	for _, ref := range []string{"api:1", "api:F1", "api#1"} {
		t.Run(ref, func(t *testing.T) {
			root, deps, fakes, _ := umbrellaProject(t)
			fakes["api"].Issues[0].Body = acceptance
			web := fmt.Sprintf("%+v", fakes["web"].Issues)
			run := func(want int, argv ...string) string {
				t.Helper()
				return fmt.Sprint(runOKWith(t, deps, root, want, argv...))
			}
			run(0, "design", "add", ref, "--title", "Export design")
			run(ExitRefused, "design", "add", "api:1", "--title", "Export design")
			run(0, "design", "put", ref, "--body-file", bodyFile(t, "# Export design text\n"))
			if d := runOKWith(t, deps, root, 0, "design", "show", ref); get(d, "id") != "api:1" || get(d, "body") != "# Export design text\n" {
				t.Errorf("design show: %v", d)
			}

			run(0, "plan", "add", ref, "--title", "Export plan", "--design", ref)
			run(ExitRefused, "plan", "add", "api:1", "--title", "Export plan")
			if d := runOKWith(t, deps, root, 0, "plan", "show", ref); !strings.Contains(fmt.Sprint(get(d, "body")), "design: note:api:1:design\n") {
				t.Errorf("plan show: %v", d)
			}
			run(0, "plan", "put", ref, "--body-file", bodyFile(t, splitPlan))
			run(0, "plan", "check", ref)
			run(0, "proof", "add", ref, "--check", "go test", "--result", "PASS", "--evidence", "ok", "--sha", "abc1234")
			if d := runOKWith(t, deps, root, 0, "plan", "pass", ref, "AC-1", "--proof", "abc1234:go test"); get(d, "item") != "api:1" {
				t.Errorf("plan pass: %v", d)
			}
			run(0, "plan", "rm", ref)
			run(ExitResolution, "plan", "show", ref)
			run(0, "design", "rm", ref)
			if got := fmt.Sprintf("%+v", fakes["web"].Issues); got != web {
				t.Errorf("web's item 1 changed:\n%s\nwas\n%s", got, web)
			}
		})
	}
	root, deps, _, _ := umbrellaProject(t)
	for ref, want := range map[string]int{"nope:1": ExitResolution, " api:1": ExitUsage, "api: 1": ExitUsage, "api:x": ExitUsage} {
		runOKWith(t, deps, root, want, "plan", "show", ref)
		runOKWith(t, deps, root, want, "design", "show", ref)
	}
}

// The ID item create prints is what the next create takes as --depends-on. It
// is stored as #N, the form readiness reads; another sub-repo's item is refused.
func TestUmbrellaCreateDependsOnPrintedID(t *testing.T) {
	root, deps, fakes, _ := umbrellaProject(t)
	create := func(want int, dir string, extra ...string) (string, string) {
		t.Helper()
		code, env, stderr := rotaRunWith(t, deps, append([]string{"--json", "-C", filepath.Join(root, dir), "item", "create"}, extra...)...)
		if code != want {
			t.Fatalf("%v: exit %d, want %d: %s", extra, code, want, stderr)
		}
		if code != 0 {
			return "", stderr
		}
		id, _ := issueGet(issueData(t, env), "id").(string)
		return id, stderr
	}
	body := func() string { is := fakes["api"].Issues; return is[len(is)-1].Body }
	first, _ := create(0, "api", "--kind", "features", "--title", "Api export here")
	if first != "api:2" {
		t.Fatalf("first id %q", first)
	}
	create(0, "api", "--kind", "tasks", "--title", "Follow the export", "--depends-on", first+", api#1 #1")
	if want := "## Depends on\n\n- #2\n- #1\n- #1"; !strings.Contains(body(), want) {
		t.Errorf("body %q, want %q", body(), want)
	}
	create(0, "", "--kind", "tasks", "--title", "Follow from the root", "--repos", "api", "--depends-on", first)
	if !strings.Contains(body(), "- #2") {
		t.Errorf("body from the root %q", body())
	}
	create(0, "", "--batch-file", guardBatch(t, `[{"kind":"tasks","title":"Batch follows the export","repos":"api","dependsOn":"api:2"}]`))
	if !strings.Contains(body(), "- #2") {
		t.Errorf("batch body %q", body())
	}

	web, api := len(fakes["web"].Issues), len(fakes["api"].Issues)
	if _, stderr := create(ExitUsage, "web", "--kind", "tasks", "--title", "Web follows the api", "--depends-on", first); !strings.Contains(stderr, "--related") {
		t.Errorf("cross-repo refusal names no way out: %s", stderr)
	}
	if len(fakes["web"].Issues) != web || len(fakes["api"].Issues) != api {
		t.Error("a refused dependency filed an item")
	}
}

// Two spellings of one item are one note, so their writers must meet on one
// lock: the lockfiles left behind name the item once per note kind.
func TestUmbrellaNoteLocksUseTheResolvedID(t *testing.T) {
	root, deps, _, _ := umbrellaProject(t)
	api := filepath.Join(root, "api")
	write := func(dir, ref string) {
		t.Helper()
		runOKWith(t, deps, dir, 0, "design", "put", ref, "--body-file", bodyFile(t, "# Design via "+ref+"\n"))
		runOKWith(t, deps, dir, 0, "plan", "put", ref, "--body-file", bodyFile(t, "# Plan via "+ref+"\n"))
		runOKWith(t, deps, dir, 0, "proof", "add", ref, "--check", "via "+ref, "--result", "PASS", "--evidence", "ok", "--sha", "abc1234")
	}
	runOKWith(t, deps, root, 0, "design", "add", "api:1", "--title", "Export design")
	runOKWith(t, deps, root, 0, "plan", "add", "api:1", "--title", "Export plan")
	write(root, "api:1")
	write(root, "api:F1")
	write(api, "1")
	write(api, "#1")

	locks, err := filepath.Glob(filepath.Join(itemNoteLockDir(&Ctx{Deps: deps}, root), "*.notes*"))
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, l := range locks {
		names = append(names, strings.TrimSuffix(filepath.Base(l), ".lock"))
	}
	if got := strings.Join(names, " "); got != "design-api:1.notes plan-api:1.notes proof-api:1.notes" {
		t.Errorf("lockfiles %q", got)
	}
}
