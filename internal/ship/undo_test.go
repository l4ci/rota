package ship

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/l4ci/rota/internal/blockedby"
	"github.com/l4ci/rota/internal/git"
	"github.com/l4ci/rota/internal/land"
)

// fakeGit answers by the joined argument list; an unknown call exits 1.
type fakeGit struct {
	out   map[string]string
	fail  map[string]bool
	calls []string
}

func (f *fakeGit) Run(args ...string) (git.Result, error) {
	k := strings.Join(args, " ")
	f.calls = append(f.calls, k)
	if f.fail[k] {
		return git.Result{ExitCode: 128, Stderr: "fatal: boom\n"}, nil
	}
	v, ok := f.out[k]
	if !ok {
		return git.Result{ExitCode: 1}, nil
	}
	return git.Result{Stdout: v + "\n"}, nil
}

// cycleRepo is a main whose HEAD is a clean rota cycle merge M over P and T.
func cycleRepo() *fakeGit {
	return &fakeGit{out: map[string]string{
		"rev-list --parents -1 HEAD":                      "M P T",
		"log --first-parent --merges --pretty=%H %s main": "M merge: cycle 1",
		"rev-list --first-parent main":                    "M\nP",
		"log -1 --pretty=%s M":                            "merge: cycle 1",
		"rev-parse --short M":                             "mmm",
		"rev-parse M^1":                                   "P",
		"rev-parse --short P":                             "ppp",
		"rev-parse M^2":                                   "T",
		"log --format=%h %at %ae %s M^1..M":               "mmm 1 a@b merge: cycle 1\naaa 1 a@b x\nbbb 1 a@b y",
		"log --no-merges --format=%B M^1..M":              "work",
		"rev-parse --verify abc^{commit}":                 "M",
		"rev-list --parents -n 1 M":                       "M P T",
		"log --first-parent --oneline M..main":            "",
		"for-each-ref --format=%(refname:short) --points-at T refs/remotes/": "",
		"diff --name-only --no-renames -z M^1 main":                          "",
	}}
}

func TestPlanUndoGuards(t *testing.T) {
	cases := []struct {
		name     string
		edit     func(*fakeGit)
		cur      string
		dirty    []string
		opts     UndoOpts
		by       string // expected Refusal.By; "" for another error
		wantMsg  string
		wantHint string
		wantKind string // "notfound" | "git"
	}{
		{name: "detached head", cur: "", by: "not on base branch", wantMsg: "currently on (detached HEAD)"},
		{name: "other branch", cur: "feat", by: "not on base branch", wantMsg: "must run on the base branch (main), currently on feat"},
		{name: "dirty tree", cur: "main", dirty: []string{"a.txt"}, by: "dirty tree", wantMsg: "uncommitted changes in a.txt", wantHint: "git stash push -u -- <path>"},
		{name: "dirty tree beside an owned file", cur: "main", dirty: []string{"own.md", "a.txt"}, by: "dirty tree", wantMsg: "uncommitted changes in a.txt",
			opts: UndoOpts{Owns: func(p string) bool { return p == "own.md" }}},
		{name: "merge lookup fails", cur: "main", wantKind: "git",
			edit: func(f *fakeGit) { f.fail["log --first-parent --merges --pretty=%H %s main"] = true }},
		{name: "subject is not a cycle", cur: "main", by: "merge subject", wantMsg: "most recent merge on main is not a rota cycle merge (subject: Merge branch x)",
			edit: func(f *fakeGit) { f.out["log --first-parent --merges --pretty=%H %s main"] = "M Merge branch x" }},
		{name: "tip pushed", cur: "main", by: "pr mode", wantMsg: "remote ref(s) at the cycle tip: origin/x, origin/y",
			edit: func(f *fakeGit) {
				f.out["for-each-ref --format=%(refname:short) --points-at T refs/remotes/"] = "origin/x\norigin/y"
			}},
		{name: "post-merge log fails", cur: "main", wantKind: "git",
			edit: func(f *fakeGit) { f.fail["log --first-parent --oneline M..main"] = true }},
		{name: "remote refs read fails", cur: "main", wantKind: "git",
			edit: func(f *fakeGit) {
				f.fail["for-each-ref --format=%(refname:short) --points-at T refs/remotes/"] = true
			}},
		{name: "cycle hashes read fails", cur: "main", wantKind: "git",
			edit: func(f *fakeGit) { f.fail["log --format=%h %at %ae %s M^1..M"] = true }},
		{name: "rev-parse fails", cur: "main", wantKind: "git",
			edit: func(f *fakeGit) { f.fail["rev-parse --short M"] = true }},
		{name: "cycle is not a commit", cur: "main", opts: UndoOpts{Cycle: "zzz"}, wantKind: "notfound", wantMsg: "--cycle hash 'zzz' is not a valid commit"},
		{name: "cycle is not a merge", cur: "main", opts: UndoOpts{Cycle: "abc"}, by: "not a merge", wantMsg: "--cycle commit abc is not a merge commit",
			edit: func(f *fakeGit) { f.out["rev-list --parents -n 1 M"] = "M P" }},
		{name: "cycle history read fails", cur: "main", opts: UndoOpts{Cycle: "abc"}, wantKind: "git",
			edit: func(f *fakeGit) { f.fail["rev-list --first-parent main"] = true }},
		{name: "cycle subject", cur: "main", opts: UndoOpts{Cycle: "abc"}, by: "merge subject", wantMsg: "--cycle commit abc has subject not matching '^merge: ' (subject: wip)",
			edit: func(f *fakeGit) { f.out["log -1 --pretty=%s M"] = "wip" }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := cycleRepo()
			f.fail = map[string]bool{}
			if tc.edit != nil {
				tc.edit(f)
			}
			_, err := PlanUndo(f, "main", tc.cur, tc.dirty, tc.opts)
			if err == nil {
				t.Fatal("want an error, got a plan")
			}
			var r *Refusal
			var nf *NotFoundError
			var ge *GitError
			switch {
			case tc.by != "":
				if !errors.As(err, &r) || r.By != tc.by {
					t.Fatalf("want refusal %q, got %#v", tc.by, err)
				}
				if !strings.Contains(r.Hint, tc.wantHint) {
					t.Errorf("hint %q lacks %q", r.Hint, tc.wantHint)
				}
			case tc.wantKind == "notfound":
				if !errors.As(err, &nf) {
					t.Fatalf("want NotFoundError, got %#v", err)
				}
			case tc.wantKind == "git":
				if !errors.As(err, &ge) {
					t.Fatalf("want GitError, got %#v", err)
				}
			}
			if !strings.Contains(err.Error(), tc.wantMsg) {
				t.Errorf("message %q lacks %q", err.Error(), tc.wantMsg)
			}
		})
	}
}

func TestPlanUndoResolves(t *testing.T) {
	f := cycleRepo()
	got := map[string]bool{}
	p, err := PlanUndo(f, "main", "main", nil, UndoOpts{IDs: func(undone func(id, hash string) (bool, error)) ([]string, error) {
		for _, h := range []string{"aaa", "bbb", "mmm", ""} {
			got[h], _ = undone("T01", h)
		}
		return []string{"T01"}, nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	want := UndoPlan{Base: "main", Merge: "M", Short: "mmm", Subject: "merge: cycle 1", PreMerge: "P", PreShort: "ppp", IDs: []string{"T01"}}
	if p.Base != want.Base || p.Merge != want.Merge || p.Short != want.Short || p.Subject != want.Subject ||
		p.PreMerge != want.PreMerge || p.PreShort != want.PreShort || p.PostCount != 0 || len(p.IDs) != 1 {
		t.Errorf("plan = %+v, want %+v", p, want)
	}
	if got[""] || !got["aaa"] || !got["bbb"] || !got["mmm"] {
		t.Errorf("undone = %v, want aaa, bbb and mmm only", got)
	}
	for _, c := range f.calls {
		if strings.HasPrefix(c, "reset") {
			t.Fatalf("PlanUndo ran %q; it must be read-only", c)
		}
	}
}

func TestApplyUndo(t *testing.T) {
	plan := UndoPlan{Merge: "M", IDs: []string{"T01", "T02"}}

	t.Run("reset then restore", func(t *testing.T) {
		f := &fakeGit{out: map[string]string{"reset --hard M^1": ""}}
		var restored []string
		if err := ApplyUndo(f, "", plan, func(ids []string) error { restored = ids; return nil }); err != nil {
			t.Fatal(err)
		}
		if len(restored) != 2 || len(f.calls) != 1 {
			t.Errorf("restored %v after calls %v", restored, f.calls)
		}
	})
	t.Run("reset failure skips restore", func(t *testing.T) {
		f := &fakeGit{fail: map[string]bool{"reset --hard M^1": true}}
		err := ApplyUndo(f, "", plan, func([]string) error { t.Fatal("restore ran after a failed reset"); return nil })
		var ge *GitError
		if !errors.As(err, &ge) {
			t.Fatalf("want GitError, got %#v", err)
		}
	})
	t.Run("restore failure is partial", func(t *testing.T) {
		f := &fakeGit{out: map[string]string{"reset --hard M^1": "", "rev-parse --short HEAD": "ppp"}}
		boom := errors.New("tracker down")
		err := ApplyUndo(f, "", plan, func([]string) error { return boom })
		var pe *PartialError
		if !errors.As(err, &pe) || pe.Head != "ppp" || !errors.Is(err, boom) {
			t.Fatalf("want PartialError at ppp wrapping boom, got %#v", err)
		}
		if !strings.Contains(err.Error(), "the reset already happened (HEAD is now ppp)") {
			t.Errorf("message = %q", err.Error())
		}
	})
	t.Run("no items skips restore", func(t *testing.T) {
		f := &fakeGit{out: map[string]string{"reset --hard M^1": ""}}
		if err := ApplyUndo(f, "", UndoPlan{Merge: "M"}, func([]string) error { t.Fatal("restore ran with no items"); return nil }); err != nil {
			t.Fatal(err)
		}
	})
}

// resetGit is a git whose reset --hard replaces one file, brings one back and
// drops one, then exits with code.
type resetGit struct {
	dir  string
	code int
}

func (g resetGit) Run(args ...string) (git.Result, error) {
	if args[0] != "reset" {
		return git.Result{Stdout: "ppp\n"}, nil
	}
	for _, f := range []string{"edited.md", "deleted.md"} {
		if err := os.WriteFile(filepath.Join(g.dir, f), []byte("old\n"), 0o644); err != nil {
			return git.Result{}, err
		}
	}
	return git.Result{ExitCode: g.code}, os.RemoveAll(filepath.Join(g.dir, "sub"))
}

func TestApplyUndoKeepsFiles(t *testing.T) {
	for _, code := range []int{0, 128} {
		dir := t.TempDir()
		added := filepath.Join(dir, "sub", "added.md")
		if err := os.Mkdir(filepath.Dir(added), 0o755); err != nil {
			t.Fatal(err)
		}
		for _, f := range []string{filepath.Join(dir, "edited.md"), added} {
			if err := os.WriteFile(f, []byte("mine\n"), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		err := ApplyUndo(resetGit{dir, code}, dir, UndoPlan{Merge: "M", Keep: []string{"deleted.md", "edited.md", "sub/added.md"}}, nil)
		if failed := errors.As(err, new(*GitError)); failed != (code != 0) || (err != nil) != failed {
			t.Errorf("reset exit %d: err = %v", code, err)
		}
		for _, f := range []string{filepath.Join(dir, "edited.md"), added} {
			if b, err := os.ReadFile(f); string(b) != "mine\n" {
				t.Errorf("reset exit %d: %s = %q, %v", code, f, b, err)
			}
		}
		if _, err := os.Stat(filepath.Join(dir, "deleted.md")); !os.IsNotExist(err) {
			t.Errorf("reset exit %d: a deleted file came back: %v", code, err)
		}
	}
}

// realGit runs git in a directory, for tests that need a real merge commit.
type realGit string

func (d realGit) Run(args ...string) (git.Result, error) {
	return git.Exec(context.Background(), string(d), args...)
}

// TestPlanUndoLandingSubjects feeds subjects made by the land producers to
// undo: a gate merge is rolled back, a train or sync merge is refused on
// purpose (see land.IsCycleMerge).
func TestPlanUndoLandingSubjects(t *testing.T) {
	cases := []struct {
		name    string
		subject func(branch string) string
		refused bool
	}{
		{"gate merge", func(b string) string { return land.MergeSubject(b, "main") }, false},
		{"train merge", func(b string) string { return land.TrainSubject(b, "main") }, true},
		{"sync merge", func(b string) string { return land.SyncSubject(b, "main") }, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			g := realGit(dir)
			sh := func(args ...string) {
				t.Helper()
				if r, err := g.Run(args...); err != nil || r.ExitCode != 0 {
					t.Fatalf("git %v: %v %+v", args, err, r)
				}
			}
			sh("init", "-q", "-b", "main")
			sh("commit", "-q", "--allow-empty", "-m", "seed")
			sh("checkout", "-q", "-b", "work")
			sh("commit", "-q", "--allow-empty", "-m", "work")
			sh("checkout", "-q", "main")
			tip, err := g.Run("rev-parse", "work")
			if err != nil {
				t.Fatal(err)
			}
			if err := land.MergeLocal(g.Run, strings.TrimSpace(tip.Stdout), tc.subject("work"), g.Run); err != nil {
				t.Fatal(err)
			}
			_, err = PlanUndo(g, "main", "main", nil, UndoOpts{})
			var r *Refusal
			switch {
			case tc.refused && (!errors.As(err, &r) || r.By != blockedby.MergeSubject):
				t.Fatalf("want a %q refusal, got %v", blockedby.MergeSubject, err)
			case !tc.refused && err != nil:
				t.Fatalf("undo refused a gate merge: %v", err)
			}
		})
	}
}

// undoRepo is a real repo on main with a seed commit; commit and merge add to
// whatever branch is checked out.
type undoRepo struct {
	realGit
	t *testing.T
}

func newUndoRepo(t *testing.T) undoRepo {
	t.Helper()
	r := undoRepo{realGit(t.TempDir()), t}
	r.sh("init", "-q", "-b", "main")
	r.commit("seed")
	return r
}

func (r undoRepo) sh(args ...string) string {
	r.t.Helper()
	res, err := r.Run(args...)
	if err != nil || res.ExitCode != 0 {
		r.t.Fatalf("git %v: %v %+v", args, err, res)
	}
	return strings.TrimSpace(res.Stdout)
}

func (r undoRepo) commit(msg string) { r.sh("commit", "-q", "--allow-empty", "-m", msg) }

// merge lands a one-commit side branch on the current branch and returns the
// merge commit.
func (r undoRepo) merge(branch, subject string) string {
	r.t.Helper()
	back := r.sh("symbolic-ref", "--short", "HEAD")
	r.sh("checkout", "-q", "-b", branch)
	r.commit("work on " + branch)
	r.sh("checkout", "-q", back)
	r.sh("merge", "-q", "--no-ff", branch, "-m", subject)
	return r.sh("rev-parse", "HEAD")
}

func wantRefusal(t *testing.T, err error, by, msg string) *Refusal {
	t.Helper()
	var r *Refusal
	if !errors.As(err, &r) || r.By != by {
		t.Fatalf("want refusal %q, got %v", by, err)
	}
	if !strings.Contains(r.Msg, msg) {
		t.Errorf("message %q lacks %q", r.Msg, msg)
	}
	return r
}

func TestPlanUndoCycleOffBaseHistory(t *testing.T) {
	t.Run("base is behind the merge", func(t *testing.T) {
		g := newUndoRepo(t)
		g.sh("checkout", "-q", "-b", "ahead")
		g.commit("not on main")
		m := g.merge("work", "merge: ahead")
		g.sh("checkout", "-q", "main")
		for _, allow := range []bool{false, true} {
			_, err := PlanUndo(g, "main", "main", nil, UndoOpts{Cycle: m, AllowPost: allow})
			wantRefusal(t, err, "not on base history", "not on the first-parent history of main")
		}
	})
	t.Run("merge reached only through a second parent", func(t *testing.T) {
		g := newUndoRepo(t)
		g.sh("checkout", "-q", "-b", "side")
		m := g.merge("work", "merge: inside side")
		g.sh("checkout", "-q", "main")
		g.sh("merge", "-q", "--no-ff", "side", "-m", "Merge branch side")
		_, err := PlanUndo(g, "main", "main", nil, UndoOpts{Cycle: m, AllowPost: true})
		wantRefusal(t, err, "not on base history", "not on the first-parent history of main")
	})
}

func TestPlanUndoPostMergeCommits(t *testing.T) {
	cases := []struct {
		name  string
		after func(undoRepo)
		named string
		count int
	}{
		{"a plain commit", func(g undoRepo) { g.commit("chore: after") }, "chore: after", 1},
		{"another merge", func(g undoRepo) { g.merge("other", "Merge branch other") }, "Merge branch other", 1},
		{"more than the message lists", func(g undoRepo) {
			for range 12 {
				g.commit("chore: more")
			}
		}, "and 2 more", 12},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			g := newUndoRepo(t)
			g.merge("older", "merge: older cycle")
			m := g.merge("work", "merge: latest cycle")
			tc.after(g)
			head := g.sh("rev-parse", "HEAD")

			_, err := PlanUndo(g, "main", "main", nil, UndoOpts{})
			r := wantRefusal(t, err, blockedby.PostMergeCommits, tc.named)
			if strings.Contains(r.Hint, "git revert") || !strings.Contains(r.Hint, "--allow-post-merge") {
				t.Errorf("hint = %q", r.Hint)
			}

			p, err := PlanUndo(g, "main", "main", nil, UndoOpts{AllowPost: true})
			if err != nil {
				t.Fatal(err)
			}
			if p.Merge != m || p.PostCount != tc.count {
				t.Errorf("plan = %+v, want %d commit(s) after %s", p, tc.count, m)
			}
			if got := g.sh("rev-parse", "HEAD"); got != head {
				t.Errorf("PlanUndo moved HEAD to %s", got)
			}
		})
	}
}

// Without a cycle merge behind it, HEAD's own shape names the refusal.
func TestPlanUndoNoCycleMerge(t *testing.T) {
	t.Run("plain commit", func(t *testing.T) {
		g := newUndoRepo(t)
		g.commit("chore: squashed")
		_, err := PlanUndo(g, "main", "main", nil, UndoOpts{AllowPost: true})
		r := wantRefusal(t, err, blockedby.NotAMerge, "HEAD is not a merge commit")
		if !strings.Contains(r.Hint, "git revert HEAD") {
			t.Errorf("hint = %q", r.Hint)
		}
	})
	t.Run("root commit", func(t *testing.T) {
		_, err := PlanUndo(newUndoRepo(t), "main", "main", nil, UndoOpts{})
		wantRefusal(t, err, blockedby.NotAMerge, "unexpected HEAD shape (0 parents)")
	})
	t.Run("foreign merge", func(t *testing.T) {
		g := newUndoRepo(t)
		g.merge("work", "Merge branch x")
		_, err := PlanUndo(g, "main", "main", nil, UndoOpts{})
		wantRefusal(t, err, blockedby.MergeSubject, "most recent merge on main is not a rota cycle merge (subject: Merge branch x)")
	})
}

// `ship finish --commit <merge>` writes the merge's own hash on the done line.
func TestPlanUndoCollectsMergeHash(t *testing.T) {
	g := newUndoRepo(t)
	m := g.merge("work", "merge: cycle")
	if _, err := PlanUndo(g, "main", "main", nil, UndoOpts{IDs: func(undone func(id, hash string) (bool, error)) ([]string, error) {
		for _, rev := range []string{m, m + "^2"} {
			h := g.sh("rev-parse", "--short", rev)
			if ok, err := undone("T01", h); !ok || err != nil {
				t.Errorf("undone(%s) = %v, %v (%s)", h, ok, err, rev)
			}
		}
		return nil, nil
	}}); err != nil {
		t.Fatal(err)
	}
}

func TestPlanUndoIDsErrorRefuses(t *testing.T) {
	boom := errors.New("read failed")
	_, err := PlanUndo(cycleRepo(), "main", "main", nil, UndoOpts{IDs: func(func(id, hash string) (bool, error)) ([]string, error) { return nil, boom }})
	if !errors.Is(err, boom) {
		t.Errorf("err = %v, want the IDs error", err)
	}
}
