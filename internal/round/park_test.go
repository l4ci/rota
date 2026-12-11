package round

import (
	"context"
	"strings"
	"testing"

	"github.com/l4ci/rota/internal/git"
)

// A git that never ran because its context ran out is a timeout, not exit 127
// ("command not found"): gitOut keeps the two apart and names the timeout.
func TestGitOutReportsTimeoutNotMissingCommand(t *testing.T) {
	for name, tc := range map[string]struct {
		err      error
		wantCode int
		wantText string
	}{
		"deadline": {context.DeadlineExceeded, 124, "timed out"},
		"no git":   {git.ErrNoGit, 127, "not installed"},
	} {
		t.Run(name, func(t *testing.T) {
			e := Env{Git: func(context.Context, string, ...string) (git.Result, error) {
				return git.Result{}, tc.err
			}}
			out, errOut, code := e.gitOut(context.Background(), "", "fetch")
			if out != "" || code != tc.wantCode || !strings.Contains(errOut, tc.wantText) {
				t.Fatalf("gitOut = %q, %q, %d; want code %d and %q in the message", out, errOut, code, tc.wantCode, tc.wantText)
			}
		})
	}
	e := Env{Git: func(context.Context, string, ...string) (git.Result, error) {
		return git.Result{Stdout: "x\n", Stderr: " boom \n", ExitCode: 3}, nil
	}}
	if out, errOut, code := e.gitOut(context.Background(), "", "fetch"); out != "x" || errOut != "boom" || code != 3 {
		t.Fatalf("exit status kept = %q, %q, %d; want x, boom, 3", out, errOut, code)
	}
}
