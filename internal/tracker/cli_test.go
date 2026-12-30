package tracker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/l4ci/rota/internal/git"
	"os/exec"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/l4ci/rota/internal/config"
	"github.com/l4ci/rota/internal/connections"
	"github.com/l4ci/rota/internal/jsonx"
	"github.com/l4ci/rota/internal/proc"
)

// fakeCLI scripts forge CLI answers and logs every call, like the fake gh in
// smoke section 54.
type fakeCLI struct {
	calls  [][]string
	dirs   []string
	stdins [][]byte
	answer func(n int, args []string) (string, string, int)
	slept  []time.Duration
}

func (f *fakeCLI) cli(provider string) *CLI {
	return &CLI{
		Provider:  provider,
		RetryWait: 7 * time.Second,
		Exec: func(_ context.Context, cmd proc.Cmd) (proc.Result, error) {
			f.calls = append(f.calls, append([]string{cmd.Name}, cmd.Args...))
			f.dirs = append(f.dirs, cmd.Dir)
			f.stdins = append(f.stdins, cmd.Stdin)
			out, errs, code := "[]", "", 0
			if f.answer != nil {
				out, errs, code = f.answer(len(f.calls), cmd.Args)
			}
			return proc.Result{Stdout: out, Stderr: errs, ExitCode: code}, nil
		},
		LookPath: func(string) (string, error) { return "/fake", nil },
		Sleep:    func(d time.Duration) { f.slept = append(f.slept, d) },
	}
}

func (f *fakeCLI) last() string { return strings.Join(f.calls[len(f.calls)-1], " ") }

func TestRunInjectsLimitsAndPagination(t *testing.T) {
	cases := []struct {
		provider string
		args     string
		want     string
	}{
		{"github", "issue list", "gh issue list --limit 1000"},
		{"github", "pr ls", "gh pr ls --limit 1000"},
		{"gitlab", "issue list", "glab issue list --per-page 100"},
		{"gitlab", "mr list", "glab mr list --per-page 100"},
		{"github", "issue list -L 5", "gh issue list -L 5"},
		{"github", "issue list -L5", "gh issue list -L5"},
		{"github", "issue list --limit=5", "gh issue list --limit=5"},
		{"gitlab", "mr list --per-page 20", "glab mr list --per-page 20"},
		{"gitlab", "mr list -P20", "glab mr list -P20"},
		{"gitlab", "pr list", "glab pr list"},
		{"github", "mr list", "gh mr list"},
		{"github", "issue view 3", "gh issue view 3"},
		{"github", "label list", "gh label list"},
		{"github", "api repos/o/r/issues", "gh api repos/o/r/issues --paginate"},
		{"github", "api -X GET repos/o/r/issues", "gh api -X GET repos/o/r/issues --paginate"},
		{"github", "api -X POST repos/o/r/issues", "gh api -X POST repos/o/r/issues"},
		{"github", "api -XPATCH repos/o/r/issues", "gh api -XPATCH repos/o/r/issues"},
		{"github", "api --method=delete x", "gh api --method=delete x"},
		{"github", "api -X POST -X GET x", "gh api -X POST -X GET x --paginate"},
		{"github", "api repos/o/r/issues -f title=x", "gh api repos/o/r/issues -f title=x"},
		{"github", "api x -ftitle=x", "gh api x -ftitle=x"},
		{"github", "api x --raw-field=a=b", "gh api x --raw-field=a=b"},
		{"github", "api x --input body.json", "gh api x --input body.json"},
		{"github", "api x --paginate", "gh api x --paginate"},
		{"gitlab", "api projects/:id/issues", "glab api projects/:id/issues --paginate"},
	}
	for _, c := range cases {
		f := &fakeCLI{}
		if _, err := f.cli(c.provider).Run(context.Background(), strings.Fields(c.args), nil); err != nil {
			t.Fatalf("%s: %v", c.args, err)
		}
		if got := f.last(); got != c.want {
			t.Errorf("%s %q: ran %q, want %q", c.provider, c.args, got, c.want)
		}
	}
}

func TestRunStdinOnlyWhenAnArgumentTakesIt(t *testing.T) {
	for _, c := range []struct {
		args string
		want []byte
	}{
		{"issue create -F -", []byte("body")},
		{"api x -F body=@-", []byte("body")},
		{"api x -f body=-", []byte("body")},
		{"issue view 3", nil},
	} {
		f := &fakeCLI{}
		if _, err := f.cli("github").Run(context.Background(), strings.Fields(c.args), strings.NewReader("body")); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(f.stdins[0], c.want) {
			t.Errorf("%q: stdin %q, want %q", c.args, f.stdins[0], c.want)
		}
	}
	// An argument that takes stdin with no reader gets an empty one, not none.
	f := &fakeCLI{}
	if _, err := f.cli("github").Run(context.Background(), []string{"issue", "create", "-F", "-"}, nil); err != nil {
		t.Fatal(err)
	}
	if f.stdins[0] == nil || len(f.stdins[0]) != 0 {
		t.Errorf("stdin %#v, want empty", f.stdins[0])
	}
}

func TestRunStdinReplayedOnRetry(t *testing.T) {
	f := &fakeCLI{answer: func(n int, _ []string) (string, string, int) {
		if n == 1 {
			return "", "HTTP 429: too many", 1
		}
		return "{}", "", 0
	}}
	if _, err := f.cli("github").Run(context.Background(), []string{"issue", "create", "-F", "-"}, strings.NewReader("body")); err != nil {
		t.Fatal(err)
	}
	if len(f.stdins) != 2 || string(f.stdins[1]) != "body" {
		t.Fatalf("stdins %q, want body twice", f.stdins)
	}
}

func TestRunRunsInDir(t *testing.T) {
	f := &fakeCLI{}
	c := f.cli("github")
	c.Dir = "/some/sub"
	if _, err := c.Run(context.Background(), []string{"issue", "view", "1"}, nil); err != nil {
		t.Fatal(err)
	}
	if f.dirs[0] != "/some/sub" {
		t.Fatalf("dir %q", f.dirs[0])
	}
}

func TestRunTruncationWarning(t *testing.T) {
	rows := func(n int) string {
		b, _ := json.Marshal(make([]struct{}, n))
		return string(b)
	}
	for _, c := range []struct {
		provider string
		args     string
		n        int
		warn     bool
	}{
		{"github", "issue list", 1000, true},
		{"github", "issue list", 3, false},
		{"github", "issue list -L 1000", 1000, false},
		{"gitlab", "mr list", 100, true},
	} {
		f := &fakeCLI{answer: func(int, []string) (string, string, int) { return rows(c.n), "note\n", 0 }}
		r, err := f.cli(c.provider).Run(context.Background(), strings.Fields(c.args), nil)
		if err != nil {
			t.Fatal(err)
		}
		warned := strings.Contains(string(r.Stderr), "hit the list limit")
		if warned != c.warn || !strings.HasPrefix(string(r.Stderr), "note\n") {
			t.Errorf("%s %q n=%d: stderr %q, want warning %v", c.provider, c.args, c.n, r.Stderr, c.warn)
		}
	}
}

func TestRunRateLimits(t *testing.T) {
	answer := func(stderr string, okOn int) func(int, []string) (string, string, int) {
		return func(n int, _ []string) (string, string, int) {
			if okOn > 0 && n >= okOn {
				return "[]", "", 0
			}
			return "", stderr, 1
		}
	}
	cases := []struct {
		name   string
		answer func(int, []string) (string, string, int)
		calls  int
		kind   Kind
		code   int
		msg    string
		slept  int
	}{
		{"primary once", answer("HTTP 429: too many", 2), 2, -1, 0, "", 1},
		{"primary twice", answer("API rate limit exceeded for user", 0), 2, KindRateLimited, 4, "github rate limit — stopped after one retry", 1},
		{"secondary", answer("You have exceeded a secondary rate limit", 0), 1, KindRateLimited, 4, "github secondary rate limit — stopped; wait several minutes before retrying", 0},
		{"abuse", answer("abuse detection mechanism", 0), 1, KindRateLimited, 4, "", 0},
		{"primary then secondary", func(n int, _ []string) (string, string, int) {
			if n == 1 {
				return "", "rate limit exceeded", 1
			}
			return "", "secondary rate limit", 1
		}, 2, KindRateLimited, 4, "github secondary rate limit — stopped; wait several minutes before retrying", 1},
		{"primary then plain failure", func(n int, _ []string) (string, string, int) {
			if n == 1 {
				return "", "rate limit exceeded", 1
			}
			return "", "boom", 9
		}, 2, -1, 0, "", 1},
		{"auth", answer("To get started, please run: gh auth login", 0), 1, KindUnavailable, 3, "gh is not authenticated; run 'gh auth login'", 0},
		{"401", answer("HTTP 401: Bad credentials", 0), 1, KindUnavailable, 3, "", 0},
	}
	for _, c := range cases {
		f := &fakeCLI{answer: c.answer}
		_, err := f.cli("github").Run(context.Background(), []string{"issue", "list"}, nil)
		if len(f.calls) != c.calls || len(f.slept) != c.slept {
			t.Errorf("%s: %d calls, %d sleeps; want %d, %d", c.name, len(f.calls), len(f.slept), c.calls, c.slept)
		}
		if c.slept > 0 && f.slept[0] != 7*time.Second {
			t.Errorf("%s: slept %v, want RetryWait", c.name, f.slept[0])
		}
		if c.kind < 0 {
			if err != nil {
				t.Errorf("%s: %v", c.name, err)
			}
			continue
		}
		var e *Error
		if !errors.As(err, &e) || e.Kind != c.kind || e.Code != c.code || (c.msg != "" && e.Message != c.msg) {
			t.Errorf("%s: err %#v, want kind %d code %d %q", c.name, err, c.kind, c.code, c.msg)
		}
		if IsCLIMissing(err) {
			t.Errorf("%s: a CLI that ran is not a missing CLI: %v", c.name, err)
		}
	}
}

func TestRunPlainFailurePassesThrough(t *testing.T) {
	f := &fakeCLI{answer: func(int, []string) (string, string, int) { return "partial", "boom: not found", 7 }}
	r, err := f.cli("github").Run(context.Background(), []string{"issue", "view", "9"}, nil)
	if err != nil || r.ExitCode != 7 || string(r.Stdout) != "partial" || string(r.Stderr) != "boom: not found" || len(f.calls) != 1 {
		t.Fatalf("got %+v, %v after %d calls", r, err, len(f.calls))
	}
}

func TestRunMissingCLI(t *testing.T) {
	for p, cli := range map[string]string{"github": "gh", "gitlab": "glab"} {
		f := &fakeCLI{}
		c := f.cli(p)
		c.LookPath = func(string) (string, error) { return "", exec.ErrNotFound }
		_, err := c.Run(context.Background(), []string{"issue", "list"}, nil)
		if !IsKind(err, KindUnavailable) || !IsCLIMissing(err) || err.Error() != cli+" is not installed" || len(f.calls) != 0 {
			t.Errorf("%s: %v", p, err)
		}
	}
}

// TestResolveProvider pins the one forge rule at its seam, an origin fake: a
// named provider decides, then the origin host; no origin is local for both
// kinds; an origin naming no forge refuses an actor and is an announced github
// for a reader.
func TestResolveProvider(t *testing.T) {
	origin := func(url string, code int) git.Runner {
		return func(_ context.Context, dir string, args ...string) (git.Result, error) {
			if strings.Join(args, " ") != "remote get-url origin" || dir != "/repo" {
				return git.Result{}, fmt.Errorf("unexpected git %q in %q", args, dir)
			}
			return git.Result{Stdout: url + "\n", ExitCode: code}, nil
		}
	}
	gh := origin("git@github.com:o/r.git", 0)
	odd := origin("https://example.com/o/r", 0)
	for _, c := range []struct {
		kind             ForgeKind
		want, configured string
		x                git.Runner
		out, how         string
	}{
		{ForgeActor, "gitlab", "github", gh, "gitlab", HowFlag},
		{ForgeActor, "auto", "gitlab", gh, "gitlab", HowConfig},
		{ForgeActor, "", "github", gh, "github", HowConfig},
		{ForgeActor, "", "auto", gh, "github", HowOrigin},
		{ForgeActor, "", "bogus", origin("https://gitlab.example.com/o/r", 0), "gitlab", HowOrigin},
		{ForgeActor, "", "auto", origin("", 2), "local", HowNoOrigin},
		{ForgeReader, "", "auto", origin("", 2), "local", HowNoOrigin},
		{ForgeActor, "", "auto", origin("", 0), "local", HowNoOrigin},
		{ForgeActor, "", "local", gh, "local", HowConfig},
		{ForgeActor, "local", "github", gh, "local", HowFlag},
		{ForgeReader, "", "github", odd, "github", HowConfig},
		{ForgeReader, "", "auto", odd, "github", HowAssumed},
		{ForgeActor, "", "auto", odd, "", ""},
	} {
		r, err := ResolveProvider(context.Background(), c.kind, c.want, c.configured, "/repo", c.x)
		if c.out == "" {
			var ufe *UnknownForgeError
			if !errors.Is(err, ErrUnknownForge) || !strings.Contains(err.Error(), "cannot determine the forge from origin https://example.com/o/r (set forge.provider)") ||
				!errors.As(err, &ufe) || ufe.Origin != "https://example.com/o/r" {
				t.Errorf("%+v: %+v, %v", c, r, err)
			}
			continue
		}
		if r.Provider != c.out || r.How != c.how || err != nil {
			t.Errorf("%+v: %+v, %v; want %s by %s", c, r, err, c.out, c.how)
		}
		if note := r.Note(); (c.how == HowAssumed) != (note != "") {
			t.Errorf("%+v: note %q", c, note)
		}
	}
	r, _ := ResolveProvider(context.Background(), ForgeReader, "", "", "/repo", odd)
	if want := "origin https://example.com/o/r names no forge; assumed github (set forge.provider)"; r.Note() != want {
		t.Errorf("note = %q, want %q", r.Note(), want)
	}
}

// TestProviderFromURL pins the classification table, which the retired
// issues-provider helper agreed with on every row.
func TestProviderFromURL(t *testing.T) {
	cases := map[string]string{
		"git@github.com:o/r.git":                 "github",
		"https://github.com/o/r":                 "github",
		"ssh://git@GitHub.Example.com/o/r":       "github",
		"https://gitlab.com/o/r.git":             "gitlab",
		"git@gitlab.internal:grp/sub/r.git":      "gitlab",
		"https://code.example.com/github/r":      "unknown",
		"https://example.com/o/r":                "unknown",
		"/srv/mirrors/github-r":                  "github",
		"file:///srv/r":                          "unknown",
		"https://user@gitlab.example.com:8443/r": "gitlab",
	}
	for url, want := range cases {
		if got := ProviderFromURL(url); got != want {
			t.Errorf("ProviderFromURL(%q) = %q, want %q", url, got, want)
		}
	}
}

func TestSettingsFromConfig(t *testing.T) {
	parse := func(s string) any {
		v, err := jsonx.Decode([]byte(s))
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	def := Settings{Provider: "auto", Source: "file", RetryWait: 60 * time.Second, NotPlannedLabel: "not-planned", Remote: "origin"}
	for _, c := range []struct {
		cfg  any
		want Settings
	}{
		{nil, def},
		{parse(`{}`), def},
		{parse(`{"forge":{"provider":null},"issues":{"source":null}}`), def},
		{parse(`{"forge":{"provider":"gitlab"},"git":{"remote":"upstream"},"issues":{"source":"jira","labels":{"notPlanned":"wontfix"}}}`),
			Settings{Provider: "gitlab", Source: "jira", RetryWait: 60 * time.Second, NotPlannedLabel: "wontfix", Remote: "upstream"}},
		// an unmigrated legacy config keeps deciding
		{parse(`{"backlog":{"backend":"issues"},"issues":{"provider":"gitlab"}}`),
			Settings{Provider: "gitlab", Source: "gitlab", RetryWait: 60 * time.Second, NotPlannedLabel: "not-planned", Remote: "origin"}},
	} {
		c.want.Labels, _ = config.ResolvedLabels(c.cfg)
		if got := SettingsFromConfig(c.cfg); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%v: %+v, want %+v", c.cfg, got, c.want)
		}
	}
}

// TestReadSettingsRefusesInvalidKeys: where SettingsFromConfig defaults an
// invalid forge.provider or issues.source, ReadSettings fails with the one
// ValidateConfig error instead.
func TestReadSettingsRefusesInvalidKeys(t *testing.T) {
	for _, raw := range []string{`{"issues":{"source":"svn"}}`, `{"forge":{"provider":"bitbucket"}}`} {
		cfg, err := jsonx.Decode([]byte(raw))
		if err != nil {
			t.Fatal(err)
		}
		want := ValidateConfig(cfg)
		if want == nil {
			t.Fatalf("%s: ValidateConfig accepts it", raw)
		}
		if _, err := ReadSettings(cfg); err == nil || err.Error() != want.Error() || !IsKind(err, KindInternal) {
			t.Errorf("%s: ReadSettings err = %v, want %v", raw, err, want)
		}
	}
	cfg, _ := jsonx.Decode([]byte(`{"issues":{"source":"jira"}}`))
	if s, err := ReadSettings(cfg); err != nil || !reflect.DeepEqual(s, SettingsFromConfig(cfg)) {
		t.Errorf("valid config: %+v, %v", s, err)
	}
}

func TestAdapterParseErrors(t *testing.T) {
	answers := map[string]string{
		"issue view":   "not json",
		"issue create": "created, no url",
		"api":          "[1][",
	}
	f := &fakeCLI{answer: func(_ int, args []string) (string, string, int) {
		return answers[args[0]+" "+args[1]], "", 0
	}}
	f2 := &fakeCLI{answer: func(int, []string) (string, string, int) { return "[{}] {}", "", 0 }}
	gh := &GitHub{base: base{cli: f.cli("github"), closing: closingGH}}
	_, err1 := gh.Get(context.Background(), NumKey(1), false)
	_, err2 := gh.Create(context.Background(), "t", "b", nil, "")
	_, err3 := (&GitHub{base: base{cli: f2.cli("github"), closing: closingGH}}).Comments(context.Background(), NumKey(1))
	for i, err := range []error{err1, err2, err3} {
		var e *Error
		if !errors.As(err, &e) || e.Kind != KindFailed || e.Code != 1 {
			t.Errorf("case %d: %#v", i, err)
		}
	}
}

func TestPagesConcatenates(t *testing.T) {
	f := &fakeCLI{answer: func(int, []string) (string, string, int) {
		return `[{"id":1,"body":"a","user":{"login":"x"}}]` + "\n" + `[{"id":"IC_2","body":"b"}]` + "\n", "", 0
	}}
	cs, err := (&GitHub{base: base{cli: f.cli("github"), closing: closingGH}}).Comments(context.Background(), NumKey(5))
	want := []Comment{{ID: "1", Body: "a", Author: "x"}, {ID: "IC_2", Body: "b"}}
	if err != nil || !reflect.DeepEqual(cs, want) {
		t.Fatalf("%+v, %v", cs, err)
	}
	if f.last() != "gh api repos/{owner}/{repo}/issues/5/comments --paginate" {
		t.Fatalf("ran %q", f.last())
	}
}

// The two constructors of the seam: the forge resolves from forge.provider and
// origin (no remote is local), the issue tracker from issues.source.
func TestNewForgeAndNewIssueTracker(t *testing.T) {
	origin := func(url string, code int) Option {
		return func(c *CLI) {
			WithExec(func(context.Context, proc.Cmd) (proc.Result, error) {
				return proc.Result{}, nil
			}, func(string) (string, error) { return "/bin/x", nil })(c)
			WithGit(func(context.Context, string, ...string) (git.Result, error) {
				return git.Result{Stdout: url + "\n", ExitCode: code}, nil
			})(c)
		}
	}
	ctx := context.Background()

	// forge: auto resolves from origin; no remote is local; local is the sentinel.
	if f, err := NewForge(ctx, Settings{Provider: "auto"}, "", "/repo", origin("git@github.com:o/r.git", 0)); err != nil || f.Provider() != "github" {
		t.Errorf("auto+github origin: %v, %v", f, err)
	}
	if _, err := NewForge(ctx, Settings{Provider: "auto"}, "", "/repo", origin("", 2)); !errors.Is(err, ErrLocalForge) {
		t.Errorf("auto, no remote: %v, want ErrLocalForge", err)
	}
	if _, err := NewForge(ctx, Settings{Provider: "local"}, "", "/repo", origin("git@github.com:o/r.git", 0)); !errors.Is(err, ErrLocalForge) {
		t.Errorf("local: %v, want ErrLocalForge", err)
	}
	if f, err := NewForge(ctx, Settings{Provider: "gitlab"}, "", "/repo", origin("", 2)); err != nil || f.Provider() != "gitlab" {
		t.Errorf("explicit gitlab, no remote: %v, %v", f, err)
	}

	// issue tracker: source decides, whatever the origin or forge says.
	if it, err := NewIssueTracker(ctx, Settings{Source: "gitlab", Provider: "github"}, "", "/repo", origin("git@github.com:o/r.git", 0)); err != nil || it.Provider() != "gitlab" {
		t.Errorf("gitlab source: %v, %v", it, err)
	}
	if _, err := NewIssueTracker(ctx, Settings{Source: "file"}, "", "/repo"); !errors.Is(err, ErrNoIssueTracker) {
		t.Errorf("file source: %v", err)
	}
	if _, err := NewIssueTracker(ctx, Settings{Source: "linear", LinearTeam: "ENG"}, "", "/repo"); !IsKind(err, KindUnavailable) || !strings.Contains(err.Error(), "issues.connection") {
		t.Errorf("linear source, no connection: %v", err)
	}
	if _, err := NewIssueTracker(ctx, Settings{Source: "jira", JiraProject: "PROJ"}, "", "/repo"); !IsKind(err, KindUnavailable) || !strings.Contains(err.Error(), "issues.connection") {
		t.Errorf("jira source, no connection: %v", err)
	}
	jiraConn := WithConnections(func(_ context.Context, name string) (connections.Connection, string, error) {
		return connections.Connection{Name: name, Kind: "jira", Site: "https://acme.example", User: "me@acme.example", Deployment: connections.DeploymentCloud}, "tok", nil
	})
	if it, err := NewIssueTracker(ctx, Settings{Source: "jira", Connection: "work", JiraProject: "PROJ"}, "", "/repo", jiraConn); err != nil || it.Provider() != "jira" {
		t.Errorf("jira source: %v, %v", it, err)
	}
	// a legacy "issues backend" with no named provider resolves from origin.
	if it, err := NewIssueTracker(ctx, Settings{Source: "issues"}, "", "/repo", origin("https://gitlab.com/o/r", 0)); err != nil || it.Provider() != "gitlab" {
		t.Errorf("legacy issues: %v, %v", it, err)
	}
	// issues.source forge: each repo's own forge, resolved from its own origin.
	if it, err := NewIssueTracker(ctx, Settings{Source: "forge", Provider: "auto"}, "", "/repo", origin("https://gitlab.com/o/r", 0)); err != nil || it.Provider() != "gitlab" {
		t.Errorf("forge source, gitlab origin: %v, %v", it, err)
	}
	if it, err := NewIssueTracker(ctx, Settings{Source: "forge", Provider: "auto"}, "", "/repo", origin("git@github.com:o/r.git", 0)); err != nil || it.Provider() != "github" {
		t.Errorf("forge source, github origin: %v, %v", it, err)
	}
	if _, err := NewIssueTracker(ctx, Settings{Source: "forge", Provider: "auto"}, "", "/repo", origin("", 2)); !IsKind(err, KindUnavailable) || !strings.Contains(err.Error(), "issues.source is forge, but the forge of /repo is local (no origin remote): there is no tracker to read") {
		t.Errorf("forge source, no remote: %v", err)
	}
	// a file backlog with a github forge still has a forge.
	if f, err := NewForge(ctx, Settings{Source: "file", Provider: "github"}, "", "/repo", origin("", 2)); err != nil || f.Provider() != "github" {
		t.Errorf("file source, github forge: %v, %v", f, err)
	}
}

// issues.source forge on an origin naming no forge: the tracker reads as a
// ForgeReader (an announced github) and refuses every write as an actor, with
// the origin in the reason (#889).
func TestForgeIssueTrackerReadsAssumedGitHubAndRefusesWrites(t *testing.T) {
	ctx := context.Background()
	var calls []string
	x := func(_ context.Context, cmd proc.Cmd) (proc.Result, error) {
		calls = append(calls, cmd.Name+" "+strings.Join(cmd.Args, " "))
		return proc.Result{Stdout: "[]"}, nil
	}
	it, err := NewIssueTracker(ctx, Settings{Source: "forge", Provider: "auto"}, "", "/repo", WithExec(x, func(string) (string, error) { return "/fake", nil }), WithGit(originGit("https://git.example.com/o/r.git")))
	if err != nil || it.Provider() != "github" {
		t.Fatalf("forge source, unknown origin: %v, %v", it, err)
	}
	if want := "origin https://git.example.com/o/r.git names no forge; assumed github (set forge.provider)"; AssumedNote(it) != want {
		t.Errorf("note = %q, want %q", AssumedNote(it), want)
	}
	if _, err := it.List(ctx, ListFilter{}); err != nil || len(calls) != 1 {
		t.Errorf("a read goes through: %v %q", err, calls)
	}
	_, err = it.AddComment(ctx, NumKey(1), "hi")
	var ufe *UnknownForgeError
	if !errors.As(err, &ufe) || !errors.Is(err, ErrUnknownForge) || ufe.Origin != "https://git.example.com/o/r.git" ||
		!strings.Contains(err.Error(), "cannot determine the forge from origin https://git.example.com/o/r.git") || len(calls) != 1 {
		t.Errorf("a write is refused before the CLI runs: %v %q", err, calls)
	}
	if err := it.Close(ctx, NumKey(1), "", ""); !errors.Is(err, ErrUnknownForge) {
		t.Errorf("close: %v", err)
	}
	gh, _ := NewIssueTracker(ctx, Settings{Source: "github"}, "", "/repo", WithExec(x, func(string) (string, error) { return "/fake", nil }))
	if AssumedNote(gh) != "" {
		t.Errorf("a named tracker assumed nothing: %q", AssumedNote(gh))
	}
}

// An invalid forge.provider or issues.source is a corrupt config (exit 70),
// not a silent default.
func TestFromConfigConstructorsRejectAnInvalidSource(t *testing.T) {
	ctx := context.Background()
	for _, raw := range []string{`{"forge":{"provider":"bitbucket"}}`, `{"issues":{"source":"svn"}}`} {
		cfg, _ := jsonx.Decode([]byte(raw))
		if err := ValidateConfig(cfg); !IsKind(err, KindInternal) {
			t.Errorf("%s: ValidateConfig %v", raw, err)
		}
		if _, err := NewForgeFromConfig(ctx, cfg, "", "/repo"); !IsKind(err, KindInternal) {
			t.Errorf("%s: NewForgeFromConfig %v", raw, err)
		}
		if _, err := NewIssueTrackerFromConfig(ctx, cfg, "/repo"); !IsKind(err, KindInternal) {
			t.Errorf("%s: NewIssueTrackerFromConfig %v", raw, err)
		}
	}
}

// A read whose gh call dies with its own "context canceled" or "deadline
// exceeded" (#3159) runs once more; a second failure is a classified
// unavailable error (exit 5), never an internal one (exit 70).
func TestRunRetriesReadOnceOnContextFailure(t *testing.T) {
	for _, msg := range []string{"context canceled", "Post \"x\": context deadline exceeded"} {
		f := &fakeCLI{answer: func(n int, _ []string) (string, string, int) {
			if n == 1 {
				return "", msg, 1
			}
			return "[]", "", 0
		}}
		r, err := f.cli("github").Run(context.Background(), []string{"issue", "list"}, nil)
		if err != nil || r.ExitCode != 0 || len(f.calls) != 2 {
			t.Fatalf("%q: err=%v exit=%d calls=%d, want one retry that succeeds", msg, err, r.ExitCode, len(f.calls))
		}
	}
	f := &fakeCLI{answer: func(int, []string) (string, string, int) { return "", "context canceled", 1 }}
	_, err := f.cli("github").Run(context.Background(), []string{"issue", "view", "5"}, nil)
	var te *Error
	if !errors.As(err, &te) || te.Kind != KindUnavailable || len(f.calls) != 2 {
		t.Fatalf("err=%v calls=%d, want KindUnavailable after exactly one retry", err, len(f.calls))
	}
}

func TestRunDoesNotRetryAWriteOnContextFailure(t *testing.T) {
	f := &fakeCLI{answer: func(int, []string) (string, string, int) { return "", "context canceled", 1 }}
	r, err := f.cli("github").Run(context.Background(), []string{"issue", "comment", "5", "--body", "x"}, nil)
	if err != nil || r.ExitCode != 1 || len(f.calls) != 1 {
		t.Fatalf("err=%v exit=%d calls=%d, want the write run once", err, r.ExitCode, len(f.calls))
	}
}

// A per-attempt timeout on a read is retried once too.
func TestRunRetriesReadOnceOnAttemptTimeout(t *testing.T) {
	calls := 0
	c := &CLI{Provider: "github", Timeout: 20 * time.Millisecond, LookPath: func(string) (string, error) { return "/fake", nil },
		Exec: func(ctx context.Context, _ proc.Cmd) (proc.Result, error) {
			calls++
			if calls == 1 {
				<-ctx.Done()
				return proc.Result{}, ctx.Err()
			}
			return proc.Result{Stdout: "[]"}, nil
		}}
	if _, err := c.Run(context.Background(), []string{"issue", "list"}, nil); err != nil || calls != 2 {
		t.Fatalf("err=%v calls=%d, want the timed-out read retried once", err, calls)
	}
}

// A canceled caller (a signal) is not retried and keeps its cause, so the
// dispatcher can answer 130 instead of 70.
func TestRunKeepsCancelCause(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	f := &fakeCLI{}
	c := f.cli("github")
	c.Exec = func(ctx context.Context, _ proc.Cmd) (proc.Result, error) {
		return proc.Result{}, ctx.Err()
	}
	_, err := c.Run(ctx, []string{"issue", "list"}, nil)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err=%v, want it to wrap context.Canceled", err)
	}
}

// Cancelling during the rate-limit wait keeps the cause, so the dispatcher
// answers 130 instead of 70.
func TestRunRateLimitWaitKeepsCancelCause(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	f := &fakeCLI{answer: func(int, []string) (string, string, int) {
		cancel()
		return "", "API rate limit exceeded", 1
	}}
	c := f.cli("github")
	c.Sleep = nil
	c.RetryWait = time.Hour
	_, err := c.Run(ctx, []string{"issue", "view", "1"}, nil)
	if !IsKind(err, KindInternal) || !errors.Is(err, context.Canceled) {
		t.Fatalf("err=%v, want KindInternal wrapping context.Canceled", err)
	}
}
