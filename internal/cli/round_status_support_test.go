package cli

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/l4ci/rota/internal/backlog"
	"github.com/l4ci/rota/internal/backlog/trackertest"
	"github.com/l4ci/rota/internal/git"
	"github.com/l4ci/rota/internal/round"
	"github.com/l4ci/rota/internal/roundcfg"
	"github.com/l4ci/rota/internal/tracker"
	"github.com/l4ci/rota/internal/worker"
)

func supportStatusDeps(t *testing.T) (string, *Deps, *trackertest.Fake) {
	t.Helper()
	root := trackerProject(t, `{"issues":{"source":"github"},"round":{"support":"mac"}}`)
	fake := &trackertest.Fake{Issues: []tracker.Issue{
		{Key: tracker.NumKey(1), Title: "Waiting work", State: "open", Labels: []string{"machine:mac"}},
		{Key: tracker.NumKey(2), Title: "Active work", State: "open", Labels: []string{"machine:mac"}, Comments: []tracker.Comment{{Body: "<!-- rota:claim mac-ben@81 -->"}}},
		{Key: tracker.NumKey(3), Title: "Main work", State: "open"},
		{Key: tracker.NumKey(4), Title: "Closed work", State: "closed", Labels: []string{"machine:mac"}},
	}}
	d := testDeps()
	d.NewTracker = func(context.Context, string, any) (backlog.Tracker, error) { return fake, nil }
	d.RoundEnv = func(context.Context, string, RoundOpts) round.Env {
		return round.Env{Forge: returnForge{fake}, SupportLabel: "machine:mac", Worker: round.FromWorkerEnv(worker.Env{Config: worker.NoConfig}), Round: roundcfg.Settings{Support: "mac"}, Git: func(context.Context, string, ...string) (git.Result, error) { return git.Result{}, nil }}
	}
	return root, d, fake
}

func TestRoundStatusSupportQueue(t *testing.T) {
	root, d, _ := supportStatusDeps(t)
	code, out, errOut := rotaInWith(t, d, root, "--json", "round", "status")
	if code != 0 {
		t.Fatalf("status exit %d: %s %s", code, out, errOut)
	}
	rows, ok := data(t, out)["support"].([]any)
	if !ok || len(rows) != 2 {
		t.Fatalf("support = %v, want only two open support issues: %s", rows, out)
	}
	byID := map[string]map[string]any{}
	for _, row := range rows {
		r := row.(map[string]any)
		byID[r["issue"].(string)] = r
	}
	if r := byID["1"]; r["title"] != "Waiting work" || r["state"] != "waiting" || r["claim"] != nil {
		t.Errorf("waiting: %v", r)
	}
	if r := byID["2"]; r["title"] != "Active work" || r["state"] != "active" || r["claim"] != "mac-ben@81" {
		t.Errorf("active: %v", r)
	}
	code, out, errOut = rotaInWith(t, d, root, "round", "status")
	if code != 0 {
		t.Fatalf("status text exit %d: %s %s", code, out, errOut)
	}
	for _, want := range []string{"support\t#1\twaiting\tWaiting work", "support\t#2\tactive\tActive work\tmac-ben@81"} {
		if !strings.Contains(out, want) {
			t.Errorf("text missing %q: %s", want, out)
		}
	}
}

func TestRoundStatusSupportQueueReadFailures(t *testing.T) {
	for _, tc := range []struct{ method, want string }{
		{"comments", "unknown"},
		{"list", "unavailable"},
	} {
		t.Run(tc.method, func(t *testing.T) {
			root, d, fake := supportStatusDeps(t)
			fake.Fail = map[string]error{tc.method: errors.New("tracker offline")}
			code, out, errOut := rotaInWith(t, d, root, "--json", "round", "status")
			if code != 0 {
				t.Fatalf("status exit %d: %s %s", code, out, errOut)
			}
			got := data(t, out)
			if tc.method == "comments" {
				rows, ok := got["support"].([]any)
				if !ok || len(rows) != 2 {
					t.Fatalf("unknown claims lost queue: %s", out)
				}
				for _, row := range rows {
					r := row.(map[string]any)
					if r["state"] != "unknown" || r["claim"] != nil {
						t.Errorf("unreadable claim: %v", r)
					}
				}
			} else if got["supportError"] == nil || got["support"] != nil || !strings.Contains(out, "support queue unavailable") {
				t.Fatalf("failed queue presented as empty or lost warning: %s %s", out, errOut)
			}
			code, out, errOut = rotaInWith(t, d, root, "round", "status")
			if code != 0 || !strings.Contains(out, "\t"+tc.want+"\t") || strings.Contains(out, "\twaiting\t") {
				t.Fatalf("failure text exit %d: %s %s", code, out, errOut)
			}
		})
	}
}

func TestRoundStatusSupportQueueEmptyAndDisabled(t *testing.T) {
	root, d, fake := supportStatusDeps(t)
	fake.Issues = nil
	code, out, _ := rotaInWith(t, d, root, "--json", "round", "status")
	if rows, ok := data(t, out)["support"].([]any); code != 0 || !ok || len(rows) != 0 {
		t.Fatalf("empty configured queue must be []: exit %d: %s", code, out)
	}
	for _, args := range [][]string{{"--json", "round", "status", "--needs-you"}, {"--json", "round", "status"}} {
		if len(args) == 3 {
			if err := os.WriteFile(filepath.Join(root, ".rota", "config.json"), []byte(`{"issues":{"source":"github"}}`), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		code, out, _ := rotaInWith(t, d, root, args...)
		got := data(t, out)
		if code != 0 || got["support"] != nil || got["supportError"] != nil {
			t.Fatalf("queue added to %v: exit %d: %s", args, code, out)
		}
	}
}

func TestRoundStatusUIRefused(t *testing.T) {
	root, d, _ := supportStatusDeps(t)
	d.IsTerminal = func(any) bool { return true }
	t.Setenv("TERM", "xterm")
	code, out, errOut := rotaInWith(t, d, root, "round", "status", "--ui")
	if code != 2 || !strings.Contains(errOut, "rota round status") {
		t.Fatalf("removed view must give plain-command hint: exit %d: %s %s", code, out, errOut)
	}
}
