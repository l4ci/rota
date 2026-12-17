package worker

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/l4ci/rota/internal/git"
	"github.com/l4ci/rota/internal/tracker"
)

// remoteExit answers `git remote get-url` with exit (or err) and every other
// git call with success.
func remoteExit(exit int, err error) func(context.Context, string, ...string) (git.Result, error) {
	return func(_ context.Context, _ string, args ...string) (git.Result, error) {
		if len(args) >= 2 && args[0] == "remote" && args[1] == "get-url" {
			return git.Result{ExitCode: exit, Stderr: "fatal: unreadable config"}, err
		}
		return git.Result{}, nil
	}
}

// An unreadable remote (exit 128) is a failed probe, never "no PR": reading it
// as none lets a slot with no recorded PR merge locally past an open PR.
func TestOpenPRForBranchFailedProbeIsBroke(t *testing.T) {
	e := Env{Config: diskConfig, Git: remoteExit(128, nil)}
	g := &gateRun{Env: e.withContext(bg), e: e, ctx: bg, root: t.TempDir(), o: GateOpts{Slot: "w1"}, branch: "w1/x"}
	url, msg := g.openPRForBranch()
	if url != "" || !strings.Contains(msg, "exit 128") {
		t.Fatalf("url=%q msg=%q; want a check-broke message naming exit 128", url, msg)
	}
}

func TestOpenPRForBranchAbsentRemoteStandsLocal(t *testing.T) {
	e := Env{Config: diskConfig, Git: remoteExit(2, nil)}
	g := &gateRun{Env: e.withContext(bg), e: e, ctx: bg, root: t.TempDir(), o: GateOpts{Slot: "w1"}, branch: "w1/x"}
	if url, msg := g.openPRForBranch(); url != "" || msg != "" {
		t.Fatalf("url=%q msg=%q; absent remote must stand local", url, msg)
	}
}

func TestCIVerifierFailedProbeIsNotAbsent(t *testing.T) {
	e := Env{Config: diskConfig, Git: remoteExit(128, nil)}
	v, msg := e.newCIVerifier(bg, t.TempDir(), stagePRForge{}, GateConfig{})
	if v != nil || !strings.Contains(msg, "exit 128") || strings.Contains(msg, "has no 'origin' remote") {
		t.Fatalf("verifier=%v msg=%q; want the failure, not 'no remote'", v, msg)
	}
	_, msg = Env{Config: diskConfig, Git: remoteExit(2, nil)}.newCIVerifier(bg, t.TempDir(), stagePRForge{}, GateConfig{})
	if !strings.Contains(msg, "has no 'origin' remote") {
		t.Fatalf("absent remote msg=%q", msg)
	}
}

func TestOpenForgeReaderFailedProbeRefuses(t *testing.T) {
	e := Env{Config: diskConfig, Git: remoteExit(128, nil)}
	_, _, ref := e.openForge(bg, t.TempDir(), "", GateConfig{}, tracker.ForgeReader)
	if ref == nil || ref.reason != forgeOpenRemote || !strings.Contains(ref.err.Error(), "exit 128") {
		t.Fatalf("refusal=%+v; want a remote refusal naming exit 128", ref)
	}
}

func TestRecoveryHeadFailedProbeKeepsFreeze(t *testing.T) {
	e := Env{Config: diskConfig, Git: func(_ context.Context, _ string, args ...string) (git.Result, error) {
		switch {
		case len(args) >= 2 && args[0] == "remote" && args[1] == "get-url":
			return git.Result{ExitCode: 128}, nil
		case args[0] == "rev-parse" && args[1] == "--abbrev-ref":
			return git.Result{Stdout: "main\n"}, nil
		case args[0] == "rev-parse":
			return git.Result{Stdout: "abc\n"}, nil
		}
		return git.Result{}, nil
	}}
	if _, err := e.recoveryHead(bg, t.TempDir(), "main"); err == nil || !strings.Contains(err.Error(), "exit 128") {
		t.Fatalf("err=%v; a failed probe must not skip the remote-moved check", err)
	}
}

func TestRemoteExistsSeparatesAbsentFromFailed(t *testing.T) {
	for _, c := range []struct {
		name   string
		exit   int
		err    error
		exists bool
		fail   string
	}{
		{name: "present", exists: true},
		{name: "absent", exit: 2},
		{name: "failed", exit: 128, fail: "exit 128"},
		{name: "no git", err: errors.New("chdir: gone"), fail: "could not run git"},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := Env{Git: remoteExit(c.exit, c.err)}
			ok, err := e.remoteExists(bg, "/x", "origin")
			if ok != c.exists || (c.fail == "") != (err == nil) || (err != nil && !strings.Contains(err.Error(), c.fail)) {
				t.Fatalf("ok=%v err=%v", ok, err)
			}
		})
	}
}
