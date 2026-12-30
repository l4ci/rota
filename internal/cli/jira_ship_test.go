package cli

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/l4ci/rota/internal/connections"
	"github.com/l4ci/rota/internal/tracker"
	"github.com/l4ci/rota/internal/tracker/jiratest"
)

// jiraShipFx is a ship repo whose issues live in a fake Jira (PROJ-1, PROJ-2)
// and whose code lands on f, a github forge.
func jiraShipFx(t *testing.T, f *forge) (work string, deps *Deps, j tracker.IssueTracker) {
	t.Helper()
	shipDeterministic(t)
	cfg := `{"forge":{"provider":"github"},"issues":{"source":"jira","connection":"work","jira":{"project":"PROJ"}}}`
	work = shipFixture(t, cfg)
	deps = useForge(t, f)
	s := jiratest.New(t, jiratest.Options{})
	deps.TrackerOptions = append(deps.TrackerOptions, tracker.WithConnections(func(_ context.Context, name string) (connections.Connection, string, error) {
		return connections.Connection{Name: name, Kind: connections.KindJira, Site: s.URL, User: "me@example.com", Deployment: connections.DeploymentCloud}, "tok", nil
	}))
	j, err := tracker.NewJira(connections.Connection{Name: "work", Kind: connections.KindJira, Site: s.URL, User: "me@example.com", Deployment: connections.DeploymentCloud}, "tok", "PROJ", "")
	if err != nil {
		t.Fatal(err)
	}
	for _, title := range []string{"Widen", "Narrow"} {
		if _, err := j.Create(context.Background(), title, "body", nil, ""); err != nil {
			t.Fatal(err)
		}
	}
	return work, deps, j
}

// Jira closes by the key in the head branch or the PR title, so --items writes
// no numbered closing line and says when neither names a listed key (#4709).
func TestShipPRItemsOnAKeyBasedTracker(t *testing.T) {
	f := shipPRForge("https://github.com/fake/repo/pull/1")
	work, deps, _ := jiraShipFx(t, f)

	for _, tc := range []struct {
		name, branch, title, items string
		unlinked                   []string
	}{
		{"neither names it", "feat/plain", "T", "PROJ-1", []string{"PROJ-1"}},
		{"branch names it", "feat/PROJ-1-widen", "T", "PROJ-1", nil},
		{"title names one of two", "feat/two", "PROJ-2 narrow", "PROJ-1,PROJ-2", []string{"PROJ-1"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			shipBranchOf(t, work, tc.branch, [3]string{strings.ReplaceAll(tc.branch, "/", "-") + ".txt", "work", ""})
			before := len(f.calls)
			o := trRunWith(t, deps, work, "Summary line\n", "ship", "pr", tc.branch, "--title", tc.title, "--body-file", "-", "--items", tc.items)
			if o.code != 0 {
				t.Fatalf("%+v", o)
			}
			created := -1
			for i := before; i < len(f.calls); i++ {
				if strings.HasPrefix(f.calls[i], "gh pr create ") {
					created = i
				}
			}
			if created < 0 {
				t.Fatalf("no PR created: %v", f.calls[before:])
			}
			if f.stdins[created] != "Summary line" {
				t.Errorf("body %q, want it unchanged", f.stdins[created])
			}
			for _, key := range []string{"PROJ-1", "PROJ-2"} {
				warned := strings.Contains(o.stderr, "will not close "+key+":")
				want := strings.Contains(strings.Join(tc.unlinked, " "), key)
				if warned != want {
					t.Errorf("%s warned=%v want %v: %q", key, warned, want, o.stderr)
				}
				if cmd := "run `rota item complete " + key + " --commit <sha>` after the merge"; want && !strings.Contains(o.stderr, cmd) {
					t.Errorf("%s: the warning does not say %q: %q", key, cmd, o.stderr)
				}
			}
		})
	}
}

// jiraPRForge is a github forge with PR 1, which closes the forge's own issue
// 1 and names no Jira key, and PR 2, whose branch names PROJ-1.
func jiraPRForge() *forge {
	merged := false
	return &forge{answer: func(_ string, args []string) (string, string, int) {
		joined := strings.Join(args, " ")
		switch {
		case strings.HasPrefix(joined, "pr list"):
			return `[{"number":1,"title":"Other","body":"Closes #1","headRefName":"feat/other","baseRefName":"main","url":"https://github.com/fake/repo/pull/1","isCrossRepository":false},
				{"number":2,"title":"Widen","body":"b","headRefName":"rota/PROJ-1-widen","baseRefName":"main","url":"https://github.com/fake/repo/pull/2","isCrossRepository":false}]`, "", 0
		case strings.HasPrefix(joined, "pr merge"):
			merged = true
		case strings.HasPrefix(joined, "pr view") && merged:
			return `{"headRefName":"rota/PROJ-1-widen","headRefOid":"feedface","baseRefName":"main","state":"MERGED","mergeCommit":{"oid":"0123456789abcdef"}}`, "", 0
		case strings.HasPrefix(joined, "pr view"):
			return `{"headRefName":"rota/PROJ-1-widen","headRefOid":"feedface","baseRefName":"main","state":"OPEN"}`, "", 0
		case strings.HasPrefix(joined, "api"):
			return "[]", "", 0
		}
		return "", "", 0
	}}
}

func mergeCalls(f *forge) (out []string) {
	for _, c := range f.calls {
		if strings.HasPrefix(c, "gh pr merge") {
			out = append(out, c)
		}
	}
	return out
}

// Without a usable forge both verbs name the forge problem, not a rota bug.
func TestKeyBasedTrackerPRVerbsNeedAForge(t *testing.T) {
	for _, tc := range []struct {
		name, origin, want string
		merge, queue       int
	}{
		{"no forge host", "https://code.example/o/r.git", `"blockedBy": "forge"`, 4, 1},
		{"local forge", "", "the forge is local", 5, 5},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := &forge{answer: func(name string, _ []string) (string, string, int) {
				if name == "git" && tc.origin != "" {
					return tc.origin + "\n", "", 0
				}
				return "", "", 1
			}}
			work, deps, _ := jiraShipFx(t, f)
			write(t, filepath.Join(work, ".rota", "config.json"), `{"issues":{"source":"jira","connection":"work","jira":{"project":"PROJ"}}}`)
			for _, run := range []struct {
				exit int
				args []string
			}{{tc.merge, []string{"--json", "ship", "pr-merge", "2"}}, {tc.queue, []string{"--json", "review", "queue"}}} {
				if o := trRunWith(t, deps, work, "", run.args...); o.code != run.exit || !strings.Contains(o.stdout, tc.want) {
					t.Errorf("%v: want exit %d and %q, got %+v", run.args, run.exit, tc.want, o)
				}
			}
		})
	}
}

// The queue reads issues from Jira and PRs from the forge, and links them by
// Jira's rule: the forge's "Closes #1" names nothing there.
func TestReviewQueueOnAKeyBasedTracker(t *testing.T) {
	work, deps, j := jiraShipFx(t, jiraPRForge())
	if err := j.AddLabels(context.Background(), "PROJ-1", []string{"needs-review"}, true); err != nil {
		t.Fatal(err)
	}
	o := trRunWith(t, deps, work, "", "--json", "review", "queue")
	if o.code != 0 {
		t.Fatalf("%+v", o)
	}
	items := data(t, o.stdout)["items"].([]any)
	if len(items) != 1 {
		t.Fatalf("items %v", items)
	}
	row := items[0].(map[string]any)
	prs := row["prs"].([]any)
	if row["id"] != "PROJ-1" || len(prs) != 1 || prs[0].(map[string]any)["number"] != float64(2) {
		t.Errorf("row %v", row)
	}
}

// A PR that names a Jira key goes through that issue's proof gate, merges on
// the forge at the judged head, and leaves the issue open.
func TestShipPRMergeOnAKeyBasedTracker(t *testing.T) {
	for _, items := range [][]string{nil, {"--items", "PROJ-1"}} {
		t.Run(strings.Join(items, " "), func(t *testing.T) {
			f := jiraPRForge()
			work, deps, j := jiraShipFx(t, f)
			args := append([]string{"--json", "ship", "pr-merge", "2"}, items...)

			o := trRunWith(t, deps, work, "", args...)
			if o.code != 4 || !strings.Contains(o.stdout, `"unproven": ["PROJ-1"]`) {
				t.Fatalf("without proof: %+v", o)
			}
			if got := mergeCalls(f); len(got) != 0 {
				t.Fatalf("merged an unproven PR: %v", got)
			}
			if o := trRunWith(t, deps, work, "", "proof", "add", "PROJ-1", "--check", "unit", "--result", "PASS", "--evidence", "ok", "--sha", "abc"); o.code != 0 {
				t.Fatalf("proof add: %+v", o)
			}

			o = trRunWith(t, deps, work, "", args...)
			d := data(t, o.stdout)
			if o.code != 0 || d["sha"] != "0123456" || len(d["closed"].([]any)) != 0 {
				t.Fatalf("with proof: %+v", o)
			}
			if got := mergeCalls(f); len(got) != 1 || !strings.Contains(got[0], "pr merge 2 ") || !strings.Contains(got[0], "--match-head-commit feedface") {
				t.Errorf("merge calls %v", got)
			}
			if is, err := j.Get(context.Background(), "PROJ-1", false); err != nil || is.State != "open" {
				t.Errorf("PROJ-1 %+v, %v; want it open", is, err)
			}

			// The printed command closes the issue as it stands, although the
			// merge commit is not in this clone, and clears the state label.
			_, cmd, _ := strings.Cut(o.stdout, "run `rota ")
			cmd, _, _ = strings.Cut(cmd, "`")
			if cmd != "item complete PROJ-1 --commit 0123456" {
				t.Fatalf("printed command %q in %s", cmd, o.stdout)
			}
			if o := trRunWith(t, deps, work, "", strings.Fields(cmd)...); o.code != 0 {
				t.Fatalf("%s: %+v", cmd, o)
			}
			if is, err := j.Get(context.Background(), "PROJ-1", false); err != nil || is.State != "closed" || len(is.Labels) != 0 {
				t.Errorf("PROJ-1 %+v, %v; want it closed without labels", is, err)
			}
		})
	}
}
