package rotatree

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/l4ci/rota/internal/gittest"
)

func TestPaths(t *testing.T) {
	r := "/p"
	cases := map[string]string{
		Dir(r):                       "/p/.rota",
		Config(r):                    "/p/.rota/config.json",
		ConfigLocal(r):               "/p/.rota/config.local.json",
		Workers(r):                   "/p/.rota/workers.json",
		Repos(r):                     "/p/.rota/repos.json",
		Status(r):                    "/p/.rota/status.json",
		Verdicts(r):                  "/p/.rota/verdicts.json",
		Backlog(r):                   "/p/.rota/BACKLOG.md",
		Decisions(r):                 "/p/.rota/DECISIONS.md",
		Milestones(r):                "/p/.rota/MILESTONES.md",
		IssueMap(r):                  "/p/.rota/issue-map.json",
		Doc(r, PlansDir, "B07"):      "/p/.rota/plans/B07.md",
		File(r, KnowledgeDir, "api"): "/p/.rota/knowledge/api",
	}
	for got, want := range cases {
		if got != want {
			t.Errorf("got %s, want %s", got, want)
		}
	}
}

func TestExists(t *testing.T) {
	d := t.TempDir()
	if Exists(d) {
		t.Fatal("empty dir has no .rota")
	}
	if err := os.Mkdir(filepath.Join(d, DirName), 0o755); err != nil {
		t.Fatal(err)
	}
	if !Exists(d) {
		t.Fatal(".rota dir not seen")
	}
}

func TestAscend(t *testing.T) {
	d := t.TempDir()
	deep := filepath.Join(d, "a", "b")
	if err := os.MkdirAll(deep, 0o755); err != nil {
		t.Fatal(err)
	}
	var seen []string
	if !Ascend(deep, func(dir string) bool {
		seen = append(seen, dir)
		return dir == d
	}) {
		t.Fatal("walk should stop at the marker")
	}
	want := []string{deep, filepath.Dir(deep), d}
	if len(seen) != len(want) {
		t.Fatalf("visited %v, want %v", seen, want)
	}
	for i := range want {
		if seen[i] != want[i] {
			t.Fatalf("visited %v, want %v", seen, want)
		}
	}
}

func TestAscendReachesFilesystemRoot(t *testing.T) {
	root := string(filepath.Separator)
	var last string
	if Ascend(t.TempDir(), func(dir string) bool { last = dir; return false }) {
		t.Fatal("a predicate that never matches must not stop the walk")
	}
	if last != root {
		t.Fatalf("last visited %q, want the filesystem root %q", last, root)
	}
}

func TestFind(t *testing.T) {
	d := t.TempDir()
	deep := filepath.Join(d, "a", "b")
	if err := os.MkdirAll(deep, 0o755); err != nil {
		t.Fatal(err)
	}
	if got, ok := Find(deep); ok && got == d {
		t.Fatal("found a root before .rota/ exists")
	}
	if err := os.Mkdir(filepath.Join(d, DirName), 0o755); err != nil {
		t.Fatal(err)
	}
	if got, ok := Find(deep); !ok || got != d {
		t.Fatalf("Find = %q, %v; want %q, true", got, ok, d)
	}
	if got, ok := Find(d); !ok || got != d {
		t.Fatalf("Find at the root itself = %q, %v", got, ok)
	}
}

func TestDoneSources(t *testing.T) {
	got := DoneSources()
	if len(got) != 2 || got[0] != BacklogFile || got[1] != ArchiveFile {
		t.Fatalf("DoneSources() = %v, want [%s %s]", got, BacklogFile, ArchiveFile)
	}
}

func TestConfigLocalOutsideALinkedWorktreeStaysAtRoot(t *testing.T) {
	mkRota := func(dir string) string {
		t.Helper()
		if err := os.MkdirAll(Dir(dir), 0o755); err != nil {
			t.Fatal(err)
		}
		return dir
	}
	addWorktree := func(repo string) string {
		t.Helper()
		wt := filepath.Join(t.TempDir(), "wt")
		gittest.Run(t, repo, "worktree", "add", "-q", "-b", "w", wt)
		return mkRota(wt)
	}
	normal := mkRota(gittest.NewRepo(t, "main"))
	bare := filepath.Join(t.TempDir(), "r.git")
	gittest.Run(t, normal, "clone", "-q", "--bare", normal, bare)
	super := mkRota(gittest.NewRepo(t, "main"))
	gittest.Run(t, super, "-c", "protocol.file.allow=always", "submodule", "add", "-q", normal, "sub")
	broken := mkRota(t.TempDir())
	if err := os.WriteFile(filepath.Join(broken, ".git"), []byte("gitdir: /nonexistent/x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	shared := filepath.Join(t.TempDir(), "wt")
	gittest.Run(t, normal, "worktree", "add", "-q", "-b", "shared", shared)
	if err := os.Symlink(Dir(normal), Dir(shared)); err != nil {
		t.Fatal(err)
	}
	for name, root := range map[string]string{
		"main checkout":                  normal,
		"no repository":                  mkRota(t.TempDir()),
		"submodule":                      mkRota(filepath.Join(super, "sub")),
		"worktree of a bare repository":  addWorktree(bare),
		"main checkout without a .rota/": addWorktree(gittest.NewRepo(t, "main")),
		"dangling pointer":               broken,
		"worktree that shares main's":    shared,
	} {
		if got, want := ConfigLocal(root), File(root, ConfigLocalFile); got != want {
			t.Errorf("%s: ConfigLocal = %s, want %s", name, got, want)
		}
	}
}

func TestStatusInALinkedWorktree(t *testing.T) {
	repo := gittest.NewRepo(t, "main")
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(repo, link); err != nil {
		t.Fatal(err)
	}
	add := func(branch, wt string) string {
		t.Helper()
		gittest.Run(t, repo, "worktree", "add", "-q", "-b", branch, wt)
		return wt
	}
	cycle := add("rota/b01-x", filepath.Join(repo, CycleWorktreeRoot, "rota", "b01-x"))
	slot := add("park/ben", filepath.Join(repo, WorktreeRoot, "ben"))
	legacy := add("rota-worker/w1", filepath.Join(repo, CycleWorktreeRoot, "rota-worker", "w1"))
	other := add("side", filepath.Join(t.TempDir(), "side"))
	claude := add("worktree-foo", filepath.Join(repo, CycleWorktreeRoot, "foo"))
	rebasing := add("rota/b02-z", filepath.Join(repo, CycleWorktreeRoot, "rota", "b02-z"))
	gittest.Commit(t, rebasing, "z", "z.txt", "z\n")
	gittest.Run(t, rebasing, "-c", "sequence.editor=sed -i.bak 1s/pick/edit/", "rebase", "-q", "-i", "HEAD~1")
	if got := gittest.Run(t, rebasing, "rev-parse", "--abbrev-ref", "HEAD"); got != "HEAD" {
		t.Fatalf("no rebase in progress: on %q", got)
	}
	app := filepath.Join(repo, "app") // a project below the repository top
	appCycle := filepath.Join(add("rota/t01-y", filepath.Join(app, CycleWorktreeRoot, "rota", "t01-y")), "app")
	for _, d := range []string{repo, app, cycle, appCycle, slot, legacy, other, claude, rebasing} {
		if err := os.MkdirAll(Dir(d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for root, want := range map[string]string{
		repo:     repo,
		cycle:    repo,
		appCycle: app,
		slot:     slot,
		legacy:   legacy,
		other:    other,
		claude:   claude,
		rebasing: repo,
		filepath.Join(link, CycleWorktreeRoot, "rota", "b01-x"): repo,
	} {
		if got := Status(root); got != File(want, StatusFile) {
			t.Errorf("Status(%s) = %s, want the file of %s", root, got, want)
		}
	}
}

func TestConfigLocalFollowsARelativeWorktreePointer(t *testing.T) {
	repo := gittest.NewRepo(t, "main")
	wt := filepath.Join(repo, ".worktrees", "ben")
	gittest.Run(t, repo, "worktree", "add", "-q", "-b", "w", wt)
	for _, d := range []string{repo, wt} {
		if err := os.MkdirAll(Dir(d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	// git worktree add --relative-paths writes this form.
	if err := os.WriteFile(filepath.Join(wt, ".git"), []byte("gitdir: ../../.git/worktrees/ben\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got, want := ConfigLocal(wt), File(repo, ConfigLocalFile); got != want {
		t.Errorf("ConfigLocal = %s, want %s", got, want)
	}
}
