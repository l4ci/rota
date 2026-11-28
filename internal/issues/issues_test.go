package issues

import (
	"context"
	"errors"
	"github.com/l4ci/rota/internal/jsonx"
	"os/exec"
	"slices"
	"strings"
	"testing"

	"github.com/l4ci/rota/internal/backlog/trackertest"
	"github.com/l4ci/rota/internal/connections"
	"github.com/l4ci/rota/internal/git"
	"github.com/l4ci/rota/internal/gittest"
	"github.com/l4ci/rota/internal/proc"
	"github.com/l4ci/rota/internal/tracker"
	"github.com/l4ci/rota/internal/tracker/itsaplantest"
	"github.com/l4ci/rota/internal/tracker/jiratest"
	"github.com/l4ci/rota/internal/tracker/lineartest"
)

// forge is a scripted gh and glab: calls records every argument list; reply
// answers by the joined arguments (first prefix that matches), and git remote
// answers with origin.
type forge struct {
	origin string
	calls  []string
	reply  map[string]reply
}

type reply struct {
	out, err string
	code     int
}

func (f *forge) env(t *testing.T) Env {
	exe := func(_ context.Context, cmd proc.Cmd) (proc.Result, error) {
		line := strings.Join(cmd.Args, " ")
		f.calls = append(f.calls, cmd.Name+" "+line)
		for prefix, r := range f.reply {
			if strings.HasPrefix(line, prefix) {
				return proc.Result{Stdout: r.out, Stderr: r.err, ExitCode: r.code}, nil
			}
		}
		return proc.Result{}, nil
	}
	look := func(n string) (string, error) { return "/fake/" + n, nil }
	gitSeam := func(context.Context, string, ...string) (git.Result, error) {
		if f.origin == "" {
			return git.Result{Stderr: "fatal: no origin", ExitCode: 2}, nil
		}
		return git.Result{Stdout: f.origin + "\n"}, nil
	}
	return Env{Opts: []tracker.Option{tracker.WithExec(exe, look), tracker.WithGit(gitSeam)}}
}

func (f *forge) did(prefix string) bool {
	for _, c := range f.calls {
		if strings.HasPrefix(c, prefix) {
			return true
		}
	}
	return false
}

const gh, gl = "https://github.com/o/r.git", "https://gitlab.com/o/r.git"

func TestLabelGitHub(t *testing.T) {
	ctx := context.Background()
	view := reply{out: `{"labels": [{"name": "have"}]}`}
	known := reply{out: `[{"name": "have"}, {"name": "new"}]`}
	none := reply{out: `[]`}
	// read-back after the write: the issue as the forge holds it then
	withNew := reply{out: `{"labels": [{"name": "have"}, {"name": "new"}, {"name": "x"}]}`}
	without := reply{out: `{"labels": []}`}
	rb := "api repos/{owner}/{repo}/issues/3"
	labelList := "api repos/{owner}/{repo}/labels?per_page=100"
	cases := []struct {
		name        string
		add         bool
		label       string
		auto        bool
		replies     map[string]reply
		wantChanged bool
		wantErr     bool
		wantCalls   []string
		noCalls     []string
	}{
		{"add present", true, "have", true, map[string]reply{"issue view": view, labelList: known, rb: view}, false, false, []string{"gh api -X POST repos/{owner}/{repo}/issues/3/labels"}, nil},
		{"add new", true, "new", true, map[string]reply{"issue view": view, labelList: known, rb: withNew}, true, false, []string{"gh api -X POST repos/{owner}/{repo}/issues/3/labels"}, nil},
		{"remove present", false, "have", true, map[string]reply{"issue view": view, rb: without}, true, false, []string{"gh api -X DELETE repos/{owner}/{repo}/issues/3/labels/have"}, nil},
		{"remove absent", false, "gone", true, map[string]reply{"issue view": view, rb: view}, false, false, nil, nil},
		{"unreadable issue", true, "x", true, map[string]reply{"issue view": {code: 1, err: "nope"}, labelList: reply{out: `[{"name": "x"}]`}, rb: withNew}, true, false, []string{"gh api -X POST repos/{owner}/{repo}/issues/3/labels"}, nil},
		{"create the label", true, "new", true, map[string]reply{"issue view": view, labelList: none, rb: withNew}, true, false, []string{"gh label create new --force", "gh api -X POST repos/{owner}/{repo}/issues/3/labels"}, nil},
		{"no creation allowed", true, "new", false, map[string]reply{"issue view": view, labelList: none}, false, true, nil, []string{"gh label create", "gh api -X POST"}},
		{"other failure", true, "new", true, map[string]reply{"issue view": view, labelList: known, "api -X POST": {code: 1, err: "server exploded"}}, false, true, nil, nil},
	}
	for _, c := range cases {
		f := &forge{origin: gh, reply: c.replies}
		changed, err := Label(ctx, f.env(t), "", tracker.NumKey(3), c.label, c.add, c.auto)
		if changed != c.wantChanged && err == nil || (err != nil) != c.wantErr {
			t.Errorf("%s: changed=%v err=%v", c.name, changed, err)
		}
		for _, w := range c.wantCalls {
			if !f.did(w) {
				t.Errorf("%s: missing call %q in %q", c.name, w, f.calls)
			}
		}
		for _, w := range c.noCalls {
			if f.did(w) {
				t.Errorf("%s: unexpected call %q in %q", c.name, w, f.calls)
			}
		}
	}
}

func TestLabelGitLab(t *testing.T) {
	ctx := context.Background()
	f := &forge{origin: gl, reply: map[string]reply{"issue view": {out: `{"labels": ["have"]}`}}}
	changed, err := Label(ctx, f.env(t), "", tracker.NumKey(3), "have", true, true)
	if err != nil || changed {
		t.Errorf("add present: %v %v", changed, err)
	}
	// glab creates a missing label on the update itself
	if f.did("glab label create") || !f.did("glab issue update 3 --label have") {
		t.Errorf("calls %q", f.calls)
	}
	f = &forge{origin: gl, reply: map[string]reply{"issue view": {out: `{"labels": ["have"]}`}}}
	if changed, err := Label(ctx, f.env(t), "", tracker.NumKey(3), "have", false, true); err != nil || !changed || !f.did("glab issue update 3 --unlabel have") {
		t.Errorf("remove: %v %v %q", changed, err, f.calls)
	}
	f = &forge{origin: gl}
	if _, err := Label(ctx, f.env(t), "", tracker.NumKey(3), "x", true, false); err != nil || f.did("glab label create") {
		t.Errorf("no creation: %v %q", err, f.calls)
	}
	// no origin: the forge is local, there is no tracker host
	f = &forge{}
	if _, err := Label(ctx, f.env(t), "", tracker.NumKey(3), "x", true, true); !errors.Is(err, ErrNoProvider) || !strings.Contains(err.Error(), "the forge is local") {
		t.Errorf("local forge: %v", err)
	}
	// an origin naming no forge: a write is the actor refusal, naming the origin
	f = &forge{origin: "https://git.example.com/o/r.git"}
	if _, err := Label(ctx, f.env(t), "", tracker.NumKey(3), "x", true, true); !errors.Is(err, tracker.ErrUnknownForge) ||
		!strings.Contains(err.Error(), "cannot label upstream issue: cannot determine the forge from origin https://git.example.com/o/r.git") || len(f.calls) != 0 {
		t.Errorf("unknown origin: %v %q", err, f.calls)
	}
	// a missing issue is not found, any other forge failure is not
	f = &forge{origin: gh, reply: map[string]reply{"api -X DELETE": {code: 1, err: "HTTP 404: Not Found"}, "api -X POST": {code: 1, err: "HTTP 404: Not Found"}, "api repos/{owner}/{repo}/issues/99": {code: 1, err: "HTTP 404: Not Found"}}}
	if _, err := Label(ctx, f.env(t), "", tracker.NumKey(99), "x", false, false); !tracker.IsKind(err, tracker.KindNotFound) {
		t.Errorf("missing issue: %v", err)
	}
	f = &forge{origin: gh, reply: map[string]reply{"api -X POST": {code: 1, err: "HTTP 500: server error"}, "api -X DELETE": {code: 1, err: "HTTP 500: server error"}}}
	if _, err := Label(ctx, f.env(t), "", tracker.NumKey(99), "x", false, false); !tracker.IsKind(err, tracker.KindFailed) {
		t.Errorf("forge error: %v", err)
	}
}

// changed matches label names by the tracker's own rule: GitHub folds case,
// so removing Bug from an issue labelled bug changes it; GitLab matches
// exactly, so there Bug is absent and nothing changes.
func TestLabelChangedFollowsLabelRule(t *testing.T) {
	ctx := context.Background()
	rb := "api repos/{owner}/{repo}/issues/3"
	f := &forge{origin: gh, reply: map[string]reply{"issue view": {out: `{"labels": [{"name": "bug"}]}`}, rb: {out: `{"labels": []}`}}}
	if changed, err := Label(ctx, f.env(t), "", tracker.NumKey(3), "Bug", false, false); err != nil || !changed {
		t.Errorf("github remove Bug from bug: changed=%v err=%v", changed, err)
	}
	f = &forge{origin: gl, reply: map[string]reply{"issue view": {out: `{"labels": ["bug"]}`}}}
	if changed, err := Label(ctx, f.env(t), "", tracker.NumKey(3), "Bug", false, false); err != nil || changed {
		t.Errorf("gitlab remove Bug from bug: changed=%v err=%v", changed, err)
	}
}

// TestInvalidConfigIsNotDefaulted: an invalid issues.source or forge.provider
// fails the verbs built on it with ValidateConfig's error instead
// of resolving as the default.
func TestInvalidConfigIsNotDefaulted(t *testing.T) {
	ctx := context.Background()
	for _, raw := range []string{`{"issues":{"source":"svn"}}`, `{"forge":{"provider":"bitbucket"}}`} {
		cfg, err := jsonx.Decode([]byte(raw))
		if err != nil {
			t.Fatal(err)
		}
		f := &forge{origin: gh}
		env := f.env(t)
		env.Config = cfg
		if _, err := Label(ctx, env, "", tracker.NumKey(99), "x", true, false); !tracker.IsKind(err, tracker.KindInternal) {
			t.Errorf("%s: Label err = %v, want KindInternal", raw, err)
		}
	}
}

// gitProject is a repo with one commit, for the commit checks of Close.
func gitProject(t *testing.T) (dir, sha string) {
	t.Helper()
	dir = t.TempDir()
	gittest.Init(t, dir, "main")
	sha = gittest.Commit(t, dir, "init", "a", "x")
	return dir, sha
}

func TestCloseGitHub(t *testing.T) {
	ctx := context.Background()
	dir, sha := gitProject(t)
	f := &forge{origin: gh, reply: map[string]reply{"issue view": {out: `{"state": "OPEN"}`}}}
	changed, err := Close(ctx, f.env(t), dir, tracker.NumKey(12), "HEAD", "B07")
	if err != nil || !changed {
		t.Fatalf("%v %v", changed, err)
	}
	if want := "gh issue close 12 --reason completed --comment Closed by rota: shipped in " + sha + " ([B07])\n\n<!-- rota:shipped -->"; !f.did(want) {
		t.Errorf("calls %q, want %q", f.calls, want)
	}
	// already closed: no write
	f = &forge{origin: gh, reply: map[string]reply{"issue view": {out: `{"state": "CLOSED"}`}}}
	if changed, err := Close(ctx, f.env(t), dir, tracker.NumKey(12), sha, ""); err != nil || changed || f.did("gh issue close") {
		t.Errorf("already closed: %v %v %q", changed, err, f.calls)
	}
	// a failed state read still closes; no item leaves no suffix
	f = &forge{origin: gh, reply: map[string]reply{"issue view": {code: 1, err: "x"}}}
	if changed, err := Close(ctx, f.env(t), dir, tracker.NumKey(12), sha, ""); err != nil || !changed || !f.did("gh issue close 12 --reason completed --comment Closed by rota: shipped in "+sha) || f.did("gh issue close 12 --reason completed --comment Closed by rota: shipped in "+sha+" (") {
		t.Errorf("unreadable state: %v %v %q", changed, err, f.calls)
	}
	// a failing close
	f = &forge{origin: gh, reply: map[string]reply{"issue close": {code: 1, err: "denied"}}}
	var te *tracker.Error
	if _, err := Close(ctx, f.env(t), dir, tracker.NumKey(12), sha, ""); !errors.As(err, &te) || te.Message != "denied" {
		t.Errorf("failing close: %v", err)
	}
}

func TestCloseGitLab(t *testing.T) {
	ctx := context.Background()
	dir, sha := gitProject(t)
	f := &forge{origin: gl, reply: map[string]reply{"issue view": {out: `{"state": "opened"}`}}}
	if changed, err := Close(ctx, f.env(t), dir, tracker.NumKey(3), sha, "F2"); err != nil || !changed {
		t.Fatalf("%v %v", changed, err)
	}
	note, closeCall := -1, -1
	for i, c := range f.calls {
		if c == "glab issue note 3 -m Closed by rota: shipped in "+sha+" ([F2])\n\n<!-- rota:shipped -->" {
			note = i
		}
		if c == "glab issue close 3" {
			closeCall = i
		}
	}
	if note < 0 || closeCall < note {
		t.Errorf("comment must precede the close: %q", f.calls)
	}
	f = &forge{origin: gl, reply: map[string]reply{"issue view": {out: `{"state": "closed"}`}}}
	if changed, err := Close(ctx, f.env(t), dir, tracker.NumKey(3), sha, ""); err != nil || changed || f.did("glab issue close") || f.did("glab issue note") {
		t.Errorf("already closed: %v %v %q", changed, err, f.calls)
	}
}

func TestCloseRefusals(t *testing.T) {
	ctx := context.Background()
	dir, sha := gitProject(t)
	f := &forge{origin: gh}
	for _, c := range []string{"deadbeef", "-x", "--output=y"} {
		if _, err := Close(ctx, f.env(t), dir, tracker.NumKey(1), c, ""); !errors.Is(err, ErrCommitNotFound) {
			t.Errorf("commit %q: %v", c, err)
		}
	}
	if len(f.calls) != 0 {
		t.Errorf("a forge call before the commit check: %q", f.calls)
	}
	var te *tracker.Error
	if _, err := Close(ctx, (&forge{}).env(t), dir, tracker.NumKey(1), sha, ""); !errors.Is(err, ErrNoProvider) {
		t.Errorf("unknown provider: %v", err)
	}
	f = &forge{origin: gh, reply: map[string]reply{"issue close": {code: 1, err: "GraphQL: Could not resolve to an Issue with the number of 99."}}}
	if _, err := Close(ctx, f.env(t), dir, tracker.NumKey(99), sha, ""); !tracker.IsKind(err, tracker.KindNotFound) {
		t.Errorf("missing issue: %v", err)
	}
	f = &forge{origin: gh, reply: map[string]reply{"auth status": {code: 1}}}
	if _, err := Close(ctx, f.env(t), dir, tracker.NumKey(1), sha, ""); !errors.As(err, &te) || te.Kind != tracker.KindUnavailable {
		t.Errorf("unauthenticated: %v", err)
	}
}

func TestStillOpen(t *testing.T) {
	ctx := context.Background()
	cases := []struct {
		provider string
		reply    reply
		want     bool
	}{
		{"github", reply{out: `{"state": "OPEN"}`}, true},
		{"github", reply{out: `{"state": "CLOSED"}`}, false},
		{"github", reply{code: 1, err: "gone"}, false},
		{"gitlab", reply{out: `{"state": "opened"}`}, true},
		{"gitlab", reply{out: `{"state": "closed"}`}, false},
		{"gitlab", reply{out: `[`}, false},
		{"gitlab", reply{code: 1}, false},
	}
	for _, c := range cases {
		f := &forge{reply: map[string]reply{"issue view": c.reply}}
		if got := StillOpen(ctx, f.env(t), c.provider, "", tracker.NumKey(5)); got != c.want {
			t.Errorf("%s %+v: %v", c.provider, c.reply, got)
		}
	}
	// a missing CLI drops the entry
	env := Env{Opts: []tracker.Option{tracker.WithExec(nil, func(string) (string, error) { return "", exec.ErrNotFound })}}
	if StillOpen(ctx, env, "github", "", tracker.NumKey(5)) {
		t.Error("kept an entry without a CLI")
	}
}

// keyForge is a Jira-shaped tracker: the issue is PROJ-123, a number is not an
// issue there.
type keyForge struct{ *trackertest.Fake }

func (keyForge) CheckAuth(context.Context) error { return nil }

func keyEnv(t *testing.T) (Env, *keyForge) {
	t.Helper()
	k := &keyForge{&trackertest.Fake{Issues: []tracker.Issue{{Key: "PROJ-123", Title: "Widen", State: "open"}}}}
	env := (&forge{origin: gh}).env(t)
	env.Forge = func(context.Context, string, string) (Forge, error) { return k, nil }
	return env, k
}

// AC-3: label, close and the still-open check take a key.
func TestKeyIssueLabelCloseStillOpen(t *testing.T) {
	ctx := context.Background()
	env, k := keyEnv(t)
	key := tracker.IssueKey("PROJ-123")
	if changed, err := Label(ctx, env, "", key, "ready", true, false); err != nil || !changed {
		t.Fatalf("add: %v %v", changed, err)
	}
	if changed, err := Label(ctx, env, "", key, "ready", true, false); err != nil || changed {
		t.Errorf("a label already there is a no-op: %v %v", changed, err)
	}
	if changed, err := Label(ctx, env, "", key, "ready", false, false); err != nil || !changed {
		t.Errorf("remove: %v %v", changed, err)
	}
	if !StillOpen(ctx, env, "github", "", key) {
		t.Error("PROJ-123 is open")
	}
	dir, sha := gitProject(t)
	if changed, err := Close(ctx, env, dir, key, sha, "PROJ-123"); err != nil || !changed {
		t.Fatalf("close: %v %v", changed, err)
	}
	if k.Issues[0].State != "closed" {
		t.Errorf("state %q", k.Issues[0].State)
	}
	if StillOpen(ctx, env, "github", "", key) {
		t.Error("PROJ-123 is closed")
	}
	if changed, err := Close(ctx, env, dir, key, sha, ""); err != nil || changed {
		t.Errorf("closing twice: %v %v", changed, err)
	}
	if _, err := Label(ctx, env, "", "PROJ-999", "x", true, false); !tracker.IsKind(err, tracker.KindNotFound) {
		t.Errorf("unknown key: %v", err)
	}
}

// With issues.source jira, label and close act on the Jira issue through
// issues.connection, whatever the origin remote is.
func TestLabelCloseOnJiraSource(t *testing.T) {
	ctx := context.Background()
	s := jiratest.New(t, jiratest.Options{})
	conn := tracker.WithConnections(func(_ context.Context, name string) (connections.Connection, string, error) {
		return connections.Connection{Name: name, Kind: connections.KindJira, Site: s.URL, User: "me@example.com", Deployment: connections.DeploymentCloud}, "tok", nil
	})
	f := &forge{origin: gh}
	env := f.env(t)
	cfg, err := jsonx.Decode([]byte(`{"issues": {"source": "jira", "connection": "work", "jira": {"project": "PROJ"}}}`))
	if err != nil {
		t.Fatal(err)
	}
	env.Config = cfg
	env.Opts = append(env.Opts, conn)
	it, err := tracker.NewIssueTrackerFromConfig(ctx, env.Config, "", conn)
	if err != nil {
		t.Fatal(err)
	}
	key, err := it.Create(ctx, "Widen", "", nil, "")
	if err != nil {
		t.Fatal(err)
	}
	if changed, err := Label(ctx, env, "", key, "ready", true, false); err != nil || !changed {
		t.Fatalf("label: %v %v", changed, err)
	}
	if is, _ := it.Get(ctx, key, false); !slices.Contains(is.Labels, "ready") {
		t.Fatalf("labels %v", is.Labels)
	}
	dir, sha := gitProject(t)
	if changed, err := Close(ctx, env, dir, key, sha, ""); err != nil || !changed {
		t.Fatalf("close: %v %v", changed, err)
	}
	if st := s.StatusOf(string(key)); st != "Done" {
		t.Errorf("status %q", st)
	}
	if len(f.calls) != 0 {
		t.Errorf("a forge CLI ran: %q", f.calls)
	}
}

// On a Jira source label names match exactly, so removing Bug from an issue
// labelled bug changes nothing (AC-2 of #4209).
func TestLabelChangedExactOnJiraSource(t *testing.T) {
	ctx := context.Background()
	s := jiratest.New(t, jiratest.Options{})
	conn := tracker.WithConnections(func(_ context.Context, name string) (connections.Connection, string, error) {
		return connections.Connection{Name: name, Kind: connections.KindJira, Site: s.URL, User: "me@example.com", Deployment: connections.DeploymentCloud}, "tok", nil
	})
	env := (&forge{origin: gh}).env(t)
	cfg, err := jsonx.Decode([]byte(`{"issues": {"source": "jira", "connection": "work", "jira": {"project": "PROJ"}}}`))
	if err != nil {
		t.Fatal(err)
	}
	env.Config = cfg
	env.Opts = append(env.Opts, conn)
	it, err := tracker.NewIssueTrackerFromConfig(ctx, env.Config, "", conn)
	if err != nil {
		t.Fatal(err)
	}
	key, err := it.Create(ctx, "Widen", "", []string{"bug"}, "")
	if err != nil {
		t.Fatal(err)
	}
	if changed, err := Label(ctx, env, "", key, "Bug", false, false); err != nil || changed {
		t.Errorf("jira remove Bug from bug: changed=%v err=%v", changed, err)
	}
}

// With issues.source linear, label and close act on the Linear issue through
// issues.connection, whatever the origin remote is.
func TestLabelCloseOnLinearSource(t *testing.T) {
	ctx := context.Background()
	s := lineartest.New(t, lineartest.Options{})
	s.AddLabel("ready", "")
	conn := tracker.WithConnections(func(_ context.Context, name string) (connections.Connection, string, error) {
		return connections.Connection{Name: name, Kind: connections.KindLinear, Site: s.URL}, "lin_api_test", nil
	})
	f := &forge{origin: gh}
	env := f.env(t)
	cfg, err := jsonx.Decode([]byte(`{"issues": {"source": "linear", "connection": "work", "linear": {"team": "ENG"}}}`))
	if err != nil {
		t.Fatal(err)
	}
	env.Config = cfg
	env.Opts = append(env.Opts, conn)
	it, err := tracker.NewIssueTrackerFromConfig(ctx, env.Config, "", conn)
	if err != nil {
		t.Fatal(err)
	}
	key, err := it.Create(ctx, "Widen", "", nil, "")
	if err != nil {
		t.Fatal(err)
	}
	if changed, err := Label(ctx, env, "", key, "ready", true, false); err != nil || !changed {
		t.Fatalf("label: %v %v", changed, err)
	}
	if got := s.Labels(string(key)); !slices.Contains(got, "ready") {
		t.Fatalf("labels %v", got)
	}
	dir, sha := gitProject(t)
	if changed, err := Close(ctx, env, dir, key, sha, ""); err != nil || !changed {
		t.Fatalf("close: %v %v", changed, err)
	}
	if st := s.StateType(string(key)); st != "completed" {
		t.Errorf("state type %q", st)
	}
	if len(f.calls) != 0 {
		t.Errorf("a forge CLI ran: %q", f.calls)
	}
}

// With issues.source itsaplan, label and close act on the itsaplan issue
// through issues.connection, whatever the origin remote is.
func TestLabelCloseOnItsaplanSource(t *testing.T) {
	ctx := context.Background()
	s := itsaplantest.New(t, itsaplantest.Options{})
	conn := tracker.WithConnections(func(_ context.Context, name string) (connections.Connection, string, error) {
		return connections.Connection{Name: name, Kind: connections.KindItsaplan, Site: s.URL}, s.Key(), nil
	})
	f := &forge{origin: gh}
	env := f.env(t)
	cfg, err := jsonx.Decode([]byte(`{"issues": {"source": "itsaplan", "connection": "plan", "itsaplan": {"project": "MKT"}}}`))
	if err != nil {
		t.Fatal(err)
	}
	env.Config = cfg
	env.Opts = append(env.Opts, conn)
	key := tracker.IssueKey(s.Add(itsaplantest.Issue{Title: "Widen"}))
	if changed, err := Label(ctx, env, "", key, "ready", true, true); err != nil || !changed {
		t.Fatalf("label: %v %v", changed, err)
	}
	if got := s.Labels(string(key)); !slices.Contains(got, "ready") {
		t.Fatalf("labels %v", got)
	}
	dir, sha := gitProject(t)
	if changed, err := Close(ctx, env, dir, key, sha, ""); err != nil || !changed {
		t.Fatalf("close: %v %v", changed, err)
	}
	if len(f.calls) != 0 {
		t.Errorf("a forge CLI ran: %q", f.calls)
	}
}

// NewEnv reads the settings once: a later change to Config is not re-parsed.
func TestNewEnvParsesSettingsOnce(t *testing.T) {
	cfg, err := jsonx.Decode([]byte(`{"issues":{"source":"gitlab"}}`))
	if err != nil {
		t.Fatal(err)
	}
	env := NewEnv(cfg, nil, nil)
	if s, err := env.settings(); err != nil || s.Source != "gitlab" {
		t.Fatalf("first read: %+v %v", s, err)
	}
	env.Config = nil
	if s, err := env.settings(); err != nil || s.Source != "gitlab" {
		t.Errorf("second read re-parsed: %+v %v", s, err)
	}
}

// An explicit issues.source of github or gitlab wins over an origin naming the
// other forge, for label and close alike.
func TestSourceWinsOverOrigin(t *testing.T) {
	ctx := context.Background()
	for _, c := range []struct{ source, origin, cli string }{
		{"gitlab", gh, "glab"},
		{"github", gl, "gh"},
	} {
		f := &forge{origin: c.origin, reply: map[string]reply{
			"issue view":                                   {out: `{"labels": [{"name": "x"}], "state": "open"}`},
			"api repos/{owner}/{repo}/issues/3":            {out: `{"labels": [{"name": "x"}], "state": "open"}`},
			"api repos/{owner}/{repo}/labels?per_page=100": {out: `[{"name": "x"}]`},
		}}
		env := f.env(t)
		cfg, err := jsonx.Decode([]byte(`{"issues":{"source":"` + c.source + `"}}`))
		if err != nil {
			t.Fatal(err)
		}
		env.Config = cfg
		if _, err := Label(ctx, env, "", tracker.NumKey(3), "x", true, false); err != nil {
			t.Fatalf("%s label: %v", c.source, err)
		}
		dir, sha := gitProject(t)
		if _, err := Close(ctx, env, dir, tracker.NumKey(3), sha, ""); err != nil {
			t.Fatalf("%s close: %v", c.source, err)
		}
		for _, call := range f.calls {
			if !strings.HasPrefix(call, c.cli+" ") {
				t.Errorf("source %s origin %s: ran %q, want only %s", c.source, c.origin, call, c.cli)
			}
		}
		if len(f.calls) == 0 {
			t.Errorf("source %s: no forge call", c.source)
		}
	}
}
