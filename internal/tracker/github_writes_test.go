package tracker

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestGitHubPRWriteVerifiesREST(t *testing.T) {
	// An accepted write can still leave the body unchanged. The caller must
	// learn that its closing references did not reach GitHub.
	for _, field := range []string{"body", "base"} {
		t.Run(field, func(t *testing.T) {
			f := &fakeCLI{answer: func(_ int, args []string) (string, string, int) {
				return `{"body":"old","base":{"ref":"main"}}`, "", 0
			}}
			g := &GitHub{base: base{cli: f.cli("github")}}
			var err error
			if field == "body" {
				err = g.PRSetBody(context.Background(), 7, "Closes #12\n`quoted` $body")
			} else {
				err = g.PRSetBase(context.Background(), 7, "release")
			}
			if err == nil || !strings.Contains(err.Error(), field) {
				t.Fatalf("unchanged %s: got %v, want a read-back error", field, err)
			}
		})
	}
}

func TestGitHubPRBodyReadBackNormalizesLineEndings(t *testing.T) {
	for _, tc := range []struct {
		name, body, readBack string
	}{
		{"CRLF read as LF", "line1\r\nline2\r\n", `{"body":"line1\nline2\n"}`},
		{"LF read as CRLF", "line1\nline2\n", `{"body":"line1\r\nline2\r\n"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := &fakeCLI{answer: func(_ int, _ []string) (string, string, int) {
				return tc.readBack, "", 0
			}}
			g := &GitHub{base: base{cli: f.cli("github")}}
			if err := g.PRSetBody(context.Background(), 7, tc.body); err != nil {
				t.Fatalf("equivalent body rejected: %v", err)
			}
		})
	}
}

func TestGitHubAssignSelfVerifiesREST(t *testing.T) {
	f := &fakeCLI{answer: func(_ int, args []string) (string, string, int) {
		if len(args) > 1 && args[0] == "api" && args[1] == "user" {
			return `{"login":"me"}`, "", 0
		}
		return `{"assignees":[{"login":"other"}]}`, "", 0
	}}
	g := &GitHub{base: base{cli: f.cli("github")}}
	err := g.AssignSelf(context.Background(), NumKey(7))
	if err == nil || !strings.Contains(err.Error(), "assignee") {
		t.Fatalf("self-assignment ignored: got %v, want a read-back error", err)
	}
}

// Exercise the real gh process boundary against the repository's stateful fake.
func githubWriteFixture(t *testing.T) Adapter {
	t.Helper()
	fakes, err := filepath.Abs("../../test/fakes")
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", fakes+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("FAKE_TRACKER_DB_DIR", "")
	t.Setenv("FAKE_TRACKER_FAIL", "")
	db := filepath.Join(t.TempDir(), "tracker.json")
	t.Setenv("FAKE_TRACKER_DB", db)
	const seed = `{"next_issue":9,"issues":[{"number":7,"title":"issue","body":"","labels":[],"milestone":null,"state":"open","state_reason":null,"closed_at":null,"assignees":["other"],"comments":[]}],"prs":[{"number":8,"title":"pr","body":"old","head":"feature","base":"main","state":"open","sha":"abcdef123456"}],"labels":[],"milestones":[]}`
	if err := os.WriteFile(db, []byte(seed), 0600); err != nil {
		t.Fatal(err)
	}
	a, err := New(context.Background(), Settings{Provider: "github"}, "", t.TempDir(), noSleep)
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func TestGitHubPRWritesPreserveHead(t *testing.T) {
	a := githubWriteFixture(t)
	ctx := context.Background()
	for _, body := range []string{"Closes #7\n`quoted` $body", ""} {
		if err := a.PRSetBody(ctx, 8, body); err != nil {
			t.Fatal(err)
		}
		if err := a.PRSetBase(ctx, 8, "release"); err != nil {
			t.Fatal(err)
		}
		got, err := a.PRView(ctx, 8)
		if err != nil || got.Body != body || got.Base != "release" || got.Head != "feature" || got.HeadSHA != "abcdef123456" {
			t.Fatalf("updated PR: %+v, %v", got, err)
		}
	}
}

func TestGitHubAssignSelfPreservesOthers(t *testing.T) {
	a := githubWriteFixture(t)
	ctx := context.Background()
	for range 2 {
		if err := a.AssignSelf(ctx, NumKey(7)); err != nil {
			t.Fatal(err)
		}
	}
	got, err := a.Get(ctx, NumKey(7), false)
	if err != nil || !slices.Equal(got.Assignees, []string{"other", "fake-user"}) {
		t.Fatalf("assignees: %v, %v", got.Assignees, err)
	}
}

func TestGitHubRemoveAbsentLabelSucceeds(t *testing.T) {
	a := githubWriteFixture(t)
	if err := a.RemoveLabels(context.Background(), NumKey(7), []string{"absent"}); err != nil {
		t.Fatalf("removing an absent label: %v", err)
	}
}

func TestGitHubWriteErrorsReachCaller(t *testing.T) {
	for _, operation := range []string{"body", "base", "assignee"} {
		for _, stage := range []string{"write", "read-back"} {
			t.Run(operation+"/"+stage, func(t *testing.T) {
				a := githubWriteFixture(t)
				path, method := "pulls/8", "PATCH"
				if operation == "assignee" {
					path, method = "issues/7", "POST"
				}
				match := "api -X " + method + " repos/{owner}/{repo}/" + path
				if stage == "read-back" {
					match = "api repos/{owner}/{repo}/" + path
				}
				t.Setenv("FAKE_TRACKER_FAIL", match)
				t.Setenv("FAKE_TRACKER_FAIL_MSG", "HTTP 422: Validation Failed")
				var err error
				switch operation {
				case "body":
					err = a.PRSetBody(context.Background(), 8, "new")
				case "base":
					err = a.PRSetBase(context.Background(), 8, "release")
				case "assignee":
					err = a.AssignSelf(context.Background(), NumKey(7))
				}
				if !IsKind(err, KindFailed) || !strings.Contains(err.Error(), "HTTP 422") {
					t.Fatalf("got %v, want the API error", err)
				}
			})
		}
	}
}
