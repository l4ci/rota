package worker

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/l4ci/rota/internal/git"
)

// A git that cannot run (missing binary, cancelled context) keeps its typed
// error through runGitErr; runGit alone folds it into exit 127.
func TestRunGitErrKeepsTypedError(t *testing.T) {
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	for name, want := range map[string]error{
		"no git":    git.ErrNoGit,
		"cancelled": context.Canceled,
		"deadline":  context.DeadlineExceeded,
	} {
		t.Run(name, func(t *testing.T) {
			e := Env{Config: diskConfig, Git: func(context.Context, string, ...string) (git.Result, error) {
				return git.Result{}, want
			}}
			out, code, err := e.runGitErr(cancelled, "", "status")
			wantCode, wantText := 127, "not installed"
			if want != git.ErrNoGit {
				wantCode, wantText = 124, "timed out"
			}
			if !errors.Is(err, want) || out != "" || code != wantCode {
				t.Fatalf("runGitErr = %q, %d, %v; want typed %v with code %d", out, code, err, want, wantCode)
			}
			if out, code := e.runGit(cancelled, "", "status"); code != wantCode || !strings.Contains(out, wantText) {
				t.Fatalf("runGit = %q, %d; want code %d naming %q", out, code, wantCode, wantText)
			}
		})
	}
	e := Env{Config: diskConfig, Git: func(context.Context, string, ...string) (git.Result, error) {
		return git.Result{Stdout: "x\n", ExitCode: 128}, nil
	}}
	if out, code, err := e.runGitErr(context.Background(), "", "status"); err != nil || out != "x" || code != 128 {
		t.Fatalf("exit status = %q, %d, %v; want x, 128, nil", out, code, err)
	}
}

// A shell runner whose context ran out reports exit 124 and names the timeout,
// not 127 (start failure), in both the production runner and IsolatedShell.
func TestShellRunnersReportTimeoutAs124(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	dir := t.TempDir()
	for name, run := range map[string]func(context.Context, string, string) (string, int){
		"execShell":     execShell,
		"IsolatedShell": IsolatedShell([]string{}),
	} {
		t.Run(name, func(t *testing.T) {
			out, code := run(ctx, dir, "sleep 5")
			if code != 124 || !strings.Contains(out, "timed out") {
				t.Fatalf("got %q, %d; want 124 naming the timeout", out, code)
			}
		})
	}
}
