package backlog

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/l4ci/rota/internal/git"
	"github.com/l4ci/rota/internal/golden"
)

func TestParseRefForms(t *testing.T) {
	for in, want := range map[string]Ref{
		"B7":        {Letter: "B", Number: 7},
		"b7":        {Letter: "B", Number: 7},
		"#7":        {Number: 7},
		"7":         {Number: 7},
		" F12 ":     {Letter: "F", Number: 12},
		"repo:B7":   {Repo: "repo", Letter: "B", Number: 7},
		"repo:#7":   {Repo: "repo", Number: 7},
		"repo:7":    {Repo: "repo", Number: 7},
		"repo#7":    {Repo: "repo", Number: 7},
		"my-web#42": {Repo: "my-web", Number: 42},
		"t07":       {Letter: "T", Number: 7},
	} {
		got, err := ParseRef(in)
		if err != nil || got != want {
			t.Errorf("ParseRef(%q) = %+v, %v; want %+v", in, got, err, want)
		}
	}
	for _, in := range []string{"", "#", "B", "X7", "B-7", "repo:", "repo:X7", "a b#7", ":7", "#7:x", "repo#B7", "1.5", "B7 B8", "repo:B7:x"} {
		if got, err := ParseRef(in); err == nil {
			t.Errorf("ParseRef(%q) = %+v, want an error", in, got)
		}
	}
}

func TestParseRefMatchesPython(t *testing.T) {
	refs := []string{"B7", "b7", "#7", "7", "repo:B7", "repo:#7", "repo:7", "repo#7", "", "#", "B", "X7", "B-7", "repo:", ":7",
		"a b#7", "repo:b07", "٢٣", "B٢", "repo#٢", "#B7", "7\n", " 7", "B7x", "repo:B7:x", "r#1#2", "r:#7", "r:#B7",
		"t5", "T5", "f 5", "5 5", " B7 ", "web:F12", "web#012", "my-web.x:T3", "00", "0"}
	var got []any
	for _, r := range refs {
		ref, err := ParseRef(r)
		if err != nil {
			got = append(got, map[string]any{"err": true})
		} else {
			got = append(got, map[string]any{"repo": ref.Repo, "letter": ref.Letter, "number": ref.Number})
		}
	}
	golden.Check(t, map[string]any{"input": refs}, got)
}

func TestOpenSelectsBackend(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, ".rota"), 0o755); err != nil {
		t.Fatal(err)
	}
	withTracker := Options{
		NewTracker: func(context.Context, string) (Tracker, error) { return &fakeTracker{}, nil },
		Cwd:        root,
		Git: func(context.Context, string, ...string) (git.Result, error) {
			return git.Result{Stdout: "web/.git"}, nil
		},
	}
	fileCfg, issuesCfg := mustDecode(t, `{}`), mustDecode(t, `{"issues": {"source": "github"}}`)

	fileOpts := withTracker
	fileOpts.NewTracker = func(context.Context, string) (Tracker, error) {
		t.Fatal("file mode built a tracker")
		return nil, nil
	}
	if b, err := Open(context.Background(), root, fileCfg, fileOpts); err != nil || b.Name() != "file" {
		t.Fatalf("file: %v, %v", b, err)
	}
	if b, err := Open(context.Background(), root, issuesCfg, withTracker); err != nil || b.Name() != "issues" {
		t.Fatalf("issues: %v, %v", b, err)
	}
	if _, err := Open(context.Background(), root, issuesCfg, Options{}); err == nil {
		t.Fatal("issues without a tracker must be an error")
	}
	if _, err := Open(context.Background(), root, mustDecode(t, `{"issues": {"source": "git"}}`), Options{}); err == nil ||
		err.Error() != `invalid issues.source "git" (expected file|github|gitlab|forge|jira|linear|itsaplan)` {
		t.Fatalf("bad backend: %v", err)
	}

	repos := filepath.Join(root, ".rota", "repos.json")
	for content, umbrella := range map[string]bool{
		`{"repos": []}`: false, `{"repos": [{"name": "web"}]}`: false, `not json`: false, `[]`: false,
		`{"repos": [{"name": "web", "path": "web"}]}`: true,
	} {
		if err := os.WriteFile(repos, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
		b, err := Open(context.Background(), root, issuesCfg, withTracker)
		if err != nil {
			t.Fatalf("repos.json %s: %v", content, err)
		}
		if _, ok := b.(SubRepoScoped); ok != umbrella {
			t.Errorf("repos.json %s: umbrella = %v, want %v", content, ok, umbrella)
		}
		if scoped, ok := b.(SubRepoScoped); ok && scoped.SubRepo() != "web" {
			t.Errorf("injected git should select web, got %q", scoped.SubRepo())
		}
	}
}
