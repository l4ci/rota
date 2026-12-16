package cli

import (
	"bytes"
	"strings"
	"testing"

	"github.com/l4ci/rota/internal/worker"
)

// tickLeavesTwoUnassigned runs the autopilot tick with #2 changed by mutate
// and fails when dana, the idle slot, ends up holding anything.
func tickLeavesTwoUnassigned(t *testing.T, mutate func(string) string) {
	t.Helper()
	f := newScopeFx(t, "warn", "")
	autopilotOn(t, f.root)
	f.deps.Getwd = func() (string, error) { return f.root, nil }
	f.issues["2"] = mutate(f.issues["2"])
	set, err := f.deps.roundSettings(f.root, roundConfigRequired)
	if err != nil {
		t.Fatal(err)
	}
	var stderr bytes.Buffer
	c := &Ctx{Path: "rota round tick", Deps: f.deps, Stderr: &stderr}
	if _, err := runAutopilotTick(c, f.root, set, "", scopePID, false); err != nil {
		t.Fatal(err)
	}
	if s := worker.LoadRegistryTolerant(f.root).Slot("dana"); s == nil || s.HeldID() != "" {
		t.Fatalf("the tick assigned #2 to dana: %+v", s)
	}
}

func TestTickNeverAssignsClosedIssue(t *testing.T) {
	tickLeavesTwoUnassigned(t, func(s string) string { return strings.Replace(s, `"state":"OPEN"`, `"state":"CLOSED"`, 1) })
}

func TestTickNeverAssignsNeedsHumanIssue(t *testing.T) {
	tickLeavesTwoUnassigned(t, func(s string) string {
		return strings.Replace(s, `"labels":[]`, `"labels":[{"name":"needs-human"}]`, 1)
	})
}

// The tick holds one read cache for its whole run, and a gate or a review in
// it can take minutes. A worker that closes or hands off an issue meanwhile
// (another process) must not leave the assign step working from the old read.
func TestTickAssignSeesIssueChangedAfterItsCandidateRead(t *testing.T) {
	for name, mutate := range map[string]func(string) string{
		"closed": func(s string) string { return strings.Replace(s, `"state":"OPEN"`, `"state":"CLOSED"`, 1) },
		"needs-human": func(s string) string {
			return strings.Replace(s, `"labels":[]`, `"labels":[{"name":"needs-human"}]`, 1)
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newScopeFx(t, "warn", "")
			autopilotOn(t, f.root)
			f.deps.Getwd = func() (string, error) { return f.root, nil }
			set, err := f.deps.roundSettings(f.root, roundConfigRequired)
			if err != nil {
				t.Fatal(err)
			}
			var stderr bytes.Buffer
			c := &Ctx{Path: "rota round tick", Deps: f.deps, Stderr: &stderr, holderPID: scopePID}
			ctx := c.Context()
			renv := withBoard(c, f.root, accountedRoundEnv(c, ctx, f.root))
			board, err := openBacklog(c, f.root, false, "")
			if err != nil {
				t.Fatal(err)
			}
			w := &tickWorld{c: c, root: f.root, set: set, renv: renv, board: board}
			if _, err := w.Candidates(ctx); err != nil {
				t.Fatal(err)
			}
			f.issues["2"] = mutate(f.issues["2"])
			if res, err := w.Assign(ctx, "2"); err == nil {
				t.Fatalf("assigned #2 from a stale read: %+v", res)
			}
			if s := worker.LoadRegistryTolerant(f.root).Slot("dana"); s == nil || s.HeldID() != "" {
				t.Fatalf("dana holds #2: %+v", s)
			}
		})
	}
}
