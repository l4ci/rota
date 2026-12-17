package cli

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/l4ci/rota/internal/cfgdir"
	"github.com/l4ci/rota/internal/config"
	"github.com/l4ci/rota/internal/gittest"
)

func TestReviewScaffoldingNoBaseDoesNotAssumeMain(t *testing.T) {
	d := t.TempDir()
	repo := filepath.Join(d, "r")
	gittest.Init(t, repo, "work")
	gittest.Run(t, repo, "commit", "-q", "--allow-empty", "-m", "init")
	gittest.Run(t, repo, "checkout", "-q", "-b", "feat")
	o := trRun(t, repo, "", "review", "scaffolding", "feat")
	if o.code != 3 || !strings.Contains(o.stderr+o.stdout, noBaseMsg) {
		t.Fatalf("code=%d out=%q err=%q; want exit 3 naming the unresolved base", o.code, o.stdout, o.stderr)
	}
}

func TestOrchestratorFactsUnresolvedBaseIsEmpty(t *testing.T) {
	for name, cfg := range map[string]string{
		"configured missing": `{"git":{"baseBranch":"gone"}}`,
		"no base":            `{}`,
	} {
		dir := t.TempDir()
		gittest.Init(t, dir, "work")
		gittest.Run(t, dir, "commit", "-q", "--allow-empty", "-m", "init")
		os.MkdirAll(filepath.Join(dir, ".rota"), 0o755)
		os.WriteFile(filepath.Join(dir, ".rota", "config.json"), []byte(cfg), 0o644)
		f := orchestratorFacts(defaultDeps(), dir, config.Load(cfgdir.OSEnv(), dir))
		if f.Base != "" {
			t.Errorf("%s: Base = %q; want empty, not a main fallback", name, f.Base)
		}
	}
}

// A set git.baseBranch that does not resolve must not leave the round env on a
// literal "main": the env carries an error naming the key instead.
func TestDefaultRoundEnvConfiguredBaseMissing(t *testing.T) {
	dir := t.TempDir()
	gittest.Init(t, dir, "master")
	gittest.Run(t, dir, "commit", "-q", "--allow-empty", "-m", "init")
	os.MkdirAll(filepath.Join(dir, ".rota"), 0o755)
	os.WriteFile(filepath.Join(dir, ".rota", "config.json"), []byte(`{"git":{"baseBranch":"gone"}}`), 0o644)
	e := buildRoundEnv(context.Background(), dir, defaultDeps(), false, defaultDeps().workerEnv(), nil)
	if e.Base == "main" {
		t.Errorf("Base = %q; want no silent main fallback", e.Base)
	}
	if !strings.Contains(e.BaseErr, "git.baseBranch") || !strings.Contains(e.BaseErr, "gone") {
		t.Errorf("BaseErr = %q; want it to name git.baseBranch and the value", e.BaseErr)
	}
}

// With no git.baseBranch and no main/master/trunk/origin/HEAD, the round env
// leaves Base empty, as resolveBase does, not a literal "main". BaseErr stays
// soft (set only for a configured base): refusing here would refuse every round
// verb in a baseless repo.
func TestDefaultRoundEnvNoBaseResolves(t *testing.T) {
	dir := noBaseRepo(t)
	e := buildRoundEnv(context.Background(), dir, defaultDeps(), false, defaultDeps().workerEnv(), nil)
	if e.Base != "" {
		t.Errorf("Base = %q; want empty, not a main fallback", e.Base)
	}
	if e.BaseErr != "" {
		t.Errorf("BaseErr = %q; want it soft when nothing is configured", e.BaseErr)
	}
}

func noBaseRepo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	gittest.Init(t, dir, "work")
	gittest.Run(t, dir, "commit", "-q", "--allow-empty", "-m", "init")
	return dir
}

func TestReviewScaffoldingBaseFlagBypassesUnresolvedBase(t *testing.T) {
	repo := noBaseRepo(t)
	gittest.Run(t, repo, "checkout", "-q", "-b", "feat")
	o := trRun(t, repo, "", "review", "scaffolding", "--base", "work", "feat")
	if o.code != 0 {
		t.Fatalf("code=%d out=%q err=%q; --base should need no resolved base", o.code, o.stdout, o.stderr)
	}
	o = trRun(t, repo, "", "review", "scaffolding", "feat")
	if o.code != 3 || !strings.Contains(o.stderr+o.stdout, "pass --base") {
		t.Errorf("code=%d out=%q err=%q; want exit 3 with the --base hint", o.code, o.stdout, o.stderr)
	}
}

func TestRoundStartWarnsWhenNoBaseResolves(t *testing.T) {
	dir := orchProject(t, false)
	os.WriteFile(filepath.Join(dir, ".rota", "config.json"), []byte(`{"git":{"baseBranch":"gone"}}`), 0o644)
	os.WriteFile(filepath.Join(dir, ".rota", "BACKLOG.md"), []byte("# TODO\n\n## Bugs\n\n## Features\n\n## Tasks\n\n## Completed\n"), 0o644)
	code, out, errOut := rotaStdin(t, dir, "", "round", "start", "--holder-pid", strconv.Itoa(os.Getpid()), "--base", "feat/x")
	if code != 0 || !strings.Contains(errOut, `git.baseBranch "gone" does not resolve`) {
		t.Errorf("code=%d out=%q err=%q; want the warning naming the set key", code, out, errOut)
	}
}

// missingBaseProject is a master-only repo whose git.baseBranch names a branch
// that does not exist.
func missingBaseProject(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	gittest.Init(t, dir, "master")
	gittest.Run(t, dir, "commit", "-q", "--allow-empty", "-m", "init")
	os.MkdirAll(filepath.Join(dir, ".rota"), 0o755)
	os.WriteFile(filepath.Join(dir, ".rota", "config.json"), []byte(`{"git":{"baseBranch":"gone"}}`), 0o644)
	os.WriteFile(filepath.Join(dir, ".rota", "BACKLOG.md"), []byte("# TODO\n\n## Bugs\n\n## Features\n\n## Tasks\n\n## Completed\n"), 0o644)
	return dir
}

func TestRoundStartRefusesConfiguredBaseMissing(t *testing.T) {
	dir := missingBaseProject(t)
	code, out, errOut := rotaStdin(t, dir, "", "round", "start", "--holder-pid", strconv.Itoa(os.Getpid()))
	if code != 3 || !strings.Contains(errOut, "git.baseBranch") {
		t.Fatalf("code=%d out=%q err=%q; want exit 3 naming git.baseBranch", code, out, errOut)
	}
	if parks := gittest.Run(t, dir, "branch", "--list", "park/*"); parks != "" {
		t.Errorf("refused start still cut park branches: %q", parks)
	}
}

func TestRoundAdoptRefusesConfiguredBaseMissing(t *testing.T) {
	dir := missingBaseProject(t)
	code, out, errOut := rotaStdin(t, dir, "", "worker", "adopt", "some/branch", "--issue", "1")
	if code != 3 || !strings.Contains(errOut, "git.baseBranch") {
		t.Fatalf("code=%d out=%q err=%q; want exit 3 naming git.baseBranch", code, out, errOut)
	}
}

func TestKeepaliveWarnsNamingMissingConfiguredBase(t *testing.T) {
	dir := kaProject(t, `{"git":{"baseBranch":"gone"}}`)
	_, _, errOut := rotaIn(t, dir, "keepalive", "run", "--backoff", "0", "--breaker", "1", "--max-restarts", "0", "--", "true")
	if !strings.Contains(errOut, `git.baseBranch "gone" does not resolve`) || !strings.Contains(errOut, "handoff is not watched") {
		t.Errorf("err=%q; want the empty-handoff warning naming the set key", errOut)
	}
}

// Package and classification require the resolved base even with an explicit
// comparison ref; scaffolding has always allowed that override without one.
func TestReviewExplicitBasePreconditions(t *testing.T) {
	repo := noBaseRepo(t)
	gittest.Run(t, repo, "checkout", "-q", "-b", "feat")
	write(t, filepath.Join(repo, "feature.txt"), "change\n")
	gittest.Run(t, repo, "add", "feature.txt")
	gittest.Run(t, repo, "commit", "-q", "-m", "feature")
	for _, tc := range []struct {
		args []string
		want int
	}{
		{[]string{"review", "package", "feat", "--base", "work"}, 3},
		{[]string{"change", "classify", "feat", "--base", "work"}, 3},
		{[]string{"review", "scaffolding", "feat", "--base", "work"}, 0},
	} {
		o := trRun(t, repo, "", tc.args...)
		if o.code != tc.want {
			t.Errorf("%v: exit %d, want %d: %s", tc.args, o.code, tc.want, o.stderr)
		}
	}
}

// The hook helpers and configuredBase read git.baseBranch through baseBranchOf,
// so a set-but-missing base is named by the same value everywhere.
func TestNoHandoffBaseMsgNamesConfiguredKey(t *testing.T) {
	dir := t.TempDir()
	os.MkdirAll(filepath.Join(dir, ".rota"), 0o755)
	os.WriteFile(filepath.Join(dir, ".rota", "config.json"), []byte(`{"git":{"baseBranch":"develop"}}`), 0o644)
	cfg := config.Load(cfgdir.OSEnv(), dir)
	if got := baseBranchOf(cfg); got != "develop" {
		t.Fatalf("baseBranchOf = %q; want develop", got)
	}
	if got := noHandoffBaseMsg(cfg); !strings.Contains(got, `git.baseBranch "develop"`) {
		t.Errorf("noHandoffBaseMsg = %q; want it to name the configured key", got)
	}
	if got := noHandoffBaseMsg(nil); got != noBaseMsg {
		t.Errorf("unset: noHandoffBaseMsg = %q; want the shared candidate list", got)
	}
}

// ship undo resolves its base like ship merge and pr: nothing resolving is
// exit 3 with the shared message, not a bare exit 4 "refused".
func TestShipUndoNoBaseIsResolutionExit(t *testing.T) {
	d := t.TempDir()
	repo := filepath.Join(d, "r")
	gittest.Init(t, repo, "work")
	gittest.Run(t, repo, "commit", "-q", "--allow-empty", "-m", "init")
	o := trRun(t, repo, "", "ship", "undo")
	if o.code != 3 || !strings.Contains(o.stderr+o.stdout, noBaseMsg) {
		t.Fatalf("code=%d out=%q err=%q; want exit 3 naming the unresolved base", o.code, o.stdout, o.stderr)
	}
}
