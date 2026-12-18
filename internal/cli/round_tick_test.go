package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/l4ci/rota/internal/host"
	"github.com/l4ci/rota/internal/proc"
	"github.com/l4ci/rota/internal/round"
	"github.com/l4ci/rota/internal/tracker"
	"github.com/l4ci/rota/internal/worker"
)

func TestAutopilotTickDeduplicatesMigrationWarnings(t *testing.T) {
	f := newScopeFx(t, "warn", `,"support":"mac"`)
	autopilotOn(t, f.root)
	f.deps.Getwd = func() (string, error) { return f.root, nil }
	f.issues["2"] = strings.Replace(f.issues["2"], `"labels":[]`, `"labels":[{"name":"site:support"}]`, 1)
	set, err := f.deps.roundSettings(f.root, roundConfigRequired)
	if err != nil {
		t.Fatal(err)
	}
	var stderr bytes.Buffer
	c := &Ctx{Path: "rota round watch", Deps: f.deps, Stderr: &stderr}
	const first = "2 still carries retired label site:support: run rota migrate labels --apply before assigning it"
	const second = "3 still carries retired label site:support: run rota migrate labels --apply before assigning it"
	tick := func(want []string) {
		t.Helper()
		if _, err := runAutopilotTick(c, f.root, set, "", scopePID, false); err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(c.warnings, want) {
			t.Errorf("warnings = %q, want %q", c.warnings, want)
		}
		var lines []string
		for _, warning := range want {
			lines = append(lines, "rota round watch: warning: "+warning+"\n")
		}
		if got := stderr.String(); got != strings.Join(lines, "") {
			t.Errorf("stderr = %q, want %q", got, strings.Join(lines, ""))
		}
	}
	tick([]string{first})
	tick([]string{first})
	// A newly arriving legacy issue still gets its own warning on the next wake.
	f.issues["3"] = strings.Replace(f.issues["2"], `"number":2`, `"number":3`, 1)
	f.issues["2"] = f.issues["3"]
	tick([]string{first, second})
	tick([]string{first, second})
	// A separate invocation reports the warning again.
	stderr.Reset()
	c = &Ctx{Path: "rota round watch", Deps: f.deps, Stderr: &stderr}
	tick([]string{second})
}

// A late tracker failure must keep the work and attention already collected,
// including through the dispatcher's failure envelope and text output.
func TestRoundTickFailureKeepsPartialReport(t *testing.T) {
	for _, jsonMode := range []bool{false, true} {
		t.Run(map[bool]string{false: "text", true: "json"}[jsonMode], func(t *testing.T) {
			f := newScopeFx(t, "warn", "")
			autopilotOn(t, f.root)
			if err := worker.Update(f.root, func(d *worker.Doc) {
				s := d.Slot("ben")
				s.SetHandle("w1:t1")
				if err := s.MarkState("blocked", ""); err != nil {
					t.Fatal(err)
				}
			}); err != nil {
				t.Fatal(err)
			}
			repaired := false
			build := f.deps.RoundEnv
			f.deps.RoundEnv = func(ctx context.Context, root string, opts RoundOpts) round.Env {
				e := build(ctx, root, opts)
				e.HostName = host.Herdr
				e.Snapshot = func(context.Context) ([]host.Agent, error) {
					return []host.Agent{{Name: host.AgentName("ben", "w1:t1"), Tab: "w2:t2", Status: host.AgentStatus{State: "blocked"}}}, nil
				}
				e.FollowTab = func(context.Context, string, string, string) error { repaired = true; return nil }
				return e
			}
			previous := trackerExec(f.deps)
			f.deps.TrackerOptions = append(f.deps.TrackerOptions, tracker.WithExec(func(ctx context.Context, cmd proc.Cmd) (proc.Result, error) {
				if repaired && len(cmd.Args) >= 2 && cmd.Args[0] == "issue" && cmd.Args[1] == "list" {
					return proc.Result{ExitCode: 1, Stderr: "tracker down"}, nil
				}
				return previous(ctx, cmd)
			}, func(name string) (string, error) { return "/fake/" + name, nil }))
			args := []string{"round", "tick", "--holder-pid", "4242"}
			if jsonMode {
				args = append([]string{"--json"}, args...)
			}
			code, out, stderr := rotaInWith(t, f.deps, f.root, args...)
			if code == 0 || !repaired || !strings.Contains(stderr, "tracker down") {
				t.Fatalf("late failure not reached: exit %d, repaired %v, out %s, stderr %s", code, repaired, out, stderr)
			}
			if jsonMode {
				d := data(t, out)
				did, _ := json.Marshal(d["did"])
				news, _ := json.Marshal(d["new"])
				if d["changed"] != true || !strings.Contains(string(did), `"action":"reconcile"`) || !strings.Contains(string(news), `"kind":"blocked"`) {
					t.Fatalf("partial report missing from failure envelope: %s", out)
				}
			} else if !strings.Contains(out, "did\treconcile\ttab-moved ben") || !strings.Contains(out, "needs-you\tblocked\tben") {
				t.Fatalf("partial report missing from failure text: %s", out)
			}
		})
	}
}
