package hook

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/l4ci/rota/internal/gittest"
)

func TestReadNoteReadsOnceAndKnowsItsMarker(t *testing.T) {
	p := filepath.Join(t.TempDir(), "main.md")
	if err := os.WriteFile(p, []byte(HandoffMarker+"\n\n## Round 7\nbody\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	n, err := ReadNote(p)
	if err != nil || !n.Exists || !n.Marked() || n.Path != p {
		t.Fatalf("got %+v %v", n, err)
	}
	if n.Body != HandoffMarker+"\n\n## Round 7\nbody\n" {
		t.Fatalf("body %q", n.Body)
	}
	if !n.Fresh(time.Minute, time.Now()) {
		t.Fatal("a just-written note is fresh")
	}
}

func TestReadNoteMissingOrUnmarked(t *testing.T) {
	d := t.TempDir()
	if n, err := ReadNote(filepath.Join(d, "none.md")); err != nil || n.Exists || n.Marked() {
		t.Fatalf("missing: %+v %v", n, err)
	}
	p := filepath.Join(d, "x.md")
	os.WriteFile(p, []byte("# pause\n"), 0o644)
	if n, err := ReadNote(p); err != nil || !n.Exists || n.Marked() {
		t.Fatalf("unmarked: %+v %v", n, err)
	}
	if n, err := ReadNote(d); err == nil || n.Exists {
		t.Fatalf("a directory is unreadable, not absent: %+v %v", n, err)
	}
}

func TestNoteConsumeArchivesTheBodyAlreadyRead(t *testing.T) {
	p := filepath.Join(t.TempDir(), "main.md")
	os.WriteFile(p, []byte(HandoffMarker+"\nbody"), 0o644)
	os.WriteFile(p+".consumed", []byte("older"), 0o644)
	n, _ := ReadNote(p)
	body, err := n.Consume()
	if err != nil || body != HandoffMarker+"\nbody" {
		t.Fatalf("got %q %v", body, err)
	}
	if _, err := os.Stat(p); err == nil {
		t.Fatal("note still in place")
	}
	if b, _ := os.ReadFile(p + ".consumed"); string(b) != HandoffMarker+"\nbody" {
		t.Fatalf("archive %q", b)
	}
	if _, err := n.Consume(); err == nil {
		t.Fatal("second consume must fail")
	}
}

// A work session's note is the main checkout's, since the worktree goes with the
// cycle. The orchestrator's stays with the checkout the orchestrator runs in.
func TestResolveHandoffInACycleWorktree(t *testing.T) {
	root := gittest.NewRepo(t, "main")
	wt := filepath.Join(root, ".claude", "worktrees", "rota", "b01-x")
	gittest.Run(t, root, "worktree", "add", "-q", "-b", "rota/b01-x", wt)
	for _, d := range []string{root, wt} {
		if err := os.MkdirAll(filepath.Join(d, ".rota"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if got, want := ResolveHandoff(HandoffFacts{Role: RoleWorkSession, Root: wt, Branch: "rota/b01-x"}), NotePath(root, "rota/b01-x"); got != want {
		t.Errorf("work session: %q, want %q", got, want)
	}
	if got, want := ResolveHandoff(HandoffFacts{Role: RoleOrchestrator, Root: wt, Base: "main"}), NotePath(wt, "main"); got != want {
		t.Errorf("orchestrator: %q, want %q", got, want)
	}
}

func TestResolveHandoff(t *testing.T) {
	root := filepath.Join(t.TempDir(), "proj")
	cases := map[string]struct {
		f    HandoffFacts
		want string
	}{
		"orchestrator uses base":       {HandoffFacts{Role: RoleOrchestrator, Root: root, Branch: "feat", Base: "main"}, NotePath(root, "main")},
		"orchestrator without base":    {HandoffFacts{Role: RoleOrchestrator, Root: root, Branch: "feat"}, ""},
		"work session uses own branch": {HandoffFacts{Role: RoleWorkSession, Root: root, Branch: "feat", Base: "main"}, NotePath(root, "feat")},
		"unset role":                   {HandoffFacts{Root: root, Branch: "feat", Base: "main"}, ""},
		"work session detached HEAD":   {HandoffFacts{Role: RoleWorkSession, Root: root, Base: "main"}, ""},
	}
	for name, c := range cases {
		if got := ResolveHandoff(c.f); got != c.want {
			t.Errorf("%s: got %q, want %q", name, got, c.want)
		}
	}
	if got := ResolveHandoff(HandoffFacts{Role: RoleWorkSession, Root: root, Branch: "feat", Repo: "web"}); got != filepath.Join(root, ".rota", "handoff", "feat@web.md") {
		t.Errorf("sub-repo path before any note = %q", got)
	}
	if got := ResolveHandoff(HandoffFacts{Role: RoleWorkSession, Root: root, Branch: "feat"}); !strings.HasSuffix(got, filepath.Join(".rota", "handoff", "feat.md")) {
		t.Errorf("work session path = %q", got)
	}
}
