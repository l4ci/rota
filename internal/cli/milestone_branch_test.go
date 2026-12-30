package cli

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/l4ci/rota/internal/gittest"
)

// branchRepo is a repo whose base is main, with a bare origin holding main.
func branchRepo(t *testing.T) (dir, origin string) {
	t.Helper()
	dir = gitRepo(t)
	origin, _ = filepath.EvalSymlinks(t.TempDir())
	gittest.Run(t, origin, "init", "-q", "--bare")
	gittest.Quiet(t, origin)
	gittest.Run(t, dir, "branch", "main")
	gittest.Run(t, dir, "remote", "add", "origin", origin)
	gittest.Run(t, dir, "push", "-q", "origin", "main")
	rotaIn(t, dir, "milestone", "add", "--title", "First", "--summary", "S")
	return dir, origin
}

func remoteHas(t *testing.T, origin, branch string) bool {
	t.Helper()
	return strings.TrimSpace(gittest.Run(t, origin, "branch", "--list", branch)) != ""
}

func milestoneStatusOf(t *testing.T, dir, id string) string {
	t.Helper()
	_, out, _ := rotaIn(t, dir, "milestone", "show", id)
	for _, l := range strings.Split(out, "\n") {
		if s, ok := strings.CutPrefix(l, "status: "); ok {
			return s
		}
	}
	return ""
}

func TestMilestoneActivateCutsBranchFromBase(t *testing.T) {
	dir, origin := branchRepo(t)
	if code, out, errOut := rotaIn(t, dir, "milestone", "status", "M01", "--to", "active"); code != 0 {
		t.Fatalf("activate: %d %s %s", code, out, errOut)
	}
	if !remoteHas(t, origin, "milestone/M01") {
		t.Fatal("milestone/M01 not on origin")
	}
	if got, want := strings.TrimSpace(gittest.Run(t, origin, "rev-parse", "milestone/M01")), strings.TrimSpace(gittest.Run(t, origin, "rev-parse", "main")); got != want {
		t.Errorf("branch at %s, base at %s", got, want)
	}
}

func TestMilestoneStatusUnknownLeavesOriginAlone(t *testing.T) {
	for _, args := range [][]string{{"--to", "active"}, {"--to", "planned"}, {"--to", "shipped", "--force"}, {"--to", "archived", "--branch", "delete"}} {
		t.Run(args[1], func(t *testing.T) {
			dir, origin := branchRepo(t)
			had := args[1] != "active"
			if had {
				gittest.Run(t, dir, "push", "-q", "origin", "main:refs/heads/milestone/M07")
			}
			if code, out, errOut := rotaIn(t, dir, append([]string{"milestone", "status", "M07"}, args...)...); code != ExitResolution {
				t.Errorf("exit %d, want %d: %s %s", code, ExitResolution, out, errOut)
			}
			if remoteHas(t, origin, "milestone/M07") != had {
				t.Errorf("milestone/M07 on origin: %t, want %t", !had, had)
			}
		})
	}
}

func TestMilestoneActivateReusesExistingBranch(t *testing.T) {
	dir, origin := branchRepo(t)
	gittest.Run(t, dir, "commit", "-q", "--allow-empty", "-m", "work")
	gittest.Run(t, dir, "push", "-q", "origin", "HEAD:refs/heads/milestone/M01")
	want := strings.TrimSpace(gittest.Run(t, origin, "rev-parse", "milestone/M01"))
	if code, out, errOut := rotaIn(t, dir, "milestone", "status", "M01", "--to", "active"); code != 0 {
		t.Fatalf("activate: %d %s %s", code, out, errOut)
	}
	if got := strings.TrimSpace(gittest.Run(t, origin, "rev-parse", "milestone/M01")); got != want {
		t.Errorf("branch moved from %s to %s", want, got)
	}
}

func TestMilestoneActivatePushFailureKeepsStatus(t *testing.T) {
	dir, origin := branchRepo(t)
	hook := filepath.Join(origin, "hooks", "pre-receive")
	os.WriteFile(hook, []byte("#!/bin/sh\necho protected >&2\nexit 1\n"), 0o755)
	code, _, errOut := rotaIn(t, dir, "milestone", "status", "M01", "--to", "active")
	if code == 0 {
		t.Fatal("activate succeeded despite a rejected push")
	}
	if !strings.Contains(errOut, "milestone/M01") {
		t.Errorf("error does not name the branch: %q", errOut)
	}
	if s := milestoneStatusOf(t, dir, "M01"); s != "planned" {
		t.Errorf("status %q, want planned", s)
	}
}

func TestMilestoneShippedDeletesBranch(t *testing.T) {
	dir, origin := branchRepo(t)
	rotaIn(t, dir, "milestone", "status", "M01", "--to", "active")
	if code, out, errOut := rotaIn(t, dir, "milestone", "status", "M01", "--to", "shipped", "--force"); code != 0 {
		t.Fatalf("ship: %d %s %s", code, out, errOut)
	}
	if remoteHas(t, origin, "milestone/M01") {
		t.Error("milestone/M01 still on origin")
	}
}

func TestMilestoneArchivedKeepRenamesAndUntagsItems(t *testing.T) {
	dir, origin := branchRepo(t)
	os.WriteFile(filepath.Join(dir, ".rota/BACKLOG.md"), []byte("# TODO\n\n## Bugs\n\n## Features\n\n## Tasks\n\n## Completed\n"), 0o644)
	rotaIn(t, dir, "item", "create", "--kind", "bugs", "--title", "Open one", "--tag", "P2", "--milestone", "M01")
	rotaIn(t, dir, "milestone", "status", "M01", "--to", "active")
	if code, _, _ := rotaIn(t, dir, "milestone", "status", "M01", "--to", "archived"); code != 2 {
		t.Fatalf("archive without --branch: exit %d, want 2", code)
	}
	if s := milestoneStatusOf(t, dir, "M01"); s != "active" {
		t.Fatalf("status %q after refused archive, want active", s)
	}
	if code, out, errOut := rotaIn(t, dir, "milestone", "status", "M01", "--to", "archived", "--branch", "keep"); code != 0 {
		t.Fatalf("archive keep: %d %s %s", code, out, errOut)
	}
	if remoteHas(t, origin, "milestone/M01") || !remoteHas(t, origin, "archive/milestone/M01") {
		t.Errorf("branches on origin: %s", gittest.Run(t, origin, "branch", "--list"))
	}
	if _, out, _ := rotaIn(t, dir, "backlog", "ids", "--milestone", "M01"); strings.TrimSpace(out) != "" {
		t.Errorf("items still tagged M01: %q", out)
	}
}

func TestMilestoneArchivedDeleteRemovesBranch(t *testing.T) {
	dir, origin := branchRepo(t)
	rotaIn(t, dir, "milestone", "status", "M01", "--to", "active")
	if code, out, errOut := rotaIn(t, dir, "milestone", "status", "M01", "--to", "archived", "--branch", "delete"); code != 0 {
		t.Fatalf("archive delete: %d %s %s", code, out, errOut)
	}
	if out := gittest.Run(t, origin, "branch", "--list", "*milestone/M01"); strings.TrimSpace(out) != "" {
		t.Errorf("branches left: %s", out)
	}
}

func TestMilestonePlannedFromActive(t *testing.T) {
	dir, origin := branchRepo(t)
	rotaIn(t, dir, "milestone", "status", "M01", "--to", "active")
	gittest.Run(t, dir, "commit", "-q", "--allow-empty", "-m", "milestone work")
	gittest.Run(t, dir, "push", "-q", "origin", "HEAD:refs/heads/milestone/M01")
	if code, _, _ := rotaIn(t, dir, "milestone", "status", "M01", "--to", "planned"); code != 4 {
		t.Fatalf("planned with commits: exit %d, want 4", code)
	}
	if s := milestoneStatusOf(t, dir, "M01"); s != "active" || !remoteHas(t, origin, "milestone/M01") {
		t.Fatalf("refusal changed state: status %q", s)
	}
	gittest.Run(t, dir, "push", "-q", "-f", "origin", "main:refs/heads/milestone/M01")
	if code, out, errOut := rotaIn(t, dir, "milestone", "status", "M01", "--to", "planned"); code != 0 {
		t.Fatalf("planned without commits: %d %s %s", code, out, errOut)
	}
	if remoteHas(t, origin, "milestone/M01") {
		t.Error("milestone/M01 still on origin")
	}
}

// behindRepo leaves origin/main one commit ahead of the local main.
func behindRepo(t *testing.T) (dir, origin string) {
	t.Helper()
	dir, origin = branchRepo(t)
	gittest.Run(t, dir, "commit", "-q", "--allow-empty", "-m", "merged upstream")
	gittest.Run(t, dir, "push", "-q", "origin", "HEAD:refs/heads/main")
	gittest.Run(t, dir, "fetch", "-q", "origin")
	return dir, origin
}

func TestMilestoneActivateCutsFromOriginBase(t *testing.T) {
	dir, origin := behindRepo(t)
	if code, out, errOut := rotaIn(t, dir, "milestone", "status", "M01", "--to", "active"); code != 0 {
		t.Fatalf("activate: %d %s %s", code, out, errOut)
	}
	if got, want := strings.TrimSpace(gittest.Run(t, origin, "rev-parse", "milestone/M01")), strings.TrimSpace(gittest.Run(t, origin, "rev-parse", "main")); got != want {
		t.Errorf("branch at %s, origin base at %s", got, want)
	}
}

func TestMilestonePlannedMeasuresAgainstOriginBase(t *testing.T) {
	dir, origin := branchRepo(t)
	rotaIn(t, dir, "milestone", "status", "M01", "--to", "active")
	gittest.Run(t, dir, "commit", "-q", "--allow-empty", "-m", "milestone work")
	gittest.Run(t, dir, "push", "-q", "origin", "HEAD:refs/heads/milestone/M01")
	// The work reached origin/main, while the local main stays behind.
	gittest.Run(t, dir, "push", "-q", "origin", "HEAD:refs/heads/main")
	gittest.Run(t, dir, "fetch", "-q", "origin")
	if code, out, errOut := rotaIn(t, dir, "milestone", "status", "M01", "--to", "planned"); code != 0 {
		t.Fatalf("planned: %d %s %s", code, out, errOut)
	}
	if remoteHas(t, origin, "milestone/M01") {
		t.Error("milestone/M01 still on origin")
	}
}

func TestMilestonePlannedRerunAfterFailedDelete(t *testing.T) {
	dir, origin := branchRepo(t)
	rotaIn(t, dir, "milestone", "status", "M01", "--to", "active")
	flag := filepath.Join(origin, "failed-once")
	hook := "#!/bin/sh\nif [ ! -e " + flag + " ]; then touch " + flag + "; echo deletes closed >&2; exit 1; fi\n"
	os.WriteFile(filepath.Join(origin, "hooks", "pre-receive"), []byte(hook), 0o755)
	if code, _, _ := rotaIn(t, dir, "milestone", "status", "M01", "--to", "planned"); code == 0 {
		t.Fatal("planned succeeded despite a rejected delete")
	}
	if s := milestoneStatusOf(t, dir, "M01"); s != "active" {
		t.Fatalf("status %q after failed delete, want active", s)
	}
	if code, out, errOut := rotaIn(t, dir, "milestone", "status", "M01", "--to", "planned"); code != 0 {
		t.Fatalf("rerun: %d %s %s", code, out, errOut)
	}
	if remoteHas(t, origin, "milestone/M01") {
		t.Error("milestone/M01 still on origin after rerun")
	}
}

// git.remote=upstream with no origin: the branch is cut on, and shipped
// deletes it from, upstream (#4867).
func TestMilestoneBranchUsesConfiguredRemote(t *testing.T) {
	dir, origin := branchRepo(t)
	gittest.Run(t, dir, "remote", "rename", "origin", "upstream")
	rotaIn(t, dir, "config", "set", "git.remote", "upstream")
	if code, out, errOut := rotaIn(t, dir, "milestone", "status", "M01", "--to", "active"); code != 0 {
		t.Fatalf("activate: %d %s %s", code, out, errOut)
	}
	if !remoteHas(t, origin, "milestone/M01") {
		t.Fatal("milestone/M01 not on upstream")
	}
	if code, out, errOut := rotaIn(t, dir, "milestone", "status", "M01", "--to", "shipped", "--force"); code != 0 {
		t.Fatalf("ship: %d %s %s", code, out, errOut)
	}
	if remoteHas(t, origin, "milestone/M01") {
		t.Fatal("milestone/M01 still on upstream")
	}
}

// unmergedMilestone is an active M01 with nothing left to audit, whose branch
// holds one commit that origin's base lacks.
func unmergedMilestone(t *testing.T) (dir, origin string) {
	t.Helper()
	dir, origin = branchRepo(t)
	rotaIn(t, dir, "milestone", "put", "M01", "--body-file", bodyFile(t, "---\nid: M01\ntitle: First\n---\n\n## Acceptance\n\n- [x] AC-1: ready\n"))
	rotaIn(t, dir, "milestone", "status", "M01", "--to", "active")
	gittest.Run(t, dir, "commit", "-q", "--allow-empty", "-m", "milestone work")
	gittest.Run(t, dir, "push", "-q", "origin", "HEAD:refs/heads/milestone/M01")
	return dir, origin
}

// Issues close when their PR lands on the milestone branch, so a clean audit
// does not say that the base has the work.
func TestMilestoneShippedRefusesUnmergedBranch(t *testing.T) {
	dir, origin := unmergedMilestone(t)
	sha := strings.TrimSpace(gittest.Run(t, dir, "rev-parse", "--short", "HEAD"))
	code, _, errOut := rotaIn(t, dir, "milestone", "status", "M01", "--to", "shipped")
	if code != ExitRefused {
		t.Fatalf("ship with an unmerged branch: exit %d, want %d: %s", code, ExitRefused, errOut)
	}
	if s := milestoneStatusOf(t, dir, "M01"); s != "active" || !remoteHas(t, origin, "milestone/M01") {
		t.Errorf("refusal changed state: status %q", s)
	}
	for _, want := range []string{"1 commit(s)", sha + " milestone work", "/rota-release", "--force"} {
		if !strings.Contains(errOut, want) {
			t.Errorf("refusal lacks %q: %s", want, errOut)
		}
	}
	code, _, errOut = rotaIn(t, dir, "milestone", "status", "M01", "--to", "shipped", "--force")
	if code != 0 || remoteHas(t, origin, "milestone/M01") {
		t.Fatalf("forced ship: exit %d, branch on origin %v: %s", code, remoteHas(t, origin, "milestone/M01"), errOut)
	}
	if !strings.Contains(errOut, sha+" milestone work") {
		t.Errorf("forced ship does not name the dropped commit: %s", errOut)
	}
}

// The branch is usually merged on the forge, so the local origin/main is stale.
func TestMilestoneShippedSeesMergeOnTheForge(t *testing.T) {
	dir, origin := unmergedMilestone(t)
	gittest.Run(t, origin, "update-ref", "refs/heads/main", "refs/heads/milestone/M01")
	if code, _, errOut := rotaIn(t, dir, "milestone", "status", "M01", "--to", "shipped"); code != 0 {
		t.Fatalf("ship: exit %d: %s", code, errOut)
	}
	if remoteHas(t, origin, "milestone/M01") {
		t.Error("milestone/M01 still on origin")
	}
}

// Commit subjects are foreign text, and a milestone can hold hundreds.
func TestMilestoneUnmergedCommitsAreCappedAndSanitized(t *testing.T) {
	dir, _ := unmergedMilestone(t)
	for i := 2; i <= 11; i++ {
		gittest.Run(t, dir, "commit", "-q", "--allow-empty", "-m", fmt.Sprintf("work %d", i))
	}
	gittest.Run(t, dir, "commit", "-q", "--allow-empty", "-m", "\x1b[31mred\x1b[0m \u202etip")
	gittest.Run(t, dir, "push", "-q", "origin", "HEAD:refs/heads/milestone/M01")
	for _, args := range [][]string{nil, {"--force"}} {
		_, _, errOut := rotaIn(t, dir, append([]string{"milestone", "status", "M01", "--to", "shipped"}, args...)...)
		if strings.ContainsAny(errOut, "\x1b\u202e") || !strings.Contains(errOut, " red tip; ") {
			t.Errorf("%v: subject is not sanitized: %q", args, errOut)
		}
		// 12 commits, newest first: the tip and work 11 to 3 are shown.
		if !strings.Contains(errOut, "12 commit(s)") || !strings.Contains(errOut, " work 3; and 2 more") || strings.Contains(errOut, "milestone work") {
			t.Errorf("%v: want 10 commits and the count of the rest: %q", args, errOut)
		}
	}
}
