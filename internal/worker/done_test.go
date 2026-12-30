package worker

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/l4ci/rota/internal/exitcode"
	"github.com/l4ci/rota/internal/git"
	"github.com/l4ci/rota/internal/gittest"
	"github.com/l4ci/rota/internal/proof"
	"github.com/l4ci/rota/internal/tracker"
)

const doneHead = "abcdef1234567890"

// doneRig is a registry with one busy slot and the fakes Done reaches outside
// package worker. git answers like a clean, pushed branch unless a test says
// otherwise.
type doneRig struct {
	t      *testing.T
	root   string
	deps   DoneDeps
	status string // `git status --porcelain` output
	remote string // <remoteName>/<branch> sha, "" when never pushed
	// remoteName is the remote the pushed copy lives on; "" means origin.
	remoteName string
	rows       map[string][]proof.Row
	closed     map[string]bool
	files      []string
	ran        []string
}

func newDoneRig(t *testing.T, slotJSON, cfg string) *doneRig {
	t.Helper()
	r := &doneRig{t: t, root: t.TempDir(), remote: doneHead, rows: map[string][]proof.Row{}, closed: map[string]bool{}}
	if err := os.MkdirAll(filepath.Join(r.root, ".rota"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(r.root, ".rota", "workers.json"), []byte(`{"slots":[`+slotJSON+`]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	e := Env{Config: memConfig(t, cfg)}
	e.Git = func(ctx context.Context, dir string, args ...string) (git.Result, error) {
		name := r.remoteName
		if name == "" {
			name = "origin"
		}
		switch strings.Join(args, " ") {
		case "rev-parse --abbrev-ref HEAD":
			return git.Result{Stdout: "ben/7-x\n"}, nil
		case "status --porcelain":
			return git.Result{Stdout: r.status}, nil
		case "remote get-url " + name:
			return git.Result{ExitCode: 1}, nil
		case "rev-parse --verify --quiet refs/remotes/" + name + "/ben/7-x":
			if r.remote == "" {
				return git.Result{ExitCode: 1}, nil
			}
			return git.Result{Stdout: r.remote + "\n"}, nil
		case "rev-parse HEAD", "rev-parse --verify --quiet ben/7-x^{commit}":
			return git.Result{Stdout: doneHead + "\n"}, nil
		}
		if strings.HasPrefix(strings.Join(args, " "), "rev-parse --verify --quiet refs/remotes/") { // a remote the branch was not pushed to
			return git.Result{ExitCode: 1}, nil
		}
		if args[0] == "rev-parse" && args[1] == "--git-common-dir" { // the ledger row's lease lookup
			return git.Result{ExitCode: 128}, nil
		}
		t.Fatalf("unexpected git %v", args)
		return git.Result{}, nil
	}
	r.deps = DoneDeps{
		Env: e,
		ExpandFiles: func(dir, base string, lines []string) ([]string, error) {
			return lines, nil
		},
		ChangedFiles: func(dir, base string) ([]string, error) { return r.files, nil },
		ProofRows:    func(id string) ([]proof.Row, error) { return r.rows[id], nil },
		Closed:       func(id string) bool { return r.closed[id] },
		RunTargeted: func(dir, command, base, head string, ids []string) (string, error) {
			r.ran = append(r.ran, command)
			return command, nil
		},
	}
	return r
}

func (r *doneRig) done(req DoneRequest) (*DoneResult, error) {
	r.t.Helper()
	req.Root, req.PoolRoot, req.Slot = r.root, r.root, "ben"
	return Done(req, r.deps)
}

func (r *doneRig) state() string {
	return LoadRegistryTolerant(r.root).Slot("ben").State()
}

func (r *doneRig) pass(id, check string) {
	r.rows[id] = append(r.rows[id], proof.Row{Check: check, Result: "PASS", Sha: doneHead})
}

func wantExit(t *testing.T, err error, code int) {
	t.Helper()
	var ee *exitcode.Error
	if !errors.As(err, &ee) || ee.Exit != code {
		t.Fatalf("err %v, want exit %d", err, code)
	}
}

const (
	oneSlot    = `{"name":"ben","branch":"ben/7-x","task":"7","state":"busy"}`
	bundleSlot = `{"name":"ben","branch":"ben/7-x","task":"7","bundle":["8"],"state":"busy"}`
	fastCfg    = `{"test":{"fast":["go test ./x"]}}`
	tddCfg     = `{"test":{"fast":["go test ./x"]},"work":{"tdd":true}}`
)

func TestDoneAckedRequestSurvivesInterruption(t *testing.T) {
	r := newDoneRig(t, oneSlot, `{}`)
	if _, err := (Env{Config: NoConfig}).PostMail(context.Background(), r.root, "ben", MailReview, "please address the review", time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := UpdateSlot(r.root, "ben", func(s *Slot) { s.AckUnread(0) }); err != nil {
		t.Fatal(err)
	}
	// Done loads a fresh registry, as after interruption and restart.
	res, err := r.done(DoneRequest{})
	if err == nil || r.state() == "done" {
		t.Fatalf("acknowledgement discharged unfinished review after reload: result %+v err %v state %s", res, err, r.state())
	}
	wantExit(t, err, exitcode.ExitRefused)
}

func TestDoneRefusesWithoutAProofRow(t *testing.T) {
	r := newDoneRig(t, oneSlot, fastCfg)
	res, err := r.done(DoneRequest{})
	wantExit(t, err, exitcode.ExitRefused)
	if res == nil || res.Changed || len(res.Missing) != 1 || res.Head != doneHead {
		t.Fatalf("result %+v", res)
	}
	if ee := err.(*exitcode.Error); !strings.Contains(ee.Hint, "rota proof record 7") {
		t.Errorf("hint %q", ee.Hint)
	}
	if r.state() == "done" {
		t.Error("a refusal must not mark the slot done")
	}
}

func TestDoneProofAtHead(t *testing.T) {
	t.Run("a PASS row for each command counts", func(t *testing.T) {
		r := newDoneRig(t, oneSlot, fastCfg)
		r.pass("7", "go test ./x")
		res, err := r.done(DoneRequest{})
		if err != nil || !res.Changed || r.state() != "done" {
			t.Fatalf("res %+v err %v state %s", res, err, r.state())
		}
	})
	t.Run("the whole-tier row counts", func(t *testing.T) {
		r := newDoneRig(t, oneSlot, fastCfg)
		r.pass("7", proof.FastTierCheck)
		if _, err := r.done(DoneRequest{}); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("a row at another sha or a FAIL row does not", func(t *testing.T) {
		r := newDoneRig(t, oneSlot, fastCfg)
		r.rows["7"] = []proof.Row{{Check: "go test ./x", Result: "PASS", Sha: "0000"}, {Check: "go test ./x", Result: "FAIL", Sha: doneHead}}
		_, err := r.done(DoneRequest{})
		wantExit(t, err, exitcode.ExitRefused)
	})
	t.Run("unset test.fast skips the proof with a warning", func(t *testing.T) {
		r := newDoneRig(t, oneSlot, `{}`)
		res, err := r.done(DoneRequest{})
		if err != nil || !res.ProofSkipped || len(res.Warnings) != 1 || !strings.Contains(res.Warnings[0], "test.fast is unset") {
			t.Fatalf("res %+v err %v", res, err)
		}
		if r.state() != "done" {
			t.Error("slot not marked done")
		}
	})
	t.Run("a partial outcome needs no proof and records the skip", func(t *testing.T) {
		r := newDoneRig(t, oneSlot, fastCfg)
		res, err := r.done(DoneRequest{Kind: OutcomePartial, Summary: []string{"a", "b", "fast pre-flight failed: TestX"}})
		if err != nil || !res.ProofSkipped || r.state() != "done" {
			t.Fatalf("res %+v err %v", res, err)
		}
	})
	t.Run("an explicit done outcome still needs the proof", func(t *testing.T) {
		r := newDoneRig(t, oneSlot, fastCfg)
		_, err := r.done(DoneRequest{Kind: OutcomeDone})
		wantExit(t, err, exitcode.ExitRefused)
	})
	t.Run("a failed outcome needs no proof", func(t *testing.T) {
		r := newDoneRig(t, oneSlot, fastCfg)
		res, err := r.done(DoneRequest{Kind: OutcomeFailed, Summary: []string{"a", "b", "c"}})
		if err != nil || !res.ProofSkipped || r.state() != "done" {
			t.Fatalf("res %+v err %v", res, err)
		}
	})
}

func TestDoneTargetedProof(t *testing.T) {
	r := newDoneRig(t, oneSlot, fastCfg)
	res, err := r.done(DoneRequest{Targeted: "go vet ./x"})
	if err != nil || !res.Targeted || res.ProofCommand != "go vet ./x" || res.Head != doneHead {
		t.Fatalf("res %+v err %v", res, err)
	}
	if len(r.ran) != 1 {
		t.Errorf("ran %v", r.ran)
	}
}

func TestDoneAcceptsProvenHeadBehindCleanMovedBase(t *testing.T) {
	r := newDoneRig(t, oneSlot, fastCfg)
	gittest.Init(t, r.root, "main")
	gittest.Commit(t, r.root, "ignore worker state", ".gitignore", ".rota/\n")
	gittest.Run(t, r.root, "checkout", "-q", "-b", "ben/7-x")
	gittest.Commit(t, r.root, "worker change", "worker.txt", "worker\n")
	head := gittest.Run(t, r.root, "rev-parse", "HEAD")
	r.rows["7"] = []proof.Row{{Check: proof.FastTierCheck, Result: "PASS", Sha: head}}
	gittest.Run(t, r.root, "update-ref", "refs/remotes/origin/ben/7-x", head)

	// The base advances after the green proof, with a non-conflicting change.
	gittest.Run(t, r.root, "checkout", "-q", "main")
	gittest.Commit(t, r.root, "another worker lands", "base.txt", "base\n")
	base := gittest.Run(t, r.root, "rev-parse", "HEAD")
	gittest.Run(t, r.root, "update-ref", "refs/remotes/origin/main", base)
	gittest.Run(t, r.root, "checkout", "-q", "ben/7-x")
	if mb := gittest.Run(t, r.root, "merge-base", "HEAD", "origin/main"); mb == base {
		t.Fatal("fixture must leave the worker behind the moved base")
	}
	gittest.Run(t, r.root, "merge-tree", "--write-tree", "HEAD", "origin/main")
	r.deps.Env.Git = git.Exec

	res, err := r.done(DoneRequest{Base: "origin/main"})
	if err != nil || res.Head != head || !res.Changed || r.state() != "done" {
		t.Fatalf("clean moved base must not invalidate proof at the pushed head: result %+v err %v state %s", res, err, r.state())
	}
	if got := gittest.Run(t, r.root, "rev-parse", "HEAD"); got != head {
		t.Fatalf("done changed the proven head: got %s, want %s", got, head)
	}
}

func TestDoneBundle(t *testing.T) {
	t.Run("every open member needs its own proof", func(t *testing.T) {
		r := newDoneRig(t, bundleSlot, fastCfg)
		r.pass("7", "go test ./x")
		_, err := r.done(DoneRequest{})
		wantExit(t, err, exitcode.ExitRefused)
		if !strings.Contains(err.Error(), "8 has no PASS") {
			t.Errorf("err %v", err)
		}
		r.pass("8", "go test ./x")
		if _, err := r.done(DoneRequest{}); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("a closed member drops out", func(t *testing.T) {
		r := newDoneRig(t, bundleSlot, fastCfg)
		r.pass("7", "go test ./x")
		r.closed["8"] = true
		if _, err := r.done(DoneRequest{}); err != nil {
			t.Fatal(err)
		}
	})
}

func TestDoneRed(t *testing.T) {
	t.Run("non-test Go with no FAIL row warns", func(t *testing.T) {
		r := newDoneRig(t, oneSlot, tddCfg)
		r.pass("7", "go test ./x")
		r.files = []string{"internal/x/x.go"}
		res, err := r.done(DoneRequest{})
		if err != nil || !res.NoRed || len(res.Warnings) != 1 || r.state() != "done" {
			t.Fatalf("res %+v err %v", res, err)
		}
	})
	t.Run("--require-red refuses", func(t *testing.T) {
		r := newDoneRig(t, oneSlot, tddCfg)
		r.pass("7", "go test ./x")
		r.files = []string{"internal/x/x.go"}
		res, err := r.done(DoneRequest{RequireRed: true})
		wantExit(t, err, exitcode.ExitRefused)
		if !res.NoRed || r.state() == "done" {
			t.Fatalf("res %+v state %s", res, r.state())
		}
	})
	t.Run("a FAIL row on any bundle issue is enough", func(t *testing.T) {
		r := newDoneRig(t, bundleSlot, tddCfg)
		r.pass("7", "go test ./x")
		r.pass("8", "go test ./x")
		r.rows["8"] = append(r.rows["8"], proof.Row{Check: "go test ./x", Result: "FAIL", Sha: "old"})
		r.files = []string{"internal/x/x.go"}
		res, err := r.done(DoneRequest{RequireRed: true})
		if err != nil || res.NoRed {
			t.Fatalf("res %+v err %v", res, err)
		}
	})
	t.Run("test-only changes need no RED", func(t *testing.T) {
		r := newDoneRig(t, oneSlot, tddCfg)
		r.pass("7", "go test ./x")
		r.files = []string{"internal/x/x_test.go"}
		if res, err := r.done(DoneRequest{RequireRed: true}); err != nil || res.NoRed {
			t.Fatalf("res %+v err %v", res, err)
		}
	})
	t.Run("an uncomputable diff is flagged, and refused under --require-red", func(t *testing.T) {
		r := newDoneRig(t, oneSlot, tddCfg)
		r.pass("7", "go test ./x")
		r.deps.ChangedFiles = func(dir, base string) ([]string, error) { return nil, errors.New("no merge base") }
		res, err := r.done(DoneRequest{})
		if err != nil || !res.NoRedUnchecked || !strings.Contains(res.Warnings[0], "no merge base") {
			t.Fatalf("res %+v err %v", res, err)
		}
		r = newDoneRig(t, oneSlot, tddCfg)
		r.pass("7", "go test ./x")
		r.deps.ChangedFiles = func(dir, base string) ([]string, error) { return nil, errors.New("no merge base") }
		_, err = r.done(DoneRequest{RequireRed: true})
		wantExit(t, err, exitcode.ExitRefused)
	})
}

func TestDoneSettledBranch(t *testing.T) {
	t.Run("a dirty worktree", func(t *testing.T) {
		r := newDoneRig(t, oneSlot, fastCfg)
		r.status = " M x.go\n"
		res, err := r.done(DoneRequest{})
		wantExit(t, err, exitcode.ExitRefused)
		if !res.Dirty {
			t.Errorf("res %+v", res)
		}
	})
	t.Run("a branch never pushed", func(t *testing.T) {
		r := newDoneRig(t, oneSlot, fastCfg)
		r.remote = ""
		res, err := r.done(DoneRequest{})
		wantExit(t, err, exitcode.ExitRefused)
		if !res.Unpushed {
			t.Errorf("res %+v", res)
		}
	})
	t.Run("a pushed copy behind HEAD", func(t *testing.T) {
		r := newDoneRig(t, oneSlot, fastCfg)
		r.remote = "1111"
		res, err := r.done(DoneRequest{})
		wantExit(t, err, exitcode.ExitRefused)
		if !res.Unpushed {
			t.Errorf("res %+v", res)
		}
	})
	t.Run("a branch pushed only to the configured remote", func(t *testing.T) {
		r := newDoneRig(t, oneSlot, `{"git":{"remote":"mirror"},"test":{"fast":["go test ./x"]}}`)
		r.remoteName = "mirror"
		r.pass("7", proof.FastTierCheck)
		if _, err := r.done(DoneRequest{}); err != nil {
			t.Fatalf("done refused a branch pushed to the configured remote: %v", err)
		}
	})
	t.Run("an unpushed branch names the configured remote", func(t *testing.T) {
		r := newDoneRig(t, oneSlot, `{"git":{"remote":"mirror"},"test":{"fast":["go test ./x"]}}`)
		r.remoteName = "mirror"
		r.remote = ""
		_, err := r.done(DoneRequest{})
		wantExit(t, err, exitcode.ExitRefused)
		var ee *exitcode.Error
		errors.As(err, &ee)
		if !strings.Contains(ee.Hint, "git push mirror ben/7-x") {
			t.Errorf("hint %q", ee.Hint)
		}
	})
	t.Run("an option-looking remote is refused before git runs", func(t *testing.T) {
		r := newDoneRig(t, oneSlot, `{"git":{"remote":"--receive-pack=sh"},"test":{"fast":["go test ./x"]}}`)
		_, err := r.done(DoneRequest{})
		wantExit(t, err, exitcode.ExitRefused)
	})
	t.Run("a failed outcome skips the check", func(t *testing.T) {
		r := newDoneRig(t, oneSlot, fastCfg)
		r.status = " M x.go\n"
		if _, err := r.done(DoneRequest{Kind: OutcomeFailed, Summary: []string{"a", "b", "c"}}); err != nil {
			t.Fatal(err)
		}
	})
}

func TestDoneFenceAndMail(t *testing.T) {
	t.Run("a stale attempt is fenced before anything runs", func(t *testing.T) {
		r := newDoneRig(t, `{"name":"ben","branch":"ben/7-x","task":"7","state":"busy","attempt":"aaaa1111"}`, fastCfg)
		res, err := r.done(DoneRequest{Attempt: "bbbb2222"})
		wantExit(t, err, exitcode.ExitRefused)
		if res != nil || r.state() == "done" {
			t.Errorf("res %+v state %s", res, r.state())
		}
	})
	t.Run("unread mail refuses", func(t *testing.T) {
		r := newDoneRig(t, oneSlot, fastCfg)
		if _, err := (Env{Config: NoConfig}).PostMail(context.Background(), r.root, "ben", "review", "REVIEW x", r.deps.Env.WithDefaults().Now()); err != nil {
			t.Fatal(err)
		}
		res, err := r.done(DoneRequest{})
		wantExit(t, err, exitcode.ExitRefused)
		if res.Unread != 1 || r.state() == "done" {
			t.Errorf("res %+v state %s", res, r.state())
		}
	})
	t.Run("an unknown slot is exit 3 with no data", func(t *testing.T) {
		r := newDoneRig(t, oneSlot, fastCfg)
		res, err := Done(DoneRequest{Root: r.root, PoolRoot: r.root, Slot: "nope"}, r.deps)
		wantExit(t, err, exitcode.ExitResolution)
		if res != nil {
			t.Errorf("res %+v", res)
		}
	})
}

func TestDoneMarksTheSlot(t *testing.T) {
	r := newDoneRig(t, oneSlot, `{}`)
	res, err := r.done(DoneRequest{Kind: OutcomePartial, Summary: []string{"did", "found", "left"}})
	if err != nil || !res.Changed {
		t.Fatalf("res %+v err %v", res, err)
	}
	s := LoadRegistryTolerant(r.root).Slot("ben")
	if k, _ := s.Outcome(); k != OutcomePartial || s.State() != "done" {
		t.Errorf("outcome %q state %q", k, s.State())
	}
	// A second done finds the slot done and changes nothing.
	res, err = r.done(DoneRequest{})
	if err != nil || res.Changed {
		t.Fatalf("second done: res %+v err %v", res, err)
	}
}

func TestDoneArchitectureReviewNeedsNoPR(t *testing.T) {
	t.Run("a review item with an unpushed branch frees the slot", func(t *testing.T) {
		r := newDoneRig(t, oneSlot, fastCfg)
		r.remote = ""
		r.deps.IsReview = func(id string) (bool, error) { return id == "7", nil }
		res, err := r.done(DoneRequest{})
		if err != nil || !res.Changed || r.state() != "done" {
			t.Fatalf("res %+v err %v state %s", res, err, r.state())
		}
	})
	t.Run("a failed minted-review lookup is an error, not a code item", func(t *testing.T) {
		r := newDoneRig(t, oneSlot, fastCfg)
		r.remote = ""
		r.deps.IsReview = func(id string) (bool, error) { return false, errors.New("permission lookup failed") }
		_, err := r.done(DoneRequest{})
		wantExit(t, err, exitcode.ExitUnavailable)
		if r.state() == "done" {
			t.Fatal("a failed lookup must not complete the slot")
		}
	})
	t.Run("a code item with an unpushed branch still refuses", func(t *testing.T) {
		r := newDoneRig(t, oneSlot, fastCfg)
		r.remote = ""
		r.deps.IsReview = func(id string) (bool, error) { return false, nil }
		res, err := r.done(DoneRequest{})
		wantExit(t, err, exitcode.ExitRefused)
		if res == nil || !res.Unpushed || !strings.Contains(err.Error(), "never pushed") || r.state() == "done" {
			t.Fatalf("res %+v err %v state %s", res, err, r.state())
		}
	})
}

type donePRForge struct {
	Forge
	info     tracker.PRInfo
	byNumber map[int]tracker.PRInfo
	prs      []tracker.PR
	err      error
}

func (f donePRForge) PRView(_ context.Context, n int) (tracker.PRInfo, error) {
	if info, ok := f.byNumber[n]; ok {
		return info, f.err
	}
	return f.info, f.err
}

func (f donePRForge) OpenPRs(context.Context) ([]tracker.PR, error) {
	return f.prs, f.err
}

func (r *doneRig) forge(f donePRForge) {
	r.t.Helper()
	if _, err := UpdateSlot(r.root, "ben", func(s *Slot) { s.SetPR(ghURL) }); err != nil {
		r.t.Fatal(err)
	}
	if f.info.State == "" {
		f.info.State = "OPEN"
	}
	r.deps.Env.Config = memConfig(r.t, `{"forge":{"provider":"github"},"test":{"fast":["go test ./x"]}}`)
	run := r.deps.Env.Git
	r.deps.Env.Git = func(ctx context.Context, dir string, args ...string) (git.Result, error) {
		if strings.Join(args, " ") == "remote get-url origin" {
			return git.Result{Stdout: "https://github.com/o/r.git\n"}, nil
		}
		return run(ctx, dir, args...)
	}
	r.deps.Env.Forge = func(string, string, tracker.Settings) (Forge, error) { return f, nil }
}

func TestDoneTerminalPR(t *testing.T) {
	for _, state := range []string{"MERGED", "CLOSED"} {
		for _, remote := range []string{"", "1111"} {
			t.Run(state+"/remote="+remote, func(t *testing.T) {
				r := newDoneRig(t, oneSlot, fastCfg)
				r.remote = remote // Deleted/pruned branch or stale tracking ref.
				r.pass("7", proof.FastTierCheck)
				r.forge(donePRForge{info: tracker.PRInfo{State: state}})
				res, err := r.done(DoneRequest{})
				if err != nil || !res.Changed || res.Unpushed || r.state() != "done" {
					t.Fatalf("res %+v err %v state %s", res, err, r.state())
				}
				warning := strings.Join(res.Warnings, "\n")
				for _, want := range []string{"push check skipped", ghURL, state} {
					if !strings.Contains(warning, want) {
						t.Errorf("warning %q must contain %q", warning, want)
					}
				}
			})
		}
	}
	for _, state := range []string{"OPEN", "UNKNOWN", "MERGED", "CLOSED"} {
		t.Run(state+"/dirty", func(t *testing.T) {
			r := newDoneRig(t, oneSlot, fastCfg)
			r.status, r.remote = " M x.go\n", ""
			r.pass("7", proof.FastTierCheck)
			r.forge(donePRForge{info: tracker.PRInfo{State: state}})
			res, err := r.done(DoneRequest{})
			wantExit(t, err, exitcode.ExitRefused)
			if !res.Dirty || r.state() != "busy" {
				t.Fatalf("res %+v state %s", res, r.state())
			}
		})
	}
	t.Run("proof still required", func(t *testing.T) {
		r := newDoneRig(t, oneSlot, fastCfg)
		r.remote = ""
		r.forge(donePRForge{info: tracker.PRInfo{State: "MERGED"}})
		res, err := r.done(DoneRequest{})
		wantExit(t, err, exitcode.ExitRefused)
		if len(res.Missing) == 0 || res.Unpushed || r.state() != "busy" {
			t.Fatalf("res %+v state %s", res, r.state())
		}
	})
}

func TestDoneTerminalPRWithoutCurrentBranch(t *testing.T) {
	for _, state := range []string{"MERGED", "CLOSED"} {
		for _, current := range []string{"HEAD", "main", "unregistered"} {
			t.Run(state+"/"+current, func(t *testing.T) {
				r := newDoneRig(t, oneSlot, fastCfg)
				r.remote = ""
				r.pass("7", proof.FastTierCheck)
				r.forge(donePRForge{info: tracker.PRInfo{State: state}})
				if current == "HEAD" {
					if _, err := UpdateSlot(r.root, "ben", func(s *Slot) {
						s.o.Set("worktree", r.root)
					}); err != nil {
						t.Fatal(err)
					}
				}
				if current == "main" {
					if _, err := UpdateSlot(r.root, "ben", func(s *Slot) {
						s.o.Set("worktree", filepath.Join(r.root, "removed-worktree"))
					}); err != nil {
						t.Fatal(err)
					}
				}
				run := r.deps.Env.Git
				r.deps.Env.Git = func(ctx context.Context, dir string, args ...string) (git.Result, error) {
					if strings.Join(args, " ") == "rev-parse --abbrev-ref HEAD" {
						if current == "unregistered" {
							return git.Result{Stdout: "main\n"}, nil
						}
						return git.Result{Stdout: current + "\n"}, nil
					}
					return run(ctx, dir, args...)
				}
				res, err := r.done(DoneRequest{})
				if err != nil || !res.Changed || res.Unpushed {
					t.Fatalf("terminal PR must keep its push waiver without a worktree branch: %+v %v", res, err)
				}
				s := LoadRegistryTolerant(r.root).Slot("ben")
				if s.Branch() != "ben/7-x" || s.PR() != ghURL || s.State() != "done" {
					t.Fatalf("completion must keep the recorded branch and PR: %q %q %q", s.Branch(), s.PR(), s.State())
				}
			})
		}
	}
}

func TestDoneAllowsConcurrentPRAdoption(t *testing.T) {
	r := newDoneRig(t, oneSlot, fastCfg)
	r.pass("7", proof.FastTierCheck)
	r.deps.Acceptance = func(_, _ string, _ []string) error {
		_, err := UpdateSlot(r.root, "ben", func(s *Slot) { s.SetPR(ghURL) })
		return err
	}
	res, err := r.done(DoneRequest{})
	if err != nil || !res.Changed {
		t.Fatalf("recording the branch's PR during done must succeed: %+v %v", res, err)
	}
	s := LoadRegistryTolerant(r.root).Slot("ben")
	if s.PR() != ghURL || s.State() != "done" {
		t.Fatalf("done must preserve the discovered PR: PR %q state %q", s.PR(), s.State())
	}
	if ev := s.Event(); ev == nil || ev.Body != ghURL {
		t.Fatalf("done event must carry the discovered PR: %+v", ev)
	}
}

func TestDoneSecondSlice(t *testing.T) {
	r, head := secondSliceDoneRig(t, "dana/7-second")
	r.rows["7"] = []proof.Row{{Check: proof.FastTierCheck, Result: "PASS", Sha: head}}
	checked := ""
	r.deps.Acceptance = func(dir, branch string, ids []string) error {
		checked = branch
		return nil
	}
	res, err := r.done(DoneRequest{})
	if err != nil || res.Head != head || checked != "dana/7-second" {
		t.Fatalf("second slice must use its pushed head, proof and acceptance: result %+v, acceptance %q, err %v", res, checked, err)
	}
	s := LoadRegistryTolerant(r.root).Slot("ben")
	if s.Branch() != "dana/7-second" || s.PR() != "https://github.com/o/r/pull/8" || s.PRMerged() || s.State() != "done" {
		t.Fatalf("second slice binding was not recorded: branch %q PR %q merged %v state %q", s.Branch(), s.PR(), s.PRMerged(), s.State())
	}
}

func secondSliceDoneRig(t *testing.T, branch string) (*doneRig, string) {
	t.Helper()
	// The slot name need not be the agent prefix (for example, w2/dana).
	r := newDoneRig(t, `{"name":"ben","branch":"dana/7-first","task":"#7","state":"busy"}`, fastCfg)
	gittest.Init(t, r.root, "dana/7-first")
	gittest.Commit(t, r.root, "first slice", ".gitignore", ".rota/\n")
	gittest.Run(t, r.root, "remote", "add", "origin", "https://github.com/o/r.git")
	gittest.Run(t, r.root, "checkout", "-q", "-b", branch)
	gittest.Commit(t, r.root, "second slice", "second.txt", "second\n")
	head := gittest.Run(t, r.root, "rev-parse", "HEAD")
	gittest.Run(t, r.root, "update-ref", "refs/remotes/origin/"+branch, head)
	r.forge(donePRForge{info: tracker.PRInfo{State: "MERGED"}, byNumber: map[int]tracker.PRInfo{
		8: {State: "OPEN", Head: branch, Body: "## Approvals\nNone\n## Rulings\nNone\n## Assumptions\nNone\n"},
	}, prs: []tracker.PR{{
		Number: 8, URL: "https://github.com/o/r/pull/8", Branch: branch, SameRepository: true,
	}}})
	r.deps.Env.Git = git.Exec
	if _, err := UpdateSlot(r.root, "ben", func(s *Slot) {
		s.SetPRMerged(true)
		s.o.Set("worktree", r.root)
	}); err != nil {
		t.Fatal(err)
	}
	return r, head
}

func TestDoneSecondSliceRefusals(t *testing.T) {
	for _, tc := range []struct {
		name, branch string
		forge        func(*donePRForge)
	}{
		{name: "another agent", branch: "ben/7-second"},
		{name: "another issue", branch: "dana/8-second"},
		{name: "issue prefix collision", branch: "dana/70-second"},
		{name: "no open PR", forge: func(f *donePRForge) { f.prs = nil }},
		{name: "fork PR", forge: func(f *donePRForge) { f.prs[0].SameRepository = false }},
		{name: "recorded PR open", forge: func(f *donePRForge) { f.info.State = "OPEN" }},
		{name: "recorded PR closed unmerged", forge: func(f *donePRForge) { f.info.State = "CLOSED" }},
		{name: "forge unavailable", forge: func(f *donePRForge) { f.err = errors.New("offline") }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			branch := tc.branch
			if branch == "" {
				branch = "dana/7-second"
			}
			r, head := secondSliceDoneRig(t, branch)
			r.rows["7"] = []proof.Row{{Check: proof.FastTierCheck, Result: "PASS", Sha: head}}
			if tc.forge != nil {
				f, err := r.deps.Env.Forge("", "", tracker.Settings{})
				if err != nil {
					t.Fatal(err)
				}
				ff := f.(donePRForge)
				tc.forge(&ff)
				r.deps.Env.Forge = func(string, string, tracker.Settings) (Forge, error) { return ff, nil }
			}
			_, err := r.done(DoneRequest{})
			wantExit(t, err, exitcode.ExitRefused)
			if !strings.Contains(err.Error(), "dana/7-first") || !strings.Contains(err.Error(), branch) {
				t.Fatalf("refusal must name recorded and current branches: %v", err)
			}
			s := LoadRegistryTolerant(r.root).Slot("ben")
			if s.Branch() != "dana/7-first" || s.PR() != ghURL || s.State() != "busy" {
				t.Fatalf("refused branch was adopted: %q %q %q", s.Branch(), s.PR(), s.State())
			}
		})
	}
}

func TestDoneSecondSliceChecksCurrentBranch(t *testing.T) {
	for _, name := range []string{"dirty", "never pushed", "unpushed commit", "first slice proof", "unmet acceptance"} {
		t.Run(name, func(t *testing.T) {
			r, head := secondSliceDoneRig(t, "dana/7-second")
			r.rows["7"] = []proof.Row{{Check: proof.FastTierCheck, Result: "PASS", Sha: head}}
			switch name {
			case "dirty":
				if err := os.WriteFile(filepath.Join(r.root, "second.txt"), []byte("edited\n"), 0o644); err != nil {
					t.Fatal(err)
				}
			case "never pushed":
				gittest.Run(t, r.root, "update-ref", "-d", "refs/remotes/origin/dana/7-second")
			case "unpushed commit":
				gittest.Commit(t, r.root, "late change", "second.txt", "late\n")
			case "first slice proof":
				r.rows["7"][0].Sha = gittest.Run(t, r.root, "rev-parse", "dana/7-first")
			case "unmet acceptance":
				r.deps.Acceptance = func(_, branch string, _ []string) error {
					if branch != "dana/7-second" {
						t.Fatalf("acceptance checked %q", branch)
					}
					return fail(exitcode.ExitRefused, "AC remains unmet")
				}
			}
			res, err := r.done(DoneRequest{})
			wantExit(t, err, exitcode.ExitRefused)
			if (name == "dirty" && !res.Dirty) || ((name == "never pushed" || name == "unpushed commit") && !res.Unpushed) ||
				(name == "first slice proof" && len(res.Missing) == 0) || (name == "unmet acceptance" && !strings.Contains(err.Error(), "AC remains unmet")) {
				t.Fatalf("wrong refusal: %+v %v", res, err)
			}
			s := LoadRegistryTolerant(r.root).Slot("ben")
			if s.Branch() != "dana/7-first" || s.PR() != ghURL || s.State() != "busy" {
				t.Fatalf("failed checks changed the binding: %q %q %q", s.Branch(), s.PR(), s.State())
			}
		})
	}
}

func TestDoneSecondSliceKeepsConcurrentAssignment(t *testing.T) {
	for _, attempt := range []string{"", "aaaa1111"} {
		t.Run("attempt="+attempt, func(t *testing.T) {
			r, head := secondSliceDoneRig(t, "dana/7-second")
			r.rows["7"] = []proof.Row{{Check: proof.FastTierCheck, Result: "PASS", Sha: head}}
			if _, err := UpdateSlot(r.root, "ben", func(s *Slot) { s.o.Set("attempt", attempt) }); err != nil {
				t.Fatal(err)
			}
			r.deps.Acceptance = func(_, _ string, _ []string) error {
				_, err := UpdateSlot(r.root, "ben", func(s *Slot) {
					s.o.Set("attempt", "bbbb2222")
					s.SetBranch("dana/9-new-assignment")
					s.SetPR("")
				})
				return err
			}
			_, err := r.done(DoneRequest{Attempt: attempt})
			wantExit(t, err, exitcode.ExitRefused)
			s := LoadRegistryTolerant(r.root).Slot("ben")
			if s.Branch() != "dana/9-new-assignment" || s.PR() != "" || s.State() != "busy" {
				t.Fatalf("overwrote the concurrent assignment: %q %q %q", s.Branch(), s.PR(), s.State())
			}
		})
	}
}

func TestDoneUnsettledPR(t *testing.T) {
	for _, tc := range []struct {
		name, state string
		err         error
		noPR        bool
	}{
		{name: "open", state: "OPEN"},
		{name: "unknown", state: "UNKNOWN"},
		{name: "forge offline", state: "MERGED", err: errors.New("forge offline")},
		{name: "no recorded PR", state: "MERGED", noPR: true},
	} {
		for _, remote := range []string{"", "1111"} {
			t.Run(tc.name+"/remote="+remote, func(t *testing.T) {
				r := newDoneRig(t, oneSlot, fastCfg)
				r.remote = remote
				r.pass("7", proof.FastTierCheck)
				r.forge(donePRForge{info: tracker.PRInfo{State: tc.state}, err: tc.err})
				if tc.noPR {
					if _, err := UpdateSlot(r.root, "ben", func(s *Slot) { s.SetPR("") }); err != nil {
						t.Fatal(err)
					}
				}
				res, err := r.done(DoneRequest{})
				wantExit(t, err, exitcode.ExitRefused)
				if !res.Unpushed || res.Changed || r.state() != "busy" {
					t.Fatalf("res %+v state %s", res, r.state())
				}
			})
		}
	}
}

func TestDoneWarnsMissingPRSections(t *testing.T) {
	r := newDoneRig(t, oneSlot, fastCfg)
	r.pass("7", proof.FastTierCheck)
	r.forge(donePRForge{info: tracker.PRInfo{Body: "## Summary\nReady."}})
	var emitted []string
	r.deps.Warn = func(message string) {
		sl := LoadRegistryTolerant(r.root).Slot("ben")
		if sl.State() != "busy" || sl.Event() != nil {
			t.Error("warning emitted after the done event was recorded")
		}
		emitted = append(emitted, message)
	}
	res, err := r.done(DoneRequest{})
	if err != nil || !res.Changed || r.state() != "done" {
		t.Fatalf("warnings must not refuse done: res %+v err %v state %s", res, err, r.state())
	}
	for _, heading := range []string{"## Approvals", "## Rulings", "## Assumptions"} {
		if !strings.Contains(strings.Join(res.Warnings, "\n"), heading) {
			t.Errorf("warnings %q do not name missing %s", res.Warnings, heading)
		}
		if !strings.Contains(strings.Join(emitted, "\n"), heading) {
			t.Errorf("emitted warnings %q do not name missing %s", emitted, heading)
		}
	}
}

func TestDonePRSectionWarnings(t *testing.T) {
	complete := "## Approvals\nNone\n## Rulings\nNone\n## Assumptions\nNone\n"
	for _, tc := range []struct {
		name, body, state string
		noPR              bool
		err               error
		want              []string
	}{
		{name: "complete", body: complete},
		{name: "empty sections", body: "## Approvals\n## Rulings\n## Assumptions\n"},
		{name: "case and whitespace", body: "##\tapprovals \r\n  ## RULINGS  \r\n## assumptions\r\n"},
		{name: "double space and indentation", body: "  ##  APPROVALS\nNone\n\t##  rulings\nNone\n  ##  Assumptions\nNone\n"},
		{name: "no PR yet", noPR: true},
		{name: "merged PR", state: "MERGED"},
		{name: "closed PR", state: "CLOSED"},
		{name: "forge unavailable", err: errors.New("forge offline")},
		{name: "approvals missing", body: "## Rulings\nNone\n## Assumptions\nNone\n", want: []string{"## Approvals"}},
		{name: "rulings missing", body: "## Approvals\nNone\n## Assumptions\nNone\n", want: []string{"## Rulings"}},
		{name: "assumptions missing", body: "## Approvals\nNone\n## Rulings\nNone\n", want: []string{"## Assumptions"}},
		{name: "mentions only", body: "Includes ## Approvals, ## Rulings and ## Assumptions.", want: []string{"## Approvals", "## Rulings", "## Assumptions"}},
		{name: "wrong heading depth", body: "### Approvals\n### Rulings\n### Assumptions\n", want: []string{"## Approvals", "## Rulings", "## Assumptions"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newDoneRig(t, oneSlot, fastCfg)
			r.pass("7", proof.FastTierCheck)
			if !tc.noPR {
				r.forge(donePRForge{info: tracker.PRInfo{Body: tc.body, State: tc.state}, err: tc.err})
			} else {
				r.deps.Env.Forge = func(string, string, tracker.Settings) (Forge, error) {
					t.Fatal("no PR must not look up a forge")
					return nil, nil
				}
			}
			res, err := r.done(DoneRequest{})
			if err != nil || !res.Changed || r.state() != "done" {
				t.Fatalf("res %+v err %v state %s", res, err, r.state())
			}
			var missing []string
			for _, warning := range res.Warnings {
				for _, heading := range []string{"## Approvals", "## Rulings", "## Assumptions"} {
					if strings.Contains(warning, heading) {
						missing = append(missing, heading)
					}
				}
			}
			if !slices.Equal(missing, tc.want) || len(res.Warnings) != len(tc.want) {
				t.Fatalf("missing %q, want %q; warnings %q", missing, tc.want, res.Warnings)
			}
		})
	}
}

func TestDoneWarnsForUnrecordedOpenPR(t *testing.T) {
	r := newDoneRig(t, oneSlot, fastCfg)
	r.pass("7", proof.FastTierCheck)
	r.forge(donePRForge{prs: []tracker.PR{{SameRepository: true, Branch: "ben/7-x", URL: ghURL, Body: "## Approvals\nNone\n## Assumptions\nNone\n"}}})
	if _, err := UpdateSlot(r.root, "ben", func(s *Slot) { s.SetPR("") }); err != nil {
		t.Fatal(err)
	}
	var emitted []string
	r.deps.Warn = func(message string) {
		if sl := LoadRegistryTolerant(r.root).Slot("ben"); sl.State() != "busy" || sl.Event() != nil {
			t.Error("warning emitted after done was recorded")
		}
		emitted = append(emitted, message)
	}
	res, err := r.done(DoneRequest{})
	if err != nil || !res.Changed || r.state() != "done" {
		t.Fatalf("res %+v err %v state %s", res, err, r.state())
	}
	if len(emitted) != 1 || !strings.Contains(emitted[0], "## Rulings") || !strings.Contains(emitted[0], ghURL) {
		t.Fatalf("warnings %q, want a missing ## Rulings warning naming the discovered PR", emitted)
	}
}

func TestDoneUnrecordedPRCleanCases(t *testing.T) {
	for _, tc := range []struct {
		name string
		prs  []tracker.PR
		err  error
	}{
		{name: "no open PR"},
		{name: "another branch", prs: []tracker.PR{{SameRepository: true, Branch: "dana/8-y", URL: ghURL}}},
		{name: "complete body", prs: []tracker.PR{{SameRepository: true, Branch: "ben/7-x", URL: ghURL, Body: "## Approvals\nNone\n## Rulings\nNone\n## Assumptions\nNone\n"}}},
		{name: "forge unavailable", err: errors.New("forge offline")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newDoneRig(t, oneSlot, fastCfg)
			r.pass("7", proof.FastTierCheck)
			r.forge(donePRForge{prs: tc.prs, err: tc.err})
			if _, err := UpdateSlot(r.root, "ben", func(s *Slot) { s.SetPR("") }); err != nil {
				t.Fatal(err)
			}
			res, err := r.done(DoneRequest{})
			if err != nil || !res.Changed || r.state() != "done" || len(res.Warnings) != 0 {
				t.Fatalf("res %+v err %v state %s", res, err, r.state())
			}
		})
	}
}

func TestDoneFinalLockRefusesLateRequests(t *testing.T) {
	for _, ack := range []bool{false, true} {
		t.Run(map[bool]string{false: "unread", true: "already read"}[ack], func(t *testing.T) {
			r := newDoneRig(t, oneSlot, `{}`)
			r.deps.RunTargeted = func(dir, command, base, head string, ids []string) (string, error) {
				if _, err := (Env{Config: NoConfig}).PostMail(context.Background(), r.root, "ben", MailBase, "base changed during verification", time.Now()); err != nil {
					t.Fatal(err)
				}
				if ack {
					if _, err := UpdateSlot(r.root, "ben", func(s *Slot) { s.AckUnread(0) }); err != nil {
						t.Fatal(err)
					}
				}
				return command, nil
			}
			res, err := r.done(DoneRequest{Targeted: "go test ./x"})
			wantExit(t, err, exitcode.ExitRefused)
			if res.Changed || res.Pending != 1 || r.state() == "done" {
				t.Fatalf("late request passed final lock: %+v err %v state %s", res, err, r.state())
			}
			wantUnread := 1
			if ack {
				wantUnread = 0
			}
			if res.Unread != wantUnread {
				t.Fatalf("unread %d, want %d", res.Unread, wantUnread)
			}
		})
	}
}

func TestDoneLegacyAndInformationalMailKeepAcknowledgementSemantics(t *testing.T) {
	for _, kind := range []string{"legacy", "informational"} {
		t.Run(kind, func(t *testing.T) {
			slot := oneSlot
			if kind == "legacy" {
				slot = `{"name":"ben","branch":"ben/7-x","task":"7","state":"busy","inbox":[{"seq":1,"kind":"review","text":"old review"}]}`
			}
			r := newDoneRig(t, slot, `{}`)
			if kind == "informational" {
				if _, err := (Env{Config: NoConfig}).PostMail(context.Background(), r.root, "ben", "notice", "context only", time.Now()); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := r.done(DoneRequest{}); err == nil {
				t.Fatal("unread informational mail did not block done")
			}
			if _, err := UpdateSlot(r.root, "ben", func(s *Slot) { s.AckUnread(0) }); err != nil {
				t.Fatal(err)
			}
			res, err := r.done(DoneRequest{})
			if err != nil || !res.Changed || r.state() != "done" {
				t.Fatalf("legacy/informational ack did not discharge: %+v %v", res, err)
			}
		})
	}
}

// doneClosingForge answers the closing references the gate's closing check asks
// the forge, and is the issue source too (issues.source = forge).
type doneClosingForge struct {
	donePRForge
	*seamIssues
	nums []int
}

func (f doneClosingForge) ClosingRefs(context.Context, int) ([]int, bool, error) {
	return f.nums, true, nil
}

func TestDoneWarnsForGateBodyRefusals(t *testing.T) {
	complete := "## Approvals\n%s\n## Rulings\nNone\n## Assumptions\nNone\n"
	partial := map[int][]string{7: {PartialSliceLabel}}
	for _, tc := range []struct {
		name, slot, body string
		labels           map[int][]string
		final            bool
		want             []string
	}{
		{name: "clean", slot: oneSlot, body: "Closes #7\n" + fmt.Sprintf(complete, "None")},
		{name: "relay cite never logged", slot: oneSlot, body: "Closes #7\n" + fmt.Sprintf(complete, "orchestrator relay round 3"), want: []string{"provenance", "round 3"}},
		{name: "logged relay cited", slot: `{"name":"ben","branch":"ben/7-x","task":"7","state":"busy","relays":[{"round":3,"ts":"t","summary":"go"}]}`,
			body: "Closes #7\n" + fmt.Sprintf(complete, "orchestrator relay round 3")},
		{name: "body leaves the issue open", slot: oneSlot, body: fmt.Sprintf(complete, "None"), want: []string{"does not close #7"}},
		{name: "partial-slice closed by keyword", slot: oneSlot, body: "Closes #7\n" + fmt.Sprintf(complete, "None"), labels: partial,
			want: []string{"slices still to come", "--final-slice ben"}},
		{name: "partial-slice closed by keyword on the final slice", slot: oneSlot, body: "Closes #7\n" + fmt.Sprintf(complete, "None"), labels: partial, final: true},
		{name: "partial-slice with Refs", slot: oneSlot, body: "Refs #7\n" + fmt.Sprintf(complete, "None"), labels: partial},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newDoneRig(t, tc.slot, fastCfg)
			r.pass("7", proof.FastTierCheck)
			f := doneClosingForge{donePRForge: donePRForge{info: tracker.PRInfo{Body: tc.body, State: "OPEN"}}, seamIssues: &seamIssues{labels: tc.labels}}
			if strings.Contains(tc.body, "Closes #7") {
				f.nums = []int{7}
			}
			r.forge(f.donePRForge)
			r.deps.Env.Config = memConfig(t, `{"forge":{"provider":"github"},"issues":{"source":"forge"},"test":{"fast":["go test ./x"]}}`)
			r.deps.Env.Forge = func(string, string, tracker.Settings) (Forge, error) { return f, nil }
			res, err := r.done(DoneRequest{FinalSlice: tc.final})
			if err != nil || !res.Changed {
				t.Fatalf("res %+v err %v", res, err)
			}
			all := strings.Join(res.Warnings, "\n")
			for _, w := range tc.want {
				if !strings.Contains(all, w) {
					t.Errorf("warnings %q miss %q", all, w)
				}
			}
			if (len(tc.want) == 0) != (len(res.Warnings) == 0) {
				t.Errorf("warnings %q, want %q", res.Warnings, tc.want)
			}
		})
	}
}

// Beside a separate issue source the forge's closing numbers are not its keys,
// so done warns about none of them.
func TestDoneIgnoresForgeNumbersBesideASeparateIssueSource(t *testing.T) {
	r := newDoneRig(t, oneSlot, fastCfg)
	r.pass("7", proof.FastTierCheck)
	f := doneClosingForge{donePRForge: donePRForge{info: tracker.PRInfo{Body: "Closes #7\nCloses #12\n## Approvals\nNone\n## Rulings\nNone\n## Assumptions\nNone\n", State: "OPEN"}}, nums: []int{7, 12}}
	r.forge(f.donePRForge)
	r.deps.Env.Config = memConfig(t, `{"forge":{"provider":"github"},"issues":{"source":"gitlab"},"test":{"fast":["go test ./x"]}}`)
	r.deps.Env.Forge = func(string, string, tracker.Settings) (Forge, error) { return f, nil }
	r.deps.Env.Issues = func(string, tracker.Settings) (Issues, error) { return &issueStub{only: "7"}, nil }
	res, err := r.done(DoneRequest{})
	if err != nil || !res.Changed || len(res.Warnings) != 0 {
		t.Fatalf("res %+v err %v, want no warning", res, err)
	}
}

// A worker runs done from its worktree: Root is the worktree, where the
// gitignored registry does not exist, and PoolRoot holds the archive. A relay
// archived under the PR stays citable (it is what the gate accepts); one never
// logged still warns.
func TestDoneReadsRelayArchiveFromPoolRoot(t *testing.T) {
	approvals := "Closes #7\n## Approvals\n%s\n## Rulings\nNone\n## Assumptions\nNone\n"
	for _, tc := range []struct {
		name, cite string
		wantWarn   bool
	}{
		{name: "archived relay cited", cite: "orchestrator relay round 2"},
		{name: "never logged relay cited", cite: "orchestrator relay round 9", wantWarn: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newDoneRig(t, oneSlot, fastCfg)
			r.pass("7", proof.FastTierCheck)
			f := doneClosingForge{donePRForge: donePRForge{info: tracker.PRInfo{Body: fmt.Sprintf(approvals, tc.cite), State: "OPEN"}}, seamIssues: &seamIssues{}, nums: []int{7}}
			r.forge(f.donePRForge)
			r.deps.Env.Config = memConfig(t, `{"forge":{"provider":"github"},"issues":{"source":"forge"},"test":{"fast":["go test ./x"]}}`)
			r.deps.Env.Forge = func(string, string, tracker.Settings) (Forge, error) { return f, nil }
			if err := Update(r.root, func(d *Doc) { d.KeepRelays(ghURL, relayLog(2, "use the shared cache")) }); err != nil {
				t.Fatal(err)
			}
			worktree := t.TempDir() // no .rota/workers.json here
			res, err := Done(DoneRequest{Root: worktree, PoolRoot: r.root, Slot: "ben"}, r.deps)
			if err != nil || !res.Changed {
				t.Fatalf("res %+v err %v", res, err)
			}
			if got := strings.Contains(strings.Join(res.Warnings, "\n"), "provenance"); got != tc.wantWarn {
				t.Errorf("provenance warning = %v, want %v: %q", got, tc.wantWarn, res.Warnings)
			}
		})
	}
}
