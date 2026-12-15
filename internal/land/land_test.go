package land

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/l4ci/rota/internal/git"
	"github.com/l4ci/rota/internal/gittest"
	"github.com/l4ci/rota/internal/tracker"
)

// repo is a real git repo on main with one commit.
type repo struct {
	t   *testing.T
	dir string
}

func newRepo(t *testing.T) *repo {
	r := &repo{t: t, dir: gittest.TempDir(t)}
	gittest.Init(t, r.dir, "main")
	r.commit("work.txt", "base\n")
	return r
}

func (r *repo) commit(file, body string) {
	gittest.Commit(r.t, r.dir, "edit "+file, file, body)
}

func (r *repo) run(args ...string) (git.Result, error) {
	cmd := exec.Command("git", args...)
	cmd.Dir = r.dir
	cmd.Env = append(os.Environ(), "LC_ALL=C")
	var so, se strings.Builder
	cmd.Stdout, cmd.Stderr = &so, &se
	err := cmd.Run()
	code := 0
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		code, err = ee.ExitCode(), nil
	}
	return git.Result{Stdout: so.String(), Stderr: se.String(), ExitCode: code}, err
}

// forge refuses a merge pinned to a commit that is no longer the PR head, as
// both forges do, and records what it was asked.
type forge struct {
	head string
	got  []tracker.MergeOpts
}

func (f *forge) PRRequestMerge(_ context.Context, _ int, o tracker.MergeOpts) error {
	f.got = append(f.got, o)
	if o.HeadSHA != f.head {
		return &tracker.Error{Kind: tracker.KindFailed, Code: 1, Message: "head branch was modified"}
	}
	return nil
}

func (f *forge) PRMerge(ctx context.Context, pr int, o tracker.MergeOpts) (string, error) {
	return "merged", f.PRRequestMerge(ctx, pr, o)
}

// TestLocalAndForgeAgree pins the behaviour both adapters share: an unpinned
// merge is refused, and a push after the verified commit never lands.
func TestLocalAndForgeAgree(t *testing.T) {
	t.Run("unpinned is refused", func(t *testing.T) {
		r := newRepo(t)
		if err := MergeLocal(r.run, "", "m", r.run); !errors.Is(err, ErrUnpinned) {
			t.Errorf("local: %v", err)
		}
		f := &forge{head: "abc"}
		if err := RequestForge(context.Background(), f, 1, "", false); !errors.Is(err, ErrUnpinned) {
			t.Errorf("forge request: %v", err)
		}
		if _, err := MergeForge(context.Background(), f, 1, "", true); !errors.Is(err, ErrUnpinned) {
			t.Errorf("forge merge: %v", err)
		}
		if len(f.got) != 0 {
			t.Errorf("forge was called: %v", f.got)
		}
	})

	t.Run("a push after the pin does not land", func(t *testing.T) {
		f := &forge{head: "newhead"} // the PR head moved past the pinned sha
		if err := RequestForge(context.Background(), f, 1, "pinned", false); err == nil {
			t.Error("forge landed a stale pin")
		}
		if got := f.got[0]; got.HeadSHA != "pinned" {
			t.Errorf("forge was not pinned: %+v", got)
		}
	})

	t.Run("a conflict aborts and leaves the tree as it was", func(t *testing.T) {
		r := newRepo(t)
		gittest.Run(r.t, r.dir, "checkout", "-q", "-b", "feat")
		r.commit("work.txt", "feat side\n")
		pin := gittest.Run(r.t, r.dir, "rev-parse", "HEAD")
		gittest.Run(r.t, r.dir, "checkout", "-q", "main")
		r.commit("work.txt", "main side\n")
		before := gittest.Run(r.t, r.dir, "rev-parse", "HEAD")

		err := MergeLocal(r.run, pin, "merge feat", r.run)
		var ce *ConflictError
		if !errors.As(err, &ce) {
			t.Fatalf("err = %v, want *ConflictError", err)
		}
		if after := gittest.Run(r.t, r.dir, "rev-parse", "HEAD"); after != before {
			t.Errorf("HEAD moved: %s -> %s", before, after)
		}
		if st := gittest.Run(r.t, r.dir, "status", "--porcelain"); st != "" {
			t.Errorf("tree dirty after abort: %q", st)
		}
	})
}

func TestMergeLocalRefusalWithoutMergeState(t *testing.T) {
	const refusal = "error: Your local changes to the following files would be overwritten by merge: work.txt"
	run := func(args ...string) (git.Result, error) {
		return git.Result{ExitCode: 2, Stderr: refusal}, nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	recovery := RecoveryGit(ctx, func(ctx context.Context, _ string, args ...string) (git.Result, error) {
		if ctx.Err() != nil {
			t.Fatalf("recovery inherited cancellation: %v", ctx.Err())
		}
		switch strings.Join(args, " ") {
		case "merge --abort":
			return git.Result{ExitCode: 128, Stderr: "fatal: There is no merge to abort (MERGE_HEAD missing)."}, nil
		case "rev-parse -q --verify MERGE_HEAD":
			return git.Result{ExitCode: 1}, nil
		default:
			t.Fatalf("unexpected recovery command: %v", args)
			return git.Result{}, nil
		}
	}, "unused")
	err := MergeLocal(run, "pin", "message", recovery)
	var me *MergeError
	if !errors.As(err, &me) || me.Code != 2 || me.Out != refusal {
		t.Fatalf("err = %v, want original *MergeError with exit 2 and git's refusal", err)
	}
	if errors.As(err, new(*CleanupError)) {
		t.Fatalf("refusal without merge state became cleanup failure: %v", err)
	}
	if f := Classify(err); f.Kind != FailMerge {
		t.Fatalf("classification = %v, want FailMerge", f.Kind)
	}
}

func TestMergeLocalRecovery(t *testing.T) {
	for _, tc := range []struct {
		name     string
		merge    git.Result
		mergeErr error
		abort    git.Result
		abortErr error
		state    git.Result
		stateErr error
	}{
		{name: "conflict abort fails", merge: git.Result{ExitCode: 1, Stdout: "CONFLICT in work.txt"}, abort: git.Result{ExitCode: 128, Stderr: "index.lock exists"}},
		{name: "non-conflict abort fails", merge: git.Result{ExitCode: 128, Stderr: "hook failed"}, abort: git.Result{ExitCode: 128, Stderr: "index.lock exists"}},
		{name: "state probe fails", merge: git.Result{ExitCode: 2, Stderr: "dirty file"}, abort: git.Result{ExitCode: 128}, state: git.Result{ExitCode: 128}},
		{name: "state probe runner fails", merge: git.Result{ExitCode: 2, Stderr: "dirty file"}, abort: git.Result{ExitCode: 128}, state: git.Result{ExitCode: 1}, stateErr: context.DeadlineExceeded},
		{name: "cancelled merge abort fails", mergeErr: context.Canceled, abortErr: context.DeadlineExceeded},
		{name: "timed out merge abort succeeds", mergeErr: context.DeadlineExceeded},
		{name: "runner error abort succeeds", mergeErr: errors.New("runner failed")},
		{name: "conflict abort succeeds", merge: git.Result{ExitCode: 1, Stdout: "CONFLICT in work.txt"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			aborts := 0
			run := func(args ...string) (git.Result, error) {
				if strings.Join(args, " ") == "rev-parse -q --verify MERGE_HEAD" {
					return tc.state, tc.stateErr
				}
				if strings.Join(args, " ") == "merge --abort" {
					aborts++
					return tc.abort, tc.abortErr
				}
				return tc.merge, tc.mergeErr
			}
			err := MergeLocal(run, "pin", "message", run)
			if aborts != 1 {
				t.Errorf("abort attempts = %d, want 1", aborts)
			}
			if err == nil {
				t.Fatal("merge failure lost")
			}
			if tc.mergeErr != nil && !errors.Is(err, tc.mergeErr) {
				t.Errorf("merge error lost: %v", err)
			}
			if tc.abortErr != nil && !errors.Is(err, tc.abortErr) {
				t.Errorf("abort error lost: %v", err)
			}
			if tc.abort.ExitCode != 0 || tc.abortErr != nil {
				if f := Classify(err); f.Kind != FailCleanup {
					t.Errorf("classification = %v, want FailCleanup", f.Kind)
				}
				for _, want := range []string{"git merge --abort", "git status", tc.merge.Stdout, tc.merge.Stderr, tc.abort.Stderr} {
					if !strings.Contains(err.Error(), want) {
						t.Errorf("error %q missing %q", err, want)
					}
				}
				if strings.Contains(err.Error(), "merge aborted") {
					t.Errorf("false restoration claim: %v", err)
				}
			} else if tc.mergeErr == nil && !strings.Contains(err.Error(), "merge aborted") {
				t.Errorf("successful abort not reported: %v", err)
			}
		})
	}
}

func TestMergeLocalDirtyTrackedFile(t *testing.T) {
	r := newRepo(t)
	gittest.Run(t, r.dir, "checkout", "-q", "-b", "feat")
	r.commit("work.txt", "feature\n")
	pin := gittest.Run(t, r.dir, "rev-parse", "HEAD")
	gittest.Run(t, r.dir, "checkout", "-q", "main")
	before := gittest.Run(t, r.dir, "rev-parse", "HEAD")
	const dirty = "uncommitted work\n"
	gittest.Write(t, r.dir, "work.txt", dirty)

	err := MergeLocal(r.run, pin, "merge feat", r.run)
	if f := Classify(err); f.Kind != FailMerge || !strings.Contains(f.Out, "would be overwritten by merge") {
		t.Fatalf("err = %v, want dirty-file merge refusal", err)
	}
	if after := gittest.Run(t, r.dir, "rev-parse", "HEAD"); after != before {
		t.Errorf("HEAD moved: %s -> %s", before, after)
	}
	body, readErr := os.ReadFile(r.dir + "/work.txt")
	if readErr != nil || string(body) != dirty {
		t.Errorf("dirty file changed: %q, %v", body, readErr)
	}
}

// The runner reports an interruption after a real merge wrote MERGE_HEAD.
// Recovery must still run after the caller's context is cancelled.
func TestInterruptedMergeRestoresTree(t *testing.T) {
	for _, failure := range []error{context.Canceled, context.DeadlineExceeded} {
		t.Run(failure.Error(), func(t *testing.T) {
			r := newRepo(t)
			gittest.Run(r.t, r.dir, "checkout", "-q", "-b", "feat")
			r.commit("work.txt", "feature\n")
			pin := gittest.Run(r.t, r.dir, "rev-parse", "HEAD")
			gittest.Run(r.t, r.dir, "checkout", "-q", "main")
			r.commit("work.txt", "main\n")
			before := gittest.Run(r.t, r.dir, "rev-parse", "HEAD")
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			run := func(args ...string) (git.Result, error) {
				res, err := r.run(args...)
				if err != nil {
					t.Fatal(err)
				}
				if res.ExitCode != 1 {
					t.Fatalf("expected actual conflict, got %+v", res)
				}
				gittest.Run(r.t, r.dir, "rev-parse", "--verify", "MERGE_HEAD")
				cancel()
				return res, failure
			}
			recovery := RecoveryGit(ctx, func(cleanup context.Context, dir string, args ...string) (git.Result, error) {
				if cleanup.Err() != nil {
					t.Fatalf("cleanup inherited cancellation: %v", cleanup.Err())
				}
				deadline, ok := cleanup.Deadline()
				if !ok || time.Until(deadline) > git.Timeout {
					t.Fatal("cleanup is not bounded")
				}
				return git.Exec(cleanup, dir, args...)
			}, r.dir)
			err := MergeLocal(run, pin, "merge", recovery)
			if !errors.Is(err, failure) {
				t.Fatalf("original failure lost: %v", err)
			}
			var ce *CleanupError
			if errors.As(err, &ce) {
				t.Fatalf("recovery failed: %v", err)
			}
			if gittest.Run(r.t, r.dir, "rev-parse", "HEAD") != before || gittest.Run(r.t, r.dir, "status", "--porcelain") != "" {
				t.Fatal("tree was not restored")
			}
			res, err := r.run("rev-parse", "--verify", "-q", "MERGE_HEAD")
			if err != nil || res.ExitCode == 0 {
				t.Fatal("MERGE_HEAD left behind")
			}
		})
	}
}
