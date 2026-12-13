package worker

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/l4ci/rota/internal/gittest"
)

// sharedProject is a project whose main checkout carries node_modules and a
// lockfile, with sharing configured.
func sharedProject(t *testing.T, setup string) string {
	t.Helper()
	cfg := `{"round":{"sharedDirs":["node_modules"]` + setup + `}}`
	b := gittest.Project(t, cfg)
	os.WriteFile(filepath.Join(b, ".gitignore"), []byte(".worktrees/\nnode_modules/\n"), 0o644)
	os.WriteFile(filepath.Join(b, "package-lock.json"), []byte("lock-a\n"), 0o644)
	gittest.Run(t, b, "add", ".gitignore", "package-lock.json")
	gittest.Run(t, b, "commit", "-q", "-m", "lock")
	os.MkdirAll(filepath.Join(b, "node_modules", "left-pad"), 0o755)
	return b
}

func linkTarget(t *testing.T, b, slot string) string {
	t.Helper()
	got, err := os.Readlink(filepath.Join(b, ".worktrees", slot, "node_modules"))
	if err != nil {
		return ""
	}
	return got
}

func TestSharedDirsLinkedOnPoolInitWithoutInstall(t *testing.T) {
	b := sharedProject(t, `,"envSetup":"npm ci"`)
	r := &setupRecorder{}
	res, err := Env{Config: diskConfig, Shell: r.shell}.PoolInit(bg, b, InitOpts{Slots: 1, Base: "main"}, &Accounts{Env: Env{Config: diskConfig}})
	if err != nil {
		t.Fatal(err)
	}
	if got, want := linkTarget(t, b, "w1"), filepath.Join(b, "node_modules"); got != want {
		t.Errorf("node_modules link = %q, want %q", got, want)
	}
	if len(r.runs) != 0 {
		t.Errorf("envSetup ran %v, want none while every directory is shared", r.runs)
	}
	if len(res.Shared) != 1 || res.Shared[0].Action != "linked" || res.Shared[0].Dir != "node_modules" || res.Shared[0].Slot != "w1" {
		t.Errorf("Shared = %+v, want one linked node_modules row for w1", res.Shared)
	}
	if out := gittest.Run(t, filepath.Join(b, ".worktrees", "w1"), "status", "--porcelain"); out != "" {
		t.Errorf("worktree is dirty after linking: %q", out)
	}
}

func TestSharedDirsLockfileComparison(t *testing.T) {
	for _, tc := range []struct {
		name, content, action string
		absent                bool
		setupRuns             int
	}{
		{name: "equal", content: "lock-a\n", action: "kept"},
		{name: "both absent", absent: true, action: "kept"},
		{name: "different", content: "lock-b\n", action: "unlinked", setupRuns: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := sharedProject(t, `,"envSetup":"npm ci"`)
			r := &setupRecorder{}
			env := Env{Config: diskConfig, Shell: r.shell}.WithDefaults()
			if _, err := env.PoolInit(bg, b, InitOpts{Slots: 1, Base: "main"}, &Accounts{Env: Env{Config: diskConfig}}); err != nil {
				t.Fatal(err)
			}
			wt := filepath.Join(b, ".worktrees", "w1")
			if tc.absent {
				for _, dir := range []string{b, wt} {
					if err := os.Remove(filepath.Join(dir, "package-lock.json")); err != nil {
						t.Fatal(err)
					}
				}
			} else if err := os.WriteFile(filepath.Join(wt, "package-lock.json"), []byte(tc.content), 0o644); err != nil {
				t.Fatal(err)
			}
			rows, err := env.slotDeps(bg, b, "w1", wt, ParseDepsConfig(env.Config(b)), 20000, 100)
			if err != nil {
				t.Fatal(err)
			}
			wantLink := filepath.Join(b, "node_modules")
			if tc.action == "unlinked" {
				wantLink = ""
			}
			if got := linkTarget(t, b, "w1"); got != wantLink {
				t.Errorf("node_modules link = %q, want %q", got, wantLink)
			}
			if len(r.runs) != tc.setupRuns {
				t.Errorf("envSetup runs = %v, want %d", r.runs, tc.setupRuns)
			}
			if len(rows) != 1 || rows[0].Action != tc.action {
				t.Errorf("rows = %+v, want one %s row", rows, tc.action)
			}
		})
	}
}

func TestSharedDirsUnreadableLockfiles(t *testing.T) {
	for _, tc := range []struct {
		name                   string
		main, slot, permission bool
	}{
		{name: "different permission-denied files", main: true, slot: true, permission: true},
		{name: "directory in main", main: true},
		{name: "directory in slot", slot: true},
		{name: "directories on both sides", main: true, slot: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := sharedProject(t, `,"envSetup":"npm ci"`)
			r := &setupRecorder{}
			env := Env{Config: diskConfig, Shell: r.shell}.WithDefaults()
			if _, err := env.PoolInit(bg, b, InitOpts{Slots: 1, Base: "main"}, &Accounts{Env: Env{Config: diskConfig}}); err != nil {
				t.Fatal(err)
			}
			wt := filepath.Join(b, ".worktrees", "w1")
			badPath := ""
			for i, dir := range []string{b, wt} {
				p := filepath.Join(dir, "package-lock.json")
				content := "" // An empty readable peer must not equal a failed read.
				if tc.permission {
					content = []string{"lock-a\n", "lock-b\n"}[i]
				}
				if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
					t.Fatal(err)
				}
				if (i == 0 && !tc.main) || (i == 1 && !tc.slot) {
					continue
				}
				if badPath == "" {
					badPath = p
				}
				if tc.permission {
					t.Cleanup(func() { _ = os.Chmod(p, 0o644) })
					if err := os.Chmod(p, 0); err != nil {
						t.Fatal(err)
					}
					if _, err := os.ReadFile(p); err == nil {
						t.Skip("filesystem permits reading mode-000 files")
					} else if !errors.Is(err, fs.ErrPermission) {
						t.Fatalf("ReadFile(%s) = %v, want permission denied", p, err)
					}
				} else {
					if err := os.Remove(p); err != nil {
						t.Fatal(err)
					}
					if err := os.Mkdir(p, 0o755); err != nil {
						t.Fatal(err)
					}
				}
			}
			rows, err := env.slotDeps(bg, b, "w1", wt, ParseDepsConfig(env.Config(b)), 20000, 100)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := os.Lstat(filepath.Join(wt, "node_modules")); !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("shared link retained: Lstat error = %v, want absence", err)
			}
			if len(r.runs) != 1 || !strings.HasPrefix(r.runs[0], wt+"|") || !strings.HasSuffix(r.runs[0], "; npm ci") {
				t.Errorf("envSetup runs = %v, want npm ci in the slot", r.runs)
			}
			if len(rows) != 1 || rows[0].Action != "unlinked" || !strings.Contains(rows[0].Reason, "cannot compare lockfiles") || !strings.Contains(rows[0].Reason, badPath) {
				t.Errorf("rows = %+v, want unlinked with lockfile read error naming %s", rows, badPath)
			}
		})
	}
}

func TestSharedDirsRelinkedWhenTargetVanished(t *testing.T) {
	b := sharedProject(t, ``)
	env := Env{Config: diskConfig, Shell: (&setupRecorder{}).shell}.WithDefaults()
	if _, err := env.PoolInit(bg, b, InitOpts{Slots: 1, Base: "main"}, &Accounts{Env: Env{Config: diskConfig}}); err != nil {
		t.Fatal(err)
	}
	wt := filepath.Join(b, ".worktrees", "w1")
	rows, _ := env.slotDeps(bg, b, "w1", wt, ParseDepsConfig(env.Config(b)), 20000, 100)
	if len(rows) != 1 || rows[0].Action != "kept" {
		t.Errorf("rows = %+v, want kept", rows)
	}
	os.Remove(filepath.Join(wt, "node_modules"))
	rows, _ = env.slotDeps(bg, b, "w1", wt, ParseDepsConfig(env.Config(b)), 20000, 100)
	if len(rows) != 1 || rows[0].Action != "linked" || linkTarget(t, b, "w1") == "" {
		t.Errorf("rows = %+v, want linked again", rows)
	}
}

func TestSharedDirsSkippedWhenMissingInMainOrUnsafe(t *testing.T) {
	b := sharedProject(t, ``)
	env := Env{Config: diskConfig, Shell: (&setupRecorder{}).shell}.WithDefaults()
	if _, err := env.PoolInit(bg, b, InitOpts{Slots: 1, Base: "main"}, &Accounts{Env: Env{Config: diskConfig}}); err != nil {
		t.Fatal(err)
	}
	wt := filepath.Join(b, ".worktrees", "w1")
	os.Remove(filepath.Join(wt, "node_modules"))
	rows, _ := env.shareDeps(b, "w1", wt, []string{"../escape", "/abs", ".venv"})
	for _, r := range rows {
		if r.Action != "skipped" {
			t.Errorf("row %+v, want skipped", r)
		}
	}
	if len(rows) != 3 {
		t.Errorf("rows = %+v, want 3", rows)
	}
}

func TestSharedDirsKeepsRealDirectory(t *testing.T) {
	b := sharedProject(t, ``)
	env := Env{Config: diskConfig, Shell: (&setupRecorder{}).shell}.WithDefaults()
	if _, err := env.PoolInit(bg, b, InitOpts{Slots: 1, Base: "main"}, &Accounts{Env: Env{Config: diskConfig}}); err != nil {
		t.Fatal(err)
	}
	wt := filepath.Join(b, ".worktrees", "w1")
	os.Remove(filepath.Join(wt, "node_modules"))
	os.MkdirAll(filepath.Join(wt, "node_modules", "own"), 0o755)
	rows, _ := env.shareDeps(b, "w1", wt, []string{"node_modules"})
	if len(rows) != 1 || rows[0].Action != "skipped" {
		t.Errorf("rows = %+v, want skipped", rows)
	}
	if _, err := os.Stat(filepath.Join(wt, "node_modules", "own")); err != nil {
		t.Errorf("the slot's own directory was touched: %v", err)
	}
}

func TestSharedDirsSkippedWhenParentIsFile(t *testing.T) {
	b := gittest.Project(t, `{}`)
	wt := gittest.Project(t, `{}`)
	if err := os.MkdirAll(filepath.Join(b, "web", "node_modules"), 0o755); err != nil {
		t.Fatal(err)
	}
	parent := filepath.Join(wt, "web")
	if err := os.WriteFile(parent, []byte("blocked\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	r := &setupRecorder{}
	env := Env{Config: diskConfig, Shell: r.shell}.WithDefaults()
	rows, err := env.slotDeps(bg, b, "w1", wt, DepsConfig{
		SharedDirs: []string{"web/node_modules"},
		EnvSetup:   "npm ci",
	}, 20000, 100)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 {
		t.Fatalf("rows = %+v, want one skipped row", rows)
	}
	if row := rows[0]; row.Action != "skipped" || !strings.Contains(row.Reason, parent) {
		t.Errorf("row = %+v, want skipped with a reason naming %s", row, parent)
	}
	if len(r.runs) != 1 || !strings.HasPrefix(r.runs[0], wt+"|") || !strings.HasSuffix(r.runs[0], "; npm ci") {
		t.Errorf("envSetup runs = %v, want npm ci in the slot", r.runs)
	}
	exclude, err := os.ReadFile(filepath.Join(wt, ".git", "info", "exclude"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(exclude), "/web/node_modules") {
		t.Errorf("failed link was added to info/exclude: %s", exclude)
	}
}

func TestSharedDirsLaterFailureRemovesEarlierLinks(t *testing.T) {
	b := gittest.Project(t, `{}`)
	wt := gittest.Project(t, `{}`)
	for _, d := range []string{"node_modules", "web/node_modules"} {
		if err := os.MkdirAll(filepath.Join(b, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(wt, "web"), []byte("blocked\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	env := Env{Config: diskConfig, Shell: (&setupRecorder{}).shell}.WithDefaults()
	rows, ok := env.shareDeps(b, "w1", wt, []string{"node_modules", "web/node_modules"})
	if ok {
		t.Fatal("shareAll = true, want false")
	}
	if _, err := os.Lstat(filepath.Join(wt, "node_modules")); err == nil {
		t.Errorf("earlier link left in place after a later link failed")
	}
	if len(rows) != 2 || rows[0].Action != "unlinked" || rows[1].Action != "skipped" {
		t.Errorf("rows = %+v, want unlinked then skipped", rows)
	}
}
