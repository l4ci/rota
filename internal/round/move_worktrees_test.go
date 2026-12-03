package round

import (
	"context"
	"slices"
	"testing"

	"github.com/l4ci/rota/internal/git"
)

func TestWorktreesOn(t *testing.T) {
	const porcelain = `worktree /repo.git
bare

worktree /repo/main
HEAD aaa
branch refs/heads/main

worktree /repo/worker one
HEAD bbb
branch refs/heads/ben/12-task
locked work in progress

worktree /repo/detached
HEAD ccc
detached

worktree /repo/worker-two
HEAD bbb
branch refs/heads/ben/12-task
prunable gitdir file points to non-existent location

worktree /repo/other
HEAD ddd
branch refs/heads/ben/12-task-extra
`
	for _, tt := range []struct {
		name, branch string
		code         int
		want         []string
	}{
		{name: "matching paths in order", branch: "ben/12-task", want: []string{"/repo/worker one", "/repo/worker-two"}},
		{name: "main", branch: "main", want: []string{"/repo/main"}},
		{name: "missing branch", branch: "missing"},
		{name: "empty branch"},
		{name: "git failure", branch: "ben/12-task", code: 1},
	} {
		t.Run(tt.name, func(t *testing.T) {
			e := Env{Git: func(_ context.Context, dir string, args ...string) (git.Result, error) {
				if dir != "/repo" || !slices.Equal(args, []string{"worktree", "list", "--porcelain"}) {
					t.Fatalf("unexpected git invocation: %s %v", dir, args)
				}
				return git.Result{Stdout: porcelain, ExitCode: tt.code}, nil
			}}
			if got := e.worktreesOn(context.Background(), "/repo", tt.branch); !slices.Equal(got, tt.want) {
				t.Fatalf("worktreesOn(%q) = %q, want %q", tt.branch, got, tt.want)
			}
		})
	}
}
