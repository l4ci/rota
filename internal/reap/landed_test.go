package reap

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/l4ci/rota/internal/git"
	"github.com/l4ci/rota/internal/postgate"
	"github.com/l4ci/rota/internal/round"
)

func TestCleanupLandedBranch(t *testing.T) {
	for _, mode := range []string{"merged", "unmerged", "moved", "race", "active", "checked out", "park", "base", "host unavailable", "refresh failed", "missing evidence", "missing merge", "stale local base", "delete fails", "missing branch", "wrong actual base", "new owner", "new checkout", "refresh turns unavailable", "symbolic topic", "local ahead", "missing confirmed head", "missing local head"} {
		t.Run(mode, func(t *testing.T) {
			req := postgate.CleanupRequest{Round: 1, Issue: "12", PR: "20", Branch: "topic", Head: "head", LocalHead: "head", Base: "main", MergeCommit: "merge"}
			current := "head"
			if mode == "local ahead" {
				req.LocalHead, current = "local-ahead", "local-ahead"
			}
			if mode == "missing confirmed head" {
				req.Head = ""
			}
			if mode == "missing local head" {
				req.LocalHead = ""
			}
			if mode == "moved" {
				current = "newhead"
			}
			if mode == "park" {
				req.Branch = "park/ben"
			}
			if mode == "base" {
				req.Branch = "main"
			}
			if mode == "missing evidence" {
				req.Round = 0
			}
			if mode == "missing merge" {
				req.MergeCommit = ""
			}
			rep := &round.Report{}
			refreshes := 0
			in := Input{Root: "/fixture", Base: "main", Remote: "origin", Refresh: func(context.Context) (*round.Report, error) {
				refreshes++
				if mode == "new owner" && refreshes > 1 {
					return &round.Report{Rows: []round.Row{{Registered: true, Name: "ben", Branch: "topic"}}}, nil
				}
				if mode == "refresh turns unavailable" && refreshes > 1 {
					return nil, nil
				}
				if mode == "refresh failed" {
					return nil, errors.New("offline")
				}
				if mode == "host unavailable" {
					return nil, nil
				}
				if mode == "active" {
					return &round.Report{Rows: []round.Row{{Registered: true, Name: "ben", Branch: "topic"}}}, nil
				}
				return rep, nil
			}}
			deleted := false
			in.Git = func(_ context.Context, _ string, args ...string) (git.Result, error) {
				cmd := strings.Join(args, " ")
				ok := func(s string) (git.Result, error) { return git.Result{Stdout: s}, nil }
				switch cmd {
				case "worktree list --porcelain":
					if mode == "checked out" || mode == "new checkout" && refreshes > 1 {
						return ok("worktree /fixture\nHEAD head\nbranch refs/heads/topic\n")
					}
					return ok("worktree /fixture\nHEAD base\nbranch refs/heads/main\n")
				case "check-ref-format refs/heads/topic":
					return ok("")
				case "symbolic-ref -q refs/heads/topic":
					if mode == "symbolic topic" {
						return ok("refs/heads/main")
					}
					return git.Result{ExitCode: 1}, nil
				case "rev-parse --verify refs/heads/topic":
					if mode == "missing branch" {
						return git.Result{ExitCode: 1}, nil
					}
					return ok(current)
				case "rev-parse --verify refs/remotes/origin/main^{commit}":
					return ok("actual-base")
				case "rev-parse --verify merge^{commit}":
					return ok("merge")
				case "merge-base --is-ancestor merge actual-base":
					if mode == "wrong actual base" {
						return git.Result{ExitCode: 1}, nil
					}
					return ok("")
				case "merge-base --is-ancestor local-ahead merge":
					return git.Result{ExitCode: 1}, nil
				case "merge-base --is-ancestor head merge":
					return ok("")
				case "merge-base --is-ancestor head actual-base":
					if mode == "unmerged" {
						return git.Result{ExitCode: 1}, nil
					}
					if mode == "race" {
						current = "newhead"
					}
					return ok("")
				case "update-ref --no-deref -d refs/heads/topic head":
					if current != "head" || mode == "delete fails" {
						return git.Result{ExitCode: 1, Stderr: "locked or moved"}, nil
					}
					deleted = true
					return ok("")
				default:
					t.Fatalf("unexpected git command %q", cmd)
					return git.Result{}, nil
				}
			}
			out := CleanupLanded(context.Background(), in, req)
			want := mode == "merged" || mode == "stale local base"
			if deleted != want || (len(out.Removed) == 1) != want {
				t.Fatalf("deleted=%v result %+v", deleted, out)
			}
			if !want && len(out.Holds)+len(out.Warnings) == 0 {
				t.Fatalf("silent hold %+v", out)
			}
			if mode == "race" && current != "newhead" {
				t.Fatal("newer ref lost")
			}
		})
	}
}
