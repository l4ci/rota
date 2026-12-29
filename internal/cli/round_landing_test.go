package cli

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/l4ci/rota/internal/fsio"
	"github.com/l4ci/rota/internal/jsonx"
	"github.com/l4ci/rota/internal/rotastate"
	"github.com/l4ci/rota/internal/roundtick"
)

// A watch that exits while its landing runs must not advise landing the same
// PRs by hand (#5946); once the owner is gone the advice is due again.
func TestTrainNudgeSkipsPRsOfARunningLanding(t *testing.T) {
	dir := nudgeProject(t, []string{"a/1-x", "b/2-y"}, []string{"a/1-x", "b/2-y"})
	addRegistryRows(t, dir, map[string][]map[string]any{"slots": {
		{"name": "a", "state": "done", "branch": "a/1-x", "pr": "#11"},
		{"name": "b", "state": "done", "branch": "b/2-y", "pr": "#12"},
	}})
	d := testDeps()
	c := &Ctx{Deps: d, ctx: context.Background()}
	if got := readyTrainNudges(c, dir, ""); len(got) != 1 {
		t.Fatalf("nudges = %+v, want one for the two waiting PRs", got)
	}
	cd, err := c.CommonDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	host, start := d.LeaseEnv().Identity(os.Getpid())
	rec := roundtick.Landing{ID: "1", PID: os.Getpid(), Host: host, Start: start, Groups: []roundtick.LandingGroup{
		{Base: "main", Targets: []roundtick.LandingTarget{{Target: "a", PR: "#11"}, {Target: "b", PR: "#12"}}}}}
	write := func() {
		t.Helper()
		if err := fsio.WriteJSONAtomic(rotastate.File(cd, roundtick.LandingFile), rec); err != nil {
			t.Fatal(err)
		}
	}
	write()
	if got := readyTrainNudges(c, dir, ""); len(got) != 0 {
		t.Fatalf("nudges = %+v, want none while the landing holds both PRs", got)
	}
	rec.Done = true
	write()
	if got := readyTrainNudges(c, dir, ""); len(got) != 1 {
		t.Fatalf("nudges = %+v, want the advice back after the landing", got)
	}
}

// `round status` and wind-down name a landing that ended before a tick could
// report it, with what became of each PR.
func TestUnreportedLandingIsNamed(t *testing.T) {
	dir := nudgeProject(t, []string{"a/1-x"}, nil)
	c := &Ctx{Deps: testDeps(), ctx: context.Background()}
	cd, err := c.CommonDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if note, err := awaitLanding(c.ctx, c, dir, cd); err != nil || note != "" {
		t.Fatalf("note %q, %v, want none without a landing", note, err)
	}
	if err := os.MkdirAll(filepath.Dir(rotastate.File(cd, roundtick.LandingFile)), 0o755); err != nil {
		t.Fatal(err)
	}
	rec := roundtick.Landing{ID: "1", Done: true, Groups: []roundtick.LandingGroup{{Base: "main", Targets: []roundtick.LandingTarget{
		{Target: "a"}, {Target: "b"}, {Target: "d"}}}},
		Results: []roundtick.Merged{{Target: "a", Landed: true}, {Target: "b", Verdict: "verify-failed"}}}
	if err := fsio.WriteJSONAtomic(rotastate.File(cd, roundtick.LandingFile), rec); err != nil {
		t.Fatal(err)
	}
	want := "a: merged; b: verify-failed; d: " + roundtick.LostWhy
	if note, err := awaitLanding(c.ctx, c, dir, cd); err != nil || !strings.Contains(note, want) {
		t.Fatalf("note %q, %v, want %q", note, err, want)
	}
	d := jsonx.NewObject()
	if lines := landingStatus(c, dir, d); len(lines) != 1 || !strings.HasPrefix(lines[0], "landing\tunreported\ta b d\t") || !strings.Contains(lines[0], want) {
		t.Fatalf("status lines %q", lines)
	}
}
