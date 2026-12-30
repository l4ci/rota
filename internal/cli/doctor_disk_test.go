package cli

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/l4ci/rota/internal/doctor"
	"github.com/l4ci/rota/internal/git"
	"github.com/l4ci/rota/internal/gittest"
	"github.com/l4ci/rota/internal/host"
	"github.com/l4ci/rota/internal/ledger"
	"github.com/l4ci/rota/internal/proc"
	"github.com/l4ci/rota/internal/reap"
	"github.com/l4ci/rota/internal/rotatree"
	"github.com/l4ci/rota/internal/round"
	"github.com/l4ci/rota/internal/worker"
)

func fixedDisk(free, total uint64) func(string) *doctor.Disk {
	return func(dir string) *doctor.Disk {
		return &doctor.Disk{Path: dir, Free: free, Total: total}
	}
}

func TestDoctorOrphanHintWhenEndingUnavailable(t *testing.T) {
	root := t.TempDir()
	run := func(context.Context, string, ...string) (git.Result, error) {
		return git.Result{Stdout: "worktree " + root + "\n"}, nil
	}
	in := reap.Input{
		Root: root, Git: run, Report: &round.Report{}, Self: 1,
		Procs: reapProcs{1: {0, 1, "init"}, 501: {1, 5010, "node"}},
		ProcessUses: func() ([]reap.ProcUse, error) {
			return []reap.ProcUse{{PID: 501, PPID: 1, Start: 5010, Comm: "node", Paths: []string{filepath.Join(root, ".worktrees", "gone")}}}, nil
		},
		Signal: func(int, uint64, syscall.Signal) error {
			t.Fatal("doctor sent a signal")
			return nil
		},
	}
	for _, state := range []string{"no proc", "no sender", "ready"} {
		t.Run(state, func(t *testing.T) {
			in := in
			in.CheapProcessUses = state != "no proc"
			if state == "no sender" {
				in.Signal = nil
			}
			left, _ := doctorLeftovers(context.Background(), run, root, "", &in, nil)
			got := strings.Join(left, "\n")
			if !strings.Contains(got, "1 orphaned processes") || !strings.Contains(got, "`rota reap --kind process`") {
				t.Fatalf("missing orphan count or preview: %s", got)
			}
			if state == "ready" {
				if !strings.Contains(got, "would end") || !strings.Contains(got, "--apply") || strings.Contains(got, "listed only") {
					t.Fatalf("runnable cleanup hint: %s", got)
				}
			} else if !strings.Contains(got, "listed only") || strings.Contains(got, "would end") || strings.Contains(got, "--apply") {
				t.Fatalf("unavailable cleanup hint: %s", got)
			}
		})
	}
}

func TestDoctorLeftoverHintsWithoutRunnableReap(t *testing.T) {
	for _, state := range []string{"no-project", "not-a-git-repo", "invalid-registry", "invalid-round-config"} {
		t.Run(state, func(t *testing.T) {
			root, sys := t.TempDir(), t.TempDir()
			if state != "no-project" {
				if err := os.Mkdir(filepath.Join(root, ".rota"), 0o755); err != nil {
					t.Fatal(err)
				}
			}
			if state == "invalid-registry" {
				os.WriteFile(filepath.Join(root, ".rota", "workers.json"), []byte("broken"), 0o600)
			}
			if state == "invalid-round-config" {
				os.WriteFile(filepath.Join(root, ".rota", "config.json"), []byte(`{"round":{"roster":42}}`), 0o600)
			}
			old := filepath.Join(sys, "rota-smoke.old")
			if err := os.Mkdir(old, 0o755); err != nil {
				t.Fatal(err)
			}
			ageTree(t, old, time.Now().Add(-3*time.Hour))
			d := testDeps()
			d.TempDir = func() string { return sys }
			d.ProcessUses = func() ([]reap.ProcUse, error) { return nil, nil }
			d.Git = func(context.Context, string, ...string) (git.Result, error) {
				if state == "no-project" || state == "not-a-git-repo" {
					return git.Result{ExitCode: 128, Stderr: "fatal: not a git repository"}, nil
				}
				return git.Result{Stdout: "worktree " + root + "\n"}, nil
			}
			d.ReapEnv = func(context.Context, string) (round.Env, reap.HostOps) {
				return (round.Env{Git: d.Git, Base: "main"}).WithWorkerEnv(worker.Env{Config: worker.NoConfig}), nil
			}
			project := root
			if state == "no-project" {
				project = ""
			}
			in, _ := d.doctorReapInput(context.Background(), project)
			left, _ := doctorLeftovers(context.Background(), d.Git, project, sys, in, d.ProcessUses)
			got := strings.Join(left, "\n")
			if !strings.Contains(got, "1 leaked temp dirs") || strings.Contains(got, "`rota reap") {
				t.Fatalf("unrunnable reap hint or lost count: %s", got)
			}
		})
	}
}

func TestDoctorPrunableHintRemovesOnlyCountedCheckouts(t *testing.T) {
	root, d := reapProject(t, nil, true)
	sys := t.TempDir()
	d.TempDir = func() string { return sys }
	paths := []struct{ path, branch string }{
		{filepath.Join(root, ".worktrees", "gone"), "kit/4-gone"},
		{filepath.Join(root, ".worktrees", "parked"), "park/ben"},
		{filepath.Join(t.TempDir(), "outside"), "kit/5-outside"},
	}
	for _, p := range paths {
		gittest.Run(t, root, "worktree", "add", "-q", "-b", p.branch, p.path, "HEAD")
		if err := os.RemoveAll(p.path); err != nil {
			t.Fatal(err)
		}
	}
	in, warn := d.doctorReapInput(context.Background(), root)
	if in == nil || len(warn) != 0 {
		t.Fatalf("input: %v, warnings: %v", in, warn)
	}
	left, _ := doctorLeftovers(context.Background(), d.Git, root, "", in, nil)
	hint := strings.Join(left, "\n")
	preview := "rota reap --kind worktree --prunable"
	apply := preview + " --apply"
	if !strings.HasPrefix(hint, "1 stale scratch worktrees") || !strings.Contains(hint, "`"+apply+"`") {
		t.Fatalf("hint must target only the counted worktree: %s", hint)
	}
	for _, command := range []string{preview, apply} {
		code, out, stderr := rotaInWith(t, d, root, append([]string{"--json"}, strings.Fields(command)[1:]...)...)
		if code != 0 {
			t.Fatalf("hint command %q: %d %s %s", command, code, out, stderr)
		}
		got := data(t, out)
		if ids := candIDs(got); !reflect.DeepEqual(ids, []string{"worktree:gone"}) {
			t.Fatalf("hint candidates: %v", ids)
		}
		if command == apply && !reflect.DeepEqual(got["reaped"], []any{"worktree:gone"}) {
			t.Fatalf("reaped: %v", got["reaped"])
		}
	}
	listed := gittest.Run(t, root, "worktree", "list", "--porcelain")
	for _, path := range []string{filepath.Join(root, ".worktrees", "old"), paths[1].path, paths[2].path} {
		if !strings.Contains(listed, "worktree "+path+"\n") {
			t.Errorf("uncounted checkout removed: %s", path)
		}
	}
	for _, kind := range []string{"", "tmp", "worktree,tmp"} {
		args := []string{"reap", "--prunable"}
		if kind != "" {
			args = append(args, "--kind", kind)
		}
		code, _, stderr := rotaInWith(t, d, root, args...)
		if code != 2 || !strings.Contains(stderr, "requires --kind worktree") {
			t.Errorf("kind %q: %d %s", kind, code, stderr)
		}
	}
}

func TestDoctorSysTmpHintRunsInProject(t *testing.T) {
	root, d := reapProject(t, nil, true)
	sys := t.TempDir()
	d.TempDir = func() string { return sys }
	d.ProcessUses = func() ([]reap.ProcUse, error) { return nil, nil }
	old := filepath.Join(sys, "rota-smoke.old")
	if err := os.Mkdir(old, 0o755); err != nil {
		t.Fatal(err)
	}
	ageTree(t, old, time.Now().Add(-3*time.Hour))
	in, warn := d.doctorReapInput(context.Background(), root)
	if in == nil || len(warn) != 0 {
		t.Fatalf("input: %v, warnings: %v", in, warn)
	}
	left, _ := doctorLeftovers(context.Background(), d.Git, root, sys, in, d.ProcessUses)
	hint := strings.Join(left, "\n")
	for _, command := range []string{"rota reap --kind systmp", "rota reap --kind systmp --apply"} {
		if !strings.Contains(hint, "`"+command+"`") {
			t.Fatalf("missing runnable command %q: %s", command, hint)
		}
		code, out, stderr := rotaInWith(t, d, root, append([]string{"--json"}, strings.Fields(command)[1:]...)...)
		if code != 0 {
			t.Fatalf("hint command %q: %d %s %s", command, code, out, stderr)
		}
		if ids := candIDs(data(t, out)); !reflect.DeepEqual(ids, []string{"systmp:rota-smoke.old"}) {
			t.Fatalf("hint candidates: %v", ids)
		}
	}
	if _, err := os.Stat(old); !os.IsNotExist(err) {
		t.Fatalf("hint failed to remove counted directory: %v", err)
	}
}

func TestDoctorDiskUsesInjectedDirectories(t *testing.T) {
	for _, tc := range []struct {
		name, gocache string
		cacheError    bool
	}{
		{name: "user-cache"},
		{name: "explicit-cache", gocache: "explicit"},
		{name: "off-falls-back", gocache: "off"},
		{name: "unknown-cache", cacheError: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			temp, cache := t.TempDir(), t.TempDir()
			now := time.Now()
			for _, entry := range []struct {
				name string
				age  time.Duration
			}{
				{"rota-smoke.old", 3 * time.Hour}, {"rota-gate-logs-old", 3 * time.Hour},
				{"rota-review-1001", 3 * time.Hour}, {"rota-gate-tmp.old", 3 * time.Hour}, {"rota-review-3003", 0},
				{"rota-smoke.fresh", 0}, {"tmp.other", 3 * time.Hour}, {"other", 3 * time.Hour},
			} {
				p := filepath.Join(temp, entry.name)
				if err := os.Mkdir(p, 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(p, "f"), make([]byte, 2048), 0o644); err != nil {
					t.Fatal(err)
				}
				age := now.Add(-entry.age)
				if err := os.Chtimes(filepath.Join(p, "f"), age, age); err != nil {
					t.Fatal(err)
				}
				if err := os.Chtimes(p, age, age); err != nil {
					t.Fatal(err)
				}
			}
			cachePath := filepath.Join(cache, "go-build")
			if tc.gocache == "explicit" {
				cachePath = filepath.Join(cache, "explicit")
			}
			if err := os.Mkdir(cachePath, 0o755); err != nil {
				t.Fatal(err)
			}
			d := testDeps()
			// A nonexistent working directory has no device, so the existing volume
			// comparison treats the fake cache as a separate volume.
			cwd, home := filepath.Join(t.TempDir(), "absent"), t.TempDir()
			d.Getwd = func() (string, error) { return cwd, nil }
			d.UserHomeDir = func() (string, error) { return home, nil }
			d.LookPath = func(string) (string, error) { return "", errors.New("no tools") }
			d.Getenv = func(k string) string {
				if k == "GOCACHE" {
					if tc.gocache == "explicit" {
						return cachePath
					}
					return tc.gocache
				}
				return ""
			}
			d.TempDir = func() string { return temp }
			d.UserCacheDir = func() (string, error) {
				if tc.cacheError {
					return "", errors.New("no user cache")
				}
				return cache, nil
			}
			d.ProcessUses = func() ([]reap.ProcUse, error) { return nil, nil }
			d.DiskUsage = fixedDisk(1000, 100000)
			// The absent cwd has no device: keep the temp dir on its volume.
			d.SameVolume = func(a, b string) bool { return a == temp || sameVolume(a, b) }
			d.Git = func(context.Context, string, ...string) (git.Result, error) { return git.Result{ExitCode: 1}, nil }
			in := doctorInput(context.Background(), d)
			if in.MinFreeDiskPercent != 10 || in.Disk == nil || in.Disk.Free != 1000 {
				t.Fatalf("default threshold / disk not read: %+v", in)
			}
			if tc.cacheError {
				if in.CacheDisk != nil {
					t.Fatalf("unknown cache checked: %+v", in.CacheDisk)
				}
			} else if in.CacheDisk == nil || in.CacheDisk.Path != cachePath {
				t.Fatalf("cache disk = %+v, want %s", in.CacheDisk, cachePath)
			}
			want := "3 leaked temp dirs under " + temp + " (6.0 KiB); inspect these directories manually (cleanup is unavailable here)"
			got, _ := in.ScanLeftovers()
			if len(got) != 1 || got[0] != want {
				t.Fatalf("leftovers = %q, want %q", got, want)
			}
			rep := doctor.Run(context.Background(), doctor.Input{
				Disk: in.Disk, CacheDisk: in.CacheDisk, MinFreeDiskPercent: in.MinFreeDiskPercent,
				ScanLeftovers: in.ScanLeftovers,
				Exec: func(context.Context, proc.Cmd) (proc.Result, error) {
					return proc.Result{}, nil
				},
				Look: func(string) (string, bool) { return "", false },
			})
			diskWarn, cacheWarn := false, false
			for _, c := range rep.Checks {
				if c.Name == "disk" && c.Status == doctor.Warn && strings.Contains(c.Detail, "1.0%") && strings.Contains(c.Hint, temp) {
					diskWarn = true
				}
				if c.Name == "go-cache-disk" && c.Status == doctor.Warn && strings.Contains(c.Hint, "go clean -cache") {
					cacheWarn = true
				}
			}
			if !diskWarn || cacheWarn == tc.cacheError {
				t.Fatalf("disk/cache warnings missing: %+v", rep.Checks)
			}
		})
	}
}

func TestDoctorDiskSkipsSharedCacheVolume(t *testing.T) {
	cache := t.TempDir()
	in := doctor.Input{Dir: t.TempDir()}
	// Same device as Dir: the repo-volume check already covers it.
	d := testDeps()
	temp := t.TempDir()
	d.TempDir = func() string { return temp }
	d.UserCacheDir = func() (string, error) { return cache, nil }
	d.Getenv = func(k string) string {
		if k == "GOCACHE" {
			return cache
		}
		return ""
	}
	d.DiskUsage = fixedDisk(1000, 100000)
	d.doctorDiskInput(context.Background(), &in, nil, "")
	if in.CacheDisk != nil {
		t.Errorf("cache on the repo volume duplicated the disk check: %+v", in.CacheDisk)
	}
}

// Leaked system temp dirs give nothing back to a low volume they are not on
// (#4700).
func TestDoctorDiskLeftoversFollowTheLowVolume(t *testing.T) {
	for _, tc := range []struct {
		name string
		same bool
	}{{"one-volume", true}, {"temp-elsewhere", false}} {
		t.Run(tc.name, func(t *testing.T) {
			temp, dir := t.TempDir(), t.TempDir()
			old := filepath.Join(temp, "rota-smoke.old")
			if err := os.Mkdir(old, 0o755); err != nil {
				t.Fatal(err)
			}
			ageTree(t, old, time.Now().Add(-3*time.Hour))
			d := testDeps()
			d.TempDir = func() string { return temp }
			d.ProcessUses = func() ([]reap.ProcUse, error) { return nil, nil }
			d.DiskUsage = fixedDisk(1000, 100000)
			d.SameVolume = func(a, b string) bool {
				return tc.same || !(a == temp && b == dir)
			}
			in := doctor.Input{Dir: dir}
			d.doctorDiskInput(context.Background(), &in, nil, "")
			var want []string
			if tc.same {
				want = []string{"1 leaked temp dirs under " + temp + " (1.0 KiB); inspect these directories manually (cleanup is unavailable here)"}
			}
			if got, _ := in.ScanLeftovers(); !reflect.DeepEqual(got, want) {
				t.Fatalf("leftovers = %q, want %q", got, want)
			}
		})
	}
}

func TestDoctorLeftoversListsStaleProjectTempEntries(t *testing.T) {
	now := time.Now()
	tempRoot := t.TempDir()
	for _, e := range []struct {
		name string
		age  time.Duration
	}{{"old-a", 3 * time.Hour}, {"old-b", 5 * time.Hour}, {"fresh", 10 * time.Minute}} {
		p := filepath.Join(tempRoot, e.name)
		if err := os.MkdirAll(p, 0o755); err != nil {
			t.Fatal(err)
		}
		f := filepath.Join(p, "f")
		if err := os.WriteFile(f, make([]byte, 1024), 0o644); err != nil {
			t.Fatal(err)
		}
		ts := now.Add(-e.age)
		os.Chtimes(f, ts, ts)
		os.Chtimes(p, ts, ts)
	}
	if err := os.WriteFile(filepath.Join(tempRoot, ".gitignore"), []byte("*\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	run := func(context.Context, string, ...string) (git.Result, error) { return git.Result{ExitCode: 1}, nil }
	root := t.TempDir()
	in := reapInput(root, tempRoot, "worktree "+root+"\n")
	in.ProcessUses = func() ([]reap.ProcUse, error) { return nil, nil }
	want := "2 entries under " + tempRoot + " (2.0 KiB) that `rota reap --kind tmp --apply` would remove; preview with `rota reap --kind tmp`"
	got, _ := doctorLeftovers(context.Background(), run, "", t.TempDir(), &in, nil)
	if len(got) != 1 || got[0] != want {
		t.Fatalf("leftovers = %q, want [%q]", got, want)
	}
	if got, _ := doctorLeftovers(context.Background(), run, "", t.TempDir(), nil, nil); len(got) != 0 {
		t.Fatalf("no temp root: leftovers = %q", got)
	}
	in.TempRoot = filepath.Join(tempRoot, "absent")
	if got, _ := doctorLeftovers(context.Background(), run, "", t.TempDir(), &in, nil); len(got) != 0 {
		t.Fatalf("missing temp root was created or listed: %q", got)
	}
}

// reapInput is the minimum reap.Input to list worktree and tmp candidates
// from a scripted `git worktree list`.
func reapInput(root, tempRoot, porcelain string) reap.Input {
	run := func(context.Context, string, ...string) (git.Result, error) {
		return git.Result{Stdout: porcelain}, nil
	}
	return reap.Input{Root: root, Base: "main", Git: run, Report: &round.Report{}, TempRoot: tempRoot}
}

func ageTree(t *testing.T, dir string, ts time.Time) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, "f"), make([]byte, 1024), 0o644); err != nil {
		t.Fatal(err)
	}
	os.Chtimes(filepath.Join(dir, "f"), ts, ts)
	os.Chtimes(dir, ts, ts)
}

// An unowned temp root produces a real census warning, not reclaimable space.
// Follow it through the CLI adapter into doctor's final disk hint.
func TestDoctorDiskCensusWarnings(t *testing.T) {
	for _, tc := range []struct {
		name, preflight string
		leaked          bool
	}{
		{name: "no-leftovers"},
		{name: "with-leftovers", leaked: true},
		{name: "invalid-registry", preflight: "registry"},
		{name: "invalid-round-config", preflight: "round"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root, sys := t.TempDir(), t.TempDir()
			tempRoot := filepath.Join(root, ".rota", "tmp")
			old := filepath.Join(tempRoot, "old-run")
			for _, dir := range []string{old, filepath.Join(root, ".git")} {
				if err := os.MkdirAll(dir, 0o755); err != nil {
					t.Fatal(err)
				}
			}
			ageTree(t, old, time.Now().Add(-3*time.Hour))
			check := rotatree.InspectTempRoot(tempRoot)
			warning := check.SkipWarning()
			var wantLeft, wantWarn []string
			if tc.leaked {
				leaked := filepath.Join(sys, "rota-smoke.old")
				if err := os.Mkdir(leaked, 0o755); err != nil {
					t.Fatal(err)
				}
				ageTree(t, leaked, time.Now().Add(-3*time.Hour))
				wantLeft = []string{"1 leaked temp dirs under " + sys + " (1.0 KiB) that `rota reap --kind systmp --apply` would remove; preview with `rota reap --kind systmp`"}
			}
			if tc.preflight != "" {
				path, body := "workers.json", "broken"
				if tc.preflight == "round" {
					path, body = "config.json", `{"round":{"roster":42}}`
				}
				if err := os.WriteFile(filepath.Join(root, ".rota", path), []byte(body), 0o600); err != nil {
					t.Fatal(err)
				}
				// A file in place of the system temp root makes ReadDir fail on every
				// platform, including when tests run as root.
				sys = filepath.Join(sys, "not-a-directory")
				if err := os.WriteFile(sys, nil, 0o600); err != nil {
					t.Fatal(err)
				}
				warning = "system temp dir unreadable: "
			}
			d := testDeps()
			d.Git = func(_ context.Context, _ string, args ...string) (git.Result, error) {
				if args[0] == "rev-parse" {
					return git.Result{Stdout: filepath.Join(root, ".git") + "\n"}, nil
				}
				return git.Result{Stdout: "worktree " + root + "\n"}, nil
			}
			d.ReapEnv = func(context.Context, string) (round.Env, reap.HostOps) {
				return (round.Env{
					Git: d.Git, Base: "main",
					Snapshot: func(context.Context) ([]host.Agent, error) { return nil, nil },
				}).WithWorkerEnv(worker.Env{Config: worker.NoConfig}), nil
			}
			d.TempDir = func() string { return sys }
			d.ProcessUses = func() ([]reap.ProcUse, error) { return nil, nil }
			d.DiskUsage = fixedDisk(1000, 100000)
			d.SameVolume = func(string, string) bool { return true }
			in := doctor.Input{
				Dir: root,
				Exec: func(context.Context, proc.Cmd) (proc.Result, error) {
					return proc.Result{}, nil
				},
				Look: func(string) (string, bool) { return "", false },
			}
			d.doctorDiskInput(context.Background(), &in, nil, root)
			left, warn := in.ScanLeftovers()
			t.Logf("reclaimable entries: %d; diagnostics: %d", len(left), len(warn))
			if !reflect.DeepEqual(left, wantLeft) {
				t.Errorf("leftovers = %q, want %q", left, wantLeft)
			}
			if tc.preflight != "" {
				if len(warn) != 2 || !strings.HasPrefix(warn[0], "cleanup unavailable: ") || !strings.HasPrefix(warn[1], warning) {
					t.Fatalf("preflight and census diagnostics must both survive: %q", warn)
				}
				wantWarn = warn
			} else {
				wantWarn = []string{warning}
				if !reflect.DeepEqual(warn, wantWarn) {
					t.Errorf("census warnings = %q, want %q", warn, wantWarn)
				}
			}
			report := doctor.Run(context.Background(), in)
			seen := false
			for _, c := range report.Checks {
				if c.Name == "temp-root" && c.Detail == check.Detail && c.Hint == check.Hint {
					seen = true
				}
			}
			if !seen {
				t.Fatal("temp-root diagnostic lost")
			}
			for _, check := range report.Checks {
				if check.Name != "disk" {
					continue
				}
				want := "free space before a round; set doctor.minFreeDiskPercent to change the threshold"
				if tc.leaked {
					want = "reclaimable rota leftovers: " + wantLeft[0]
				}
				if tc.preflight != "" {
					want += "; " + strings.Join(wantWarn, "; ")
				}
				if check.Status != doctor.Warn || check.Hint != want {
					t.Fatalf("census diagnostic lost or labeled reclaimable: %+v", check)
				}
				return
			}
			t.Fatal("missing low-disk warning")
		})
	}
}

// A tmp entry a live process uses is listed by reap but held, so doctor must
// not call it reclaimable.
func TestDoctorLeftoversSkipsHeldTmpEntries(t *testing.T) {
	now := time.Now()
	tempRoot, root := t.TempDir(), t.TempDir()
	if err := os.WriteFile(filepath.Join(tempRoot, ".gitignore"), []byte("*\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, n := range []string{"free", "busy"} {
		p := filepath.Join(tempRoot, n)
		if err := os.MkdirAll(p, 0o755); err != nil {
			t.Fatal(err)
		}
		ageTree(t, p, now.Add(-3*time.Hour))
	}
	in := reapInput(root, tempRoot, "worktree "+root+"\n")
	in.ProcessUses = func() ([]reap.ProcUse, error) {
		return []reap.ProcUse{{PID: 7, Paths: []string{filepath.Join(tempRoot, "busy")}}}, nil
	}
	run := func(context.Context, string, ...string) (git.Result, error) { return git.Result{ExitCode: 1}, nil }
	got, _ := doctorLeftovers(context.Background(), run, "", t.TempDir(), &in, nil)
	if len(got) != 1 || !strings.HasPrefix(got[0], "1 entries under ") {
		t.Fatalf("leftovers = %q, want one line counting only the unheld entry", got)
	}
}

// Doctor and reap build one reap.Input, so a held-rule field one sets the
// other sets too: a field only reap fills would make doctor count differently.
func TestDoctorReapInputMatchesReapVerbInput(t *testing.T) {
	root, d := reapProject(t, nil, true)
	ctx := context.Background()
	if err := os.MkdirAll(filepath.Join(root, ".rota"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, ".rota", "config.json"), []byte(`{"round":{"roster":["kit","ben"]}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := ledger.Append(root, ledger.Entry{TS: time.Now(), Kind: ledger.KindAdopt, Slot: "kit", Detail: ledger.AdoptDetail("odd-branch")}); err != nil {
		t.Fatal(err)
	}
	set, err := d.roundSettings(root, roundConfigRequired)
	if err != nil || len(set.Roster) != 2 {
		t.Fatalf("roster = %v, %v", set.Roster, err)
	}
	want, _, err := d.reapInput(ctx, root, set.Roster)
	if err != nil {
		t.Fatal(err)
	}
	if !want.Adopted["odd-branch"] {
		t.Fatalf("fixture adopted = %v", want.Adopted)
	}
	got, warn := d.doctorReapInput(ctx, root)
	if got == nil || len(warn) != 0 {
		t.Fatalf("doctor input = %v, warn %v", got, warn)
	}
	if got.Root != want.Root || got.Base != want.Base || got.TempRoot != want.TempRoot || got.SystemTemp != want.SystemTemp ||
		got.SkillCache != want.SkillCache || got.SkillCacheKeep != want.SkillCacheKeep {
		t.Errorf("value fields differ:\ndoctor %+v\nreap   %+v", got, want)
	}
	has := func(in reap.Input) []bool {
		return []bool{in.Git != nil, in.Report != nil, in.Host != nil, in.Lease != nil, in.Refresh != nil, in.ProcessUses != nil, in.Adopted != nil}
	}
	if !reflect.DeepEqual(got.Roster, want.Roster) || !reflect.DeepEqual(got.Adopted, want.Adopted) {
		t.Errorf("held-rule data differs: doctor roster %v adopted %v, reap roster %v adopted %v", got.Roster, got.Adopted, want.Roster, want.Adopted)
	}
	if !reflect.DeepEqual(has(*got), has(want)) {
		t.Errorf("wired fields differ: doctor %v, reap %v", has(*got), has(want))
	}
}

func TestDoctorTempRootWarningFromLinkedWorktree(t *testing.T) {
	repo := gittest.NewRepo(t, "main")
	root := filepath.Join(repo, ".rota", "tmp")
	if err := os.MkdirAll(root, 0o700); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(root, ".gitignore")
	if err := os.WriteFile(marker, []byte("exported ignore\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	wt := filepath.Join(t.TempDir(), "wt")
	gittest.Run(t, repo, "worktree", "add", "-q", wt, "-b", "other")
	if err := os.Mkdir(filepath.Join(wt, ".rota"), 0o700); err != nil {
		t.Fatal(err)
	}
	d := doctorDeps(t, nil)
	d.Getwd = func() (string, error) { return wt, nil }
	d.Git = git.Exec
	d.DiskUsage = fixedDisk(90, 100)
	d.SameVolume = func(string, string) bool { return true }
	run := func() doctor.Report {
		in := doctorInput(context.Background(), d)
		if in.ProjectRoot != wt || in.TempRoot != root {
			t.Fatalf("project %q, temp root %q", in.ProjectRoot, in.TempRoot)
		}
		return doctor.Run(context.Background(), in)
	}
	var found bool
	for _, c := range run().Checks {
		if c.Name == "temp-root" {
			found = true
			if c.Status != doctor.Warn || !strings.Contains(c.Detail, marker) || !strings.Contains(c.Hint, "rota git tmp-dir") {
				t.Fatalf("warning: %+v", c)
			}
		}
	}
	if !found {
		t.Fatal("normal doctor input did not report main checkout marker")
	}
	backup := filepath.Join(t.TempDir(), "gitignore")
	if err := os.Rename(marker, backup); err != nil {
		t.Fatal(err)
	}
	if out := trRunWith(t, d, repo, "", "git", "tmp-dir"); out.code != 0 {
		t.Fatalf("repair failed: %s %s", out.stdout, out.stderr)
	}
	if b, err := os.ReadFile(marker); err != nil || string(b) != "*\n" {
		t.Fatalf("repair did not restore the main checkout marker: %q, %v", b, err)
	}
	for _, c := range run().Checks {
		if c.Name == "temp-root" {
			t.Fatalf("doctor still warns after repair: %+v", c)
		}
	}
}
