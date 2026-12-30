package worker

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/l4ci/rota/internal/gittest"
	"github.com/l4ci/rota/internal/landing"
	"github.com/l4ci/rota/internal/verdict"
)

// nestedWorld is newWorld with the project in the subfolder app of the
// repository: w.dir is the project root, and pkg.txt is tracked there only.
func nestedWorld(t *testing.T, cfg string) *world {
	t.Helper()
	w := newWorld(t, "")
	if err := os.RemoveAll(filepath.Join(w.dir, ".rota")); err != nil {
		t.Fatal(err)
	}
	w.dir = filepath.Join(w.dir, "app")
	if err := os.MkdirAll(filepath.Join(w.dir, ".rota"), 0o755); err != nil {
		t.Fatal(err)
	}
	trainWrite(t, w, "pkg.txt", "pkg")
	w.setConfig(cfg)
	return w
}

// nestedSlots cuts one slot branch per name, each with a tracked app/<name>.txt
// and the extra files.
func nestedSlots(t *testing.T, w *world, extra map[string]string, names ...string) {
	t.Helper()
	var slots []string
	for _, n := range names {
		gittest.Run(t, w.dir, "checkout", "-q", "-b", n, "main")
		trainWrite(t, w, n+".txt", n)
		for f, body := range extra {
			trainWrite(t, w, f, body)
		}
		gittest.Run(t, w.dir, "checkout", "-q", "main")
		slots = append(slots, fmt.Sprintf(`{"name":%q,"branch":%q,"task":"B01"}`, n, n))
	}
	if err := os.WriteFile(filepath.Join(w.dir, ".rota", "workers.json"), []byte(`{"slots":[`+strings.Join(slots, ",")+`]}`), 0o644); err != nil {
		t.Fatal(err)
	}
}

// The gate and the train run every command where `rota test run` runs it: in
// the project folder, here of the scratch tree.
func TestNestedProjectVerifiesInItsFolder(t *testing.T) {
	const vacuous = `"vacuousCheck":true,"filePattern":"\\.test$|_test\\.go$"`
	for _, tc := range []struct {
		name, tests, note string
		extra             map[string]string
		item              string
	}{
		{name: "full and e2e", tests: `"full":["test -f pkg.txt && test -f w1.txt"],"e2e":["test -f pkg.txt"]`},
		{name: "small files", tests: `"full":["false"],"small":["ls {files}"]`, note: "ran test.small"},
		{name: "small with a file outside", tests: `"full":["true"],"small":["false {files}"]`, extra: map[string]string{"../other.txt": "x"}},
		{name: "vacuous files", tests: `"full":["true"],` + vacuous + `,"vacuousCommand":"sh {files}"`,
			extra: map[string]string{"w.test": "test -f w1.txt"}, note: "VACUOUS-PASS"},
		{name: "vacuous packages", tests: `"full":["true"],` + vacuous + `,"vacuousCommand":"ls {packages}/w_test.go && test -f w1.txt # {tests}"`,
			extra: map[string]string{"w_test.go": "package w\n\nfunc TestW() {}"}, note: "VACUOUS-PASS"},
		{name: "try it", tests: `"full":["true"]`, item: "## Try it\n\n- test -f pkg.txt\n", note: "PASS, 1 Try it step"},
	} {
		for _, verb := range []string{"gate", "train"} {
			t.Run(tc.name+" "+verb, func(t *testing.T) {
				w := nestedWorld(t, `{"issues":{"source":"file"},"change":{"smallBelow":100,"smallPaths":["**"]},"test":{`+tc.tests+`}}`)
				nestedSlots(t, w, tc.extra, "w1")
				var item func(string) (string, bool, error)
				if tc.item != "" {
					item = func(string) (string, bool, error) { return tc.item, true, nil }
				}
				var v, msg string
				var notes []string
				if verb == "gate" {
					res, err := w.gate(false, GateOpts{ItemBody: item})
					if err != nil {
						t.Fatal(err)
					}
					v, msg, notes = res.Verdict, res.Err, res.Notes
				} else {
					res, err := w.train(TrainOpts{Targets: []string{"w1"}, ItemBody: item})
					if err != nil {
						t.Fatal(err)
					}
					v, msg, notes = res.Verdict, res.Err, res.Notes
				}
				if v != landing.GatePass || !strings.Contains(strings.Join(notes, "\n"), tc.note) {
					t.Fatalf("verdict %s, want pass with note %q: %s\nnotes %v", v, tc.note, msg, notes)
				}
				if !w.onMain("w1.txt") {
					t.Error("the branch did not land")
				}
				// The one worktree listed is the main checkout: w.dir is below it.
				if trees := w.scratchTrees(); len(trees) != 1 {
					t.Errorf("scratch trees left: %v", trees)
				}
			})
		}
	}
}

// The alone-runs that tell an interaction from a culprit run in the project
// folder too.
func TestNestedProjectTrainClassifiesInItsFolder(t *testing.T) {
	w := nestedWorld(t, `{"test":{"full":["test -f pkg.txt && ! { test -f b1.txt && test -f b2.txt; }"]}}`)
	nestedSlots(t, w, nil, "b1", "b2")
	res, err := w.train(TrainOpts{Targets: []string{"b1", "b2"}, Order: []string{"b1", "b2"}})
	if err != nil || len(res.Interaction) != 2 {
		t.Fatalf("want b1 and b2 named as an interaction: %+v %v", res, err)
	}
}

func TestNestedProjectBaseCheckBisectsInItsFolder(t *testing.T) {
	w := nestedWorld(t, `{"test":{"full":["test -f pkg.txt && ! test -f bad.txt"]}}`)
	if err := os.MkdirAll(filepath.Join(filepath.Dir(w.dir), ".git", "rota"), 0o755); err != nil {
		t.Fatal(err)
	}
	base := func() (BaseCheck, error) {
		return w.env(false).BaseCheck(bg, w.dir, BaseCheckOpts{Base: "main", BaseSHA: gittest.Run(t, w.dir, "rev-parse", "main")})
	}
	if res, err := base(); err != nil || res.Verdict != "green" {
		t.Fatalf("green base: %+v %v", res, err)
	}
	trainWrite(t, w, "bad.txt", "bad")
	bad := gittest.Run(t, w.dir, "rev-parse", "main")
	trainWrite(t, w, "later.txt", "later")
	if res, err := base(); err != nil || res.Verdict != "red" || res.CulpritCommit != bad {
		t.Fatalf("want culprit %s: %+v %v", bad, res, err)
	}
}

func TestNestedProjectRefsRunInItsFolder(t *testing.T) {
	w, _ := refsWorld(t, "true")
	top := w.dir
	w.dir = filepath.Join(top, "app")
	gittest.Run(t, top, "fetch", "-q", "origin")
	gittest.Run(t, top, "checkout", "-q", "--detach", "origin/"+intBranch)
	if err := os.MkdirAll(w.dir, 0o755); err != nil {
		t.Fatal(err)
	}
	trainWrite(t, w, "pkg.txt", "pkg")
	tip := gittest.Run(t, top, "rev-parse", "HEAD")
	gittest.Run(t, top, "push", "-q", "origin", "HEAD:refs/heads/"+intBranch)
	if err := os.Rename(filepath.Join(top, ".rota"), filepath.Join(w.dir, ".rota")); err != nil {
		t.Fatal(err)
	}
	// The pattern matches repo-relative paths, as test.refsPattern says.
	w.setConfig(`{"test":{"full":["true"],"refs":["test -f pkg.txt && echo new > a.png"],"refsPattern":"^app/a\\.png$"}}`)
	w.record(intBranch, tip, verdict.Look)
	res, err := w.refs()
	if err != nil || res.Verdict != RefsRenewed || strings.Join(res.Files, " ") != "app/a.png" {
		t.Fatalf("renew: %+v %v", res, err)
	}
}

// nestedPool is a project in the app folder with one slot, set up by command.
func nestedPool(t *testing.T, round string) (app, wt string) {
	t.Helper()
	repo := gittest.NewRepo(t, "main")
	app = filepath.Join(repo, "app")
	for f, body := range map[string]string{
		".rota/config.json":         `{"round":` + round + `}`,
		".gitignore":                ".worktrees/\n.rota/\nnode_modules/\n",
		"package-lock.json":         "lock\n",
		"node_modules/left-pad/pkg": "x",
	} {
		p := filepath.Join(app, f)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	gittest.Run(t, repo, "add", "app")
	gittest.Run(t, repo, "commit", "-q", "-m", "app")
	if _, err := goInit(t, app, InitOpts{Slots: 1, Base: "main"}); err != nil {
		t.Fatal(err)
	}
	return app, filepath.Join(app, ".worktrees", "w1")
}

// round.envSetup and round.sharedDirs name files of the project, so they apply
// in its folder of the slot's worktree. The hash stays in the git dir.
func TestNestedProjectSetsUpItsFolderOfTheSlot(t *testing.T) {
	app, wt := nestedPool(t, `{"envSetup":"cat package-lock.json >> .setup-ran"}`)
	ran := func() string {
		b, _ := os.ReadFile(filepath.Join(wt, "app", ".setup-ran"))
		return string(b)
	}
	if ran() != "lock\n" {
		t.Fatalf("setup did not run in the project folder: %q", ran())
	}
	if _, err := goInit(t, app, InitOpts{Slots: 1, Base: "main"}); err != nil || ran() != "lock\n" {
		t.Errorf("setup ran again with nothing changed: %q %v", ran(), err)
	}
	if err := os.WriteFile(filepath.Join(wt, "app", "package-lock.json"), []byte("new\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := goInit(t, app, InitOpts{Slots: 1, Base: "main"}); err != nil || ran() != "lock\nnew\n" {
		t.Errorf("setup did not run for a changed lockfile: %q %v", ran(), err)
	}

	app, wt = nestedPool(t, `{"sharedDirs":["node_modules"]}`)
	if got, _ := os.Readlink(filepath.Join(wt, "app", "node_modules")); got != filepath.Join(app, "node_modules") {
		t.Errorf("node_modules in the slot links to %q", got)
	}
	if out := gittest.Run(t, wt, "status", "--porcelain"); out != "" {
		t.Errorf("the link shows in git status: %q", out)
	}
}

// A worker starts where its project is. The registry and the host's own
// worktree calls keep the top of the worktree.
func TestNestedProjectDispatchStartsInItsFolder(t *testing.T) {
	app, wt := nestedPool(t, `{}`)
	f := &sweepHost{tmuxFake()}
	if _, err := envWith(f).Dispatch(bg, app, DispatchOpts{Slot: "w1", BodyFile: writeBrief(t, "t"), Task: "T1"}); err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(wt, "app"); f.spawnOpts.Cwd != want {
		t.Errorf("session starts in %q, want %q", f.spawnOpts.Cwd, want)
	}
	if got := strings.Join(f.calls, ","); !strings.Contains(got, "sweep app") {
		t.Errorf("leftover shells swept elsewhere: %s", got)
	}
	if got := LoadRegistryTolerant(app).Slot("w1").Worktree(); got != wt {
		t.Errorf("registry worktree %q, want the git top %q", got, wt)
	}
}

// Two projects of one repository can have the same test.full. A green run of
// one is no evidence for the other, and neither drops the other's record.
func TestNestedProjectsKeepTheirOwnVerifiedBase(t *testing.T) {
	const cfg = `{"test":{"full":["test ! -f bad.txt"]}}`
	w := nestedWorld(t, cfg)
	top := filepath.Dir(w.dir)
	lib := *w
	lib.dir = filepath.Join(top, "lib")
	for _, dir := range []string{filepath.Join(lib.dir, ".rota"), filepath.Join(top, ".rota"), filepath.Join(top, ".git", "rota")} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	lib.setConfig(cfg)
	atTop := lib
	atTop.dir = top
	atTop.setConfig(cfg)
	trainWrite(t, &lib, "bad.txt", "bad")
	check := func(p *world, want string) {
		t.Helper()
		res, err := p.env(false).BaseCheck(bg, p.dir, BaseCheckOpts{Base: "main", BaseSHA: gittest.Run(t, top, "rev-parse", "main")})
		if err != nil || res.Verdict != want {
			t.Errorf("base check in %s: %+v %v, want %s", filepath.Base(p.dir), res, err, want)
		}
	}
	check(&atTop, "green")
	check(w, "green")
	check(&lib, "red")
	check(w, "reused")
	check(&atTop, "reused")
}

// The vacuous check and test.small spell their files as {files} everywhere does.
func TestTestTemplateFilesAreNoOptions(t *testing.T) {
	if got := expandTestTemplate("sh {files}", []string{"--version", "a b"}, nil, nil); got != "sh './--version' 'a b'" {
		t.Errorf("vacuous command: %s", got)
	}
}
