package cli

import (
	"errors"
	"github.com/l4ci/rota/internal/proc"
	"github.com/l4ci/rota/internal/tracker"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A tracker error with control bytes reaches the support line sanitized, like
// the titles and claims on the same rows (#5112 item 1).
func TestRoundStatusSupportErrorLineIsSanitized(t *testing.T) {
	root, d, fake := supportStatusDeps(t)
	fake.Fail = map[string]error{"list": errors.New("offline\x1b[31mRED\x07")}
	code, out, errOut := rotaInWith(t, d, root, "round", "status")
	if code != 0 {
		t.Fatalf("status exit %d: %s %s", code, out, errOut)
	}
	for _, line := range strings.Split(out, "\n") {
		if strings.HasPrefix(line, "support\tunavailable\t") && strings.ContainsAny(line, "\x1b\x07") {
			t.Errorf("support line carries control bytes: %q", line)
		}
	}
	if !strings.Contains(out, "support\tunavailable\t") {
		t.Errorf("no support unavailable line: %q", out)
	}
}

// A stored review.fileDeferred that is not an enum member exits 5 whatever the
// bad value is: "", "Minor" and non-strings read alike (#5112 item 2).
func TestVerdictFileDeferredBadStoredFloorExitsUnavailable(t *testing.T) {
	for _, stored := range []string{`""`, `"Minor"`, `false`, `0`} {
		t.Run(stored, func(t *testing.T) {
			dir := fileDeferredRepo(t)
			if err := os.WriteFile(filepath.Join(dir, ".rota", "config.json"), []byte(`{"review":{"fileDeferred":`+stored+`}}`+"\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			code, _, errOut := fileDeferred(t, dir, "review-quality", `{"severity":"major","title":"x","file":"a.go"}`)
			if code != ExitUnavailable {
				t.Errorf("stored %s: exit %d, want 5: %s", stored, code, errOut)
			}
		})
	}
}

// A stored issues.autoCreateLabel that is not a boolean exits 5 in
// `issues label` instead of reading as truthy or falsy (#5112 item 3).
func TestIssuesLabelBadStoredAutoCreateExitsUnavailable(t *testing.T) {
	for _, stored := range []string{`""`, `0`, `"yes"`} {
		t.Run(stored, func(t *testing.T) {
			origin := "https://github.com/o/r.git"
			root := issuesRepo(t, origin)
			if err := os.WriteFile(filepath.Join(root, ".rota", "config.json"), []byte(`{"issues":{"source":"github","autoCreateLabel":`+stored+`}}`+"\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			deps := testDeps()
			issuesForge(t, deps, origin, map[string]string{"issue view": `{"labels": []}`, "label list": `[{"name": "x"}]`, "api repos/{owner}/{repo}/issues/3": `{"labels": [{"name": "x"}]}`})
			code, _, errOut := rotaRunWith(t, deps, "--json", "-C", root, "issues", "label", "3", "--add", "x")
			if code != ExitUnavailable {
				t.Errorf("stored %s: exit %d, want 5: %s", stored, code, errOut)
			}
		})
	}
}

// `status add` splits --repos and --worktrees by one rule: a trailing comma on
// both lists still pairs up (#5112 item 10).
func TestStatusAddSplitsReposAndWorktreesAlike(t *testing.T) {
	root := trackerProject(t, "")
	os.WriteFile(filepath.Join(root, ".rota", "repos.json"), []byte(`{"repos": [{"name": "api", "path": "api"}, {"name": "web", "path": "web"}]}`), 0o644)
	code, env, _ := rotaRun(t, "--json", "-C", root, "status", "add", "b", "--items", "B01", "--repos", "api,web,", "--worktrees", "/a,/b,")
	if code != 0 {
		t.Fatalf("exit %d, want 0: %v", code, env)
	}
}

// trackerExec is the executor Deps.TrackerOptions install (nil: the real
// one), for a test that wraps it.
func trackerExec(d *Deps) proc.Runner {
	cl := &tracker.CLI{}
	for _, o := range d.trackerOptions(noForgeReads) {
		o(cl)
	}
	return cl.Exec
}
