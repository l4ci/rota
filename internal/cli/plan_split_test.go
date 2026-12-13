package cli

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/l4ci/rota/internal/backlog/trackertest"
	"github.com/l4ci/rota/internal/marker"
	"github.com/l4ci/rota/internal/tracker"
)

const splitPlan = "## Tasks\n\n- **T1** — Parse export records\n  - Serves: AC-1\n  - Files: internal/export/parse.go\n  - Verify: go test ./internal/export\n\n- **T2** — Print export records\n  - Serves: AC-2\n  - Verify: go test ./internal/print\n"

func splitFixture(t *testing.T) (string, *Deps, *trackertest.Fake) {
	t.Helper()
	root := trackerProject(t, issuesConfig)
	fake := flowFixture()
	fake.Issues[0].Labels = append(fake.Issues[0].Labels, "partial-slice")
	fake.Issues[0].Body = "## Acceptance\n\n- [ ] AC-1: export records parse\n- [ ] AC-2: export records print\n"
	deps := withTracker(t, fake)
	runOKWith(t, deps, root, 0, "plan", "add", "7", "--title", "Export plan")
	runOKWith(t, deps, root, 0, "plan", "put", "7", "--body-file", bodyFile(t, splitPlan))
	return root, deps, fake
}

func TestPlanSplitCreatesChildAndDelegatesTask(t *testing.T) {
	root, deps, fake := splitFixture(t)
	runOKWith(t, deps, root, 0, "item", "claim", "7", "--as", "alice@87")
	d := runOKWith(t, deps, root, 0, "plan", "split", "#7", "--task", "T1")
	child, _ := get(d, "id").(string)
	if child == "" || child == "7" || get(d, "type") != "F" || get(d, "parent") != "7" || get(d, "changed") != true {
		t.Fatalf("split answer: %v", d)
	}
	shown := runOKWith(t, deps, root, 0, "item", "show", child)
	childIssue, err := fake.Get(context.Background(), tracker.IssueKey(child), false)
	if err != nil {
		t.Fatal(err)
	}
	body := childIssue.Body
	for _, want := range []string{"export records parse", "https://example.test/issues/7", "internal/export/parse.go", "go test ./internal/export"} {
		if !strings.Contains(body, want) {
			t.Errorf("child lacks %q: %s", want, body)
		}
	}
	if strings.Contains(body, "export records print") || get(shown, "claimedBy") != nil {
		t.Fatalf("child inherited other task or claim: %v", shown)
	}
	plan := runOKWith(t, deps, root, 0, "plan", "show", "7")
	text, _ := get(plan, "body").(string)
	if !strings.Contains(text, "Delegated") || !strings.Contains(text, "do not build") || !strings.Contains(text, "Print export records") || strings.Contains(text, "internal/export/parse.go") {
		t.Fatalf("parent task not delegated: %s", text)
	}
	parent := runOKWith(t, deps, root, 0, "item", "show", "7")
	parentIssue, err := fake.Get(context.Background(), tracker.NumKey(7), false)
	if err != nil {
		t.Fatal(err)
	}
	parentBody := parentIssue.Body
	if !strings.Contains(parentBody, "T1") || !strings.Contains(parentBody, "Split tasks") || get(parent, "claimedBy") != "alice@87" {
		t.Fatalf("parent split or claim lost: %v", parent)
	}
	runOKWith(t, deps, root, 0, "item", "claim", child, "--as", "bob@87")
	runOKWith(t, deps, root, ExitRefused, "item", "claim", child, "--as", "charlie@87")
	// Retrying uses the existing delegation instead of creating another child.
	again := runOKWith(t, deps, root, 0, "plan", "split", "F7", "--task", "T1")
	if get(again, "id") != child || get(again, "changed") != false {
		t.Fatalf("retry: %v", again)
	}
}

// TestPlanSplitMeasurements can also run on the base checkout with this test
// file copied in: an absent split verb measures zero created/assignable children.
func TestPlanSplitMeasurements(t *testing.T) {
	root, deps, fake := splitFixture(t)
	runOKWith(t, deps, root, 0, "item", "claim", "7", "--as", "alice@87")
	runOKWith(t, deps, root, ExitRefused, "item", "claim", "7", "--as", "bob@87")
	before := len(fake.Issues)
	code, env, stderr := issueRunWith(t, deps, root, "plan", "split", "7", "--task", "T1")
	assignable := 0
	if code == 0 {
		child := get(issueData(t, env), "id").(string)
		runOKWith(t, deps, root, 0, "item", "claim", child, "--as", "bob@87")
		runOKWith(t, deps, root, ExitRefused, "item", "claim", child, "--as", "charlie@87")
		assignable++
	} else if code != ExitUsage || !strings.Contains(stderr, "unknown command") {
		t.Fatalf("unexpected split failure: %d %v %s", code, env, stderr)
	}
	parent := runOKWith(t, deps, root, 0, "item", "show", "7")
	if get(parent, "claimedBy") != "alice@87" {
		t.Fatalf("parent holder changed: %v", parent)
	}
	t.Logf("measurement: children created for one task=%d; independently claimable children=%d; maximum holders per issue=1", len(fake.Issues)-before, assignable)
}

func TestPlanSplitPreconditions(t *testing.T) {
	for _, tc := range []struct {
		name, plan, task, child string
		code                    int
		prepare                 func(*trackertest.Fake)
	}{
		{name: "missing partial-slice", code: ExitRefused, prepare: func(f *trackertest.Fake) { f.Issues[0].Labels = []string{"type:feature"} }},
		{name: "closed parent", code: ExitRefused, prepare: func(f *trackertest.Fake) { f.Issues[0].State = "closed" }},
		{name: "unknown task", task: "T99", code: ExitResolution},
		{name: "unknown criterion", plan: strings.Replace(splitPlan, "AC-1", "AC-99", 1), code: ExitRefused},
		{name: "no serves", plan: strings.Replace(splitPlan, "  - Serves: AC-1\n", "", 1), code: ExitRefused},
		{name: "no verify", plan: strings.Replace(splitPlan, "  - Verify: go test ./internal/export\n", "", 1), code: ExitRefused},
		{name: "duplicate task", plan: strings.Replace(splitPlan, "T2", "T1", 1), code: ExitRefused},
		{name: "unrelated child", child: "9", code: ExitRefused},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root, deps, fake := splitFixture(t)
			if tc.plan != "" {
				runOKWith(t, deps, root, 0, "plan", "put", "7", "--body-file", bodyFile(t, tc.plan))
			}
			if tc.prepare != nil {
				tc.prepare(fake)
			}
			task := tc.task
			if task == "" {
				task = "T1"
			}
			args := []string{"plan", "split", "7", "--task", task}
			if tc.child != "" {
				args = append(args, "--child", tc.child)
			}
			d := runOKWith(t, deps, root, tc.code, args...)
			if d == nil || get(d, "changed") != false || len(fake.Issues) != 3 {
				t.Fatalf("refusal must report no writes and create no child: data=%v issues=%d", d, len(fake.Issues))
			}
		})
	}
	root := gitRepo(t)
	runOK(t, root, ExitRefused, "plan", "split", "7", "--task", "T1")
}

func TestPlanSplitRecoversTrackerWrites(t *testing.T) {
	for _, failed := range []string{"edit_comment", "edit"} {
		t.Run(failed, func(t *testing.T) {
			root, deps, fake := splitFixture(t)
			fake.Fail = map[string]error{failed: &tracker.Error{Kind: tracker.KindUnavailable, Message: "tracker write unavailable"}}
			code, env, stderr := issueRunWith(t, deps, root, "plan", "split", "7", "--task", "T1")
			if code != ExitUnavailable {
				t.Fatalf("partial write: exit %d: %v %s", code, env, stderr)
			}
			d := issueData(t, env)
			child, _ := get(d, "id").(string)
			if child == "" || get(d, "changed") != true || len(fake.Issues) != 4 || !strings.Contains(stderr, "--child "+child) {
				t.Fatalf("child recovery data lost: %v %s", d, stderr)
			}
			delete(fake.Fail, failed)
			args := []string{"plan", "split", "7", "--task", "T1"}
			repaired := runOKWith(t, deps, root, 0, args...)
			if get(repaired, "id") != child || len(fake.Issues) != 4 {
				t.Fatalf("repair duplicated child: %v issues=%d", repaired, len(fake.Issues))
			}
			parent, _ := fake.Get(context.Background(), tracker.NumKey(7), true)
			if !strings.Contains(parent.Body, "Split tasks") {
				t.Fatalf("repair did not save parent body: %s", parent.Body)
			}
			runOKWith(t, deps, root, 0, "plan", "check", "7")
		})
	}
}

func TestPlanSplitKeyTracker(t *testing.T) {
	root, deps, fake := splitFixture(t)
	fake.KeyPrefix = "ENG"
	fake.Issues[0].Key = "ENG-7"
	// The plan note follows its issue, rather than a numeric lookup.
	d := runOKWith(t, deps, root, 0, "plan", "split", "ENG-7", "--task", "T1")
	if get(d, "parent") != "ENG-7" || get(d, "id") != "ENG-4" {
		t.Fatalf("key tracker split: %v", d)
	}
	child, _ := fake.Get(context.Background(), "ENG-4", false)
	if !strings.Contains(child.Body, "Parent: ENG-7") || strings.Contains(child.Body, "#0") {
		t.Fatalf("key tracker source: %s", child.Body)
	}
	runOKWith(t, deps, root, 0, "plan", "split", "ENG-7", "--task", "T1")
}

func TestPlanSplitUmbrella(t *testing.T) {
	root, deps, fakes, _ := umbrellaProject(t)
	fake := fakes["api"]
	fake.Issues[0].Labels = append(fake.Issues[0].Labels, "partial-slice")
	fake.Issues[0].Body = "## Acceptance\n\n- [ ] AC-1: export records parse\n- [ ] AC-2: export records print\n"
	fake.Issues[0].Comments = append(fake.Issues[0].Comments, tracker.Comment{ID: "201", Author: "fake-user", Body: marker.NoteHeader("plan", 1, 1) + splitPlan})
	args := []string{"--repo", "api", "plan", "split", "1", "--task", "T1"}
	d := runOKWith(t, deps, root, 0, args...)
	child := fmt.Sprint(get(d, "id"))
	if !strings.HasPrefix(child, "api:") || get(d, "parent") != "api:1" {
		t.Fatalf("umbrella split identities: %v", d)
	}
	again := runOKWith(t, deps, root, 0, "plan", "split", "api:1", "--task", "T1", "--child", child)
	if get(again, "id") != child || get(again, "changed") != false {
		t.Fatalf("umbrella retry: %v", again)
	}
}

func TestPlanSplitRejectsForeignChild(t *testing.T) {
	root, deps, fakes, _ := umbrellaProject(t)
	for _, repo := range []string{"web", "api"} {
		parent := &fakes[repo].Issues[0]
		parent.Labels = append(parent.Labels, "partial-slice")
		parent.Body = "## Acceptance\n\n- [ ] AC-1: export records parse\n- [ ] AC-2: export records print\n"
		parent.Comments = append(parent.Comments, tracker.Comment{ID: "201", Author: "fake-user", Body: marker.NoteHeader("plan", 1, 1) + splitPlan})
	}
	web := runOKWith(t, deps, root, 0, "--repo", "web", "plan", "split", "1", "--task", "T1")
	child := fmt.Sprint(get(web, "id"))
	// Both parents are issue 1, and both plans have T1. Their children still
	// belong to different parents: a qualified child cannot cross repositories.
	runOKWith(t, deps, root, ExitRefused, "--repo", "api", "plan", "split", "1", "--task", "T1", "--child", child)
	parent, _ := fakes["api"].Get(context.Background(), tracker.NumKey(1), true)
	if strings.Contains(parent.Body, "Split tasks") || len(fakes["api"].Issues) != 1 {
		t.Fatalf("foreign-child refusal wrote the parent or created a child: %+v", parent)
	}
}

type splitChildReadFailure struct {
	*trackertest.Fake
	key   tracker.IssueKey
	allow int
}

func (f *splitChildReadFailure) Get(ctx context.Context, key tracker.IssueKey, comments bool) (tracker.Issue, error) {
	if key == f.key {
		if f.allow == 0 {
			return tracker.Issue{}, &tracker.Error{Kind: tracker.KindUnavailable, Message: "child read unavailable"}
		}
		f.allow--
	}
	return f.Fake.Get(ctx, key, comments)
}

func TestPlanSplitUnreadChildDoesNotClaimExistence(t *testing.T) {
	for _, kind := range []string{"missing", "get", "detail"} {
		t.Run(kind, func(t *testing.T) {
			root, deps, fake := splitFixture(t)
			child := "999"
			want := ExitResolution
			if kind != "missing" {
				d := runOKWith(t, deps, root, 0, "plan", "split", "7", "--task", "T1")
				child = fmt.Sprint(get(d, "id"))
				reader := &splitChildReadFailure{Fake: fake, key: tracker.IssueKey(child)}
				if kind == "detail" {
					reader.allow = 1
				}
				deps = withTracker(t, reader)
				want = ExitUnavailable
			}
			code, env, stderr := issueRunWith(t, deps, root, "plan", "split", "7", "--task", "T1", "--child", child)
			if code != want || strings.Contains(stderr, " exists") || strings.Contains(stderr, "--child "+child) || get(issueData(t, env), "id") != "" {
				t.Fatalf("unread child must report only its read error: exit %d %v %s", code, env, stderr)
			}
		})
	}
}

func TestPlanSplitInheritsParentType(t *testing.T) {
	for _, tc := range []struct{ letter, label string }{
		{"B", "type:bug"}, {"F", "type:feature"}, {"T", "type:task"},
	} {
		t.Run(tc.letter, func(t *testing.T) {
			root, deps, fake := splitFixture(t)
			fake.Issues[0].Labels = []string{tc.label, "partial-slice", "size:Major", "risk:high"}
			d := runOKWith(t, deps, root, 0, "plan", "split", "7", "--task", "T1")
			child := tracker.IssueKey(fmt.Sprint(get(d, "id")))
			issue, err := fake.Get(context.Background(), child, false)
			if err != nil {
				t.Fatal(err)
			}
			if get(d, "type") != tc.letter || !slices.Equal(issue.Labels, []string{tc.label}) {
				t.Fatalf("child must inherit type only, leaving size/risk to the operator: %v labels=%v", d, issue.Labels)
			}
		})
	}
}

func TestPlanSplitHelpNamesKey(t *testing.T) {
	code, env, stderr := issueRun(t, t.TempDir(), "plan", "split", "--help")
	details, _ := ddata(t, env)["details"].(string)
	if code != 0 || !strings.Contains(details, "rota plan split <key> --task <Tn>") {
		t.Fatalf("help must show the parent key: exit %d details=%q %s", code, details, stderr)
	}
}

func TestPlanSplitAmbiguousRecoveryRequiresChild(t *testing.T) {
	root, deps, fake := splitFixture(t)
	d := runOKWith(t, deps, root, 0, "plan", "split", "7", "--task", "T1")
	child := fmt.Sprint(get(d, "id"))
	issue, err := fake.Get(context.Background(), tracker.IssueKey(child), false)
	if err != nil {
		t.Fatal(err)
	}
	// An older interrupted split or another machine may have left two open
	// children with this source. Neither should be selected arbitrarily.
	if _, err := fake.Create(context.Background(), issue.Title, issue.Body, issue.Labels, issue.Milestone); err != nil {
		t.Fatal(err)
	}
	runOKWith(t, deps, root, 0, "plan", "put", "7", "--body-file", bodyFile(t, splitPlan))
	d = runOKWith(t, deps, root, ExitRefused, "plan", "split", "7", "--task", "T1")
	if get(d, "changed") != false || len(fake.Issues) != 5 {
		t.Fatalf("ambiguous recovery must create no issue: %v issues=%d", d, len(fake.Issues))
	}
	d = runOKWith(t, deps, root, 0, "plan", "split", "7", "--task", "T1", "--child", child)
	if get(d, "id") != child || len(fake.Issues) != 5 {
		t.Fatalf("explicit recovery: %v issues=%d", d, len(fake.Issues))
	}
}
