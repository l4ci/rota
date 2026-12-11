package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/l4ci/rota/internal/proc"
	_ "github.com/l4ci/rota/internal/testiso"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/l4ci/rota/internal/extknowledge"
	"github.com/l4ci/rota/internal/git"
	"github.com/l4ci/rota/internal/gittest"
	"github.com/l4ci/rota/internal/tracker"
)

func TestKnowledgeExternalPRUsesCloneForge(t *testing.T) {
	for _, tc := range []struct{ provider, url string }{
		{"github", "https://github.com/fake/repo/pull/1"},
		{"gitlab", "https://gitlab.com/fake/repo/-/merge_requests/1"},
	} {
		t.Run(tc.provider, func(t *testing.T) {
			project, clone, remote := extFixture(t, `{"write":"pr","branch":"main"}`)
			// The project's forge is unrelated to the shared knowledge repo.
			if o := knNew(t, project, "", "config", "set", "forge.provider", "local"); o.rc != 0 {
				t.Fatal(o)
			}
			fakes, err := filepath.Abs("../../test/fakes")
			if err != nil {
				t.Fatal(err)
			}
			t.Setenv("PATH", fakes+string(os.PathListSeparator)+os.Getenv("PATH"))
			t.Setenv("FAKE_TRACKER_DB_DIR", "")
			t.Setenv("FAKE_TRACKER_DB", filepath.Join(t.TempDir(), "tracker.json"))
			d := testDeps()
			d.Getwd = func() (string, error) { return project, nil }
			d.Proc = func(context.Context, proc.Cmd) (proc.Result, error) {
				return proc.Result{ExitCode: 1, Stderr: "PR creation bypassed the forge"}, nil
			}
			d.TrackerOptions = []tracker.Option{tracker.WithExec(func(ctx context.Context, cmd proc.Cmd) (proc.Result, error) {
				if cmd.Dir != clone {
					t.Fatalf("forge ran in %q, want knowledge clone %q", cmd.Dir, clone)
				}
				r, err := proc.Run(ctx, proc.Cmd{Name: cmd.Name, Dir: cmd.Dir, Args: cmd.Args, Stdin: cmd.Stdin})
				return proc.Result{Stdout: r.Stdout, Stderr: r.Stderr, ExitCode: r.ExitCode}, err
			}, nil), tracker.WithGit(func(context.Context, string, ...string) (git.Result, error) {
				// Keep git transfers local; only forge detection sees the hosted origin.
				return git.Result{Stdout: "https://" + tc.provider + ".com/fake/repo.git\n"}, nil
			})}
			var stdout, stderr bytes.Buffer
			rc := mainWith(d, []string{"knowledge", "add", "--external", "--topic", "Go", "--title", "Via Forge", "--body-file", "-"}, strings.NewReader("body"), &stdout, &stderr)
			if rc != 0 || !strings.Contains(stdout.String(), tc.url) {
				t.Fatalf("external write: rc=%d stdout=%s stderr=%s", rc, &stdout, &stderr)
			}
			forge, err := tracker.NewForge(context.Background(), tracker.Settings{}, tc.provider, clone)
			if err != nil {
				t.Fatal(err)
			}
			pr, err := forge.PRView(context.Background(), 1)
			if err != nil || pr.Base != "main" || pr.Title != `knowledge: add "Via Forge" to Go` || !strings.HasPrefix(pr.Head, "rota-knowledge/go-") || !strings.Contains(pr.Body, "external knowledge base policy") {
				t.Fatalf("created PR: %+v, err=%v", pr, err)
			}
			if !strings.Contains(gittest.Run(t, remote, "show", pr.Head+":topics/go.md"), "**Via Forge**") {
				t.Fatal("PR head does not contain the pushed learning")
			}
			if strings.Contains(gittest.Run(t, remote, "show", "main:topics/go.md"), "Via Forge") {
				t.Fatal("PR write changed the remote base")
			}
			if gittest.Run(t, clone, "branch", "--show-current") != "main" || gittest.Run(t, clone, "status", "--porcelain") != "" {
				t.Fatal("knowledge clone was not restored cleanly")
			}
		})
	}
}

// extFixture is a project plus a cloned external knowledge repo (with a local
// bare remote) whose path is set in the global config.
func extFixture(t *testing.T, policy string) (project, clone, remote string) {
	t.Helper()
	t.Setenv("ROTA_CONFIG_DIR", t.TempDir())
	root := gittest.TempDir(t)
	seed := filepath.Join(root, "seed")
	gittest.Init(t, seed, "main")
	gittest.Write(t, seed, "README.md", "# Knowledge index\n\n- [Go](topics/go.md) — testing quirks\n")
	gittest.Write(t, seed, "topics/go.md", "# Go\n\n- **Table tests** — Use t.Run. <!-- 2026-01-02 source:rota -->\n")
	if policy != "" {
		gittest.Write(t, seed, "rota-knowledge.json", policy)
	}
	gittest.Run(t, seed, "add", ".")
	gittest.Run(t, seed, "commit", "-q", "-m", "seed")
	remote = filepath.Join(root, "remote.git")
	gittest.Run(t, root, "clone", "-q", "--bare", seed, remote)
	gittest.Quiet(t, remote)
	clone = filepath.Join(root, "clone")
	gittest.Run(t, root, "clone", "-q", remote, clone)
	gittest.Quiet(t, clone)
	project = knProject(t, false)
	if o := knNew(t, project, "", "config", "set", "knowledge.external", clone, "--global"); o.rc != 0 {
		t.Fatalf("config set: %+v", o)
	}
	return project, clone, remote
}

func TestKnowledgeExternalUnsetKeyExitsWithHint(t *testing.T) {
	t.Setenv("ROTA_CONFIG_DIR", t.TempDir())
	project := knProject(t, false)
	for _, args := range [][]string{
		{"knowledge", "query", "--external", "Go"},
		{"knowledge", "topics", "--external"},
		{"knowledge", "add", "--external", "--topic", "Go", "--title", "T", "--body-file", "-"},
		{"knowledge", "amend", "--external", "--topic", "Go", "--fragment", "x", "--mode", "append", "--body-file", "-"},
	} {
		o := knNew(t, project, "body", args...)
		if o.rc != ExitResolution || !strings.Contains(o.stderr, "knowledge.external") {
			t.Errorf("%v: rc=%d stderr=%q", args, o.rc, o.stderr)
		}
	}
}

func TestKnowledgeExternalQueryAndTopics(t *testing.T) {
	project, _, _ := extFixture(t, "")
	o := knNew(t, project, "", "knowledge", "query", "--external", "go", "rust")
	if o.rc != 0 || !strings.HasPrefix(o.stdout, "## Go\n") || !strings.Contains(o.stdout, "**Table tests**") {
		t.Fatalf("query: %+v", o)
	}
	if !strings.Contains(o.stderr, `no external topic matches "rust"`) {
		t.Errorf("missing-topic warning: %q", o.stderr)
	}
	o = knNew(t, project, "", "knowledge", "topics", "--external", "--json")
	var env struct {
		Data struct {
			Topics []struct {
				Name    string
				Bullets int
			}
		}
	}
	if err := json.Unmarshal([]byte(o.stdout), &env); err != nil || len(env.Data.Topics) != 1 || env.Data.Topics[0].Name != "Go" || env.Data.Topics[0].Bullets != 1 {
		t.Fatalf("topics: %v %+v", err, o)
	}
}

func TestKnowledgeExternalAddPushesAndSaysDefault(t *testing.T) {
	project, clone, remote := extFixture(t, "")
	o := knNew(t, project, "worktrees share one object store.", "knowledge", "add", "--external", "--topic", "Git", "--title", "Worktrees", "--body-file", "-")
	if o.rc != 0 || !strings.Contains(o.stdout, "added: Git :: Worktrees") || !strings.Contains(o.stdout, "defaulted to") {
		t.Fatalf("add: %+v", o)
	}
	if got := gittest.Run(t, remote, "show", "main:topics/git.md"); !strings.Contains(got, "**Worktrees** — worktrees share one object store.") || !strings.Contains(got, "source:"+filepath.Base(project)) {
		t.Fatalf("remote file = %q", got)
	}
	if gittest.Run(t, clone, "status", "--porcelain") != "" {
		t.Fatal("clone left dirty")
	}
	o = knNew(t, project, "also append", "knowledge", "amend", "--external", "--topic", "Git", "--fragment", "Worktrees", "--mode", "append", "--body-file", "-")
	if o.rc != 0 || !strings.Contains(o.stdout, "amended: topics/git.md") {
		t.Fatalf("amend: %+v", o)
	}
}

func TestKnowledgeExternalRefusesProjectOnlyFlags(t *testing.T) {
	project, _, _ := extFixture(t, "")
	if o := knNew(t, project, "", "knowledge", "query", "--external", "--tier", "confirmed", "Go"); o.rc != ExitUsage {
		t.Errorf("--tier with --external: rc=%d", o.rc)
	}
	if o := knNew(t, project, "b", "knowledge", "add", "--topic", "Architecture", "--title", "T", "--hook", "h", "--body-file", "-"); o.rc != ExitUsage {
		t.Errorf("--hook without --external: rc=%d", o.rc)
	}
	_ = os.Stdout
}

func TestDoctorInputReadsExternalKnowledgeState(t *testing.T) {
	project, clone, _ := extFixture(t, "")
	old, _ := os.Getwd()
	if err := os.Chdir(project); err != nil {
		t.Fatal(err)
	}
	defer os.Chdir(old)
	got := doctorInput(context.Background(), testDeps()).ExternalKnowledge
	if got.Path != clone || !got.Exists || !got.IsGit || !got.HasRemote || got.HasPolicy {
		t.Fatalf("state = %+v", got)
	}
	gittest.Write(t, clone, "rota-knowledge.json", `{"write":"pr"}`)
	if got := doctorInput(context.Background(), testDeps()).ExternalKnowledge; !got.HasPolicy {
		t.Fatalf("policy file not seen: %+v", got)
	}
	if o := knNew(t, project, "", "config", "set", "knowledge.external", filepath.Join(clone, "gone"), "--global"); o.rc != 0 {
		t.Fatal(o)
	}
	if got := doctorInput(context.Background(), testDeps()).ExternalKnowledge; got.Exists || got.Path == "" {
		t.Fatalf("missing path: %+v", got)
	}
	if o := knNew(t, project, "", "config", "set", "knowledge.external", "", "--global"); o.rc != 0 {
		t.Fatal(o)
	}
	if got := doctorInput(context.Background(), testDeps()).ExternalKnowledge; got.Path != "" {
		t.Fatalf("unset: %+v", got)
	}
}

func TestExtErrExitCodes(t *testing.T) {
	cases := []struct {
		err  error
		want int
	}{
		{extknowledge.ErrOffline, ExitUnavailable},
		{extknowledge.ErrPush, ExitFailed},
		{extknowledge.ErrDirty, ExitRefused},
		{extknowledge.ErrBusy, ExitRefused},
	}
	for _, tc := range cases {
		var e *Error
		if !errors.As(extErr(fmt.Errorf("%w: x", tc.err)), &e) || e.Exit != tc.want {
			t.Fatalf("%v: got %+v, want exit %d", tc.err, e, tc.want)
		}
	}
}

func TestKnowledgeExternalSeenFlags(t *testing.T) {
	project, clone, _ := extFixture(t, "")
	add := func(stdin string, args ...string) knOut {
		return knNew(t, project, stdin, append([]string{"knowledge", "add", "--topic", "Go", "--title", "T1", "--body-file", "-"}, args...)...)
	}
	// Usage errors.
	if o := add("b", "--seen", "godot@4.6"); o.rc != ExitUsage {
		t.Errorf("--seen without --external: rc=%d", o.rc)
	}
	for _, bad := range []string{"godot@", "@4.6", "Go Dot@4", "Godot@4.6"} {
		if o := add("b", "--external", "--seen", bad); o.rc != ExitUsage {
			t.Errorf("--seen %q: rc=%d %q", bad, o.rc, o.stderr)
		}
	}
	// Bare tool with no manifest: exit 3 naming the tool.
	if o := add("b", "--external", "--seen", "godot"); o.rc != ExitResolution || !strings.Contains(o.stderr, "godot") {
		t.Errorf("bare godot: rc=%d %q", o.rc, o.stderr)
	}
	if gittest.Run(t, clone, "status", "--porcelain") != "" || gittest.Run(t, clone, "rev-list", "--count", "HEAD") != "1" {
		t.Fatal("a refused add wrote something")
	}
	// Explicit version writes the stamp.
	if o := add("b", "--external", "--seen", "godot@4.6"); o.rc != 0 {
		t.Fatalf("add: %+v", o)
	}
	if got := gittest.Run(t, clone, "show", "HEAD:topics/go.md"); !strings.Contains(got, "seen:godot@4.6 -->") {
		t.Fatalf("file = %q", got)
	}
	// Bare tool takes the project's version.
	os.WriteFile(filepath.Join(project, "project.godot"), []byte("config/features=PackedStringArray(\"4.8\", \"Forward Plus\")\n"), 0o644)
	if o := knNew(t, project, "b", "knowledge", "add", "--external", "--topic", "Go", "--title", "T2", "--body-file", "-", "--seen", "godot"); o.rc != 0 {
		t.Fatalf("bare add: %+v", o)
	}
	if got := gittest.Run(t, clone, "show", "HEAD:topics/go.md"); !strings.Contains(got, "seen:godot@4.8 -->") {
		t.Fatalf("file = %q", got)
	}
	// Mixed bare + explicit: godot from project.godot, swift as given.
	if o := knNew(t, project, "b", "knowledge", "add", "--external", "--topic", "Go", "--title", "T3", "--body-file", "-", "--seen", "godot swift@6"); o.rc != 0 {
		t.Fatalf("mixed add: %+v", o)
	}
	if got := gittest.Run(t, clone, "show", "HEAD:topics/go.md"); !strings.Contains(got, "seen:godot@4.8,swift@6 -->") {
		t.Fatalf("file = %q", got)
	}
	// The project is on 4.8: T1 (seen 4.6) is flagged, T2 is not, JSON lists it.
	o := knNew(t, project, "", "knowledge", "query", "--external", "go")
	if !strings.Contains(o.stdout, "**T1** — b (seen on godot 4.6, project on 4.8: recheck) <!--") || strings.Contains(o.stdout, "**T2** — b (seen") {
		t.Fatalf("query: %q", o.stdout)
	}
	o = knNew(t, project, "", "knowledge", "query", "--external", "go", "--json")
	var env struct {
		Data struct {
			Recheck []struct{ Topic, Title, Tool, Seen, Project string }
		}
	}
	if err := json.Unmarshal([]byte(o.stdout), &env); err != nil || len(env.Data.Recheck) != 1 || env.Data.Recheck[0].Title != "T1" || env.Data.Recheck[0].Project != "4.8" {
		t.Fatalf("json: %v %q", err, o.stdout)
	}
}

func TestKnowledgeExternalSplit(t *testing.T) {
	project, clone, _ := extFixture(t, "")
	for _, title := range []string{"Parallel subtests", "Golden files"} {
		if o := knNew(t, project, "body of "+title, "knowledge", "add", "--external", "--topic", "Go", "--title", title, "--body-file", "-"); o.rc != 0 {
			t.Fatalf("add: %+v", o)
		}
	}
	plan := `{"subtopics":[{"name":"Testing","hook":"test habits","titles":["Table tests","Parallel subtests"]}]}`
	if o := knNew(t, project, plan, "knowledge", "split", "--topic", "Go", "--plan", "-"); o.rc != ExitUsage {
		t.Fatalf("split without --external: %+v", o)
	}
	if o := knNew(t, project, "{nope", "knowledge", "split", "--external", "--topic", "Go", "--plan", "-"); o.rc != ExitUsage {
		t.Fatalf("malformed plan: %+v", o)
	}
	if o := knNew(t, project, `{"subtopics":[{"name":"T","titles":["Nope"]}]}`, "knowledge", "split", "--external", "--topic", "Go", "--plan", "-"); o.rc != ExitResolution {
		t.Fatalf("unknown title: %+v", o)
	}
	if o := knNew(t, project, "", "knowledge", "split", "--external", "--topic", "Go"); o.rc != ExitUsage {
		t.Fatalf("flat topic without a plan: %+v", o)
	}
	o := knNew(t, project, plan, "knowledge", "split", "--external", "--topic", "Go", "--plan", "-", "--json")
	if o.rc != 0 {
		t.Fatalf("split: %+v", o)
	}
	var out struct {
		Data struct {
			Topic     string
			Changed   bool
			Left      int
			Folded    int
			Subtopics []struct {
				Name, File string
				Bullets    int
			}
		}
	}
	if err := json.Unmarshal([]byte(o.stdout), &out); err != nil {
		t.Fatalf("json: %v: %s", err, o.stdout)
	}
	d := out.Data
	if d.Topic != "Go" || !d.Changed || d.Left != 1 || d.Folded != 0 || len(d.Subtopics) != 1 || d.Subtopics[0].Name != "Go: Testing" || d.Subtopics[0].File != "topics/go/testing.md" || d.Subtopics[0].Bullets != 2 {
		t.Fatalf("data = %+v", d)
	}
	if _, err := os.Stat(filepath.Join(clone, "topics/go.md")); !os.IsNotExist(err) {
		t.Fatal("flat file must be gone")
	}
	o = knNew(t, project, "", "knowledge", "query", "--external", "--all", "Go")
	for _, want := range []string{"## Go\n", "- [Testing](testing.md) — test habits", "**Golden files**", "## Go: Testing\n", "**Table tests**"} {
		if o.rc != 0 || !strings.Contains(o.stdout, want) {
			t.Fatalf("query --all missing %q: %+v", want, o)
		}
	}
	o = knNew(t, project, plan, "knowledge", "split", "--external", "--topic", "Go", "--plan", "-")
	if o.rc != 0 || !strings.Contains(o.stdout, "unchanged: Go") {
		t.Fatalf("rerun: %+v", o)
	}
}

func TestKnowledgeExternalMatch(t *testing.T) {
	project, _, _ := extFixture(t, "")
	o := knNew(t, project, "", "knowledge", "query", "--external", "--match", "t.run")
	if o.rc != 0 || o.stdout != "## Go\n- **Table tests** — Use t.Run. <!-- 2026-01-02 source:rota -->\n" {
		t.Fatalf("match: %+v", o)
	}
	o = knNew(t, project, "", "knowledge", "query", "--external", "--match", "nothing here", "--json")
	var env struct {
		Data struct {
			Text    string
			Matches int
			Missing []string
			Recheck []any
		}
	}
	if err := json.Unmarshal([]byte(o.stdout), &env); err != nil || o.rc != 0 || env.Data.Text != "" || env.Data.Matches != 0 || env.Data.Missing == nil || env.Data.Recheck == nil {
		t.Fatalf("no hit: %v %+v", err, o)
	}
	for _, args := range [][]string{
		{"query", "--external", "--match", ""},
		{"query", "--external", "--match", "  "},
		{"query", "--match", "x", "Go"},
	} {
		if o := knNew(t, project, "", append([]string{"knowledge"}, args...)...); o.rc != ExitUsage {
			t.Errorf("%v: rc=%d", args, o.rc)
		}
	}
}

func TestKnowledgeExternalHitCountsInStats(t *testing.T) {
	project, clone, _ := extFixture(t, "")
	head := gittest.Run(t, clone, "rev-parse", "HEAD")
	o := knNew(t, project, "", "knowledge", "hit", "--external", "--topic", "Go", "--title", "Table tests", "--json")
	if o.rc != 0 || !strings.Contains(o.stdout, `"hits": 1`) || !strings.Contains(o.stdout, `"changed": true`) {
		t.Fatalf("hit: %+v", o)
	}
	if o = knNew(t, project, "", "knowledge", "hit", "--external", "--topic", "Go", "--title", "Nope"); o.rc != ExitResolution {
		t.Fatalf("unknown bullet rc=%d %+v", o.rc, o)
	}
	if o = knNew(t, project, "", "knowledge", "hit", "--external", "--topic", "Go"); o.rc != ExitUsage {
		t.Fatalf("missing title rc=%d", o.rc)
	}
	o = knNew(t, project, "", "knowledge", "stats", "--external", "--json")
	var env struct {
		Data struct {
			Topics []struct {
				Hits  int
				Items []struct {
					Title   string
					Hits    int
					LastHit string
				}
			}
		}
	}
	if err := json.Unmarshal([]byte(o.stdout), &env); err != nil || len(env.Data.Topics) != 1 || env.Data.Topics[0].Hits != 1 || env.Data.Topics[0].Items[0].Hits != 1 || env.Data.Topics[0].Items[0].LastHit == "" {
		t.Fatalf("stats: %v %+v", err, o)
	}
	if o = knNew(t, project, "", "knowledge", "stats", "--external"); !strings.Contains(o.stdout, ", 1 hits") {
		t.Fatalf("stats text: %q", o.stdout)
	}
	if now := gittest.Run(t, clone, "rev-parse", "HEAD"); now != head || strings.TrimSpace(gittest.Run(t, clone, "status", "--porcelain")) != "" {
		t.Fatal("hit changed the clone")
	}
}

func TestKnowledgeExternalSplitWithoutPlanShowsShape(t *testing.T) {
	project, _, _ := extFixture(t, "")
	o := knNew(t, project, "", "knowledge", "split", "--external", "--topic", "Go")
	if o.rc != ExitUsage || !strings.Contains(o.stderr, "needs --plan") || !strings.Contains(o.stderr, `{"subtopics":[{"name":"…","hook":"…","titles":["…"]}]}`) || !strings.Contains(o.stderr, "/rota-learn --external-review") {
		t.Fatalf("split without a plan: %+v", o)
	}
	if o := knNew(t, project, "", "knowledge", "split", "--help"); !strings.Contains(o.stdout+o.stderr, `{"subtopics":[{"name","hook","titles"}]}`) {
		t.Fatalf("--plan help names no shape: %+v", o)
	}
}

func TestKnowledgeExternalPolish(t *testing.T) {
	project, _, _ := extFixture(t, "")
	if o := knNew(t, project, "", "knowledge", "stats", "--external"); !strings.Contains(o.stdout, "Go: 1 bullet,") {
		t.Fatalf("stats text: %q", o.stdout)
	}
	if o := knNew(t, project, "", "knowledge", "topics", "--external"); !strings.Contains(o.stdout, "Go: 1 bullet ") && !strings.Contains(o.stdout, "Go: 1 bullet\n") {
		t.Fatalf("topics text: %q", o.stdout)
	}
	o := knNew(t, project, "", "knowledge", "query", "--external", "--match", "nothing here")
	if o.rc != 0 || o.stdout != "" || !strings.Contains(o.stderr, `no bullet matches "nothing here"`) {
		t.Fatalf("no hit: %+v", o)
	}
}

func TestKnowledgeExternalMissingGitIdentityIsRefused(t *testing.T) {
	project, _, _ := extFixture(t, "")
	t.Setenv("GIT_AUTHOR_NAME", "")
	t.Setenv("GIT_COMMITTER_NAME", "")
	o := knNew(t, project, "body", "knowledge", "add", "--external", "--topic", "Go", "--title", "New one", "--body-file", "-")
	if o.rc != ExitRefused || !strings.Contains(o.stderr, "git config user.name") {
		t.Fatalf("add without identity: %+v", o)
	}
}

func TestKnowledgeExternalAddUnknownSubtopicHead(t *testing.T) {
	project, _, _ := extFixture(t, "")
	o := knNew(t, project, "body", "knowledge", "add", "--external", "--topic", "Unknown: Sub", "--title", "T", "--body-file", "-")
	if o.rc != ExitResolution || !strings.Contains(o.stderr, "add to") {
		t.Fatalf("unknown head: %+v", o)
	}
}

// extWalkFixture is extFixture with two outdated bullets in Go and a split Git
// topic that has a stray flat file. The project runs go 1.30.
func extWalkFixture(t *testing.T) (project, clone string) {
	t.Helper()
	project, clone, _ = extFixture(t, "")
	gittest.Write(t, project, "go.mod", "module x\n\ngo 1.30\n")
	gittest.Write(t, clone, "README.md", "# Knowledge index\n\n- [Go](topics/go.md) — testing quirks\n- [Git](topics/git/README.md) — vcs\n- [Git](topics/git.md) — vcs\n")
	gittest.Write(t, clone, "topics/go.md", "# Go\n\n- **Table tests** — Use t.Run. <!-- 2026-01-02 source:rota seen:go@1.20 -->\n- **Vet** — Always vet. <!-- 2026-01-02 source:rota seen:go@1.21 -->\n")
	gittest.Write(t, clone, "topics/git/README.md", "# Git\n\n- **Worktrees** — share objects. <!-- 2026-01-02 source:rota -->\n")
	gittest.Write(t, clone, "topics/git.md", "# Git\n\n- **Stash** — shared stack. <!-- 2026-01-02 source:rota -->\n")
	gittest.Run(t, clone, "add", ".")
	gittest.Run(t, clone, "commit", "-q", "-m", "walk fixture")
	gittest.Run(t, clone, "push", "-q")
	return project, clone
}

func TestKnowledgeExternalMatchRecheckRowsFollowPrintedBullets(t *testing.T) {
	project, _ := extWalkFixture(t)
	o := knNew(t, project, "", "knowledge", "query", "--external", "--match", "t.run", "--json")
	var env struct {
		Data struct {
			Recheck []map[string]string
		}
	}
	if err := json.Unmarshal([]byte(o.stdout), &env); err != nil || o.rc != 0 {
		t.Fatalf("match: %v %+v", err, o)
	}
	want := []map[string]string{{"topic": "Go", "title": "Table tests", "tool": "go", "seen": "1.20", "project": "1.30"}}
	if !reflect.DeepEqual(env.Data.Recheck, want) {
		t.Fatalf("recheck = %v, want %v", env.Data.Recheck, want)
	}
}

func TestKnowledgeExternalMissingAndStraysSameWithMatch(t *testing.T) {
	project, _ := extWalkFixture(t)
	for _, args := range [][]string{
		{"knowledge", "query", "--external", "git", "nope", "", " ", "Nope "},
		{"knowledge", "query", "--external", "--match", "zzz", "git", "nope", "", " ", "Nope "},
	} {
		o := knNew(t, project, "", append(args, "--json")...)
		var env struct {
			Data struct {
				Missing []string
			}
		}
		if err := json.Unmarshal([]byte(o.stdout), &env); err != nil || o.rc != 0 {
			t.Fatalf("%v: %v %+v", args, err, o)
		}
		if !reflect.DeepEqual(env.Data.Missing, []string{"nope"}) {
			t.Errorf("%v: missing = %q", args, env.Data.Missing)
		}
		o = knNew(t, project, "", args...)
		if n := strings.Count(o.stderr, "no external topic matches"); n != 1 {
			t.Errorf("%v: %d missing warnings: %q", args, n, o.stderr)
		}
		if n := strings.Count(o.stderr, "stray file topics/git.md"); n != 1 {
			t.Errorf("%v: %d stray warnings: %q", args, n, o.stderr)
		}
	}
}

// Doctor reports unreadable indexed files and strays through its real stats walk.
// rota:tree-scan
func TestDoctorReportsUnreadableExternalFiles(t *testing.T) {
	for _, rel := range []string{"README.md", "topics/go.md", "topics/git/README.md", "topics/git/hooks.md", "topics/git.md"} {
		t.Run(rel, func(t *testing.T) {
			project, clone := extWalkFixture(t)
			if strings.HasSuffix(rel, "hooks.md") {
				knWrite(t, filepath.Join(clone, "topics/git/README.md"), "# Git\n\n- [Hooks](hooks.md) — checks\n")
			}
			if rel != "README.md" {
				index := filepath.Join(clone, "README.md")
				raw, err := os.ReadFile(index)
				if err != nil {
					t.Fatal(err)
				}
				knWrite(t, index, string(raw)+"- [Bad](topics/*.md)\n")
			}
			source := filepath.Join(clone, rel)
			if err := os.Remove(source); err != nil && !os.IsNotExist(err) {
				t.Fatal(err)
			}
			if err := os.Mkdir(source, 0o755); err != nil {
				t.Fatal(err)
			}
			_, out, _ := rotaInWith(t, doctorDeps(t, nil), project, "doctor", "--json")
			var env struct {
				Data struct {
					Checks []struct{ Name, Status, Detail string }
				}
			}
			if err := json.Unmarshal([]byte(out), &env); err != nil {
				t.Fatalf("%v: %s", err, out)
			}
			var size, index bool
			for _, c := range env.Data.Checks {
				if c.Status != "warn" {
					continue
				}
				size = size || c.Name == "external knowledge size" && strings.Contains(c.Detail, rel)
				index = index || c.Name == "external knowledge index" && strings.Contains(c.Detail, "[Bad]")
			}
			// Without a readable root index there are no index lines to report.
			if !size || !index && rel != "README.md" {
				t.Fatalf("doctor misses the report for unreadable %s (size %t, index %t): %s", rel, size, index, out)
			}
		})
	}
}

// A calendar-impossible date is the same refusal (exit 4, nothing written) on
// external add and external amend.
func TestKnowledgeExternalBadDateExitsAlike(t *testing.T) {
	project, clone, _ := extFixture(t, "")
	if o := knNew(t, project, "b", "knowledge", "add", "--external", "--topic", "Go", "--title", "T1", "--body-file", "-", "--date", "2026-01-05"); o.rc != 0 {
		t.Fatalf("seed add: %+v", o)
	}
	head := gittest.Run(t, clone, "rev-parse", "HEAD")
	for _, bad := range []string{"2026-02-30", "26-1-1", "yesterday"} {
		add := knNew(t, project, "b", "knowledge", "add", "--external", "--topic", "Go", "--title", "T2", "--body-file", "-", "--date", bad)
		amend := knNew(t, project, "", "knowledge", "amend", "--external", "--topic", "Go", "--fragment", "T1", "--date", bad)
		if add.rc != ExitRefused || amend.rc != ExitRefused {
			t.Errorf("date %q: add rc=%d %q, amend rc=%d %q; want both %d", bad, add.rc, add.stderr, amend.rc, amend.stderr, ExitRefused)
		}
	}
	if gittest.Run(t, clone, "rev-parse", "HEAD") != head || gittest.Run(t, clone, "status", "--porcelain") != "" {
		t.Fatal("a refused date wrote something")
	}
}
