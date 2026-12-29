package reap

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/l4ci/rota/internal/git"
	"github.com/l4ci/rota/internal/host"
	"github.com/l4ci/rota/internal/postgate"
	"github.com/l4ci/rota/internal/rotatree"
	"github.com/l4ci/rota/internal/round"
)

func scratchFixture(t *testing.T, kind string) (Input, postgate.CleanupRequest, string) {
	t.Helper()
	root := tmpRoot(t, nil)
	if err := os.Chmod(root, 0700); err != nil {
		t.Fatal(err)
	}
	req := postgate.CleanupRequest{Round: 1, Slot: "ben", Attempt: "first", Issue: "12", PR: "20", Branch: "ben/12", Head: "head", Base: "main", MergeCommit: "merge"}
	name := "rota-review-test"
	if kind == "gate" {
		name = "rota-gate-bin-test"
	}
	if kind == "worker" {
		name = filepath.Join("slots", "ben", "rota-item-test")
	}
	path := filepath.Join(root, name)
	if err := os.MkdirAll(path, 0700); err != nil {
		t.Fatal(err)
	}
	o := rotatree.ScratchOwner{Round: req.Round, Slot: req.Slot, Attempt: req.Attempt, Issue: req.Issue, Branch: req.Branch, PR: req.PR, Head: req.Head}
	if kind == "worker" {
		o.PR = ""
		o.Head = ""
	}
	if err := rotatree.MarkScratch(path, kind, []rotatree.ScratchOwner{o}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(path, "payload"), []byte("1234567"), 0600); err != nil {
		t.Fatal(err)
	}
	in := Input{Root: root, TempRoot: root, Base: "main", Refresh: func(context.Context) (*round.Report, error) {
		return &round.Report{Rows: []round.Row{{Registered: true, Name: "ben", Branch: "park/ben"}}}, nil
	}, ProcessUses: func() ([]ProcUse, error) { return nil, nil }, Git: func(_ context.Context, _ string, args ...string) (git.Result, error) {
		if strings.Join(args, " ") != "worktree list --porcelain" {
			t.Fatalf("unexpected git mutation/probe %q", args)
		}
		return git.Result{Stdout: "worktree /fixture\nbranch refs/heads/main\n"}, nil
	}}
	return in, req, path
}

func rewriteScratch(t *testing.T, path string, change func(*rotatree.ScratchRecord)) {
	t.Helper()
	m := filepath.Join(path, rotatree.ScratchMarker)
	b, err := os.ReadFile(m)
	if err != nil {
		t.Fatal(err)
	}
	var rec rotatree.ScratchRecord
	if err = json.Unmarshal(b, &rec); err != nil {
		t.Fatal(err)
	}
	change(&rec)
	b, err = json.Marshal(rec)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(m, b, 0600); err != nil {
		t.Fatal(err)
	}
}

func TestRoundScratchCleanupFreshOwned(t *testing.T) {
	for _, kind := range []string{"worker", "review", "gate"} {
		t.Run(kind, func(t *testing.T) {
			in, req, path := scratchFixture(t, kind)
			size, _, _, _ := entryStat(path)
			sibling := filepath.Join(filepath.Dir(path), "handmade")
			if err := os.Mkdir(sibling, 0700); err != nil {
				t.Fatal(err)
			}
			out := CleanupLandedScratch(context.Background(), in, req)
			if len(out.Removed) != 1 || out.Bytes() != size || len(out.Holds)+len(out.Warnings) != 0 {
				t.Fatalf("size %d result %+v", size, out)
			}
			if _, err := os.Lstat(path); !os.IsNotExist(err) {
				t.Fatalf("target survives: %v", err)
			}
			if _, err := os.Stat(sibling); err != nil {
				t.Fatal("handmade sibling removed", err)
			}
			if _, err := os.Stat(filepath.Dir(path)); err != nil {
				t.Fatal("parent removed", err)
			}
			retry := CleanupLandedScratch(context.Background(), in, req)
			if len(retry.Removed) != 0 || len(retry.Warnings) != 0 {
				t.Fatalf("retry %+v", retry)
			}
		})
	}
}

func TestRoundScratchCleanupSafety(t *testing.T) {
	for _, mode := range []string{"live process", "unknown processes", "nil processes", "host unknown", "refresh error", "nil refresh", "git error", "new worktree", "host agent", "root symlink", "ancestor symlink", "directory symlink", "marker symlink", "changed marker", "replaced marker", "replaced directory", "changed files", "different attempt", "different round", "different PR", "different head", "same SHA other PR", "partial owner", "duplicate owner", "unknown kind", "wrong path", "traversal path", "duplicate JSON", "ambiguous casing", "trailing JSON", "unknown JSON field", "incomplete owner", "legacy", "public directory", "public marker", "missing landing", "missing verified head", "missing attempt", "missing root marker"} {
		t.Run(mode, func(t *testing.T) {
			in, req, path := scratchFixture(t, "review")
			marker := filepath.Join(path, rotatree.ScratchMarker)
			original := in.TempRoot
			switch mode {
			case "live process":
				in.ProcessUses = func() ([]ProcUse, error) {
					return []ProcUse{{PID: 42, Paths: []string{filepath.Join(path, "payload")}}}, nil
				}
			case "unknown processes":
				in.ProcessUses = func() ([]ProcUse, error) { return nil, errors.New("denied") }
			case "nil processes":
				in.ProcessUses = nil
			case "host unknown":
				in.Refresh = func(context.Context) (*round.Report, error) { return nil, nil }
			case "refresh error":
				in.Refresh = func(context.Context) (*round.Report, error) { return nil, errors.New("offline") }
			case "nil refresh":
				in.Refresh = nil
			case "git error":
				in.Git = func(context.Context, string, ...string) (git.Result, error) {
					return git.Result{}, errors.New("failed")
				}
			case "new worktree":
				in.Git = func(context.Context, string, ...string) (git.Result, error) {
					return git.Result{Stdout: "worktree " + filepath.Join(path, "tree") + "\nbranch refs/heads/topic\n"}, nil
				}
			case "host agent":
				in.Refresh = func(context.Context) (*round.Report, error) {
					return &round.Report{Agents: []host.Agent{{Name: "live", Cwd: path}}}, nil
				}
			case "root symlink":
				link := filepath.Join(t.TempDir(), "link")
				if err := os.Symlink(original, link); err != nil {
					t.Fatal(err)
				}
				in.TempRoot = link
			case "ancestor symlink":
				link := filepath.Join(t.TempDir(), "link")
				if err := os.Symlink(filepath.Dir(original), link); err != nil {
					t.Fatal(err)
				}
				in.TempRoot = filepath.Join(link, filepath.Base(original))
			case "directory symlink":
				target := path + "-real"
				if err := os.Rename(path, target); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(target, path); err != nil {
					t.Fatal(err)
				}
			case "marker symlink":
				target := marker + "-real"
				if err := os.Rename(marker, target); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(target, marker); err != nil {
					t.Fatal(err)
				}
			case "changed marker":
				in.ProcessUses = func() ([]ProcUse, error) {
					rewriteScratch(t, path, func(r *rotatree.ScratchRecord) { r.Owners[0].Attempt = "second" })
					return nil, nil
				}
			case "replaced marker":
				in.ProcessUses = func() ([]ProcUse, error) {
					b, _ := os.ReadFile(marker)
					if err := os.Rename(marker, marker+"old"); err != nil {
						t.Fatal(err)
					}
					if err := os.WriteFile(marker, b, 0600); err != nil {
						t.Fatal(err)
					}
					return nil, nil
				}
			case "replaced directory":
				moved := false
				in.ProcessUses = func() ([]ProcUse, error) {
					if moved {
						return nil, nil
					}
					moved = true
					if err := os.Rename(path, path+"old"); err != nil {
						t.Fatal(err)
					}
					if err := os.Mkdir(path, 0700); err != nil {
						t.Fatal(err)
					}
					return nil, nil
				}
			case "changed files":
				in.ProcessUses = func() ([]ProcUse, error) {
					if err := os.WriteFile(filepath.Join(path, "new"), []byte("new"), 0600); err != nil {
						t.Fatal(err)
					}
					return nil, nil
				}
			case "different attempt":
				req.Attempt = "second"
			case "different round":
				req.Round = 2
			case "different PR", "same SHA other PR":
				req.PR = "21"
			case "different head":
				req.Head = "other"
			case "partial owner":
				rewriteScratch(t, path, func(r *rotatree.ScratchRecord) { o := r.Owners[0]; o.PR = "21"; r.Owners = append(r.Owners, o) })
			case "duplicate owner":
				rewriteScratch(t, path, func(r *rotatree.ScratchRecord) { r.Owners = append(r.Owners, r.Owners[0]) })
			case "unknown kind":
				rewriteScratch(t, path, func(r *rotatree.ScratchRecord) { r.Kind = "user" })
			case "wrong path":
				rewriteScratch(t, path, func(r *rotatree.ScratchRecord) { r.Path = path + "-other" })
			case "traversal path":
				rewriteScratch(t, path, func(r *rotatree.ScratchRecord) { r.Path = filepath.Dir(path) + "/x/../" + filepath.Base(path) })
			case "duplicate JSON", "ambiguous casing":
				b, _ := os.ReadFile(marker)
				prefix := `{"version":1,`
				if mode == "ambiguous casing" {
					prefix = `{"VERSION":2,`
				}
				b = append([]byte(prefix), b[1:]...)
				if err := os.WriteFile(marker, b, 0600); err != nil {
					t.Fatal(err)
				}
			case "trailing JSON":
				b, _ := os.ReadFile(marker)
				if err := os.WriteFile(marker, append(b, []byte(` {}`)...), 0600); err != nil {
					t.Fatal(err)
				}
			case "unknown JSON field":
				b, _ := os.ReadFile(marker)
				b = append([]byte(`{"user":true,`), b[1:]...)
				if err := os.WriteFile(marker, b, 0600); err != nil {
					t.Fatal(err)
				}
			case "incomplete owner":
				rewriteScratch(t, path, func(r *rotatree.ScratchRecord) { r.Owners[0].Head = "" })
			case "legacy":
				if err := os.Rename(marker, marker+"old"); err != nil {
					t.Fatal(err)
				}
			case "public directory":
				if err := os.Chmod(path, 0755); err != nil {
					t.Fatal(err)
				}
			case "public marker":
				if err := os.Chmod(marker, 0644); err != nil {
					t.Fatal(err)
				}
			case "missing verified head":
				req.LandedOwners = []rotatree.ScratchOwner{{Round: req.Round, Slot: req.Slot, Attempt: req.Attempt, Issue: req.Issue, Branch: req.Branch, PR: req.PR, Head: req.Head}}
				req.Head = ""
			case "missing landing":
				req.MergeCommit = ""
			case "missing attempt":
				req.Attempt = ""
			case "missing root marker":
				if err := os.Rename(filepath.Join(original, ".gitignore"), filepath.Join(original, "ignore-old")); err != nil {
					t.Fatal(err)
				}
			}
			out := CleanupLandedScratch(context.Background(), in, req)
			if len(out.Removed) != 0 {
				t.Fatalf("unsafe removal %+v", out)
			}
			if _, err := os.Lstat(path); err != nil {
				t.Fatal("target lost", err)
			}
		})
	}
}

func TestRoundScratchSharedTrain(t *testing.T) {
	for _, all := range []bool{false, true} {
		t.Run(map[bool]string{false: "partial", true: "all landed"}[all], func(t *testing.T) {
			in, req, path := scratchFixture(t, "gate")
			var first, other rotatree.ScratchOwner
			rewriteScratch(t, path, func(r *rotatree.ScratchRecord) {
				first = r.Owners[0]
				other = first
				other.Issue = "13"
				other.PR = "21"
				other.Branch = "dana/13"
				other.Slot = "dana"
				r.Owners = append(r.Owners, other)
			})
			req.LandedOwners = []rotatree.ScratchOwner{first}
			if all {
				req.LandedOwners = append(req.LandedOwners, other)
			}
			out := CleanupLandedScratch(context.Background(), in, req)
			if (len(out.Removed) == 1) != all {
				t.Fatalf("all=%v result %+v", all, out)
			}
		})
	}
}

func TestRoundScratchLateProtectionAndRemovalWarning(t *testing.T) {
	for _, mode := range []string{"late host", "late checkout", "late refresh error", "late unavailable", "remove error"} {
		t.Run(mode, func(t *testing.T) {
			in, req, path := scratchFixture(t, "worker")
			if mode == "remove error" {
				if os.Getuid() == 0 {
					t.Skip("permission denial needs an unprivileged user")
				}
				nested := filepath.Join(path, "nested")
				if err := os.Mkdir(nested, 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(nested, "file"), []byte("held"), 0600); err != nil {
					t.Fatal(err)
				}
				if err := os.Chmod(nested, 0500); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { os.Chmod(nested, 0700) })
			} else {
				reads := 0
				in.Refresh = func(context.Context) (*round.Report, error) {
					reads++
					if reads > 1 {
						switch mode {
						case "late host":
							return &round.Report{Agents: []host.Agent{{Name: "late", Cwd: path}}}, nil
						case "late refresh error":
							return nil, errors.New("late failure")
						case "late unavailable":
							return nil, nil
						}
					}
					return &round.Report{}, nil
				}
				in.Git = func(context.Context, string, ...string) (git.Result, error) {
					if mode == "late checkout" && reads > 1 {
						return git.Result{Stdout: "worktree " + filepath.Join(path, "tree") + "\nbranch refs/heads/topic\n"}, nil
					}
					return git.Result{}, nil
				}
			}
			out := CleanupLandedScratch(context.Background(), in, req)
			if len(out.Removed) != 0 || len(out.Holds)+len(out.Warnings) == 0 {
				t.Fatalf("unsafe/silent result %+v", out)
			}
			if mode == "remove error" && len(out.Warnings) == 0 {
				t.Fatalf("missing warning %+v", out)
			}
		})
	}
}

func TestRoundScratchManagedScopeOnly(t *testing.T) {
	in, req, path := scratchFixture(t, "worker")
	owner := rotatree.ScratchOwner{Round: 1, Slot: "ben", Attempt: "first", Issue: "12", Branch: "ben/12"}
	// Even a valid marker cannot authorize arbitrary paths or a reusable slot.
	held := []string{
		filepath.Dir(path),
		filepath.Join(in.TempRoot, "slots", "ben", "handmade"),
		filepath.Join(in.TempRoot, "rota-item-wrong-parent"),
		filepath.Join(in.TempRoot, "slots", "dana", "rota-item-other-slot"),
	}
	for _, dir := range held {
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
		if err := rotatree.MarkScratch(dir, "worker", []rotatree.ScratchOwner{owner}); err != nil {
			t.Fatal(err)
		}
	}
	out := CleanupLandedScratch(context.Background(), in, req)
	if len(out.Removed) != 1 || out.Removed[0].Name != path {
		t.Fatalf("unexpected removals %+v", out)
	}
	for _, dir := range held {
		if _, err := os.Stat(dir); err != nil {
			t.Fatalf("protected path %s: %v", dir, err)
		}
	}
}

func TestRoundScratchReviewUnlinksPayloadWithoutFollowingIt(t *testing.T) {
	in, req, path := scratchFixture(t, "review")
	outside := t.TempDir()
	keep := filepath.Join(outside, "keep")
	if err := os.WriteFile(keep, []byte("outside"), 0600); err != nil {
		t.Fatal(err)
	}
	for link, target := range map[string]string{"references": "../references", "external": outside, "loop": "."} {
		if err := os.Symlink(target, filepath.Join(path, link)); err != nil {
			t.Fatal(err)
		}
	}
	got := CleanupLandedScratch(context.Background(), in, req)
	if len(got.Removed) != 1 {
		t.Fatalf("review export held: %+v", got)
	}
	if _, err := os.Lstat(path); !os.IsNotExist(err) {
		t.Fatalf("review left behind: %v", err)
	}
	if data, err := os.ReadFile(keep); err != nil || string(data) != "outside" {
		t.Fatalf("link target changed: %q, %v", data, err)
	}
}

func TestRoundScratchRechecksSessionAndProcesses(t *testing.T) {
	for _, mode := range []string{"same session", "parked live session", "unclaimed parked agent", "late process", "late process error", "reassigned", "retired", "host change during final scan", "host loss during final scan", "replacement during final scan", "checkout during final scan"} {
		t.Run(mode, func(t *testing.T) {
			in, req, path := scratchFixture(t, "worker")
			if err := os.Chmod(filepath.Join(in.TempRoot, rotatree.IgnoreFile), 0644); err != nil {
				t.Fatal(err)
			}
			reads := 0
			in.Refresh = func(context.Context) (*round.Report, error) {
				row := round.Row{Name: "ben", Registered: true, Branch: "park/ben"}
				if reads >= 2 {
					if mode == "host change during final scan" {
						row.Agent = "unclaimed"
					}
					if mode == "host loss during final scan" {
						return nil, errors.New("host lost")
					}
				}
				switch mode {
				case "same session":
					row.Issue = req.Issue
					row.Branch = req.Branch
				case "parked live session":
					row.Agent = "ben"
				case "unclaimed parked agent":
					row.Worktree = filepath.Join(in.Root, "pool", "ben")
					agent := host.Agent{Name: "rota-ben-t5", Tab: "w1:t5", Cwd: row.Worktree}
					return &round.Report{Rows: []round.Row{row, {Name: agent.Name, Agent: agent.Name, Tab: agent.Tab}}, Agents: []host.Agent{agent}}, nil
				case "reassigned", "retired":
					if mode == "reassigned" {
						row.Agent = "ben"
					}
					row.Issue = "13"
					row.Branch = "ben/13"
				}
				return &round.Report{Rows: []round.Row{row}}, nil
			}
			if mode == "checkout during final scan" {
				in.Git = func(context.Context, string, ...string) (git.Result, error) {
					if reads > 1 {
						return git.Result{Stdout: "worktree " + filepath.Join(path, "nested") + "\nbranch refs/heads/protected\n"}, nil
					}
					return git.Result{}, nil
				}
			}
			in.ProcessUses = func() ([]ProcUse, error) {
				reads++
				if mode == "replacement during final scan" && reads == 2 {
					if err := os.Rename(path, path+"-saved"); err != nil {
						t.Fatal(err)
					}
					if err := os.Mkdir(path, 0700); err != nil {
						t.Fatal(err)
					}
					if err := os.WriteFile(filepath.Join(path, "handmade"), []byte("keep"), 0600); err != nil {
						t.Fatal(err)
					}
				}
				if reads > 1 {
					if mode == "late process" {
						return []ProcUse{{PID: 42, Paths: []string{filepath.Join(path, "payload")}}}, nil
					}
					if mode == "late process error" {
						return nil, errors.New("late read failed")
					}
				}
				return nil, nil
			}
			got := CleanupLandedScratch(context.Background(), in, req)
			_, err := os.Lstat(path)
			if mode == "retired" {
				if !os.IsNotExist(err) || len(got.Removed) != 1 {
					t.Fatalf("retired attempt retained: %+v", got)
				}
			} else if err != nil || len(got.Removed) != 0 || len(got.Holds) == 0 {
				t.Fatalf("missing live hold: %+v, %v", got, err)
			}
		})
	}
}

func TestRoundScratchReusedLiveSlotNeedsConfirmedReplacement(t *testing.T) {
	in, req, old := scratchFixture(t, "worker")
	next := filepath.Join(filepath.Dir(old), "rota-item-next")
	if err := os.Mkdir(next, 0700); err != nil {
		t.Fatal(err)
	}
	o := rotatree.ScratchOwner{Round: req.Round, Slot: req.Slot, Issue: "13", Branch: "ben/13", Attempt: "second"}
	if err := rotatree.MarkScratch(next, "worker", []rotatree.ScratchOwner{o}); err != nil {
		t.Fatal(err)
	}
	agent := host.Agent{Name: "ben", Tab: "w1:t5", Cwd: filepath.Join(in.Root, "pool", "ben")}
	row := round.Row{Name: "ben", Registered: true, Issue: o.Issue, Branch: o.Branch, Agent: agent.Name, Tab: agent.Handle(), Worktree: agent.Cwd}
	in.Refresh = func(context.Context) (*round.Report, error) {
		return &round.Report{Rows: []round.Row{row}, Agents: []host.Agent{agent}}, nil
	}
	for _, attempt := range []string{"", req.Attempt, o.Attempt} {
		row.SessionAttempt = attempt
		got := CleanupLandedScratch(context.Background(), in, req)
		if _, err := os.Stat(next); err != nil {
			t.Fatal("replacement scratch lost", err)
		}
		_, err := os.Stat(old)
		if attempt == o.Attempt {
			if len(got.Removed) != 1 || !os.IsNotExist(err) {
				t.Fatalf("retired TMPDIR retained: %+v", got)
			}
		} else if len(got.Removed) != 0 || err != nil {
			t.Fatalf("unproven replacement lost old TMPDIR: %+v", got)
		}
	}
}

// Every kind Go can allocate is cleaned under its own parent and nowhere else.
func TestRoundScratchEveryKindUnderItsParentOnly(t *testing.T) {
	for _, kind := range rotatree.ScratchKinds() {
		t.Run(kind, func(t *testing.T) {
			in, req, fixture := scratchFixture(t, kind)
			if err := os.RemoveAll(fixture); err != nil {
				t.Fatal(err)
			}
			o := rotatree.ScratchOwner{Round: req.Round, Slot: req.Slot, Attempt: req.Attempt, Issue: req.Issue, Branch: req.Branch, PR: req.PR, Head: req.Head}
			if kind == rotatree.ScratchWorker {
				o.PR, o.Head = "", ""
			}
			alloc := func(parent string) string {
				if err := os.MkdirAll(parent, 0700); err != nil {
					t.Fatal(err)
				}
				dir, err := rotatree.NewScratch(parent, kind, []rotatree.ScratchOwner{o})
				if err != nil {
					t.Fatal(err)
				}
				return dir
			}
			right := rotatree.ScratchParent(in.TempRoot, kind, req.Slot)
			want := alloc(right)
			var held []string
			for _, parent := range []string{in.TempRoot, filepath.Join(in.TempRoot, "slots", "ben"), filepath.Join(in.TempRoot, "slots", "dana")} {
				if parent != right {
					held = append(held, alloc(parent))
				}
			}
			out := CleanupLandedScratch(context.Background(), in, req)
			if len(out.Removed) != 1 || out.Removed[0].Name != want {
				t.Fatalf("want only %s removed: %+v", want, out)
			}
			for _, dir := range held {
				if _, err := os.Stat(dir); err != nil {
					t.Errorf("removed outside its parent: %s: %v", dir, err)
				}
			}
		})
	}
}

// A literal record, as written before allocation moved into rotatree.
func TestRoundScratchAcceptsEarlierRecord(t *testing.T) {
	in, req, path := scratchFixture(t, "gate")
	record := `{"version":1,"path":"` + path + `","kind":"gate","owners":[{"round":1,"slot":"ben","attempt":"first","issue":"12","branch":"ben/12","pr":"20","head":"head"}]}`
	if err := os.WriteFile(filepath.Join(path, rotatree.ScratchMarker), []byte(record), 0600); err != nil {
		t.Fatal(err)
	}
	out := CleanupLandedScratch(context.Background(), in, req)
	if len(out.Removed) != 1 || out.Removed[0].Name != path {
		t.Fatalf("earlier record not accepted: %+v", out)
	}
}
